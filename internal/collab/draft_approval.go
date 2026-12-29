package collab

import (
	"context"
	"crypto/sha256"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/useopendesk/opendesk/internal/audit"
	"github.com/useopendesk/opendesk/internal/auth"
	"github.com/useopendesk/opendesk/internal/httpx"
)

// Bind both the fields the reviewer sees and the MIME bytes submitted to the provider.
const draftFieldsHash = `sha256(convert_to(jsonb_build_array(m.from_addr,m.to_addrs,m.cc_addrs,m.bcc_addrs,
 m.reply_to,m.subject,m.body_html,m.body_text,m.attachments,m.message_id,m.thread_id,m.remote_id)::text,'UTF8'))`

const currentDraft = ` FROM collab_messages m
 WHERE d.workspace_id = $1 AND d.draft_id = $2 AND d.account_id = $3 AND d.attempted_at IS NULL
 AND m.workspace_id = d.workspace_id AND m.account_id = d.account_id AND m.id = d.draft_id
 AND m.draft AND m.created_at = $4 AND d.fields_sha256 = ` + draftFieldsHash

const eligibleSendKeys = ` FROM api_keys k WHERE k.workspace_id = $1 AND k.created_by = $2
 AND k.revoked_at IS NULL AND (k.expires_at IS NULL OR k.expires_at > now())
 AND 'collab:send' = ANY(k.scopes) AND $3 = ANY(k.send_account_ids)`

type sendKey struct {
	ID     uuid.UUID `json:"id"`
	Name   string    `json:"name"`
	Prefix string    `json:"prefix"`
}

var errApproval = httpx.E(409, "draft_approval_required", "Review the saved draft in Mail and approve this version for this key. If a send was attempted, check Sent first.")

func (s *service) registerDraftApprovals(api huma.API) {
	collabOp(api, huma.Operation{OperationID: "list-collab-send-keys", Method: http.MethodGet, Path: "/v1/collab/drafts/{id}/send-keys", Summary: "List your keys eligible to send this draft"},
		func(ctx context.Context, in *DraftIDInput) (*struct{ Body []sendKey }, error) {
			p, err := s.require(ctx, auth.RoleAgent)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			m, a, _, err := s.loadDraft(ctx, p, in.ID)
			if err != nil {
				return nil, err
			}
			if _, err = visibleAccount(ctx, s.d.DB.Pool, p, a.ID); err != nil {
				return nil, notFound(err, "Account")
			}
			rows, err := s.d.DB.Pool.Query(ctx, `SELECT k.id, k.name, k.prefix`+eligibleSendKeys+`
				AND EXISTS (SELECT 1 FROM collab_draft_sends WHERE workspace_id = $1 AND draft_id = $4 AND attempted_at IS NULL)
				ORDER BY k.name, k.id`, p.WorkspaceID, p.UserID, m.AccountID, m.ID)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			keys, err := pgx.CollectRows(rows, pgx.RowToStructByPos[sendKey])
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			return &struct{ Body []sendKey }{keys}, nil
		})

	collabOp(api, huma.Operation{OperationID: "approve-collab-draft", Method: http.MethodPost, Path: "/v1/collab/drafts/{id}/approve-send", Summary: "Approve one send of a reviewed draft", DefaultStatus: http.StatusNoContent},
		func(ctx context.Context, in *struct {
			ID   string `path:"id"`
			Body struct {
				Key     uuid.UUID `json:"api_key_id"`
				Version string    `json:"draft_version" minLength:"1" maxLength:"32"`
			}
		}) (*struct{}, error) {
			p, err := s.require(ctx, auth.RoleAgent)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			m, a, _, unlock, err := s.lockDraft(ctx, p, in.ID, in.Body.Version, "")
			if err != nil {
				return nil, err
			}
			defer unlock()
			if in.Body.Version == "" {
				return nil, errApproval
			}
			if len(m.To)+len(m.Cc)+len(m.Bcc) == 0 {
				return nil, httpx.Validation("Add a recipient.")
			}
			err = s.d.DB.Tx(ctx, func(tx pgx.Tx) error {
				if _, err := visibleAccount(ctx, tx, p, a.ID); err != nil {
					return notFound(err, "Account")
				}
				var key uuid.UUID
				if err := tx.QueryRow(ctx, `SELECT k.id`+eligibleSendKeys+` AND k.id = $4 FOR SHARE`, p.WorkspaceID, p.UserID, a.ID, in.Body.Key).Scan(&key); err != nil {
					return notFound(err, "API key")
				}
				tag, err := tx.Exec(ctx, `UPDATE collab_draft_sends d SET api_key_id = $5, approved_by = $6, approved_at = now()`+currentDraft,
					p.WorkspaceID, m.ID, a.ID, m.CreatedAt, key, p.UserID)
				if err != nil {
					return err
				}
				if tag.RowsAffected() != 1 {
					return errApproval
				}
				return audit.Log(ctx, tx, p, p.WorkspaceID, "collab.draft_send_approved", "collab_message", &m.ID,
					map[string]any{"api_key_id": key, "account_id": a.ID, "version": in.Body.Version})
			})
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			return nil, nil
		})

	collabOp(api, huma.Operation{OperationID: "send-approved-collab-draft", Method: http.MethodPost, Path: "/v1/collab/drafts/{id}/send-approved", Summary: "Send an approved draft once"},
		func(ctx context.Context, in *struct {
			ID   string `path:"id"`
			Body struct {
				Version string `json:"draft_version" minLength:"1" maxLength:"32"`
			}
		}) (*struct{ Body approvedSendResult }, error) {
			id, err := s.sendApproved(ctx, in.ID, in.Body.Version)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			return &struct{ Body approvedSendResult }{approvedSendResult{id}}, nil
		})
}

type approvedSendResult struct {
	MessageID uuid.UUID `json:"message_id"`
}

func (s *service) sendApproved(ctx context.Context, id, version string) (uuid.UUID, error) {
	p, accounts, err := s.collabKeyMember(ctx, s.d.DB.Pool, auth.RoleAgent, auth.ScopeCollabSend, false)
	if err != nil {
		return uuid.Nil, err
	}
	if !s.d.Limiter.Allow("collab-send:"+p.UserID.String(), sendPerMinute, time.Minute) {
		return uuid.Nil, httpx.RateLimited()
	}
	m, a, t, unlock, err := s.lockDraft(ctx, p, id, version, "")
	if err != nil {
		return uuid.Nil, err
	}
	defer unlock()
	if _, err := grantedAccount(ctx, s.d.DB.Pool, p, accounts, a.ID); err != nil {
		return uuid.Nil, err
	}
	if m.RawKey == "" || version == "" {
		return uuid.Nil, errApproval
	}
	// Refuse unrelated keys before opening storage or a provider. The atomic
	// claim below rechecks authorization after loading the message.
	var approved bool
	if err := s.d.DB.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM collab_draft_sends
        WHERE workspace_id = $1 AND draft_id = $2 AND api_key_id = $3 AND approved_by = $4
        AND attempted_at IS NULL AND approved_at > now() - interval '15 minutes')`,
		p.WorkspaceID, m.ID, p.APIKeyID, p.UserID).Scan(&approved); err != nil {
		return uuid.Nil, err
	}
	if !approved {
		return uuid.Nil, errApproval
	}
	raw, err := s.loadRaw(ctx, a, m, t.RemoteID)
	if err != nil {
		return uuid.Nil, errApproval
	}
	digest := sha256.Sum256(raw)
	recipients := recipientsOf(raw)
	if len(recipients) == 0 || len(recipients) > maxRecipients {
		return uuid.Nil, httpx.Validation("Check the draft recipients.")
	}
	prov, dp, err := s.drafter(ctx, a)
	if err != nil {
		return uuid.Nil, err
	}
	defer prov.Close()

	// Commit the attempt before crossing the provider boundary. Even an ambiguous
	// timeout or a failure to store Sent leaves this revision spent.
	err = s.d.DB.Tx(ctx, func(tx pgx.Tx) error {
		member, accounts, err := s.collabKeyMember(ctx, tx, auth.RoleAgent, auth.ScopeCollabSend, true)
		if err != nil {
			return err
		}
		account, err := grantedAccount(ctx, tx, member, accounts, a.ID)
		if err != nil {
			return err
		}
		idents, err := accountIdentities(ctx, tx, account)
		if err != nil {
			return err
		}
		if _, ok := usableSender(account, idents, m.From.Email); !ok {
			return errApproval
		}
		tag, err := tx.Exec(ctx, `UPDATE collab_draft_sends d SET attempted_at = now()`+currentDraft+`
			AND d.api_key_id = $5 AND d.approved_by = $6 AND d.raw_sha256 = $7 AND d.approved_at > now() - interval '15 minutes'`,
			member.WorkspaceID, m.ID, a.ID, m.CreatedAt, member.APIKeyID, member.UserID, digest[:])
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return errApproval
		}
		return audit.Log(ctx, tx, member, member.WorkspaceID, "collab.draft_send_attempted", "collab_message", &m.ID,
			map[string]any{"api_key_id": member.APIKeyID, "account_id": a.ID, "version": version})
	})
	if err != nil {
		return uuid.Nil, err
	}
	sctx, cancel := context.WithTimeout(ctx, providerTimeout)
	defer cancel()
	// Send the verified bytes. A provider's draft id can refer to an independently edited copy.
	ref, err := prov.Send(sctx, raw, SendInfo{From: m.From.Email, Recipients: recipients, ThreadRemoteID: t.RemoteID})
	if err != nil {
		return uuid.Nil, errSend(safeError(err))
	}
	if err := dp.DeleteDraft(sctx, m.ref(t.RemoteID), bare(m.MessageID)); err != nil {
		s.log.Info("collab sent draft not removed from Drafts", "account_id", a.ID, "reason", safeError(err))
	}
	return s.storeSentDraft(ctx, a, raw, ref, p.UserID, m, afterSend{})
}
