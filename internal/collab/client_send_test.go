package collab

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/useopendesk/opendesk/internal/auth"
	"github.com/useopendesk/opendesk/internal/email"
)

// asking serves the API as the MCP server's own tool calls it, after it can ask the person.
func (w *world) asking(p *auth.Principal) *httptest.Server {
	w.t.Helper()
	inner := w.api(p).Config.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		inner.ServeHTTP(rw, r.WithContext(auth.WithAskedInClient(r.Context())))
	}))
	w.t.Cleanup(srv.Close)
	return srv
}

func TestForwardAndConfirmedSend(t *testing.T) {
	w := newWorld(t)
	g := newFakeGmail(t)
	w.useGmail(g)
	a := w.account(w.agent, ProviderGoogle, VisibilityPrivate, Audience{})
	g.add("source", "thread", []string{"INBOX", "UNREAD"}, testMail{from: "source@example.invalid", to: a.Email, subject: "Files", msgID: "source@example.invalid", body: "Original text"})
	if err := w.s.syncAccount(w.ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	source := w.messageByRemote(a, "source")
	raw, err := email.BuildMIME(&email.OutMessage{From: mail.Address{Address: "source@example.invalid"}, To: []string{a.Email}, Subject: "Files", Text: "Original text",
		Attachments: []email.OutAttachment{{Filename: "report.txt", ContentType: "text/plain", Data: []byte("synthetic report")}}}, false)
	if err != nil {
		t.Fatal(err)
	}
	put := func(key string, data []byte) {
		if err := w.d.Storage.Put(w.ctx, key, bytes.NewReader(data), int64(len(data)), "message/rfc822"); err != nil {
			t.Fatal(err)
		}
	}
	key := "collab/" + source.ID.String() + ".eml"
	put(key, raw)
	mustExec(t, w.d, `UPDATE collab_messages SET raw_key=$2, attachments=$3 WHERE id=$1`, source.ID, key, []storedAttachment{{Index: 0, Filename: "report.txt", ContentType: "text/plain", Size: 16}})
	drafter := w.api(w.key(w.agent, "Writer", auth.ScopeCollabDraft))
	human := w.api(w.agent)
	sender := w.key(w.agent, "Sender", auth.ScopeCollabSend)
	client := w.asking(sender)
	other := w.key(w.agent, "Other", auth.ScopeCollabSend)
	grant := func(k *auth.Principal) {
		mustExec(t, w.d, `UPDATE api_keys SET send_account_ids=ARRAY[$1::uuid] WHERE id=$2`, a.ID, k.APIKeyID)
	}
	body := map[string]any{"account_id": a.ID, "mode": "forward", "message_id": source.ID, "to": []string{"to@example.invalid"}, "bcc": []string{"hidden@example.invalid"}, "subject": "",
		"body_html": `<p>Please <a href="https://elsewhere.example.invalid/x">review</a></p>`}
	if st := doJSON(t, "POST", w.api(w.key(w.owner, "No access", auth.ScopeCollabDraft)).URL+"/v1/collab/drafts", body, nil); st != 404 {
		t.Fatalf("private source: %d", st)
	}
	var d MailMessage
	if st := doJSON(t, "POST", drafter.URL+"/v1/collab/drafts", body, &d); st != 200 || !d.Draft || d.ThreadID == source.ThreadID || !strings.Contains(d.BodyText, "Original text") || len(d.Attachments) != 1 || d.Attachments[0].Filename != "report.txt" || len(g.sent) != 0 {
		t.Fatalf("forward: %d %+v", st, d)
	}
	path := "/v1/collab/drafts/" + d.ID.String()
	check := func(what, url string, b any, want int) {
		t.Helper()
		var e apiError
		if st := doJSON(t, "POST", url, b, &e); st != want {
			t.Fatalf("%s: %d %s, want %d", what, st, e.Code, want)
		}
	}
	version := map[string]any{"draft_version": d.DraftVersion}
	review := func(k *auth.Principal) SendReview {
		t.Helper()
		var r SendReview
		if st := doJSON(t, "POST", w.asking(k).URL+path+"/send-review", version, &r); st != 200 || r.Confirmation == "" {
			t.Fatalf("review: %d", st)
		}
		return r
	}
	yes := func(r SendReview) map[string]any { return map[string]any{"confirmation": r.Confirmation} }

	check("no sending account", client.URL+path+"/send-review", version, 404)
	grant(sender)
	grant(other)
	r := review(sender)
	if len(r.To) != 1 || r.To[0] != "to@example.invalid" || len(r.Bcc) != 1 || len(r.Files) != 1 || r.Files[0] != "report.txt" ||
		len(r.Links) != 1 || r.Links[0] != "https://elsewhere.example.invalid/x" || !strings.Contains(r.Text, "Original text") || len(g.sent) != 0 {
		t.Fatalf("review: %+v", r)
	}

	// The question is the MCP server's to ask: the same key gets neither route on its own.
	direct := w.api(sender).URL + path
	check("direct review", direct+"/send-review", version, 403)
	check("direct send", direct+"/send-confirmed", yes(r), 403)
	check("regular send", direct+"/send", nil, 403)
	check("draft scope", w.asking(w.key(w.agent, "Writer 2", auth.ScopeCollabDraft)).URL+path+"/send-review", version, 403)

	submit := client.URL + path + "/send-confirmed"
	check("made-up confirmation", submit, map[string]any{"confirmation": "yes"}, 409)
	check("another key's answer", w.asking(other).URL+path+"/send-confirmed", yes(r), 409)
	mustExec(t, w.d, `UPDATE api_keys SET send_account_ids='{}' WHERE id=$1`, sender.APIKeyID)
	check("account removed", submit, yes(r), 404)
	grant(sender)
	mustExec(t, w.d, `UPDATE members SET role='viewer' WHERE workspace_id=$1 AND user_id=$2`, w.wid, w.agent.UserID)
	check("viewer", submit, yes(r), 403)
	mustExec(t, w.d, `UPDATE members SET role='agent' WHERE workspace_id=$1 AND user_id=$2`, w.wid, w.agent.UserID)

	// An edit after the question makes the answer worthless.
	var revised MailMessage
	if st := doJSON(t, "PUT", human.URL+path, map[string]any{"to": []string{"changed@example.invalid"}, "subject": "Changed", "body_html": "<p>Edited</p>"}, &revised); st != 200 {
		t.Fatalf("edit: %d", st)
	}
	check("edited since", submit, yes(r), 409)
	check("old version", client.URL+path+"/send-review", version, 409)
	version["draft_version"] = revised.DraftVersion
	r = review(sender)
	var savedKey string
	if err := w.d.DB.Pool.QueryRow(w.ctx, `SELECT raw_key FROM collab_messages WHERE id=$1`, d.ID).Scan(&savedKey); err != nil {
		t.Fatal(err)
	}
	put(savedKey, raw)
	check("stored copy replaced", submit, yes(r), 409)
	put(savedKey, []byte(g.drafts.raws[len(g.drafts.raws)-1]))
	if len(g.sent) != 0 {
		t.Fatal("sent without a valid answer")
	}
	results := make(chan int, 2)
	for range 2 {
		go func() { results <- doJSON(t, "POST", submit, yes(r), nil) }()
	}
	first, second := <-results, <-results
	if (first != 200 && second != 200) || first == second || len(g.sent) != 1 || !strings.Contains(g.sent[0], "changed@example.invalid") || !strings.Contains(g.sent[0], "report.txt") || len(g.drafts.sent) != 0 {
		t.Fatalf("concurrent send: %d, %d, submitted %d", first, second, len(g.sent))
	}
	check("sent already", submit, yes(r), 404)
}

type uncertainProvider struct {
	demoProvider
	calls int
}

func (f *uncertainProvider) Send(context.Context, []byte, SendInfo) (SentRef, error) {
	f.calls++
	return SentRef{}, context.DeadlineExceeded
}

func TestConfirmedSendTimeoutSpendsVersion(t *testing.T) {
	w := newWorld(t)
	a := w.account(w.agent, ProviderGoogle, VisibilityPrivate, Audience{})
	f := &uncertainProvider{}
	w.s.newProvider = func(context.Context, *accountRow) (Provider, error) { return f, nil }
	human := w.api(w.agent)
	sender := w.key(w.agent, "Sender", auth.ScopeCollabSend)
	mustExec(t, w.d, `UPDATE api_keys SET send_account_ids=$1 WHERE id=$2`, []uuid.UUID{a.ID}, sender.APIKeyID)
	client := w.asking(sender)
	var d MailMessage
	if st := doJSON(t, "POST", human.URL+"/v1/collab/drafts", map[string]any{"mode": "new", "account_id": a.ID, "subject": "Test", "body_html": "<p>Hello</p>", "to": []string{"test@example.invalid"}}, &d); st != 200 {
		t.Fatalf("draft: %d", st)
	}
	path := "/v1/collab/drafts/" + d.ID.String()
	version := map[string]any{"draft_version": d.DraftVersion}
	var r SendReview
	if st := doJSON(t, "POST", client.URL+path+"/send-review", version, &r); st != 200 {
		t.Fatalf("review: %d", st)
	}
	send := func() int {
		return doJSON(t, "POST", client.URL+path+"/send-confirmed", map[string]any{"confirmation": r.Confirmation}, nil)
	}
	if send() != 502 || send() != 409 || doJSON(t, "POST", client.URL+path+"/send-review", version, nil) != 409 || f.calls != 1 {
		t.Fatalf("expected one attempt, got %d", f.calls)
	}
	if st := doJSON(t, "POST", human.URL+path+"/send", nil, nil); st != 409 {
		t.Fatalf("web retry after timeout: %d", st)
	}
}
