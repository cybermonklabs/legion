package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const olderPluginEntry int64 = 2

func seedOwedPhase(t *testing.T, r *pauseDaemonRig, issue string, c supervise.Claim) {
	t.Helper()
	r.seed(r.root(issue, phase.Implementing), c)
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutPhase(ctx, tx, record.PhaseRow{Issue: issue, Role: c.Role, Claim: c.Token}); err != nil {
			return err
		}
		_, err := recordtest.SeedEntry(ctx, tx, r.records, issue, c.Role,
			record.RunEntry{Entry: olderPluginEntry, Task: "Implement " + issue + " again: the review asked for a change."}, r.clock.Now().UTC())
		return err
	}); err != nil {
		t.Fatalf("record the run of %s's %s: %v", issue, c.Role, err)
	}
	tag, err := r.pool.Exec(r.ctx, `update claims set given_entry = $2, work_revision = 1, work_revision_op = 'fixture' where token = $1`,
		string(c.Token), olderPluginEntry)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("record %s level with entry %d, which it has not finished: %v", c.Token, olderPluginEntry, err)
	}
}

func olderPluginStarts(t *testing.T, r *pauseDaemonRig, issue string, role claim.Role) []record.SuperviseRequest {
	t.Helper()
	rows, err := r.pool.Query(r.ctx, `select payload from outbox
		where kind = 'supervise' and issue = $1 and payload->>'op' = 'start' and payload->>'role' = $2 order by id`, issue, string(role))
	if err != nil {
		t.Fatalf("read the starts of %s's %s: %v", issue, role, err)
	}
	defer rows.Close()
	var starts []record.SuperviseRequest
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			t.Fatalf("read a start of %s's %s: %v", issue, role, err)
		}
		var start record.SuperviseRequest
		if err := json.Unmarshal(payload, &start); err != nil {
			t.Fatalf("decode a start of %s's %s: %v", issue, role, err)
		}
		starts = append(starts, start)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the starts of %s's %s: %v", issue, role, err)
	}
	return starts
}

func replacementUp(t *testing.T, r *pauseDaemonRig, token claim.Token) *shim {
	t.Helper()
	launch := lastLaunch(t, r.rt.Runtime, token)
	sh := r.dialShim(launch.BootToken)
	r.eventually("the hello of "+string(token)+"'s replacement to reach its machine", func() bool {
		return r.claim(token).State == supervise.StateShimConnected
	})
	held := r.claim(token)
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: held.Session, OmpSessionFile: held.SessionFile,
		AgentID: "older-plugin-replacement", PluginContract: api.DaemonAPIVersion,
	}, false)
	if status != http.StatusOK {
		t.Fatalf("register %s's replacement = %d; body %s", token, status, body)
	}
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		t.Fatalf("decode the registration of %s's replacement %s: %v", token, body, err)
	}
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: held.Session, Secret: registered.Secret, Generation: registered.Generation,
	}, false); status != http.StatusNoContent {
		t.Fatalf("ready %s's replacement = %d; body %s", token, status, body)
	}
	return sh
}

func firstTaskPrompt(t *testing.T, r *pauseDaemonRig, sh *shim, token claim.Token) (supervise.Delivery, shimwire.Prompt) {
	t.Helper()
	var sent supervise.Delivery
	r.eventually("the pending task of "+string(token)+" to be put to its replacement", func() bool {
		p := r.claim(token).Pending
		if p == nil || !p.Prompted {
			return false
		}
		sent = *p
		return true
	})
	return sent, sh.prompt()
}

func ownerStepNotices(t *testing.T, r *pauseDaemonRig, issue string) int {
	t.Helper()
	var queued int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from outbox where issue = $1 and kind = $2 and payload->>'kind' = $3`,
		issue, string(record.OutboxKindNotice), string(record.OwnerStepNotice)).Scan(&queued); err != nil {
		t.Fatalf("count the owner-step notices of %s: %v", issue, err)
	}
	return queued
}

func ownerStepReceipts(t *testing.T, r *pauseDaemonRig, issue string) map[int64]string {
	t.Helper()
	rows, err := r.pool.Query(r.ctx, `select starts, owner_told_session from retained_runs
		where issue = $1 and kind = 'step' and place = 5 and owner_told_session <> '' order by starts`, issue)
	if err != nil {
		t.Fatalf("read the receipts of %s's owner steps: %v", issue, err)
	}
	defer rows.Close()
	receipts := map[int64]string{}
	for rows.Next() {
		var starts int64
		var session string
		if err := rows.Scan(&starts, &session); err != nil {
			t.Fatalf("read a receipt of %s's owner step: %v", issue, err)
		}
		receipts[starts] = session
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the receipts of %s's owner steps: %v", issue, err)
	}
	return receipts
}
