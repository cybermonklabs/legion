package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/roleholder"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// A planner whose launches run out holds its issue, and the hold is its architect's alone: the
// architect's role topic takes the held and worker-died notices once each, the held one carrying
// the failure that held the issue, and the controller's role topic takes neither, because the
// controller's skill does nothing for a hold its architect has not escalated
// (#4065).
//
// A tree architect whose own launches run out is the case the controller still hears, from an
// outbox row of its own that workflow's claimFailed writes beside the architect's row, once the
// registered controller session holds the controller's role live. Here that architect is one the
// operator starts, on its tree under the key of a root that waits in the line, the one workflow
// record an operator's tree stands beside (record.OperatorHoldsTree). The listener refuses the
// controller's role topic twice first, as a stream outage answers: only the controller's row
// retries, so the architect's topic is sent the worker-died once however long the controller's
// topic keeps failing, and every try carries the one key the controller's subscriber dedupes on.
// The controller's copy carries the failure record in place of the architect's reason, without
// the row's routing.
func TestARunOutHoldReachesTheArchitectAloneAndAControllerCopysRetriesNeverResendTheArchitects(t *testing.T) {
	t.Parallel()
	listener := newNoticeListener()
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	cfg := workflowConfig(t, workflowNATS(t))
	cfg.EnvoyURL = server.URL
	cfg.LaunchFailureLimit = 1
	rt := fake.NewRuntime()
	rt.ScriptSpawn(fake.SpawnResult{Err: errors.New("pane launch failed")}, fake.SpawnResult{Err: errors.New("pane launch failed")})
	o := fakeRuntime(rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	// The test applies a fact with the workflow's own handlers, as the daemon's rank reader applies
	// its facts (overrides.supervising), to run an admission pass at a moment of its choosing.
	applies := make(chan func(context.Context, string, string, intake.Fact) (intake.Result, error), 1)
	o.supervising = func(_ *supervisor, apply func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
		applies <- apply
	}
	d := startDaemon(t, cfg, o)
	apply := <-applies

	token, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	controllerTopic := notify.RoleTopicPrefix + string(claim.ControllerToken(token))
	registerProjectControllerAs(t, cfg.PostgresDSN, token, "ses-controller")
	listener.holds(string(claim.ControllerToken(token)), "ses-controller")
	// The registered controller is told the project's own wakes too (a tick, a free slot), so the
	// refusals and the reads of its topic below are of the notices they name alone.
	named := func(published []listenerPublish, messages ...string) []listenerPublish {
		var matched []listenerPublish
		for _, p := range published {
			if slices.Contains(messages, p.Message) {
				matched = append(matched, p)
			}
		}
		return matched
	}
	architectTopic := func(issue string) string {
		t.Helper()
		architect, err := claim.NewToken(token, issue, claim.RoleArchitect)
		if err != nil {
			t.Fatal(err)
		}
		return notify.RoleTopicPrefix + string(architect)
	}
	raw, err := pgxpool.New(context.Background(), cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the daemon's database: %v", err)
	}
	pool := store.NewPool(raw)
	t.Cleanup(pool.Close)
	// standing is where a root stands as an admission pass reads it: its phase, its status, whether
	// its tree lingers and whether it holds a slot. runningTree answers the one it recorded, and
	// standingOf reads the one the record holds now.
	type standing struct {
		phase   phase.Phase
		status  string
		lingers bool
		slotted bool
	}
	// Each tree is recorded in one transaction, as the daemon writes it. A tree the workflow runs is
	// admitted: its record at work, the slot its work holds and its lifecycle open under the
	// workflow's authority, as promotion writes them. The lifecycle is what says the tree runs now
	// that a slot counts one issue at work, so a pass that saw the slot without it would take the
	// tree out of the workflow and its architect would be told nothing. A tree whose architect the
	// operator starts here holds its lifecycle under the operator's authority, which that start asks
	// for, and the one workflow record such a tree stands beside is its root waiting in the line, at
	// todo with no slot (record.OperatorHoldsTree): promotion waits on the operator's lifetime
	// (treelifecycle.ErrAuthorityHeld), so an admission pass leaves that root where it stands
	// whenever one runs, the passes the rank reader's reads apply among them. Slot indexes are
	// unique across the shared database, so each slotted tree takes the next free one.
	runningTree := func(issue string, authority treelifecycle.Authority) standing {
		t.Helper()
		recorded := record.Issue{
			Key: issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: issue, Project: cfg.Project, Title: "held", Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "U",
		}
		if authority == treelifecycle.AuthorityOperator {
			recorded.Phase, recorded.Status, recorded.HandedOver = phase.Admitted, "todo", true
		}
		slotted := authority == treelifecycle.AuthorityWorkflow
		if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
			records := record.NewStore()
			if err := records.PutIssue(context.Background(), tx, recorded); err != nil {
				return err
			}
			if slotted {
				taken, err := records.Slots(context.Background(), tx)
				if err != nil {
					return err
				}
				index := 0
				for _, slot := range taken {
					index = max(index, slot.Index+1)
				}
				if err := records.PutSlot(context.Background(), tx, record.Slot{Issue: issue, Index: index, AdmittedAt: time.Now()}); err != nil {
					return err
				}
			}
			_, err := records.OpenTreeLifecycle(context.Background(), tx, token, issue, authority)
			return err
		}); err != nil {
			t.Fatalf("record the running tree %s: %v", issue, err)
		}
		hostWorkspace(t, cfg.StateDir, "acme/widgets", issue)
		return standing{phase: recorded.Phase, status: recorded.Status, slotted: slotted}
	}
	standingOf := func(issue string) standing {
		t.Helper()
		stands, err := store.ReadOnly(context.Background(), pool, "read where "+issue+" stands", func(ctx context.Context, tx pgx.Tx) (standing, error) {
			records := record.NewStore()
			recorded, err := records.Issue(ctx, tx, issue)
			if err != nil {
				return standing{}, err
			}
			if recorded == nil {
				return standing{}, errors.New(issue + " has no record")
			}
			slots, err := records.Slots(ctx, tx)
			if err != nil {
				return standing{}, err
			}
			return standing{phase: recorded.Phase, status: recorded.Status, lingers: recorded.LingerUntil != nil,
				slotted: slices.ContainsFunc(slots, func(slot record.Slot) bool { return slot.Issue == issue })}, nil
		})
		if err != nil {
			t.Fatalf("read where %s stands: %v", issue, err)
		}
		return stands
	}
	rowsOf := func(issue string) int {
		t.Helper()
		var rows int
		if err := pool.QueryRow(context.Background(), "select count(*) from outbox where issue = $1", issue).Scan(&rows); err != nil {
			t.Fatalf("count the outbox rows of %s: %v", issue, err)
		}
		return rows
	}

	// The planner's one launch the limit allows fails, and the operator is answered with it; the
	// claim is failed, and the workflow holds the issue.
	held := cfg.Project + "-1"
	runningTree(held, treelifecycle.AuthorityWorkflow)
	if status, body := d.request(http.MethodPost, "/legion/v1/operator/claims", api.SpawnRequest{Tree: held, Issue: held, Role: claim.RolePlanner, Prompt: "Plan it."}, true); status != http.StatusInternalServerError || !strings.Contains(string(body), "pane launch failed") {
		t.Fatalf("spawn the planner = %d %s, want its one launch refused", status, body)
	}
	testwait.Eventually(t, "every notice row of the hold finished and its architect told twice", func() bool {
		return rowsOf(held) == 0 && len(listener.acceptedOn(architectTopic(held))) == 2
	})
	onArchitect := listener.acceptedOn(architectTopic(held))
	if onArchitect[0].Message != "held on "+held || onArchitect[1].Message != "worker-died on "+held {
		t.Fatalf("the architect's role topic took %+v, want held then worker-died, once each", onArchitect)
	}
	heldNotices := []string{"held on " + held, "worker-died on " + held}
	if told, tried := named(listener.acceptedOn(controllerTopic), heldNotices...), named(listener.refusedOn(controllerTopic), heldNotices...); len(told) != 0 || len(tried) != 0 {
		t.Fatalf("the controller's role topic took %+v and refused %+v, want nothing of %s published to it: a hold its architect has not escalated is the architect's", told, tried, held)
	}
	// The held notice the architect reads carries the failure that held the issue: the one word for
	// what failed the claim, the sentence beside it and each count against the limit it ran out at
	// (workflow's claimFailed).
	var payload record.Notice
	if err := json.Unmarshal([]byte(onArchitect[0].Payload), &payload); err != nil {
		t.Fatalf("decode the architect's payload %q: %v", onArchitect[0].Payload, err)
	}
	limit := supervise.Limits{LaunchFailures: cfg.LaunchFailureLimit,
		PromptFailures: cfg.PromptFailureLimit, PromptRetires: cfg.PromptRetireLimit}
	want := record.Notice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning, Failure: &record.NoticeFailure{
		Cause:          string(supervise.CauseLaunchRefused),
		Detail:         "launch failures ran out: pane launch failed",
		LaunchFailures: record.FailureBudget{Count: limit.LaunchFailures, Limit: limit.LaunchFailures},
		Deaths:         record.FailureBudget{Limit: limit.LaunchFailures},
		PromptFailures: record.FailureBudget{Limit: limit.PromptFailures},
		PromptRetires:  record.FailureBudget{Limit: limit.PromptRetires},
		// The two causes the claim recorded, which the architect reading this line has no other
		// way to learn (dispatch://INFRA-714 R6).
		StartFailure: "pane launch failed",
	}}
	if !reflect.DeepEqual(payload, want) {
		t.Fatalf("the architect's payload = %+v with failure %+v, want %+v with failure %+v beside its reason",
			payload, payload.Failure, want, want.Failure)
	}

	// A tree architect's own launch runs out on another tree, the operator's, whose root waits in
	// the line and is not done: the controller is told from a row of its own, and its topic refuses
	// the first two tries.
	failed := cfg.Project + "-2"
	recorded := runningTree(failed, treelifecycle.AuthorityOperator)
	// One admission pass runs here, before the launch, whatever else runs one: a fact of the
	// daemon's rank reader (delivery_rank.go), which runs the pass rule's pass whatever it wrote
	// (admit's passFact), as the read that took the root out in CI did. The read's own fact
	// (intake.RankDecisionRead) runs that pass only for the ask admission holds out, which the test
	// cannot name, so this is the reader's other one, an expiry, which marks nothing unread of a
	// decision with no hidden inputs. The pass leaves the operator's root where it stands.
	if _, err := apply(context.Background(), "delivery-rank", "delivery-rank-expired:"+cfg.Project+":forced-pass", intake.RankExpired{At: time.Now()}); err != nil {
		t.Fatalf("run an admission pass: %v", err)
	}
	if stands := standingOf(failed); stands != recorded {
		t.Fatalf("after an admission pass the operator's root %s stands %+v, want %+v as it was recorded: a pass leaves a root that waits behind the operator's tree where it stands", failed, stands, recorded)
	}
	died := "worker-died on " + failed
	listener.refuseFirstOf(controllerTopic, died, 2)
	if status, body := d.request(http.MethodPost, "/legion/v1/operator/claims", api.SpawnRequest{Tree: failed, Issue: failed, Role: claim.RoleArchitect, Prompt: "Reply ready and wait."}, true); status != http.StatusInternalServerError || !strings.Contains(string(body), "pane launch failed") {
		t.Fatalf("spawn the architect = %d %s, want its one launch refused", status, body)
	}
	testwait.Eventually(t, "every notice row of the failed architect finished and the controller's copy taken", func() bool {
		return rowsOf(failed) == 0 && len(named(listener.acceptedOn(controllerTopic), died)) == 1
	})
	if onArchitect := listener.acceptedOn(architectTopic(failed)); len(onArchitect) != 1 || onArchitect[0].Message != "worker-died on "+failed {
		t.Fatalf("the architect's role topic took %+v, want the worker-died once however often the controller's topic refused", onArchitect)
	}
	refused, taken := named(listener.refusedOn(controllerTopic), died), named(listener.acceptedOn(controllerTopic), died)[0]
	if len(refused) != 2 {
		t.Fatalf("the controller's topic refused %d publishes, want the 2 it was set to refuse", len(refused))
	}
	for _, try := range refused {
		if try.DedupeKey != taken.DedupeKey {
			t.Fatalf("a refused try carried key %q and the taken one %q, want one key across the row's tries", try.DedupeKey, taken.DedupeKey)
		}
	}
	if taken.Message != "worker-died on "+failed {
		t.Fatalf("the controller took %+v, want worker-died on %s", taken, failed)
	}
	payload = record.Notice{}
	if err := json.Unmarshal([]byte(taken.Payload), &payload); err != nil {
		t.Fatalf("decode the controller's payload %q: %v", taken.Payload, err)
	}
	// The controller's copy of the tree architect's own worker-died carries the failure record, as
	// the planner's hold above carries it to its architect, so its reason leaves out the sentence
	// the record's detail holds (workflow's deathReason); the launch recorded no pod end, so the
	// reason is empty. Its phase is the root's, admitted, where the root waits in the line.
	wantController := record.Notice{Kind: "worker-died", Role: claim.RoleArchitect, Phase: phase.Admitted, Failure: want.Failure}
	if !reflect.DeepEqual(payload, wantController) {
		t.Fatalf("the controller's payload = %+v with failure %+v, want %+v with failure %+v",
			payload, payload.Failure, wantController, wantController.Failure)
	}
}

// noticeListener is the Envoy listener's publish route as the outbox uses it: it takes every
// publish, but for the first refusals of one message on a topic (refuseFirstOf), which it answers
// 500 as a stream outage does
// (packages/envoy/cmd/listener/api.go publishHandler). A publish it takes on the role topic
// (notify.RoleTopicPrefix) of a role a test gave a live holder (holds) names that session as the
// holder it stored the message for, as the listener's 200 does (listenerwire.PublishResponse's
// holder, which notify.Publisher.Publish answers); every other publish it takes names none. Its
// role lookup (GET /v1/roles/<role>) names the live holder a test gave a role (holds), and answers
// every other role as one no claim names, as the listener's 404 does (writeRoleHolderError).
//
// refuseUnheld, which refuseUnheldRoles sets, is the real listener's answer to a publish that asks
// it to keep nothing (keep: false, as notify.Publisher.Publish sends) on the role topic of a role
// no live session holds: 404 unclaimed (writeRoleHolderError), which the outbox reads as
// notify.ErrNoHolder. A held message waits on it (the daemon's deliverHeld); a role message
// (roleMessage) and a notice to an architect whose claim ended (noticeAnswered) end undelivered.
// Each such publish is recorded among the refused (refusedOn), so a test sees what the daemon
// tried to send to a role nobody holds. It is off by default, and such a publish is then taken as
// one delivered to nobody: the rigs that leave it off do not mark the holder of every session they
// register, so the refusal would hold back messages they wait for.
type noticeListener struct {
	mu      sync.Mutex
	refuse  map[string]int
	holders map[string]string
	// refuseOnly is the message the refusals of a topic are kept for (refuseFirstOf): a publish
	// to the topic with another message is taken.
	refuseOnly   map[string]string
	refuseUnheld bool
	accepted     []listenerPublish
	refused      []listenerPublish
}

type listenerPublish struct {
	Topic     string `json:"topic"`
	Message   string `json:"message"`
	Payload   string `json:"payload"`
	DedupeKey string `json:"dedupe_key"`
}

func newNoticeListener() *noticeListener {
	return &noticeListener{refuse: map[string]int{}, holders: map[string]string{}, refuseOnly: map[string]string{}}
}

// holds makes session the live holder the listener names for role.
func (l *noticeListener) holds(role, session string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.holders[role] = session
}

// refuseUnheldRoles makes the listener refuse a publish that asks it to keep nothing on the role
// topic of a role no live session holds, as the real listener does (refuseUnheld).
func (l *noticeListener) refuseUnheldRoles() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.refuseUnheld = true
}

func (l *noticeListener) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if role, ok := strings.CutPrefix(r.URL.Path, "/v1/roles/"); ok && r.Method == http.MethodGet {
		holder, held := l.holders[role]
		if !held {
			writeUnclaimed(w, "role "+role+" is unclaimed")
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"role": role, "holder": holder, "holder_state": notify.StateLive,
			"last_seen": time.Now().UnixMilli(), "capabilities": []string{}})
		return
	}
	if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/publish" {
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "not found"})
		return
	}
	var request struct {
		listenerPublish
		Keep *bool `json:"keep"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	published := request.listenerPublish
	if l.refuse[published.Topic] > 0 && l.refuseOnly[published.Topic] == published.Message {
		l.refuse[published.Topic]--
		l.refused = append(l.refused, published)
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "nats: no response from stream"})
		return
	}
	role, onRole := strings.CutPrefix(published.Topic, notify.RoleTopicPrefix)
	holder, held := l.holders[role]
	if onRole && !held && l.refuseUnheld && request.Keep != nil && !*request.Keep {
		l.refused = append(l.refused, published)
		writeUnclaimed(w, "no holder for role "+role)
		return
	}
	l.accepted = append(l.accepted, published)
	if onRole && held {
		_ = json.NewEncoder(w).Encode(map[string]string{"holder": holder, "holder_state": notify.StateLive})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]string{})
}

// writeUnclaimed is the listener's 404 for a role no live session holds, as its role lookup and
// its publish route both answer it (writeRoleHolderError): message names the role, and the reason
// is roleholder.Unclaimed, which notify reads as notify.ErrNoHolder.
func writeUnclaimed(w http.ResponseWriter, message string) {
	w.WriteHeader(http.StatusNotFound)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message, "reason": roleholder.Unclaimed})
}

// refuseFirstOf makes the listener refuse the next n publishes to topic that carry message.
func (l *noticeListener) refuseFirstOf(topic, message string, n int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.refuse[topic], l.refuseOnly[topic] = n, message
}

func (l *noticeListener) acceptedOn(topic string) []listenerPublish {
	l.mu.Lock()
	defer l.mu.Unlock()
	return onTopic(l.accepted, topic)
}

func (l *noticeListener) refusedOn(topic string) []listenerPublish {
	l.mu.Lock()
	defer l.mu.Unlock()
	return onTopic(l.refused, topic)
}

func onTopic(published []listenerPublish, topic string) []listenerPublish {
	var matched []listenerPublish
	for _, p := range published {
		if p.Topic == topic {
			matched = append(matched, p)
		}
	}
	return matched
}
