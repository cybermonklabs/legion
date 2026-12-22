package api

import (
	"context"
	"crypto/sha256"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Dispatch reserves version 8 for the issue daemon's v2 asks without an anchor or recipient override.
// Other issue questions and document blocks get random version 4 IDs, never a caller's ID.
const daemonAskVersion = 8

// daemonAskIDSQL checks the reserved version and RFC variant on the ask aliased a.
const daemonAskIDSQL = `(substr(a.id::text, 15, 1) = '8' and substr(a.id::text, 20, 1) in ('8', '9', 'a', 'b'))`

const askOwnerAcceptsOpenAsk = `(i.key is null or i.closed_at is null or ` + daemonAskIDSQL + `)`

// Count both in one scan so an issue read can select the closed-issue count without joining
// the issue table again.
const issueAskTotals = `count(*) as total, count(*) filter (where ` + daemonAskIDSQL + `) as daemon_total`

func isDaemonAskID(id string) bool {
	parsed, err := uuid.Parse(id)
	return err == nil && parsed.Variant() == uuid.RFC4122 && parsed.Version() == daemonAskVersion
}

func (s *server) provesDaemonAsk(r *http.Request, issue string) bool {
	project, named := s.callerProject(r)
	credential := resolvedCredential(r.Context())
	return named && project == legionProjectOf(issue) && provesIssueDaemon(credential, issue) && !credential.Delegated
}

// A daemon's keyed ask keeps its identity after Dispatch sweeps the request's cached answer.
// The issue key separates episodes on different issues, even if they have the same request key.
func newDaemonAskID(issue, key string) (string, error) {
	var id uuid.UUID
	if key == "" {
		var err error
		if id, err = uuid.NewRandom(); err != nil {
			return "", err
		}
	} else {
		sum := sha256.Sum256([]byte("dispatch:daemon-ask\x00" + issue + "\x00" + key))
		id = uuid.UUID(sum[:16])
	}
	id[6] = id[6]&0x0f | daemonAskVersion<<4
	id[8] = id[8]&0x3f | 0x80
	return id.String(), nil
}

// askOpenedByIssueDaemon reads the opening event under the owner's lock because the ask's
// current author can change. The ID preserves the authorization used at creation: a broker
// token can prove a session named like a daemon without holding legion-status.
func askOpenedByIssueDaemon(ctx context.Context, tx pgx.Tx, issue, id string) (bool, error) {
	var opened bool
	err := tx.QueryRow(ctx, `
		select coalesce((
			select actor @> jsonb_build_object('kind', 'session', 'id', $3::text, 'project', $4::text, 'proven', true)
			from (
				select actor, id from events
				where type = 'ask.opened' and issue_key = $1 and payload->>'id' = $2
				offset 0
			) openings
			order by id limit 1
		), false)
	`, issue, id, legionDaemonSessionOf(issue), legionProjectOf(issue)).Scan(&opened)
	return opened, err
}

func (s *server) requireOpenAskOwner(ctx context.Context, tx pgx.Tx, own owner, id string, personAnswerOrResolve bool) error {
	err := s.requireOpenOwner(ctx, tx, own)
	if err != errIssueClosed || !personAnswerOrResolve || own.IssueKey == nil || !isDaemonAskID(id) {
		return err
	}
	opened, err := askOpenedByIssueDaemon(ctx, tx, *own.IssueKey, id)
	if err != nil {
		return err
	}
	return refuseClosed(opened, refusedWhenClosed)
}

func refuseAgentReplyToClosedDaemonAsk(ctx context.Context, tx pgx.Tx, open bool, own owner, askID *string, actor model.Actor) error {
	if open || own.IssueKey == nil || askID == nil || directPersonLogin(actor) != "" || !isDaemonAskID(*askID) {
		return nil
	}
	opened, err := askOpenedByIssueDaemon(ctx, tx, *own.IssueKey, *askID)
	if err != nil {
		return err
	}
	return refuseClosed(!opened, refusedWhenClosed)
}
