package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/modelreplay"
	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testrank"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// admissionReferenceFixture drives the real handler chain synchronously, as ancestryLine and
// drainFixtureRank do. Dispatch owns creation, moves, board ranks and rank answers; the fixture
// reads its stored events through the live decoder. ApplyFact returns after the commit hooks,
// so each observation reads committed effects once, without an expected-winner wait or an
// outbox/runtime-arrival ordering assumption. This is not a proof of consumer delivery or launch.
// Dispatch publishes on a real NATS; no second daemon consumer races this scripted event driver.
//
// Event-to-fresh-rank settlement is bounded to 20 s, including PostgreSQL and rank HTTP calls.
// The subsequent one-shot observation has its own 20 s bound. Neither waits on rank answer order:
// the barrier is a processed scripted fact followed by a fresh valid read.
// No background loop, synthetic rank answer, prebuilt-binary requirement or launcher is added.
type admissionReferenceFixture struct {
	*personHandoverRig
	at        time.Time
	epoch     time.Time
	records   record.Store
	admission *admit.Admission
	runtime   *workflowRuntime
	handlers  []intake.Handler
	seen      map[string]int64
	names     map[string]string
	step      int
	action    string
	family    string
	freshFrom time.Time
}

func newAdmissionReferenceFixture(t *testing.T, cap int) *admissionReferenceFixture {
	t.Helper()
	if os.Getenv("LEGION_TEST_PG_DSN") == "" {
		t.Fatal("LEGION_TEST_PG_DSN is required for the real admission reference")
	}
	broker := testnats.URL(t) // Take the broker before Dispatch reconciles its notification stream.
	// A supplied binary runs directly; empty keeps the process's cached build and template.
	board := startScratchDispatchOn(t, scratchDispatchOptions{
		root: os.Getenv(testbuild.RootEnv), binary: os.Getenv(admissionDispatchBinaryEnv), natsURL: broker,
	})
	h := newProjectRigOn(t, board, broker, "AR"+randomSuffix(t)[:7], liveRepo, cap)
	st, err := store.Open(t.Context(), h.cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	epoch := time.Now().UTC().Truncate(24 * time.Hour).Add(24 * time.Hour)
	r := &admissionReferenceFixture{personHandoverRig: h, epoch: epoch, at: epoch,
		records: record.NewStore(), seen: map[string]int64{}, names: map[string]string{},
		family: "admission-highest-eligible-first"}
	log := slog.New(slog.NewJSONHandler(h.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	engine := workflow.New(r.records, workflow.Config{Project: h.cfg.Project, Repositories: testRepositories,
		Steps: h.cfg.Gates.Design, Clock: func() time.Time { return r.at }}, log)
	r.admission = admit.New(r.records, engine, cap, h.cfg.Project, log)
	r.admission.UseClock(func() time.Time { return r.at })
	r.handlers = []intake.Handler{blockers.NewMirror(r.records, h.cfg.Project), engine, r.admission}
	r.runtime = &workflowRuntime{pool: h.pool, records: r.records, admission: r.admission,
		dispatch:        dispatch.New(board.base, dispatch.BearerTransport(board.token, nil)),
		dispatchProject: h.cfg.Project, handlers: r.handlers, log: log}
	return r
}

func (r *admissionReferenceFixture) begin(hour int, action string) {
	r.at = r.epoch.Add(time.Duration(hour) * time.Hour)
	r.step, r.action, r.freshFrom = hour, action, time.Now()
}

func (r *admissionReferenceFixture) file(name, title string, priority int, labelled bool) scratchIssue {
	r.t.Helper()
	fields := map[string]any{"force": true, "priority": priority}
	if labelled {
		fields["labels"] = []string{"legion"}
	}
	issue := r.create(asPerson, title, fields)
	r.names[issue.Key] = name
	r.applyEvents(issue)
	return issue
}

func (r *admissionReferenceFixture) change(key string, fields map[string]any) scratchIssue {
	r.t.Helper()
	issue := r.patch(key, asPerson, fields)
	r.applyEvents(issue)
	return issue
}

// applyEvents uses Dispatch's stored bytes, not a fact assembled from the expected winner.
// The rank driver is the bounded form of drainFixtureRank's existing Answer path; its reader
// is workflowRuntime.fetchDeliveryRank over the actual dispatch.HTTPClient, not testrank.Decision.
func (r *admissionReferenceFixture) applyEvents(issue scratchIssue) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(r.t.Context(), 20*time.Second)
	defer cancel()
	events, err := r.runtime.dispatch.EventsAfter(ctx, issue.Key, r.seen[issue.Key])
	if err != nil {
		r.t.Fatalf("read the stored events of %s: %v", issue.Key, err)
	}
	applied := false
	for _, raw := range events {
		var event scratchEvent
		if err := json.Unmarshal(raw, &event); err != nil {
			r.t.Fatalf("decode the stored event of %s: %v", issue.Key, err)
		}
		fact, unread, err := intake.DecodeDispatchEvent(r.cfg.Project, issue.Key, raw)
		if err != nil || len(unread) != 0 {
			r.t.Fatalf("decode Dispatch event %s: unread=%v error=%v", event.factID(), unread, err)
		}
		if fact != nil {
			result, err := intake.ApplyFact(ctx, r.pool, "dispatch", event.factID(), fact, r.handlers...)
			if err != nil || result.Refusal != nil {
				r.t.Fatalf("apply Dispatch event %s: result=%+v error=%v", event.factID(), result, err)
			}
			marked, err := intake.Applied(ctx, r.pool, "dispatch", []string{event.factID()})
			if err != nil {
				r.t.Fatalf("read the scripted fact's processed mark: %v", err)
			}
			if !marked[event.factID()] {
				r.fail("processed-fact", issue.Key, "processed", "unprocessed", nil)
			}
			if err := testrank.Answer(ctx, r.pool, r.admission, func(ctx context.Context, ask intake.RankAsk) (*record.RankDecision, error) {
				read := r.runtime.fetchDeliveryRank(ctx, ask)
				if read.Answer == nil {
					return nil, fmt.Errorf("real Dispatch rank read: %s", read.Unread)
				}
				return read.Answer, nil
			}, r.handlers...); err != nil {
				r.t.Fatalf("apply the real Dispatch rank answer: %v", err)
			}
			applied = applied || event.Seq == issue.LastSeq
		}
		r.seen[issue.Key] = event.Seq
	}
	if !applied {
		r.t.Fatalf("the stored feed of %s has no applied fact at the scripted sequence %d", issue.Key, issue.LastSeq)
	}
}

// admissionReferenceSource contains only raw Dispatch facts. No production RankDecision,
// effective rank, chosen winner, observed work duration or observed slot enters the reference.
type admissionReferenceSource struct {
	scratchIssue
	Rank      string    `json:"rank"`
	CreatedAt time.Time `json:"created_at"`
	Priority  *int      `json:"priority"`
	BlockedBy []string  `json:"blocked_by"`
}

func (r *admissionReferenceFixture) source(key string) admissionReferenceSource {
	r.t.Helper()
	var source admissionReferenceSource
	dispatchCallAs(r.t, r.baseURL, http.MethodGet, "/api/v1/issues/"+key, nil, &source, asPerson)
	if source.Key != key || source.Rank == "" || source.CreatedAt.IsZero() {
		r.t.Fatalf("Dispatch's raw rank/creation record of %s is incomplete: %+v", key, source)
	}
	return source
}

type admissionReferenceObservation struct {
	Holders  map[string]bool
	Ordinary []string
	Released []string
}

func (r *admissionReferenceFixture) observe() admissionReferenceObservation {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(r.t.Context(), 20*time.Second)
	defer cancel()
	var observed admissionReferenceObservation
	observed.Holders = map[string]bool{}
	err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		state, err := r.records.RankState(ctx, tx, r.cfg.Project)
		if err != nil {
			return err
		}
		if state.Unread != nil || state.Decision == nil || state.Decision.RequestedAt.Before(r.freshFrom) {
			return fmt.Errorf("no fresh valid rank read after the scripted fact: %+v", state)
		}
		slots, err := r.records.Slots(ctx, tx)
		if err != nil {
			return err
		}
		for _, slot := range slots {
			observed.Holders[slot.Issue] = true
		}
		return nil
	})
	if err != nil {
		r.t.Fatalf("observe the completed fact/rank barrier: %v", err)
	}

	// All writers here are synchronous ApplyFact calls. Their OnCommit per-slot lines have
	// finished before this one copy of the log. Join each pass's given[].kind to those lines:
	// the pass summary classifies grants, while the per-slot lines supply their actual order.
	var pending []string
	loggedHolders := map[string]bool{}
	for _, raw := range strings.Split(r.logs.String(), "\n") {
		if raw == "" {
			continue
		}
		var line struct {
			Message string             `json:"msg"`
			Issue   string             `json:"issue"`
			Given   []record.SlotGiven `json:"given"`
		}
		if err := json.Unmarshal([]byte(raw), &line); err != nil {
			r.t.Fatalf("decode the daemon's own JSON log: %v", err)
		}
		switch line.Message {
		case "admission: slot taken":
			pending = append(pending, line.Issue)
			loggedHolders[line.Issue] = true
		case "admission: slot released":
			observed.Released = append(observed.Released, line.Issue)
			delete(loggedHolders, line.Issue)
		case admit.PassMovedSlotsLine:
			if len(pending) != len(line.Given) {
				r.fail("grant-observation", line.Issue, fmt.Sprint(line.Given), fmt.Sprint(pending), nil)
			}
			for _, key := range pending {
				at := slices.IndexFunc(line.Given, func(given record.SlotGiven) bool { return given.Issue == key })
				if at < 0 {
					r.fail("grant-observation", key, "a pass classification", "no matching given entry", nil)
				}
				switch line.Given[at].Kind {
				case "queued_root", "first_phase":
					observed.Ordinary = append(observed.Ordinary, key)
				case "returning", "answered", "waiting_on_issue":
					// A continuation is a real slot grant but not a new ordinary run.
				default:
					r.fail("grant-observation", key, "a known grant kind", line.Given[at].Kind, nil)
				}
				line.Given = slices.Delete(line.Given, at, at+1)
			}
			pending = pending[:0]
		}
	}
	if len(pending) != 0 || !maps.Equal(loggedHolders, observed.Holders) {
		r.fail("grant-observation", "", fmt.Sprint(observed.Holders), fmt.Sprint(loggedHolders),
			map[string]string{"unclassified": fmt.Sprint(pending)})
	}
	return observed
}

func (r *admissionReferenceFixture) order(keys []string) string {
	names := make([]string, len(keys))
	for at, key := range keys {
		names[at] = r.names[key]
		if names[at] == "" {
			names[at] = key
		}
	}
	return strings.Join(names, ",")
}

func (r *admissionReferenceFixture) fail(kind, issue, expected, actual string, details map[string]string) {
	r.t.Helper()
	fields := map[string]string{"test": r.t.Name(), "state": fmt.Sprint(r.step), "action": r.action,
		"kind": kind, "family": r.family, "step": r.action, "issue": issue,
		"expected": expected, "actual": actual}
	for name, value := range details {
		fields[name] = value
	}
	line, err := json.Marshal(fields)
	if err != nil {
		r.t.Fatalf("encode the admission disagreement: %v", err)
	}
	r.t.Logf("%s%s", modelreplay.DisagreementPrefix, line)
	r.t.Fatalf("%s at %s for %s: expected %s, actual %s", kind, r.action, issue, expected, actual)
}
