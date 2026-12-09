package workflow

//ci:reads packages/daemon/internal/workflow/prfoldmodel/** TestPullRequestFoldModelAgreesWithTheCode generates and replays these Quint traces

import (
	"encoding/json"
	"fmt"
	"math/big"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/modelreplay"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// This draft runs against the historical production code, not against a Go translation of Quint.
// Each case fails at its first different state. The actual side is a production PullRequest, or
// the database the real workflow engine writes through intake.ApplyFact. The adapter holds no
// judgement, fence, review-decision, pending-settlement or wake counters.
func TestPullRequestFoldModelAgreesWithTheCode(t *testing.T) {
	t.Parallel()
	q := modelreplay.Quint(t)
	for _, tc := range [...]struct {
		name  string
		steps int
	}{
		{"push_last", 5}, {"push_first", 5}, {"empty_reopen", 5}, {"run_bound", 33},
		{"nil_empty", 5}, {"mixed", 4}, {"cancel", 5}, {"status", 5}, {"status_equal", 6},
		{"skipped", 4}, {"tied", 8}, {"waiting_bound", 17}, {"copies_bound", 18},
		{"repeats_bound", 19}, {"moves_bound", 33}, {"settled_bound", 33}, {"names_bound", 34},
	} {
		name := tc.name
		t.Run("classify_"+name, func(t *testing.T) {
			traces := foldReplayTrace(t, q, name, tc.steps)
			for _, trace := range traces {
				var actual record.PullRequest
				modelreplay.Replay(t, trace, func(st modelreplay.State) error {
					s := foldReplayVar(st.Vars, "s").(modelreplay.Record)
					want := foldReplayPR(s["f"].(modelreplay.Record)["pr"].(modelreplay.Record), false)
					event := foldReplayVar(st.Vars, "last").(modelreplay.Record)
					if st.Index == 0 {
						actual = want
					} else {
						actual = foldReplayApply(actual, event)
					}
					return foldReplayCompare(foldReplayProjection(actual), foldReplayProjection(want))
				})
			}
		})
	}
	for _, name := range []string{"push_last", "push_first", "early", "merge_read"} {
		t.Run("engine_"+name, func(t *testing.T) {
			rig := newWakeRig(t) // migrated PostgreSQL, real PodRecordsOf, released claims and engine
			for _, trace := range foldReplayTrace(t, q, name, 7) {
				modelreplay.Replay(t, trace, func(st modelreplay.State) error {
					s := foldReplayVar(st.Vars, "s").(modelreplay.Record)
					f := s["f"].(modelreplay.Record)
					want := foldReplayPR(f["pr"].(modelreplay.Record), false)
					if st.Index == 0 {
						want.Issue, want.Repo, want.Number, want.Branch, want.State = "LEGION-208", "sjawhar/legion", 42, "legion/LEGION-208", record.PullRequestOpen
						seedRecord(t, rig.pool, func(tx pgx.Tx) error { return record.NewStore().PutPullRequest(t.Context(), tx, want) })
					} else {
						event := foldReplayVar(st.Vars, "last").(modelreplay.Record)
						if fact := foldReplayFact(event); fact != nil {
							if result, err := intake.ApplyFact(t.Context(), rig.pool, "model-replay", fmt.Sprintf("%s:%d", name, st.Index), fact, rig.engine); err != nil || result.Refusal != nil {
								return fmt.Errorf("apply %s: refusal=%v error=%v", event["k"], result.Refusal, err)
							}
						}
					}
					actual, err := foldReplayStoredPR(t, rig.pool)
					if err != nil {
						return err
					}
					if err := foldReplayCompare(foldReplayProjection(actual), foldReplayProjection(want)); err != nil {
						return err
					}
					if got, expected := len(wakeStarts(t, rig.pool)), int(foldReplayInt(f, "wakes")); got != expected {
						return fmt.Errorf("durable supervise starts Go=%d model=%d", got, expected)
					}
					return nil
				})
			}
		})
	}
	t.Run("engine_approval_waits_for_completion", func(t *testing.T) {
		pool := migratedPool(t)
		seedReview(t, pool, "green")
		engine := testEngine(config.DesignGateRootIssues, nil)
		for _, trace := range foldReplayTrace(t, q, "approval", 6) {
			modelreplay.Replay(t, trace, func(st modelreplay.State) error {
				s := foldReplayVar(st.Vars, "s").(modelreplay.Record)
				r := s["r"].(modelreplay.Record)
				want := foldReplayPR(r["pr"].(modelreplay.Record), true)
				event := foldReplayVar(st.Vars, "last").(modelreplay.Record)
				if st.Index == 0 {
					want.Issue, want.Repo, want.Number, want.Branch, want.State = "LEGION-208", "sjawhar/legion", 42, "legion/LEGION-208", record.PullRequestOpen
					seedRecord(t, pool, func(tx pgx.Tx) error { return record.NewStore().PutPullRequest(t.Context(), tx, want) })
				} else {
					var fact intake.Fact
					switch event["k"] {
					case "settle":
						c := foldReplayCandidate(int(foldReplayInt(event, "i")))
						c.Head, c.Generation, c.Snapshot, c.CheckRuns = headOne, 1, "ok", []record.AttemptRun{{Name: "A", ID: 1}, {Name: "B", ID: 1}}
						fact = intake.PullRequestChecks{Repo: "sjawhar/legion", Number: 42, HeadSHA: c.Head, CheckRuns: c.CheckRuns, Generation: c.Generation, Snapshot: c.Snapshot}
					case "merge-read":
						fact = intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, HeadSHA: headOne,
							Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean, ReadAt: foldReplayTime(1), ReviewsRequested: new(0), HeadChecks: record.HeadChecksConcluded}
					case "deliver":
						fact = intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 1, State: "approved", Author: testReviewApp, CommitID: headOne,
							SubmittedAt: reviewTestedAt, Body: roundReviewBody(t, pool, "ses-reviewer", "reviewed", headOne)}
					case "complete":
						fact = intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim,
							Summary: "reviewed", Commit: headOne, HandoffRecord: "model-review", HandoffVersion: 1}
					}
					if fact != nil {
						result, err := intake.ApplyFact(t.Context(), pool, "model-replay", fmt.Sprintf("review:%d", st.Index), fact, engine)
						if err != nil || result.Refusal != nil {
							return fmt.Errorf("apply %s: refusal=%v error=%v", event["k"], result.Refusal, err)
						}
					}
				}
				if got := string(issuePhase(t, pool)); got != r["phase"].(string) {
					return fmt.Errorf("phase Go=%s model=%s", got, r["phase"])
				}
				actual, err := foldReplayStoredPR(t, pool)
				if err != nil {
					return err
				}
				return foldReplayCompare(foldReplayProjection(actual), foldReplayProjection(want))
			})
		}
	})
}

func foldReplayTrace(t *testing.T, q modelreplay.QuintRunner, name string, steps int) []modelreplay.Trace {
	t.Helper()
	opts := modelreplay.RunOptions{Main: "packages/daemon/internal/workflow/prfoldmodel/replay.qnt", Module: "fold_replay_" + name,
		Seed: "0x626604", Traces: 1, Samples: 1, Steps: steps}
	t.Logf("module=%s seed=%s samples=%d steps=%d", opts.Module, opts.Seed, opts.Samples, opts.Steps)
	return q.Run(t, opts)
}

func foldReplayVar(values modelreplay.Record, name string) modelreplay.Value {
	var found modelreplay.Value
	count := 0
	for key, value := range values {
		if key == name || strings.HasSuffix(key, "::"+name) {
			found = value
			count++
		}
	}
	if count != 1 {
		panic(fmt.Sprintf("expected one %s variable; found %d", name, count))
	}
	return found
}
func foldReplayInt(m modelreplay.Record, key string) int64   { return m[key].(*big.Int).Int64() }
func foldReplayText(m modelreplay.Record, key string) string { return m[key].(string) }
func foldReplayTime(n int64) time.Time {
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(1700000000+n, 0).UTC()
}
func foldReplayHead(s string, real bool) string {
	if s == "deleted" {
		return record.NoCommit
	}
	if !real {
		return s
	}
	if s == "h1" {
		return headOne
	}
	if s == "h2" {
		return strings.Repeat("2", 40)
	}
	return s
}
func foldReplayStrings(v modelreplay.Value) []string {
	out := []string{}
	for _, x := range v.(modelreplay.List) {
		out = append(out, x.(string))
	}
	return out
}
func foldReplayPushes(v modelreplay.Value, real bool) []record.ClassifiedPush {
	out := []record.ClassifiedPush{}
	for _, x := range v.(modelreplay.List) {
		m := x.(modelreplay.Record)
		out = append(out, record.ClassifiedPush{
			Before: foldReplayHead(foldReplayText(m, "before"), real), SHA: foldReplayHead(foldReplayText(m, "sha"), real), Sender: foldReplayText(m, "sender"), ByReviewApp: m["app"].(bool)})
	}
	return out
}
func foldReplaySettlement(m modelreplay.Record, real bool) record.Settlement {
	s := record.Settlement{Head: foldReplayHead(foldReplayText(m, "head"), real), Generation: foldReplayInt(m, "generation"), Snapshot: foldReplayText(m, "snapshot"),
		Failing: foldReplayStrings(m["failing"]), Cancelled: foldReplayStrings(m["cancelled"])}
	if m["runsSet"].(bool) {
		s.CheckRuns = []record.AttemptRun{}
	}
	for _, x := range m["runs"].(modelreplay.List) {
		r := x.(modelreplay.Record)
		s.CheckRuns = append(s.CheckRuns, record.AttemptRun{
			Name: foldReplayText(r, "name"), ID: foldReplayInt(r, "id"), Head: foldReplayHead(foldReplayText(r, "head"), real),
			Conclusion: record.RunConclusion(foldReplayText(r, "conclusion")), GitHubConclusion: foldReplayText(r, "word")})
	}
	for _, x := range m["statuses"].(modelreplay.List) {
		r := x.(modelreplay.Record)
		s.Statuses = append(s.Statuses, record.CommitStatus{
			Context: foldReplayText(r, "context"), State: record.CommitStatusState(foldReplayText(r, "state")), CreatedAt: foldReplayTime(foldReplayInt(r, "createdAt")), Head: foldReplayHead(foldReplayText(r, "head"), real)})
	}
	return s
}
func foldReplaySettlements(v modelreplay.Value, real bool) []record.Settlement {
	var out []record.Settlement
	for _, x := range v.(modelreplay.List) {
		out = append(out, foldReplaySettlement(x.(modelreplay.Record), real))
	}
	return out
}
func foldReplayJudgement(m modelreplay.Record, real bool) record.Judgement {
	c := foldReplaySettlement(modelreplay.Record{"head": m["checkedHead"], "runsSet": m["runsSet"], "runs": m["runs"], "generation": m["generation"],
		"snapshot": m["snapshot"], "failing": m["failing"], "cancelled": m["cancelled"], "statuses": m["statuses"]}, real)
	j := record.Judgement{HeadSHA: foldReplayHead(foldReplayText(m, "head"), real), CheckedHead: c.Head, CheckRuns: c.CheckRuns, Failing: c.Failing, Cancelled: c.Cancelled,
		Generation: c.Generation, Snapshot: c.Snapshot, Statuses: c.Statuses, Mergeability: record.Mergeability(foldReplayText(m, "mergeable")), MergeState: record.MergeState(foldReplayText(m, "mergeState")),
		StateReadAt: foldReplayTime(foldReplayInt(m, "stateReadAt")), HeadChecks: record.HeadChecks(foldReplayText(m, "headChecks")),
		NullMergeableReads: int(foldReplayInt(m, "nullReads")), NullMergeableSince: foldReplayTime(foldReplayInt(m, "nullSince")), EvidenceReadAt: foldReplayTime(foldReplayInt(m, "evidenceAt"))}
	if n := foldReplayInt(m, "requested"); n >= 0 {
		j.ReviewsRequested = new(int(n))
	}
	for _, x := range m["moves"].(modelreplay.List) {
		r := x.(modelreplay.Record)
		j.Moves = append(j.Moves, record.Move{
			Before: foldReplayHead(foldReplayText(r, "before"), real), SHA: foldReplayHead(foldReplayText(r, "sha"), real), Pushed: r["pushed"].(bool), Repeats: foldReplayPushes(r["repeats"], real)})
	}
	return j
}
func foldReplayPR(m modelreplay.Record, real bool) record.PullRequest {
	j := foldReplayJudgement(m, real)
	p := record.PullRequest{HeadSHA: j.HeadSHA, CheckedHead: j.CheckedHead, Failing: j.Failing, Cancelled: j.Cancelled, CheckRuns: j.CheckRuns,
		Generation: j.Generation, Snapshot: j.Snapshot, Statuses: j.Statuses, Moves: j.Moves, Mergeability: j.Mergeability, MergeState: j.MergeState,
		StateReadAt: j.StateReadAt, ReviewsRequested: j.ReviewsRequested, HeadChecks: j.HeadChecks, NullMergeableReads: j.NullMergeableReads,
		NullMergeableSince: j.NullMergeableSince, EvidenceReadAt: j.EvidenceReadAt, HeadUpdatedAt: foldReplayTime(foldReplayInt(m, "headUpdatedAt")),
		Pushes: foldReplayPushes(m["pushes"], real), SettledHeads: foldReplaySettlements(m["settledHeads"], real)}
	variant := m["hrun"].(modelreplay.Variant)
	if variant.Tag == "Open" {
		hr := variant.Value.(modelreplay.Record)
		p.Run = &record.HeadRun{Anchor: foldReplayJudgement(hr["anchor"].(modelreplay.Record), real), Pushes: foldReplayPushes(hr["pushes"], real),
			Since: foldReplayTime(foldReplayInt(hr, "since")), Settled: foldReplaySettlements(hr["settled"], real)}
		for _, x := range hr["names"].(modelreplay.List) {
			n := x.(modelreplay.Record)
			p.Run.Names = append(p.Run.Names, record.Named{
				Before: foldReplayHead(foldReplayText(n, "before"), real), SHA: foldReplayHead(foldReplayText(n, "sha"), real), Sender: foldReplayText(n, "sender"), At: foldReplayTime(foldReplayInt(n, "at"))})
		}
		for _, x := range hr["steps"].(modelreplay.List) {
			n := x.(modelreplay.Record)
			step := record.RunStep{}
			switch n["kind"] {
			case "head":
				step.Head = foldReplayHead(foldReplayText(n, "head"), real)
				step.Before = foldReplayHead(foldReplayText(n, "before"), real)
				step.Sender = foldReplayText(n, "sender")
				step.SyncedAt = foldReplayTime(foldReplayInt(n, "at"))
			case "settlement":
				c := foldReplaySettlement(n["settlement"].(modelreplay.Record), real)
				step.Settlement = &c
			case "reopen":
				step.Reopened = true
			}
			p.Run.Steps = append(p.Run.Steps, step)
		}
	}
	return p
}

// These are the model's fixed boundary inputs, not actual-side state or a decision implementation.
func foldReplayPush(i int) record.ClassifiedPush {
	if i >= 4 && i < 22 {
		return record.ClassifiedPush{Before: "unlinked", SHA: fmt.Sprintf("h%d", i-3)}
	}
	switch i {
	case 0:
		return record.ClassifiedPush{Before: "h1", SHA: "h2", Sender: "a"}
	case 1:
		return record.ClassifiedPush{Before: "h2", SHA: "h3", Sender: "a"}
	case 2:
		return record.ClassifiedPush{Before: "h1", SHA: "h2", Sender: "b"}
	case 3:
		return record.ClassifiedPush{Before: "h2", Sender: "a"}
	case 22:
		return record.ClassifiedPush{Before: "h1", SHA: "h2", ByReviewApp: true, Sender: "a"}
	case 23:
		return record.ClassifiedPush{Before: "h1", SHA: record.NoCommit, Sender: "a"}
	case 24:
		return record.ClassifiedPush{Before: "h1", SHA: "h2"}
	case 25:
		return record.ClassifiedPush{Before: "h2", SHA: "h1", ByReviewApp: true, Sender: "a"}
	case 26:
		return record.ClassifiedPush{Before: "h2", SHA: "h4", ByReviewApp: true, Sender: "a"}
	default:
		panic(fmt.Sprintf("unknown model push %d", i))
	}
}
func foldReplaySync(i int) (string, classify.Arrival) {
	if i >= 5 && i < 22 {
		j := i - 4
		return fmt.Sprintf("h%d", j+1), classify.Arrival{Before: fmt.Sprintf("h%d", j), At: foldReplayTime(int64(10 + j))}
	}
	if i >= 22 && i < 39 {
		j := i - 22
		return fmt.Sprintf("h%d", 17-j), classify.Arrival{Before: fmt.Sprintf("h%d", 18-j), At: foldReplayTime(int64(40 + j))}
	}
	if i >= 39 && i < 75 {
		j := i - 39
		sender := "a"
		if j >= 18 {
			sender = "b"
		}
		return fmt.Sprintf("h%d", j%18+1), classify.Arrival{Before: "unlinked", Sender: sender, At: foldReplayTime(2)}
	}
	var h, before, sender string
	var at int64
	switch i {
	case 0:
		h = "h2"
	case 1:
		h, before, sender, at = "h2", "h1", "a", 2
	case 2:
		h, before, sender, at = "h3", "h2", "a", 3
	case 3:
		h, before, at = "h3", "h2", 3
	case 4:
		h, before, sender, at = "h1", "h2", "a", 4
	case 75:
		h, before, sender, at = "h3", "h2", "a", 2
	case 76:
		h, before, sender, at = "h2", "h1", "a", 1
	case 77:
		h, before, sender, at = "h4", "h2", "a", 4
	case 78:
		h, before, sender, at = "h1", "h2", "a", 2
	case 79:
		h, before, sender, at = "h2", "h1", "b", 2
	default:
		panic(fmt.Sprintf("unknown model synchronize %d", i))
	}
	return h, classify.Arrival{Before: before, Sender: sender, At: foldReplayTime(at)}
}
func foldReplayCandidate(i int) classify.SettlementCandidate {
	a := record.AttemptRun{Name: "A", ID: 1}
	if i >= 6 && i < 24 {
		h := fmt.Sprintf("h%d", i-5)
		return classify.SettlementCandidate{Head: h, CheckRuns: []record.AttemptRun{a}, Generation: 1, Snapshot: h}
	}
	c := classify.SettlementCandidate{Head: "h2", CheckRuns: []record.AttemptRun{a}, Generation: 5, Snapshot: "c5"}
	switch i {
	case 0:
	case 1:
		c.CheckRuns = append(c.CheckRuns, record.AttemptRun{Name: "B", ID: 1})
		c.Generation = 3
		c.Snapshot = "c3"
	case 2:
		c.CheckRuns[0].ID = 2
		c.Generation = 6
		c.Snapshot = "r6"
		c.Failing = []string{"A"}
	case 3:
		c.Head = "h1"
		c.Generation = 1
		c.Snapshot = "s1"
	case 4:
		c.Statuses = []record.CommitStatus{{Context: "S", State: record.CommitStatusFailure, CreatedAt: foldReplayTime(2)}}
	case 5:
		c.Head = "h3"
		c.Generation = 1
		c.Snapshot = "t3"
	case 24:
		c.CheckRuns = []record.AttemptRun{}
		c.Generation = 0
		c.Snapshot = ""
	case 25:
		c.CheckRuns = nil
		c.Generation = 0
		c.Snapshot = "nil"
	case 26:
		c.CheckRuns = append(c.CheckRuns, record.AttemptRun{Name: "B", ID: 2})
		c.Generation = 9
		c.Snapshot = "mixed-base"
	case 27:
		c.CheckRuns = []record.AttemptRun{{Name: "A", ID: 2}, {Name: "B", ID: 1}}
		c.Generation = 1
		c.Snapshot = "mixed"
		c.Failing = []string{"B"}
	case 28:
		c.CheckRuns = []record.AttemptRun{{Name: "A", ID: 2}, {Name: "B", ID: 3}}
		c.Generation = 2
		c.Snapshot = "cancel"
		c.Cancelled = []string{"B"}
	case 29, 30:
		c.Generation = 0
		c.Snapshot = "status"
		state := record.CommitStatusFailure
		if i == 30 {
			state = record.CommitStatusSuccess
			c.Snapshot = "equal-second"
		}
		c.Statuses = []record.CommitStatus{{Context: "S", State: state, CreatedAt: foldReplayTime(3)}}
	case 31:
		c.CheckRuns = []record.AttemptRun{{Name: "A", ID: 2}, {Name: "B", ID: 3}}
		c.Generation = 3
		c.Snapshot = "fresh"
		c.Statuses = []record.CommitStatus{{Context: "S", State: record.CommitStatusSuccess, CreatedAt: foldReplayTime(3)}}
	default:
		panic(fmt.Sprintf("unknown model settlement %d", i))
	}
	return c
}
func foldReplayApply(pr record.PullRequest, e modelreplay.Record) record.PullRequest {
	i := int(foldReplayInt(e, "i"))
	switch e["k"] {
	case "push":
		return classify.ApplyPush(pr, foldReplayPush(i))
	case "sync":
		h, a := foldReplaySync(i)
		if classify.LateLifecycle(a.At, pr.HeadUpdatedAt) || !classify.MovesBy(pr, h) {
			pr = classify.NameMove(pr, record.Named{Before: a.Before, SHA: h, Sender: a.Sender, At: a.At})
		} else {
			pr = classify.AdvancePullRequestHead(pr, a, h)
		}
		pr.HeadUpdatedAt = classify.LatestClock(pr.HeadUpdatedAt, a.At)
	case "settle":
		pr, _ = classify.ApplyCheckSettlement(pr, foldReplayCandidate(i))
	case "reopen":
		pr = classify.Reopen(pr, []string{"", "h2"}[i])
	}
	return pr
}
func foldReplayFact(e modelreplay.Record) intake.Fact {
	i := int(foldReplayInt(e, "i"))
	switch e["k"] {
	case "push":
		p := foldReplayPush(i)
		return intake.Push{Repo: "sjawhar/legion", Branch: "legion/LEGION-208", Before: p.Before, After: p.SHA, Sender: p.Sender}
	case "sync":
		h, a := foldReplaySync(i)
		return intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: h, Before: a.Before, Sender: a.Sender, UpdatedAt: a.At}
	case "settle":
		c := foldReplayCandidate(i)
		return intake.PullRequestChecks{Repo: "sjawhar/legion", Number: 42, HeadSHA: c.Head, CheckRuns: c.CheckRuns, Generation: c.Generation, Snapshot: c.Snapshot, Failing: c.Failing, Cancelled: c.Cancelled, Statuses: c.Statuses}
	case "read":
		heads := []string{"h2", "h2", "h1", "h2"}
		states := []record.MergeState{record.MergeStateClean, record.MergeStateBlocked, record.MergeStateClean, record.MergeStateUnknown}
		times := []int64{5, 4, 3, 0}
		m := record.MergeabilityMergeable
		requested := new(0)
		checks := record.HeadChecksConcluded
		if i == 3 {
			m = record.MergeabilityUnknown
			requested = nil
			checks = record.HeadChecksUnread
		}
		return intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, HeadSHA: heads[i], Mergeable: m, MergeState: states[i], ReadAt: foldReplayTime(times[i]), ReviewsRequested: requested, HeadChecks: checks}
	}
	return nil
}
func foldReplayStoredPR(t *testing.T, pool *pgxpool.Pool) (record.PullRequest, error) {
	var pr *record.PullRequest
	var err error
	seedRecord(t, pool, func(tx pgx.Tx) error {
		pr, err = record.NewStore().PullRequest(t.Context(), tx, "LEGION-208")
		return err
	})
	if pr == nil {
		return record.PullRequest{}, fmt.Errorf("the production store lost the pull request: %v", err)
	}
	return *pr, err
}

// All F, E, J and H fields, including the run anchor's remembered settlements. JudgementChanged
// intentionally omits E and H and is not this oracle.
func foldReplayProjection(p record.PullRequest) record.PullRequest {
	return record.PullRequest{HeadSHA: p.HeadSHA, CheckedHead: p.CheckedHead, Failing: p.Failing, Cancelled: p.Cancelled, CheckRuns: p.CheckRuns,
		Generation: p.Generation, Snapshot: p.Snapshot, Statuses: p.Statuses, Moves: p.Moves, Mergeability: p.Mergeability, MergeState: p.MergeState,
		StateReadAt: p.StateReadAt, ReviewsRequested: p.ReviewsRequested, HeadChecks: p.HeadChecks, NullMergeableReads: p.NullMergeableReads,
		NullMergeableSince: p.NullMergeableSince, EvidenceReadAt: p.EvidenceReadAt, HeadUpdatedAt: p.HeadUpdatedAt, Pushes: p.Pushes, Run: p.Run, SettledHeads: p.SettledHeads}
}

// Normalize nil lists exactly where the fold treats nil as empty; CheckRuns remains distinct.
// Reflection visits Run.Settled too, unlike JSON, which deliberately excludes that field.
func foldReplayValue(v reflect.Value, field string) any {
	if v.Type() == reflect.TypeOf(time.Time{}) {
		return v.Interface().(time.Time).UTC().Format(time.RFC3339Nano)
	}
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			return nil
		}
		return foldReplayValue(v.Elem(), field)
	case reflect.Struct:
		out := map[string]any{}
		for i := range v.NumField() {
			f := v.Type().Field(i)
			if f.IsExported() {
				out[f.Name] = foldReplayValue(v.Field(i), f.Name)
			}
		}
		return out
	case reflect.Slice:
		if v.IsNil() && field == "CheckRuns" {
			return nil
		}
		out := []any{}
		for i := range v.Len() {
			out = append(out, foldReplayValue(v.Index(i), field))
		}
		return out
	default:
		return v.Interface()
	}
}
func foldReplayCompare(actual, expected record.PullRequest) error {
	a := foldReplayValue(reflect.ValueOf(actual), "")
	b := foldReplayValue(reflect.ValueOf(expected), "")
	if reflect.DeepEqual(a, b) {
		return nil
	}
	return fmt.Errorf("%s", foldReplayDifference("PullRequest", a, b))
}
func foldReplayDifference(path string, a, b any) string {
	if reflect.DeepEqual(a, b) {
		return ""
	}
	if ma, ok := a.(map[string]any); ok {
		if mb, ok := b.(map[string]any); ok {
			keys := make([]string, 0, len(ma))
			for k := range ma {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				if d := foldReplayDifference(path+"."+k, ma[k], mb[k]); d != "" {
					return d
				}
			}
		}
	}
	if aa, ok := a.([]any); ok {
		if bb, ok := b.([]any); ok {
			if len(aa) != len(bb) {
				return fmt.Sprintf("%s length Go=%d model=%d", path, len(aa), len(bb))
			}
			for i := range aa {
				if d := foldReplayDifference(fmt.Sprintf("%s[%d]", path, i), aa[i], bb[i]); d != "" {
					return d
				}
			}
		}
	}
	av, _ := json.Marshal(a)
	bv, _ := json.Marshal(b)
	return fmt.Sprintf("%s Go=%s model=%s", path, av, bv)
}
