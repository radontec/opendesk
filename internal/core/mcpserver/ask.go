package mcpserver

import (
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Asking the person (contracts/agent.md "Asking the person"): a tool answers its first call
// with a question, the client shows it in its own window, and calls the tool again with the
// answer. The server keeps nothing in between, so any instance takes the second call.

// askVersion is the first protocol version whose clients answer a question by calling again.
const askVersion = "2026-07-28"

const askID = "confirm"

type answer string

const (
	answerNone answer = ""        // not asked yet
	answerYes  answer = "accept"  // the person agreed
	answerNo   answer = "decline" // the person refused
	answerLeft answer = "cancel"  // the person closed the question
)

// canAsk reports a client that shows the person a question.
func (c *caller) canAsk() bool {
	if c.req == nil || c.req.ProtocolVersion() < askVersion {
		return false
	}
	caps := c.req.ClientCapabilities()
	if caps == nil || caps.Elicitation == nil {
		return false
	}
	// Naming no mode means form.
	return caps.Elicitation.Form != nil || caps.Elicitation.URL == nil
}

// ask puts a yes or no question to the person. state comes back with the answer.
func ask(question, state string) *mcp.CallToolResult {
	return &mcp.CallToolResult{RequestState: state, InputRequests: mcp.InputRequestMap{askID: &mcp.ElicitParams{
		Mode: "form", Message: question,
		RequestedSchema: map[string]any{"type": "object", "properties": map[string]any{}},
	}}}
}

// personAnswer is the person's answer and the state the question carried. Anything but a clear
// yes or no counts as closing the question.
func (c *caller) personAnswer() (answer, string) {
	if c.req == nil || c.req.Params == nil || len(c.req.Params.InputResponses) == 0 {
		return answerNone, ""
	}
	res, ok := c.req.Params.InputResponses[askID].(*mcp.ElicitResult)
	if !ok || res == nil {
		return answerLeft, ""
	}
	switch a := answer(res.Action); a {
	case answerYes, answerNo:
		return a, c.req.Params.RequestState
	}
	return answerLeft, ""
}
