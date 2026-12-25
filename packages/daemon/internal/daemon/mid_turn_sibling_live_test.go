//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func queueMidTurnPhaseTask(t *testing.T, r *liveAgentProof, issue, task string) string {
	t.Helper()
	return queueMidTurnPhaseTaskWithKept(t, r, issue, task, nil)
}

func queueMidTurnPhaseTaskWithKept(t *testing.T, r *liveAgentProof, issue, task string, kept *record.KeptDecisions) string {
	t.Helper()
	var id int64
	err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		runs, err := r.records.OpenRuns(ctx, tx, []string{issue})
		if err != nil {
			return err
		}
		var entry int64
		for _, run := range runs {
			if run.Role == claim.RoleImplementer && run.Ref.Generation() == 1 {
				entry = run.Entry.Entry + 1
				break
			}
		}
		if entry == 0 {
			return fmt.Errorf("no open implementation run for %s", issue)
		}
		now := time.Now()
		if _, err := recordtest.SeedEntry(ctx, tx, r.records, issue, claim.RoleImplementer, record.RunEntry{Entry: entry, Task: task}, now); err != nil {
			return err
		}
		if kept != nil {
			for _, mark := range kept.Decisions {
				if err := r.records.AddParkedDecision(ctx, tx, record.ParkedDecision{Issue: mark.Issue, Ref: mark.Ref,
					Decision: mark.Decision, Actor: mark.Actor, At: mark.At, Seq: mark.Seq}); err != nil {
					return err
				}
			}
			if err := r.records.KeepReadmittedApproval(ctx, tx, issue, kept.KeptApproval); err != nil {
				return err
			}
		}
		row, err := record.NewOutboxRow(issue, record.SuperviseRequest{
			Op: "start", Tree: issue, Role: claim.RoleImplementer, Generation: 1, Phase: phase.Implementing,
			PlanTask: stepplan.DefaultTask, Task: task, Entry: entry, Kept: kept,
		}, now)
		if err != nil {
			return err
		}
		id, err = r.records.EnqueueID(ctx, tx, row)
		return err
	})
	if err != nil || id <= 0 {
		t.Fatalf("queue the phase task: row=%d err=%v", id, err)
	}
	return fmt.Sprintf("outbox:%d", id)
}

type midTurnSiblingTraffic struct {
	token    claim.Token
	session  string
	receipts atomic.Uint64
	errors   <-chan error
}

func startMidTurnSiblingTraffic(t *testing.T, r *liveAgentProof, envoy *paneEnvoy, stand *scriptedStandin, token claim.Token, suffix string) *midTurnSiblingTraffic {
	t.Helper()
	marker := "SIBLING-TURN-" + suffix
	var sawMarker bool
	answer := stand.hold(func(req seenRequest) bool {
		sawMarker = strings.Contains(req.conversation, marker)
		return true
	})
	t.Cleanup(answer.let)
	if status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/deliver", api.DeliverRequest{Task: marker}, true); status != http.StatusOK {
		t.Fatalf("start sibling turn: operator deliver returned %d %s", status, body)
	}
	select {
	case <-answer.arrived:
	case <-time.After(30 * time.Second):
		t.Fatal("the sibling did not start its held model step")
	}
	if !sawMarker {
		t.Fatal("the sibling's isolated model did not see the task that started its held step")
	}
	var initial supervise.Claim
	r.await("the recorded sibling turn to match its held model step", 10*time.Second, func() bool {
		initial = midTurnClaim(t, r, token)
		d := initial.Pending
		return initial.Session != "" && initial.State == supervise.StateWorking && d != nil &&
			d.Task == marker && !d.ConfirmedAt.IsZero()
	})

	ctx, cancel := context.WithCancel(t.Context())
	errs, done := make(chan error, 1), make(chan struct{})
	traffic := &midTurnSiblingTraffic{token: token, session: initial.Session, errors: errs}
	t.Cleanup(func() { cancel(); <-done })
	go func() {
		defer close(done)
		client := &http.Client{Timeout: 3 * time.Second}
		tick := time.NewTicker(250 * time.Millisecond)
		defer tick.Stop()
		for i := 0; ; i++ {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			key := fmt.Sprintf("sibling-%s-%d", suffix, i)
			if err := midTurnPublishSibling(ctx, client, envoy.listener, token, initial.Session, key); err != nil {
				if ctx.Err() == nil {
					errs <- err
				}
				return
			}
			traffic.receipts.Add(1)
		}
	}()
	r.await("the sibling's first two Envoy receipts", 10*time.Second, func() bool {
		traffic.check(t)
		return traffic.receipts.Load() >= 2
	})
	traffic.requireWorking(t, r, 0)
	return traffic
}

func (s *midTurnSiblingTraffic) check(t *testing.T) {
	t.Helper()
	select {
	case err := <-s.errors:
		t.Fatal(err)
	default:
	}
}

func (s *midTurnSiblingTraffic) requireWorking(t *testing.T, r *liveAgentProof, since uint64) {
	t.Helper()
	s.check(t)
	count := s.receipts.Load()
	c := midTurnClaim(t, r, s.token)
	if count <= since || c.State != supervise.StateWorking || c.Session != s.session {
		t.Fatalf("sibling traffic did not continue in the held turn: receipts=%d (already %d), state=%s, session=%q (want %q)", count, since, c.State, c.Session, s.session)
	}
	r.note("the listener stored %d Envoy messages for the same working sibling session", count)
}

func midTurnPublishSibling(ctx context.Context, client *http.Client, listener string, token claim.Token, session, key string) error {
	body, err := json.Marshal(map[string]string{
		"topic":           "notifications.role." + string(token),
		"message":         "Sibling traffic " + key,
		"source_session":  "rig-launch",
		"idempotency_key": key,
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, listener+"/v1/messages/publish", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var receipt struct {
		Holder  string `json:"holder"`
		EventID string `json:"event_id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&receipt); err != nil || resp.StatusCode != http.StatusOK || receipt.Holder != session || receipt.EventID == "" {
		return fmt.Errorf("sibling Envoy publish for %s: status=%d holder=%q event=%q err=%v; want a stored message for %s", token, resp.StatusCode, receipt.Holder, receipt.EventID, err, session)
	}
	return nil
}
