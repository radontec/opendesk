package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"unicode"

	"github.com/useopendesk/opendesk/internal/auth"
	"github.com/useopendesk/opendesk/internal/collab"
)

// What the question shows of a long mail. What is left out is counted, never hidden.
const (
	maxAskedText  = 3000
	maxAskedLinks = 10
)

type collabSendResult struct {
	Sent bool `json:"sent"`
	// Outcome is sent, declined, dismissed, ask_in_mail or unknown.
	Outcome   string `json:"outcome"`
	MessageID string `json:"message_id,omitempty"`
	OpenURL   string `json:"open_url,omitempty"`
	Note      string `json:"note"`
}

func sendCollabDraft(ctx context.Context, c *caller, raw json.RawMessage) (any, error) {
	a, err := decode[struct {
		DraftID string `json:"draft_id"`
		Version string `json:"draft_version"`
	}](raw)
	if err != nil {
		return nil, err
	}
	id, err := idRef(a.DraftID, "draft_id")
	if err != nil {
		return nil, err
	}
	if a.Version == "" {
		return nil, invalid("draft_version is required")
	}
	ctx = auth.WithAskedInClient(ctx)
	path := "/v1/collab/drafts/" + id

	said, confirmation := c.personAnswer()
	switch said {
	case answerNo:
		return collabSendResult{Outcome: "declined", Note: "The person said no. The draft is still there. Do not ask again unless they bring it up."}, nil
	case answerLeft:
		return collabSendResult{Outcome: "dismissed", Note: "The person closed the question without answering. The draft is still there. Ask what they want to change."}, nil
	case answerNone:
		var review collab.SendReview
		if err := c.do(ctx, http.MethodPost, path+"/send-review", nil, map[string]string{"draft_version": a.Version}, &review); err != nil {
			return nil, err
		}
		if !c.canAsk() {
			return collabSendResult{Outcome: "ask_in_mail",
				OpenURL: strings.TrimRight(c.srv.d.Cfg.AppURL, "/") + "/mail/drafts/" + review.ThreadID.String(),
				Note:    "Not sent. This app cannot ask the person, so give them the link: it opens the draft in Mail, where they press Send."}, nil
		}
		return ask(sendQuestion(review), review.Confirmation), nil
	}

	var sent collab.ConfirmedSend
	err = c.do(ctx, http.MethodPost, path+"/send-confirmed", nil, map[string]string{"confirmation": confirmation}, &sent)
	if statusOf(err) >= 500 {
		return collabSendResult{Outcome: "unknown", Note: "The mail provider did not confirm the send, so it may have gone out. Do not send it again. " +
			"Ask the person to check Sent first."}, nil
	}
	if err != nil {
		return nil, err
	}
	return collabSendResult{Sent: true, Outcome: "sent", MessageID: sent.MessageID.String(), Note: "Sent."}, nil
}

// sendQuestion is the whole email as the person reads it before saying yes. The addresses
// come first and every value stays on its own line, so a body cannot pass for them.
func sendQuestion(r collab.SendReview) string {
	var b strings.Builder
	b.WriteString("Send this email?\n\n")
	row := func(label string, values ...string) {
		for i, v := range values {
			values[i] = oneLine(v)
		}
		if v := strings.Join(values, ", "); v != "" {
			b.WriteString(label + ": " + v + "\n")
		}
	}
	row("From", r.From)
	row("To", r.To...)
	row("Cc", r.Cc...)
	row("Bcc", r.Bcc...)
	row("Subject", r.Subject)
	row("Files", r.Files...)
	links := r.Links
	more := max(0, len(links)-maxAskedLinks)
	row("Links to", links[:len(links)-more]...)
	if more > 0 {
		fmt.Fprintf(&b, "And %d more links\n", more)
	}
	text := []rune(strings.TrimSpace(visibleText(r.Text)))
	if len(text) == 0 {
		b.WriteString("\n(no text)")
		return b.String()
	}
	b.WriteString("\n" + string(text[:min(len(text), maxAskedText)]))
	if n := len(text) - maxAskedText; n > 0 {
		fmt.Fprintf(&b, "\n\n(%d more characters are not shown. Open the draft in Mail to read all of it.)", n)
	}
	return b.String()
}

func oneLine(s string) string { return strings.Join(strings.Fields(visibleText(s)), " ") }

// visibleText drops characters that change how the rest reads without being seen.
func visibleText(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
}
