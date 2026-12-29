package collab

import (
	"bytes"
	"context"
	"net/mail"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/useopendesk/opendesk/internal/auth"
	"github.com/useopendesk/opendesk/internal/email"
)

func TestForwardAndApproveDraft(t *testing.T) {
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
	bot := w.api(sender)
	other := w.key(w.agent, "Other", auth.ScopeCollabSend)
	grant := func(k *auth.Principal) {
		mustExec(t, w.d, `UPDATE api_keys SET send_account_ids=ARRAY[$1::uuid] WHERE id=$2`, a.ID, k.APIKeyID)
	}
	body := map[string]any{"account_id": a.ID, "mode": "forward", "message_id": source.ID, "to": []string{"to@example.invalid"}, "bcc": []string{"hidden@example.invalid"}, "subject": "", "body_html": "<p>Please review</p>"}
	if st := doJSON(t, "POST", w.api(w.key(w.owner, "No access", auth.ScopeCollabDraft)).URL+"/v1/collab/drafts", body, nil); st != 404 {
		t.Fatalf("private source: %d", st)
	}
	var d MailMessage
	if st := doJSON(t, "POST", drafter.URL+"/v1/collab/drafts", body, &d); st != 200 || !d.Draft || d.ThreadID == source.ThreadID || !strings.Contains(d.BodyText, "Original text") || len(d.Attachments) != 1 || d.Attachments[0].Filename != "report.txt" || len(g.sent) != 0 {
		t.Fatalf("forward: %d %+v", st, d)
	}
	path := "/v1/collab/drafts/" + d.ID.String()
	approve := map[string]any{"api_key_id": sender.APIKeyID, "draft_version": d.DraftVersion}
	send := map[string]any{"draft_version": d.DraftVersion}
	check := func(url string, b any, want int) {
		t.Helper()
		if st := doJSON(t, "POST", url, b, nil); st != want {
			t.Fatalf("%s: %d, want %d", url, st, want)
		}
	}
	review := human.URL + path + "/approve-send"
	submit := bot.URL + path + "/send-approved"
	check(review, approve, 404)
	check(submit, send, 404)
	grant(sender)
	grant(other)
	check(submit, send, 409)
	check(drafter.URL+path+"/send-approved", send, 403)
	check(bot.URL+path+"/approve-send", approve, 403)
	check(review, map[string]any{"api_key_id": sender.APIKeyID}, 422)
	check(submit, map[string]any{"approved": true, "draft_version": d.DraftVersion}, 422)
	check(bot.URL+path+"/send", nil, 403)
	check(review, approve, 204)
	check(w.api(other).URL+path+"/send-approved", send, 409)
	mustExec(t, w.d, `UPDATE api_keys SET send_account_ids='{}' WHERE id=$1`, sender.APIKeyID)
	check(submit, send, 404)
	grant(sender)
	mustExec(t, w.d, `UPDATE members SET role='viewer' WHERE workspace_id=$1 AND user_id=$2`, w.wid, w.agent.UserID)
	check(submit, send, 403)
	mustExec(t, w.d, `UPDATE members SET role='agent' WHERE workspace_id=$1 AND user_id=$2`, w.wid, w.agent.UserID)
	mustExec(t, w.d, `UPDATE collab_draft_sends SET approved_at=now()-interval '16 minutes' WHERE draft_id=$1`, d.ID)
	check(submit, send, 409)
	check(review, approve, 204)
	var revised MailMessage
	if st := doJSON(t, "PUT", human.URL+path, map[string]any{"to": []string{"changed@example.invalid"}, "subject": "Changed", "body_html": "<p>Edited</p>"}, &revised); st != 200 {
		t.Fatalf("edit: %d", st)
	}
	check(review, approve, 409)
	check(submit, send, 409)
	send["draft_version"] = revised.DraftVersion
	approve["draft_version"] = revised.DraftVersion
	check(submit, send, 409)
	check(review, approve, 204)
	var savedKey string
	if err := w.d.DB.Pool.QueryRow(w.ctx, `SELECT raw_key FROM collab_messages WHERE id=$1`, d.ID).Scan(&savedKey); err != nil {
		t.Fatal(err)
	}
	put(savedKey, raw)
	check(submit, send, 409)
	put(savedKey, []byte(g.drafts.raws[len(g.drafts.raws)-1]))
	if len(g.sent) != 0 {
		t.Fatal("unapproved submission")
	}
	results := make(chan int, 2)
	for range 2 {
		go func() { results <- doJSON(t, "POST", submit, send, nil) }()
	}
	first, second := <-results, <-results
	if (first != 200 && second != 200) || first == second || len(g.sent) != 1 || !strings.Contains(g.sent[0], "changed@example.invalid") || !strings.Contains(g.sent[0], "report.txt") || len(g.drafts.sent) != 0 {
		t.Fatalf("concurrent send: %d, %d, submitted %d", first, second, len(g.sent))
	}
	check(submit, send, 404)
}

type uncertainProvider struct {
	demoProvider
	calls int
}

func (f *uncertainProvider) Send(context.Context, []byte, SendInfo) (SentRef, error) {
	f.calls++
	return SentRef{}, context.DeadlineExceeded
}

func TestApprovedDraftTimeoutConsumesApproval(t *testing.T) {
	w := newWorld(t)
	a := w.account(w.agent, ProviderGoogle, VisibilityPrivate, Audience{})
	f := &uncertainProvider{}
	w.s.newProvider = func(context.Context, *accountRow) (Provider, error) { return f, nil }
	human := w.api(w.agent)
	sender := w.key(w.agent, "Sender", auth.ScopeCollabSend)
	mustExec(t, w.d, `UPDATE api_keys SET send_account_ids=$1 WHERE id=$2`, []uuid.UUID{a.ID}, sender.APIKeyID)
	bot := w.api(sender)
	var d MailMessage
	if st := doJSON(t, "POST", human.URL+"/v1/collab/drafts", map[string]any{"mode": "new", "account_id": a.ID, "subject": "Test", "body_html": "<p>Hello</p>", "to": []string{"test@example.invalid"}}, &d); st != 200 {
		t.Fatalf("draft: %d", st)
	}
	path := "/v1/collab/drafts/" + d.ID.String()
	approve := func() int {
		return doJSON(t, "POST", human.URL+path+"/approve-send", map[string]any{"api_key_id": sender.APIKeyID, "draft_version": d.DraftVersion}, nil)
	}
	send := func() int {
		return doJSON(t, "POST", bot.URL+path+"/send-approved", map[string]any{"draft_version": d.DraftVersion}, nil)
	}
	if approve() != 204 || send() != 502 || send() != 409 || approve() != 409 || f.calls != 1 {
		t.Fatalf("expected one attempt, got %d", f.calls)
	}
	if st := doJSON(t, "POST", human.URL+path+"/send", nil, nil); st != 409 {
		t.Fatalf("web retry after timeout: %d", st)
	}
}
