package daemon

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// causalRig also supplies the registered architect for the surviving completion routes.
type causalRig struct {
	*mnwRig
	d         *mnwDispatch
	client    *dispatch.HTTPClient
	sup       *supervisor
	grants    *credential.Grants
	owner     claim.Token
	architect supervise.Claim
}

// Keep the merged child closed in the daemon until a test delivers its Dispatch event.
func newCausalRig(t *testing.T, d *mnwDispatch, client *dispatch.HTTPClient, rootSeq int64, pool *store.Pool) *causalRig {
	t.Helper()
	local := *d
	local.t = t
	shown, err := client.IssueRow(t.Context(), mnwChild)
	if err != nil {
		t.Fatalf("read the closed child: %v", err)
	}
	closedSeq := shown.LastSeq
	if shown.Status != record.DoneStatus {
		closedSeq = local.patch(mnwChild, map[string]any{"status": record.DoneStatus})
	}
	r := newMNWRigOn(t, pool, client, "")
	r.liveTree(rootSeq, closedSeq)
	r.transact(func(ctx context.Context, tx pgx.Tx) error {
		_, err := r.records.PutMergeSnapshot(ctx, tx, mnwChild, record.Merge{Number: 43, Head: strings.Repeat("1", 40),
			SHA: strings.Repeat("2", 40), Base: "main", Repo: liveRepo, MergedAt: r.clock().Add(-time.Hour)})
		return err
	})
	owner, err := claim.NewToken(mnwToken, mnwRoot, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	seedSessionClaim(t, r.pool, string(owner), mnwToken, mnwRoot, mnwRoot, "ses-causal-owner")
	sup, _ := newOutboxSupervisor(t, mnwToken, t.TempDir())
	machine, _, err := createPinnedForTest(t, sup, r.ctx, supervise.Claim{Token: owner, Project: mnwToken, Tree: mnwRoot, Issue: mnwRoot,
		Role: claim.RoleArchitect, State: supervise.StateReady, Session: "ses-causal-owner",
		CapabilityHash: []byte("causal-owner-capability"), PluginContract: api.DaemonAPIVersion()}, "")
	if err != nil {
		t.Fatal(err)
	}
	return &causalRig{mnwRig: r, d: &local, client: client, sup: sup, grants: credential.New(nil), owner: owner, architect: machine.Claim()}
}

// consumerApply applies fact as the Dispatch consumer does: the daemon's preparation of it
// (prepareRepository, which first applies an earlier caller's write the fact would pass over),
// then the fact path with the daemon's handlers.
func (r *causalRig) consumerApply(t *testing.T, fact intake.DispatchIssue) {
	t.Helper()
	prepared, err := r.w.prepareRepository(r.ctx, fact)
	if err != nil {
		t.Fatalf("prepare the event %d of %s as the consumer does: %v", fact.Seq, fact.Key, err)
	}
	r.facts++
	if _, err := intake.ApplyFact(r.ctx, r.pool, "dispatch", fmt.Sprintf("causal-consumer-%d", r.facts), prepared, r.handlers...); err != nil {
		t.Fatalf("apply the event %d of %s as the consumer does: %v", fact.Seq, fact.Key, err)
	}
}

// The running parent keeps a closed child eligible for a next change in place.
func causalDispatch(t *testing.T) (*mnwDispatch, *dispatch.HTTPClient, int64) {
	t.Helper()
	d := newMNWDispatch(t)
	dispatchCall(t, d.server.base, http.MethodPut, "/api/v1/projects/"+mnwProject+"/default-repository", map[string]string{"repo": liveRepo}, nil)
	rootSeq := d.patch(mnwRoot, map[string]any{"status": "in_progress", "labels": []string{"legion"}})
	return d, dispatch.New(d.server.base, api.DaemonAPIVersion(), dispatch.BearerTransport(d.server.token, nil)), rootSeq
}

// A newer person edit may be delivered before the status event of an unsettled write
// left by the previous daemon. Only the committed request may start work.
func TestALaterPersonEditKeepsTheEarlierCommittedStatusRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		committed bool
		late      bool
	}{
		{name: "status delivered first", committed: true},
		{name: "person edit delivered first", committed: true, late: true},
		{name: "earlier write never sent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, client, rootSeq := causalDispatch(t)
			r := newCausalRig(t, d, client, rootSeq, isolatedOutboxPool(t))
			closed, err := client.IssueRow(r.ctx, mnwChild)
			if err != nil || closed.Status != "done" {
				t.Fatalf("starting Dispatch reading = %+v, %v; want a closed child", closed, err)
			}
			write := record.OwnWriteAsker{Issue: mnwChild, ReadingSeq: closed.LastSeq, Status: "todo",
				Requester: claim.RoleController, Operation: "legion:legacy:" + mnwChild}
			recordOwnWriteIn(t, r.pool, write)

			after := closed.LastSeq
			var earlier intake.DispatchIssue
			if tc.committed {
				written, err := client.SetStatusAtKeyed(r.ctx, closed, "todo", write.Operation)
				if err != nil {
					t.Fatal(err)
				}
				facts := issueFactsOf(loggedEventsAfter(t, client, mnwChild, after))
				if len(facts) != 1 || facts[0].Seq != written.LastSeq || !facts[0].DaemonActor || !facts[0].StatusChanged {
					t.Fatalf("the earlier write's events = %+v, want its one daemon todo at %d", facts, written.LastSeq)
				}
				earlier, after = facts[0], written.LastSeq
			} else {
				// An unrelated event advances the reading without looking like the missing write.
				dispatchCallAs(t, d.server.base, http.MethodPost, "/api/v1/issues/"+mnwChild+"/comments",
					map[string]string{"body": "Work is still needed."}, nil, asPerson)
			}

			// Dispatch refuses an edit of a closed issue's other fields, so the reopen is a status
			// write alone.
			fields := map[string]any{"title": "Revised child scope"}
			if !tc.committed {
				fields = map[string]any{"status": "todo"}
			}
			var edited createdIssue
			dispatchCallAs(t, d.server.base, http.MethodPatch, "/api/v1/issues/"+mnwChild, fields, &edited, asPerson)
			facts := issueFactsOf(loggedEventsAfter(t, client, mnwChild, after))
			if len(facts) != 1 || facts[0].Seq != edited.LastSeq || facts[0].Status != "todo" ||
				facts[0].DaemonActor || facts[0].DispatchUser() != "smoke" || facts[0].StatusChanged == tc.committed {
				t.Fatalf("the person's events = %+v, want one todo observation from smoke at %d (status change %t)",
					facts, edited.LastSeq, !tc.committed)
			}
			if tc.committed && !tc.late {
				r.consumerApply(t, earlier)
			}
			r.consumerApply(t, facts[0])

			wantRole, wantPerson := record.RequesterPerson, "smoke"
			if tc.committed {
				wantRole, wantPerson = claim.RoleController, ""
			}
			r.started(mnwChild, 2, wantRole)
			var requests []record.Defect
			r.read(func(ctx context.Context, tx pgx.Tx) error {
				var err error
				requests, err = r.records.OpenDefects(ctx, tx, mnwChild)
				return err
			})
			if len(requests) != 1 || requests[0].Kind != record.DefectKindRequest ||
				requests[0].Role != wantRole || requests[0].Person != wantPerson || requests[0].CarriedBy != 2 {
				t.Fatalf("open requests = %+v, want one request of %s %q carried by change 2", requests, wantRole, wantPerson)
			}
			if left := ownWriteRowsIn(t, r.pool, mnwChild); len(left) != 0 {
				t.Fatalf("unsettled rows = %q, want none", left)
			}
			if tc.committed {
				r.consumerApply(t, earlier)
				r.started(mnwChild, 2, wantRole)
			}
		})
	}
}
