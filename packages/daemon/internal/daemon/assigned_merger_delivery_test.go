package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// assignedCutoverLine is the boot's line for each merger its cutover repair owes a start
// (workflow's oweCutoverMerger).
const assignedCutoverLine = "workflow: the cutover owes a stopped merger its merging task"

// TestAssignedMergerDeliveryWhileGateClosed holds that a merger assigned to its issue's current
// merging entry, whose pod the idle release took, is woken for each message it is owed while a
// new spec version waits for approval: while the tree's design gate is closed on the record and
// in Dispatch, the daemon reads no Dispatch approval and queues no gate seed for the wake, and the
// issue stays in merging. Assigned means the merger's claim runs the open merging run of the
// issue's task at its current generation, that run names the pull request and stands at a
// positive entry, and the released claim serves that entry of that generation. Each case runs the
// whole daemon over the dequeue rig (newDequeueRig) with its own database. A claim of an earlier
// generation, a claim of an earlier merging entry and a merger owed news whose change set is not
// recorded stay held until what holds them clears.
func TestAssignedMergerDeliveryWhileGateClosed(t *testing.T) {
	t.Parallel()
	t.Run("queue-removal", func(t *testing.T) {
		t.Parallel()
		r := newAssignedDeliveryRig(t)
		issue := r.seed(t, "", 1, 1, 1, 1, supervise.SuspendedByReleased, false)
		r.gate(t, issue.key, false)
		r.boot(t)
		mark := r.gateMark(t, issue.key)
		r.removal(t, issue)
		r.await(t, "the assigned merger woken for the removal while the design gate is closed", func() bool {
			return r.wakes(t, issue.key) >= 1
		})
		r.delivered(t, issue)
		r.wokenOnce(t, issue)
		r.unchanged(t, issue, mark)
	})
	t.Run("linked-queue-removal", func(t *testing.T) {
		t.Parallel()
		r := newAssignedDeliveryRig(t)
		issue := r.seed(t, "", 1, 1, 1, 1, supervise.SuspendedByReleased, false)
		const linkedHead = "linked-head"
		seedLinks(t, r.pool, issue.key, []record.PullRequestLink{{Issue: issue.key, Repo: linkedDeploy, Number: issue.number}},
			linkedPullRow(issue.key, linkedDeploy, issue.number, "deploy/change", linkedHead))
		r.gate(t, issue.key, false)
		r.boot(t)
		mark := r.gateMark(t, issue.key)
		enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, issue.key, record.MergeQueueRemoval{
			Repo: linkedDeploy, Number: issue.number, Head: linkedHead,
		}, time.Now()))
		r.await(t, "the assigned merger woken for the linked pull request's removal", func() bool {
			return r.wakes(t, issue.key) >= 1
		})
		r.registerWoken(t, issue)
		r.listener.holds(issue.topic)
		r.await(t, "the linked removal's row to finish", func() bool {
			return outboxRowsOfKind(t, r.pool, issue.key, record.OutboxKindMergeQueueRemoval) == 0
		})
		messages := r.listener.accepted(issue.topic)
		if len(messages) != 1 || !strings.Contains(messages[0].Message, fmt.Sprintf("%s#%d", linkedDeploy, issue.number)) ||
			!strings.Contains(messages[0].Message, linkedHead) {
			t.Fatalf("merger received %+v; want one removal for %s#%d at %s", messages, linkedDeploy, issue.number, linkedHead)
		}
		r.wokenOnce(t, issue)
		r.unchanged(t, issue, mark)
	})
	t.Run("merge-forward", func(t *testing.T) {
		t.Parallel()
		r := newAssignedDeliveryRig(t)
		issue := r.seed(t, "", 1, 1, 1, 1, supervise.SuspendedByReleased, false)
		r.gate(t, issue.key, false)
		r.boot(t)
		mark := r.gateMark(t, issue.key)
		r.recordPullRequest(t, issue, func(pr *record.PullRequest) {
			pr.MergeForward = &record.MergeForward{Head: issue.head, Base: "main", Role: claim.RoleMerger,
				Phase: phase.Merging, Why: record.ConflictMergeNext, AskedAt: time.Now().UTC()}
		})
		enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, issue.key, record.MergeForwardMessage{
			Role: claim.RoleMerger, Step: record.MergeForwardAsk, Head: issue.head, Base: "main", Phase: phase.Merging,
			PullRequest: issue.number, Why: record.ConflictMergeNext,
		}, time.Now()))
		r.await(t, "the assigned merger woken for its merge-forward ask while the design gate is closed", func() bool {
			return r.wakes(t, issue.key) >= 1
		})
		r.registerWoken(t, issue)
		r.listener.holds(issue.topic)
		r.await(t, "the merge-forward ask delivered to the woken merger's session", func() bool {
			return outboxRowsOfKind(t, r.pool, issue.key, record.OutboxKindMergeForward) == 0
		})
		delivered := r.listener.accepted(issue.topic)
		if len(delivered) != 1 || !strings.Contains(delivered[0].Message, fmt.Sprintf("%s#%d", startedAgainRepo, issue.number)) ||
			!strings.Contains(delivered[0].Message, issue.head) {
			t.Fatalf("the woken merger's topic was delivered %+v, want the merge-forward ask of %s#%d at %s once",
				delivered, startedAgainRepo, issue.number, issue.head)
		}
		r.wokenOnce(t, issue)
		r.unchanged(t, issue, mark)
	})
	t.Run("ci-settlement", func(t *testing.T) {
		t.Parallel()
		r := newAssignedDeliveryRig(t)
		issue := r.seed(t, "", 1, 1, 1, 1, supervise.SuspendedByReleased, false)
		r.gate(t, issue.key, false)
		r.boot(t)
		mark := r.gateMark(t, issue.key)
		r.settlement(t, issue)
		r.settlementDelivered(t, issue)
		r.unchanged(t, issue, mark)
	})
	t.Run("retry", func(t *testing.T) {
		t.Parallel()
		r := newAssignedDeliveryRig(t)
		issue := r.seed(t, "", 1, 1, 1, 1, supervise.SuspendedByReleased, false)
		r.gate(t, issue.key, false)
		r.boot(t)
		mark := r.gateMark(t, issue.key)
		r.removal(t, issue)
		r.await(t, "the assigned merger woken for the removal while the design gate is closed", func() bool {
			return r.wakes(t, issue.key) >= 1
		})
		r.registerWoken(t, issue)
		r.unconfirmedOnce(issue.topic)
		r.listener.holds(issue.topic)
		r.await(t, "the removal row waiting on its backoff after its holder did not confirm the first publish", func() bool {
			var last string
			var later bool
			if err := r.pool.QueryRow(context.Background(), `select coalesce(max(last_error), ''), coalesce(bool_or(next_at > now()), false)
				from outbox where issue = $1 and kind = $2`, issue.key, string(record.OutboxKindMergeQueueRemoval)).Scan(&last, &later); err != nil {
				t.Fatalf("read the removal row of %s: %v", issue.key, err)
			}
			return strings.Contains(last, "did not confirm") && later && len(r.listener.accepted(issue.topic)) == 0
		})
		r.await(t, "the same row delivering the removal on its next attempt", func() bool {
			return outboxRowsOfKind(t, r.pool, issue.key, record.OutboxKindMergeQueueRemoval) == 0
		})
		r.told(t, issue, false)
		r.wokenOnce(t, issue)
		r.unchanged(t, issue, mark)
	})
	t.Run("stale-assignment", func(t *testing.T) {
		t.Parallel()
		assignedMergerStillHeld(t, 2, 1, 1, 1, false)
	})
	t.Run("stale-entry", func(t *testing.T) {
		t.Parallel()
		assignedMergerStillHeld(t, 1, 1, 2, 1, false)
	})
	t.Run("news-still-held", func(t *testing.T) {
		t.Parallel()
		assignedMergerStillHeld(t, 1, 1, 1, 1, true)
	})
	t.Run("cutover-repair", func(t *testing.T) {
		t.Parallel()
		r := newAssignedDeliveryRig(t)
		issue := r.seed(t, "", 1, 1, 1, 1, supervise.SuspendedByReleased, true)
		r.gate(t, issue.key, false)
		r.boot(t)
		if lines := r.logged(t, assignedCutoverLine, issue.key); len(lines) != 1 {
			t.Fatalf("the boot's cutover repair logged %v for %s, want one start owed to its merger", lines, issue.key)
		}
		r.await(t, "the cutover repair's start resuming the assigned merger while the design gate is closed", func() bool {
			return len(resumesOf(r.rt, issue.merger)) >= 1
		})
		r.staysMerging(t, issue)
		r.closed(t, issue.key)
	})
	t.Run("boot-resume", func(t *testing.T) {
		t.Parallel()
		r := newAssignedDeliveryRig(t)
		issue := r.seed(t, "", 1, 1, 1, 1, supervise.SuspendedByDaemon, false)
		r.gate(t, issue.key, false)
		r.boot(t)
		if lines := r.logged(t, assignedCutoverLine, issue.key); len(lines) != 0 {
			t.Fatalf("the boot's cutover repair logged %v for %s, want it to pass over a merger with no READY head", lines, issue.key)
		}
		r.await(t, "the boot's resume of the merger the daemon suspended while the design gate is closed", func() bool {
			return len(resumesOf(r.rt, issue.merger)) >= 1
		})
		r.staysMerging(t, issue)
		r.closed(t, issue.key)
	})
}

// TestUnstartedWorkStillWaitsForTheDesignGate holds that a new spec version waiting for approval
// still holds work that has not started: a member's first phase, and a start that moves an issue
// into merging, whose merger serves no merging entry yet. Neither spawns while the tree's design
// gate is closed, and each spawns once the record shows the gate open and Dispatch shows the
// approval standing.
func TestUnstartedWorkStillWaitsForTheDesignGate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		key   string
		start func(r *startsRig) record.SuperviseRequest
	}{
		{name: "unstarted-first-phase", key: startsChild, start: func(r *startsRig) record.SuperviseRequest { return r.firstPhase(startsChild) }},
		{name: "unstarted-merger", key: startsRoot, start: func(r *startsRig) record.SuperviseRequest {
			r.merger()
			r.moves(startsRoot, phase.Merging, claim.RoleMerger, phase.Reviewing)
			return phaseStart(claim.RoleMerger, phase.Merging)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newStartsRig(t, config.DesignGateRootIssues.Steps(), closedGate())
			r.client.answers(startsNotStanding())
			start := tc.start(r)
			if err := r.execute(tc.key, start); !errors.Is(err, wait.ErrWaiting) || !strings.Contains(err.Error(), "design gate") {
				t.Fatalf("the start = %v, want it waiting for the closed design gate", err)
			}
			if r.spawns() != 0 || r.client.reads() != 0 || len(r.seeds()) != 0 {
				t.Fatalf("while the gate is closed: spawns = %d, reads = %d, seeds = %v; want nothing spawned, read or seeded",
					r.spawns(), r.client.reads(), r.seeds())
			}
			putOutboxGate(t, r.pool, r.records, *startsGate())
			r.client.answers(startsStanding())
			if err := r.execute(tc.key, start); err != nil {
				t.Fatalf("the start once the gate opened = %v, want it run", err)
			}
			if r.spawns() != 1 || r.client.reads() != 1 || len(r.seeds()) != 0 {
				t.Fatalf("once the gate opened: spawns = %d, reads = %d, seeds = %v; want one spawn on one read and no seed",
					r.spawns(), r.client.reads(), r.seeds())
			}
		})
	}
}

// assignedDeliveryRig is the dequeue rig with three stand-ins of its own: a Dispatch that counts
// every read of a document, a listener that can answer one publish as a holder that did not
// confirm it, and a record of the worker stream's address, which a resumed merger's process dials.
type assignedDeliveryRig struct {
	*dequeueRig
	built *built
	mu    sync.Mutex
	// reads is how many times the daemon read each document, by its artifact id.
	reads map[string]int
	// unconfirmed is the topic whose next publish the listener answers 504 receipt_timeout, ""
	// for none.
	unconfirmed string
}

func newAssignedDeliveryRig(t *testing.T) *assignedDeliveryRig {
	t.Helper()
	r := &assignedDeliveryRig{dequeueRig: newDequeueRig(t), built: &built{}, reads: map[string]int{}}
	r.o.runtime = fakeRuntime(r.rt, r.built).runtime
	r.o.catchUpRetry = time.Millisecond
	// The cases write their rows behind the daemon (enqueueOutbox), which the outbox runs at its
	// next sweep: at the daemon's own interval, outboxLease, that sweep can come as late as
	// dequeueWait.
	r.o.outboxSweep = time.Second
	board := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if document, read := strings.CutPrefix(req.URL.Path, "/api/v1/artifacts/"); read && req.Method == http.MethodGet {
			document, _, _ = strings.Cut(document, "/")
			r.mu.Lock()
			r.reads[document]++
			r.mu.Unlock()
		}
		switch {
		case r.approvals.serve(w, req):
		case servedBootCall(t, w, req, r.cfg.Project):
		case req.Method == http.MethodGet && req.URL.Path == "/api/v1/issues":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[]`)
		default:
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		}
	}))
	t.Cleanup(board.Close)
	r.cfg.DispatchURL = board.URL
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if fromTheDaemon(t, w, req, dequeueEnvoyToken) && !r.answeredUnconfirmed(w, req) {
			r.listener.ServeHTTP(w, req)
		}
	}))
	t.Cleanup(listener.Close)
	r.cfg.EnvoyURL = listener.URL
	return r
}

// unconfirmedOnce has the listener answer the next publish to topic as the listener answers a
// holder that sent no receipt in time (notify.ErrNotDelivered).
func (r *assignedDeliveryRig) unconfirmedOnce(topic string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.unconfirmed = topic
}

// answeredUnconfirmed answers req, where it is the publish unconfirmedOnce armed, with the 504 of
// a holder that sent no receipt, and says whether it did. Any other request is left whole.
func (r *assignedDeliveryRig) answeredUnconfirmed(w http.ResponseWriter, req *http.Request) bool {
	if req.Method != http.MethodPost || req.URL.Path != "/v1/messages/publish" {
		return false
	}
	body, err := io.ReadAll(req.Body)
	req.Body = io.NopCloser(bytes.NewReader(body))
	var published listenerPublish
	if err != nil || json.Unmarshal(body, &published) != nil {
		return false
	}
	r.mu.Lock()
	armed := r.unconfirmed != "" && r.unconfirmed == published.Topic
	if armed {
		r.unconfirmed = ""
	}
	r.mu.Unlock()
	if !armed {
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusGatewayTimeout)
	_, _ = io.WriteString(w, `{"error":"the holder did not confirm the event in time (receipt_timeout)","reason":"receipt_timeout","event_id":"unconfirmed-once","holder":""}`)
	return true
}

// seed records, before the boot, one issue in merging at generation run, an open pull request at
// its head, and its merger: the open merging run of the issue's task raised to entry, run by the
// merger's claim and naming the pull request; a phases row READY at the head where ready is set;
// and a claim suspended by by that serves generation serving at entry served, given entry. The
// issue is a tree root where tree is "", and otherwise a member of tree, its claim bound to that
// root's lifecycle. The merger's holders took version 1 of the tree's spec (design_news_told).
func (r *assignedDeliveryRig) seed(t *testing.T, tree string, run, serving uint64, entry, served int64, by supervise.SuspendSource, ready bool) dequeueIssue {
	t.Helper()
	index := len(r.issues) + 1
	key := r.cfg.Project + "-" + strconv.Itoa(index)
	issue := dequeueIssue{key: key, number: 300 + index, head: dequeueHead(300 + index)}
	if tree == "" {
		tree = key
	}
	held := r.claim(t, key, claim.RoleMerger, supervise.StateSuspended)
	held.Tree, held.ServingGeneration, held.GivenEntry, held.ServedEntry, held.SuspendedBy = tree, serving, entry, served, by
	issue.merger, issue.topic = held.Token, notify.RoleTopicPrefix+string(held.Token)
	recorded := startedAgainIssue(r.cfg, key, tree, phase.Merging)
	recorded.Generation = run
	if key == tree {
		seedWorkflowTree(t, r.cfg.PostgresDSN, r.project, recorded, held)
	} else {
		putOutboxIssue(t, r.pool, r.records, recorded)
		st, err := testpg.OpenStore(context.Background(), r.cfg.PostgresDSN)
		if err != nil {
			t.Fatalf("open the store: %v", err)
		}
		_, err = st.AdmitClaim(context.Background(), held)
		st.Close()
		if err != nil {
			t.Fatalf("record the merger of %s: %v", key, err)
		}
	}
	if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		row := record.PhaseRow{Issue: key, Role: claim.RoleMerger}
		if ready {
			row.HandoffCommit, row.Verdict, row.CompletedAt = issue.head, "READY", time.Now().UTC()
		}
		if err := r.records.PutPhase(ctx, tx, row); err != nil {
			return err
		}
		if _, err := recordtest.SeedEntry(ctx, tx, r.records, key, claim.RoleMerger,
			record.RunEntry{Entry: entry, Task: "Merge the pull request.", From: phase.Reviewing}, time.Now().UTC()); err != nil {
			return err
		}
		if err := r.records.PutPullRequest(ctx, tx, openPullRequest(issue)); err != nil {
			return err
		}
		merging, found, err := r.records.RunOfClaim(ctx, tx, key, run, issue.merger)
		if err != nil {
			return err
		}
		named := record.RunPullRequestOf(merging)
		if !found || merging.Mark != record.RunOpen || merging.Ref.Kind() != record.PlaceMerge || merging.Role != claim.RoleMerger ||
			merging.Entry.Entry != entry || named == nil || named.Repo != startedAgainRepo || named.Number != issue.number {
			return fmt.Errorf("the merger's run is %+v (found %t), want its open merging run at entry %d naming %s#%d",
				merging, found, entry, startedAgainRepo, issue.number)
		}
		return r.records.RaiseTold(ctx, tx, key, record.AudienceHolder, "", raisedTo(map[record.DesignStep]int{record.DesignStepSpec: 1}), time.Now().UTC())
	}); err != nil {
		t.Fatalf("record the merger of %s: %v", key, err)
	}
	return r.track(issue)
}

// gate records tree's spec gate at version 2, and Dispatch showing the same approval: approved
// at version 1 while version 2 waits for a person, or approved at version 2 where open.
func (r *assignedDeliveryRig) gate(t *testing.T, tree string, open bool) {
	t.Helper()
	approved := 1
	if open {
		approved = 2
	}
	r.approvals.approve("spec-"+tree, approved, 2)
	putOutboxGate(t, r.pool, r.records, record.DesignGate{Issue: tree, Step: record.DesignStepSpec, ArtifactID: "spec-" + tree,
		LatestVersion: 2, ApprovedVersion: &approved, EverOpened: true})
}

// assignedGateMark is how many reads of a tree's spec Dispatch has answered and how many gate
// seeds of the tree the outbox has been written.
type assignedGateMark struct{ reads, seeds int }

func (r *assignedDeliveryRig) gateMark(t *testing.T, tree string) assignedGateMark {
	t.Helper()
	seeds := outboxWrites(t, r.pool, tree, record.OutboxKindGateSeed)
	r.mu.Lock()
	defer r.mu.Unlock()
	return assignedGateMark{reads: r.reads["spec-"+tree], seeds: seeds}
}

// removal queues the merge-queue removal of issue's pull request at its head, the row the
// workflow writes once its read finds the pull request open (record.MergeQueueRemoval).
func (r *assignedDeliveryRig) removal(t *testing.T, issue dequeueIssue) {
	t.Helper()
	enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, issue.key, record.MergeQueueRemoval{Number: issue.number, Head: issue.head}, time.Now()))
}

// settlement publishes CI's settlement of issue's pull request head, every check passed, as
// Envoy relays it, and waits until the workflow has taken the wake of its released merger.
func (r *assignedDeliveryRig) settlement(t *testing.T, issue dequeueIssue) {
	t.Helper()
	group := func() map[string]any { return map[string]any{"names": []string{}, "truncated": false} }
	payload, err := json.Marshal(map[string]any{
		"kind": "checks", "repo": startedAgainRepo, "number": strconv.Itoa(issue.number), "sha": issue.head,
		"check_runs": []map[string]any{{"name": "build", "id": 1}}, "generation": 1, "snapshot": issue.key + "-settled",
		"settled_at": time.Now().UnixMilli(), "failed": group(), "passed": group(), "running": group(), "queued": group(),
		"cancelled": group(), "skipped": group(),
	})
	if err != nil {
		t.Fatalf("encode the settlement: %v", err)
	}
	subject := fmt.Sprintf("notifications.github.%s.pr.%d.checks", strings.ReplaceAll(startedAgainRepo, "/", "."), issue.number)
	publishDaemonGrantEnvelope(t, r.js, subject, "github", "checks-"+issue.key, string(payload))
	r.await(t, "the workflow's wake of the released merger on the settlement", func() bool {
		var wakes int
		if err := r.pool.QueryRow(context.Background(), `select count(*) from pod_resumes where issue = $1 and kind = $2`,
			issue.key, pods.WakeChecks).Scan(&wakes); err != nil {
			t.Fatalf("read the checks wakes of %s: %v", issue.key, err)
		}
		return wakes == 1
	})
}

// delivered registers issue's woken merger, lets its session hold the role, and holds that the
// removal reached that session once.
func (r *assignedDeliveryRig) delivered(t *testing.T, issue dequeueIssue) {
	t.Helper()
	r.registerWoken(t, issue)
	r.listener.holds(issue.topic)
	r.await(t, "the removal's row to finish once the woken session holds the merger's role", func() bool {
		return outboxRowsOfKind(t, r.pool, issue.key, record.OutboxKindMergeQueueRemoval) == 0
	})
	r.told(t, issue, false)
}

// settlementDelivered holds that issue's merger was resumed once and that its process, connected
// to the worker stream and registered in the session the claim recorded, was given one task: the
// settlement's wake, every check of the head passed.
func (r *assignedDeliveryRig) settlementDelivered(t *testing.T, issue dequeueIssue) {
	t.Helper()
	r.await(t, "the merger's resume for its settlement while the design gate is closed", func() bool {
		return len(resumesOf(r.rt, issue.merger)) >= 1
	})
	launch := lastLaunch(t, r.rt, issue.merger)
	r.built.mu.Lock()
	address := r.built.address
	r.built.mu.Unlock()
	agent := dialCutoverAgent(t, address, launch.BootToken, nil)
	r.await(t, "the hello of the resumed merger's process to reach its machine", func() bool {
		return r.d.claim(issue.merger).State == string(supervise.StateShimConnected)
	})
	held := r.d.claim(issue.merger)
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{BootToken: launch.BootToken,
		SessionID: held.Session, OmpSessionFile: held.SessionFile, AgentID: "agent-" + issue.key, PluginContract: api.DaemonAPIVersion()}, false)
	if status != http.StatusOK {
		t.Fatalf("register the session %s of %s's resumed merger = %d; body %s", held.Session, issue.key, status, body)
	}
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		t.Fatalf("decode the registration of %s's resumed merger: %v", issue.key, err)
	}
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{ClaimToken: issue.merger,
		SessionID: held.Session, Secret: registered.Secret, Generation: registered.Generation}, false); status != http.StatusNoContent {
		t.Fatalf("ready %s's resumed merger = %d; body %s", issue.key, status, body)
	}
	want := "The wake is a CI settlement on your pull request's head: " + issue.head[:12] + " passed every check"
	r.await(t, "the settlement's task to reach the resumed merger's session", func() bool {
		return slices.ContainsFunc(agent.told(), func(task string) bool { return strings.Contains(task, want) })
	})
	if tasks := agent.told(); len(tasks) != 1 {
		t.Fatalf("the resumed merger's session was given %d tasks %q, want the settlement's alone", len(tasks), tasks)
	}
	if resumes := len(resumesOf(r.rt, issue.merger)); resumes != 1 {
		t.Fatalf("the runtime resumed %s's merger %d times, want once", issue.key, resumes)
	}
	r.staysMerging(t, issue)
}

// notResumed holds that issue's released merger is still released, never resumed, and told
// nothing.
func (r *assignedDeliveryRig) notResumed(t *testing.T, issue dequeueIssue) {
	t.Helper()
	held := r.d.claim(issue.merger)
	if resumes := len(resumesOf(r.rt, issue.merger)); resumes != 0 || held.State != string(supervise.StateSuspended) ||
		held.SuspendedBy != string(supervise.SuspendedByReleased) {
		t.Fatalf("%s's merger stands %s by %q after %d resumes, want it released and never resumed", issue.key, held.State, held.SuspendedBy, resumes)
	}
	r.nothingPublished(t, issue)
}

func (r *assignedDeliveryRig) staysMerging(t *testing.T, issue dequeueIssue) {
	t.Helper()
	if stands := r.phase(t, issue.key); stands != phase.Merging {
		t.Fatalf("%s stands in %s, want %s: a delivery moves no phase", issue.key, stands, phase.Merging)
	}
}

// closed holds that tree's spec gate is closed on the record, version 1 approved and version 2
// waiting, so a wake the case saw happened under the closed gate. It is that precondition, not a
// proof that the wake left the gate closed: this rig's Dispatch answers no issue read, so no gate
// seed of the boot can open the gate.
func (r *assignedDeliveryRig) closed(t *testing.T, tree string) {
	t.Helper()
	var gates map[record.DesignStep]record.DesignGate
	if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		gates, err = r.records.GatesOf(ctx, tx, tree)
		return err
	}); err != nil {
		t.Fatalf("read the design gate of %s: %v", tree, err)
	}
	spec := gates[record.DesignStepSpec]
	if spec.LatestVersion != 2 || spec.ApprovedVersion == nil || *spec.ApprovedVersion != 1 || record.GateOpen(spec) {
		t.Fatalf("the spec gate of %s is %+v, want version 2 waiting over version 1 approved", tree, spec)
	}
}

// unchanged holds that issue still merges under its closed gate and that the wake read no
// Dispatch approval and queued no gate seed since before.
func (r *assignedDeliveryRig) unchanged(t *testing.T, issue dequeueIssue, before assignedGateMark) {
	t.Helper()
	r.staysMerging(t, issue)
	r.closed(t, issue.key)
	if after := r.gateMark(t, issue.key); after != before {
		t.Fatalf("the spec of %s was read and seeded %+v before the wake and %+v after it, want no read of Dispatch's approval and no gate seed",
			issue.key, before, after)
	}
}

// assignedMergerStillHeld runs a merge-queue removal and a CI settlement, each to the released
// merger of its own issue of one tree, whose claims serve generation serving at entry served
// beside merging runs raised to entry of issues at generation run. Each row records the wait that
// holds it (the closed design gate, or with news the approved design's change set not recorded),
// and neither merger is woken or told. Once what holds them clears, each merger is woken once and
// given its message.
func assignedMergerStillHeld(t *testing.T, run, serving uint64, entry, served int64, news bool) {
	t.Helper()
	r := newAssignedDeliveryRig(t)
	removal := r.seed(t, "", run, serving, entry, served, supervise.SuspendedByReleased, false)
	settled := r.seed(t, removal.key, run, serving, entry, served, supervise.SuspendedByReleased, false)
	r.gate(t, removal.key, news)
	r.boot(t)
	r.removal(t, removal)
	if run != serving {
		// The workflow queues no settlement wake for a claim of an earlier generation, so the row is
		// the one a checks wake writes (workflow's wakeRow).
		detail := settled.head[:12] + " passed every check"
		enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, settled.key, record.SuperviseRequest{Op: "start", Tree: removal.key,
			Role: claim.RoleMerger, Generation: run, WakeKind: pods.WakeChecks, WakeDetail: detail,
			Task: workflow.WakeTask(pods.WakeChecks, detail, workflow.StoppedByRelease)}, time.Now()))
	} else {
		r.settlement(t, settled)
	}
	held := "design gate"
	if news {
		held = "to be recorded"
	}
	for _, row := range []struct {
		issue dequeueIssue
		kind  record.OutboxKind
	}{{removal, record.OutboxKindMergeQueueRemoval}, {settled, record.OutboxKindSupervise}} {
		r.await(t, fmt.Sprintf("the %s row of %s to record its wait on %s", row.kind, row.issue.key, held), func() bool {
			return strings.Contains(r.lastError(t, row.issue.key, row.kind), held)
		})
	}
	r.nobodyWoken(t, removal)
	r.nothingPublished(t, removal)
	r.notResumed(t, settled)
	r.recordChanges(t, removal)
	if !news {
		r.gate(t, removal.key, true)
	}
	r.await(t, "the removal's merger woken once what held it cleared", func() bool {
		return r.wakes(t, removal.key) >= 1
	})
	r.delivered(t, removal)
	r.wokenOnce(t, removal)
	r.settlementDelivered(t, settled)
}
