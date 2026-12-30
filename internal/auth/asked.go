package auth

import "context"

type askedInClientKey struct{}

// WithAskedInClient marks a request opendesk's own MCP server makes for a tool that asks the
// person in their AI client first (contracts/collab.md "Sending from an AI client"). Only that
// tool sets it, so the routes behind it answer no other request a credential makes.
func WithAskedInClient(ctx context.Context) context.Context {
	return context.WithValue(ctx, askedInClientKey{}, true)
}

// AskedInClient reports a request marked by WithAskedInClient.
func AskedInClient(ctx context.Context) bool {
	asked, _ := ctx.Value(askedInClientKey{}).(bool)
	return asked
}
