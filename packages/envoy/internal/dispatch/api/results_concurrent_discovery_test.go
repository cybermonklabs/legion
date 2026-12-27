package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAReadRefusedTheClaimNeverAnswersWithoutTheHeadAnotherReadFinds(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(t *testing.T, rig *discoveryRig, gates *raceGates, b discoveryCaller, head string)
	}{
		{
			name: "B is refused the claim while A holds it, and A stores after B answers",
			run: func(t *testing.T, rig *discoveryRig, gates *raceGates, b discoveryCaller, head string) {
				bClaiming := gates.hold(raceClaiming, raceB)
				aClaimed := gates.hold(raceClaimed, raceA)
				bAnswer := rig.start(t, raceRead(t.Context(), raceB), b)
				testwait.Receive(t, "B to reach the claim of the commit", bClaiming.arrived)
				aAnswer := rig.start(t, raceRead(t.Context(), raceA), discoveryWriter)
				testwait.Receive(t, "A to take the claim of the commit", aClaimed.arrived)
				bClaiming.open()
				read := rig.finish(t, testwait.Receive(t, "B's answer", bAnswer), b, "B's read")
				aClaimed.open()
				rig.finish(t, testwait.Receive(t, "A's answer", aAnswer), discoveryWriter, "A's read")
				wantLearnedHead(t, rig, read, head)
			},
		},
		{
			name: "B is refused the claim after A has stored",
			run: func(t *testing.T, rig *discoveryRig, gates *raceGates, b discoveryCaller, head string) {
				bClaiming := gates.hold(raceClaiming, raceB)
				aClaimed := gates.hold(raceClaimed, raceA)
				bAnswer := rig.start(t, raceRead(t.Context(), raceB), b)
				testwait.Receive(t, "B to reach the claim of the commit", bClaiming.arrived)
				aAnswer := rig.start(t, raceRead(t.Context(), raceA), discoveryWriter)
				testwait.Receive(t, "A to take the claim of the commit", aClaimed.arrived)
				aClaimed.open()
				rig.finish(t, testwait.Receive(t, "A's answer", aAnswer), discoveryWriter, "A's read")
				bClaiming.open()
				read := rig.finish(t, testwait.Receive(t, "B's answer", bAnswer), b, "B's read")
				wantLearnedHead(t, rig, read, head)
			},
		},
		{
			name: "B's stored-heads check finds the head A stored after B read its bases",
			run: func(t *testing.T, rig *discoveryRig, gates *raceGates, b discoveryCaller, head string) {
				bReading := gates.hold(raceReadingThrough, raceB)
				bAnswer := rig.start(t, raceRead(t.Context(), raceB), b)
				testwait.Receive(t, "B to reach the stored-heads check of the commit", bReading.arrived)
				aAnswer := rig.start(t, raceRead(t.Context(), raceA), discoveryWriter)
				rig.finish(t, testwait.Receive(t, "A's answer", aAnswer), discoveryWriter, "A's read")
				bReading.open()
				read := rig.finish(t, testwait.Receive(t, "B's answer", bAnswer), b, "B's read")
				wantLearnedHead(t, rig, read, head)
			},
		},
		{
			name: "A claims before B's speculative reads, so B asks GitHub itself",
			run: func(t *testing.T, rig *discoveryRig, gates *raceGates, b discoveryCaller, head string) {
				aClaimed := gates.hold(raceClaimed, raceA)
				aAnswer := rig.start(t, raceRead(t.Context(), raceA), discoveryWriter)
				testwait.Receive(t, "A to take the claim of the commit", aClaimed.arrived)
				before := rig.github.snapshot()
				read := rig.finish(t, testwait.Receive(t, "B's answer", rig.start(t, raceRead(t.Context(), raceB), b)), b, "B's read")
				asked := rig.github.since(before)
				t.Logf("B, while A held the claim, asked GitHub %v", asked)
				if stored := learnedHeadRows(t, rig); stored != 0 {
					t.Errorf("while A held the claim, Dispatch stored %d rows of pull request 61, want none: B stores nothing", stored)
				}
				aClaimed.open()
				rig.finish(t, testwait.Receive(t, "A's answer", aAnswer), discoveryWriter, "A's read")
				wantLearnedHead(t, rig, read, head)
				wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
				if stored := learnedHeadRows(t, rig); stored != 1 {
					t.Errorf("after A's read Dispatch stores %d rows of pull request 61, want A's one", stored)
				}
			},
		},
		{
			name: "A's ask fails, and B, refused by A's claim, answers read_failed",
			run: func(t *testing.T, rig *discoveryRig, gates *raceGates, b discoveryCaller, head string) {
				rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryServerError)
				rig.finish(t, testwait.Receive(t, "A's answer", rig.start(t, raceRead(t.Context(), raceA), discoveryWriter)), discoveryWriter, "A's read")
				read, asked := rig.read(t, b, "B's read")
				rig.wantStands(t, read, "k1", passAtUnheaded, notKnownResult)
				rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+head)
				wantPass(t, read, "k1", notKnownPass, head+": yes")
				wantPass(t, read, "k3", notKnownPass, head+": no (fail)")
				wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 0)
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			forEachCaller(t, func(t *testing.T, b discoveryCaller) {
				rig, head := newDiscoveryIssue(t, fixtureAppPEM(t), false)
				rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
				rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryAnswered(parityOpenPull(61, unheadedCommit, rig.issue)))
				gates := newRaceGates(t)
				gates.install(rig.served)
				row.run(t, rig, gates, b, head)
			})
		})
	}
}

func TestAReadJoinsTheCommitPullsFetchAnotherReadOfItsProcessHasUnderWay(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	pulls := pullsKey(parityRepo, unheadedCommit)

	t.Run("GitHub answers the leader's fetch, so both reads learn its head from that one call", func(t *testing.T) {
		t.Parallel()
		rig, head := newDiscoveryIssue(t, appKey, false)
		rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
		rig.github.answer(pulls, discoveryAnswered(parityOpenPull(61, unheadedCommit, rig.issue)))
		leader, joiner, asked := readsSharingOneFetch(t, rig)
		wantAsked(t, asked, pulls, 1)
		wantLearnedHead(t, rig, joiner, head)
		wantLearnedHead(t, rig, leader, head)
	})

	t.Run("GitHub answers the leader's fetch 502 at every try and the joiner claims first, so the leader's line names its own error and the joiner's names the leader's read", func(t *testing.T) {
		t.Parallel()
		logged := &logtest.Buffer{}
		rig, head := newDiscoveryIssue(t, appKey, false, func(options *testServerOptions) {
			options.logger = slog.New(slog.NewJSONHandler(logged, nil))
		})
		rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
		rig.github.answer(pulls, discoveryBadGateway)
		leader, joiner, asked := readsSharingOneFetch(t, rig)
		wantAsked(t, asked, pulls, pageAttempts)
		for _, read := range []issueResults{joiner, leader} {
			rig.wantStands(t, read, "k1", passAtUnheaded, notKnownResult)
			rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+head)
			wantPass(t, read, "k1", notKnownPass, head+": yes")
			wantPass(t, read, "k3", notKnownPass, head+": no (fail)")
		}
		lines := commitPullsCauseLines(t, logged)
		if len(lines) != 2 {
			t.Fatalf("the two reads wrote %d lines naming the failed read of %s, want the joiner's and then the leader's: %v", len(lines), pulls, lines)
		}
		joined, led := lines[0], lines[1]
		for _, line := range lines {
			if line["level"] != "INFO" || line["repo"] != parityRepo || !slices.Equal(causeChecks(line), []string{"k1", "k3"}) {
				t.Errorf("the line %v is not an INFO line of %s naming the checks k1 and k3", line, parityRepo)
			}
		}
		leaderID, _ := led["log_id"].(string)
		if leaderID == "" || joined["log_id"] == leaderID {
			t.Errorf("the leader's line names log_id %q and the joiner's %v, want one id of each read", leaderID, joined["log_id"])
		}
		if text, _ := led["error"].(string); !strings.Contains(text, "502") {
			t.Errorf("the leader's line names the error %q, want its own fetch's 502", text)
		}
		if earlier, named := led["earlier_log_id"]; named {
			t.Errorf("the leader's line names the earlier read %v, want its own fetch alone", earlier)
		}
		if joined["earlier_log_id"] != leaderID {
			t.Errorf("the joiner's line names the earlier read %v, want the leader's %s", joined["earlier_log_id"], leaderID)
		}
		if text, _ := joined["earlier_error"].(string); !strings.Contains(text, "502") {
			t.Errorf("the joiner's line names the earlier error %q, want the leader's 502", text)
		}
	})

	t.Run("the leader's GitHub deadline cuts its read of a named pull request's commits while the joiner's deadline has time left, so the joiner asks GitHub itself and learns the head", func(t *testing.T) {
		t.Parallel()
		clock := clocktest.New(time.Now().UTC().Truncate(time.Second))
		rig, head := newDiscoveryIssue(t, appKey, false, func(options *testServerOptions) {
			options.clock = clock
		})
		rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
		rig.namesUnattributedPull()
		history := messagesKey(parityRepo, 62)
		rig.github.answer(history, discoveryAnswered(fmt.Sprintf(
			`[{"sha":%q,"commit":{"message":%q}}]`, unheadedCommit, rig.issue+": the work")))
		reading := make(chan struct{})
		var first sync.Once
		rig.github.holds(func(_ http.ResponseWriter, r *http.Request, key string) bool {
			held := false
			if key == history {
				first.Do(func() { held = true; close(reading) })
			}
			if !held {
				return false
			}
			select {
			case <-r.Context().Done():
			case <-t.Context().Done():
			}
			return true
		})
		gates := newRaceGates(t)
		walking := gates.hold(raceReadingThrough, raceA)
		joining := gates.hold(raceJoining, raceB)
		gates.install(rig.served)
		before := rig.github.snapshot()
		leading := rig.start(t, raceRead(t.Context(), raceA), discoveryWriter)
		testwait.Receive(t, "the leader's read of pull request 62's commits to reach GitHub", reading)
		clock.Advance(resultsGitHubTimeout / 2)
		answered := rig.start(t, raceRead(t.Context(), raceB), discoveryWriter)
		testwait.Receive(t, "the joiner to wait on the leader's fetch", joining.arrived)
		joining.open()
		clock.Advance(resultsGitHubTimeout / 2)
		joiner := rig.finish(t, testwait.Receive(t, "the joiner's answer", answered), discoveryWriter, "the joiner's read")
		walking.open()
		rig.finish(t, testwait.Receive(t, "the leader's answer", leading), discoveryWriter, "the leader's read")
		asked := rig.github.since(before)
		wantAsked(t, asked, pulls, 2)
		wantAsked(t, asked, history, 2)
		learned := fmt.Sprintf("pull request 62 at %.7s", unheadedCommit)
		rig.wantStands(t, joiner, "k1", passAtUnheaded, model.CommitAtBasis+" "+learned)
		wantPass(t, joiner, "k1", model.PassStandsYes, head+": yes", learned+": yes")
	})

	t.Run("GitHub answers the leader's read of a named pull request's commits 502 at every try and the joiner completes the claim, so the leader's line names its own history read and the joiner's names the leader's", func(t *testing.T) {
		t.Parallel()
		logged := &logtest.Buffer{}
		rig, _ := newDiscoveryIssue(t, appKey, false, func(options *testServerOptions) {
			options.logger = slog.New(slog.NewJSONHandler(logged, nil))
		})
		rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
		rig.namesUnattributedPull()
		history := messagesKey(parityRepo, 62)
		rig.github.answer(history, discoveryBadGateway)
		leader, joiner, asked := readsSharingOneFetch(t, rig)
		wantAsked(t, asked, pulls, 1)
		wantAsked(t, asked, history, pageAttempts)
		for _, read := range []issueResults{joiner, leader} {
			rig.wantStands(t, read, "k1", passAtUnheaded, notKnownResult)
		}
		if held := rig.served.commitPulls.Held(parityRepo, unheadedCommit, rig.clock.now()); held != delivery.CommitPullCompleted {
			t.Errorf("the joiner left the claim %v, want completed: it stored pull request 62's head at the commit", held)
		}
		lines := historyCauseLines(t, logged, 62)
		if len(lines) != 2 {
			t.Fatalf("the two reads wrote %d lines naming the failed read of pull request 62's commits, want the joiner's and then the leader's: %v", len(lines), lines)
		}
		joined, led := lines[0], lines[1]
		leaderID, _ := led["log_id"].(string)
		if leaderID == "" || joined["log_id"] == leaderID {
			t.Errorf("the leader's line names log_id %q and the joiner's %v, want one id of each read", leaderID, joined["log_id"])
		}
		if text, _ := led["error"].(string); !strings.Contains(text, "502") {
			t.Errorf("the leader's line names the error %q, want its own read's 502", text)
		}
		if earlier, named := led["earlier_log_id"]; named {
			t.Errorf("the leader's line names the earlier read %v, want its own read alone", earlier)
		}
		if joined["earlier_log_id"] != leaderID {
			t.Errorf("the joiner's line names the earlier read %v, want the leader's %s", joined["earlier_log_id"], leaderID)
		}
		if text, _ := joined["earlier_error"].(string); !strings.Contains(text, "502") {
			t.Errorf("the joiner's line names the earlier error %q, want the leader's 502", text)
		}
	})
}

func TestAReadOnlyReadLeadsNoFetchAWriterTakes(t *testing.T) {
	t.Parallel()
	rig, head := newDiscoveryIssue(t, fixtureAppPEM(t), false)
	rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	pulls := pullsKey(parityRepo, unheadedCommit)
	rig.github.answer(pulls, discoveryAnswered(parityOpenPull(61, unheadedCommit, rig.issue)))
	arrived, release := make(chan struct{}), make(chan struct{})
	open := sync.OnceFunc(func() { close(release) })
	defer open()
	writerNext := make(chan string, 2)
	var first, second sync.Once
	rig.github.holds(func(_ http.ResponseWriter, r *http.Request, key string) bool {
		if key != pulls {
			return false
		}
		held := false
		first.Do(func() { held = true; close(arrived) })
		if !held {
			second.Do(func() { writerNext <- "asked GitHub itself" })
			return false
		}
		select {
		case <-release:
		case <-r.Context().Done():
		case <-t.Context().Done():
		}
		return false
	})
	rig.served.resultsJoined = func(ctx context.Context, _, sha string) {
		if name, _ := ctx.Value(raceReadKey{}).(string); name == raceA && sha == unheadedCommit {
			writerNext <- "joined the read-only read's fetch"
		}
	}
	before := rig.github.snapshot()
	readOnly := rig.start(t, raceRead(t.Context(), raceB), discoveryReadOnly)
	testwait.Receive(t, "the read-only read's fetch of the commit's pull requests to reach GitHub", arrived)
	writing := rig.start(t, raceRead(t.Context(), raceA), discoveryWriter)
	if next := testwait.Receive(t, "the writer to ask GitHub or join the read-only read's fetch", writerNext); next != "asked GitHub itself" {
		t.Errorf("the writer %s, want it to ask GitHub itself: a read-only read leads no fetch", next)
	}
	open()
	writer := rig.finish(t, testwait.Receive(t, "the writer's answer", writing), discoveryWriter, "the writer's read")
	rig.finish(t, testwait.Receive(t, "the read-only read's answer", readOnly), discoveryReadOnly, "the read-only read")
	wantAsked(t, rig.github.since(before), pulls, 2)
	wantLearnedHead(t, rig, writer, head)
	if stored := learnedHeadRows(t, rig); stored != 1 {
		t.Errorf("Dispatch stores %d rows of pull request 61, want the writer's one", stored)
	}
}

func TestAReadRefusedByAFailedClaimNamesTheReadThatFailedIt(t *testing.T) {
	t.Parallel()
	logged := &logtest.Buffer{}
	rig, _ := newDiscoveryIssue(t, fixtureAppPEM(t), false, func(options *testServerOptions) {
		options.logger = slog.New(slog.NewJSONHandler(logged, nil))
	})
	rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	pulls := pullsKey(parityRepo, unheadedCommit)
	rig.github.answer(pulls, discoveryBadGateway)
	rig.read(t, discoveryWriter, "the read whose ask of GitHub fails")
	refused, asked := rig.read(t, discoveryWriter, "the read the failed claim refuses")
	wantAsked(t, asked, pulls, 0)
	rig.wantStands(t, refused, "k1", passAtUnheaded, notKnownResult)
	lines := commitPullsCauseLines(t, logged)
	if len(lines) != 2 {
		t.Fatalf("the two reads wrote %d lines naming the read of %s, want the failed read's and then the refused read's: %v", len(lines), pulls, lines)
	}
	failed, held := lines[0], lines[1]
	failedID, _ := failed["log_id"].(string)
	if text, _ := held["error"].(string); !strings.Contains(text, errClaimFailed.Error()) {
		t.Errorf("the refused read's line names the error %q, want the failed claim", text)
	}
	if failedID == "" || held["earlier_log_id"] != failedID {
		t.Errorf("the refused read's line names the earlier read %v, want the failed read's %q", held["earlier_log_id"], failedID)
	}
	if text, _ := held["earlier_error"].(string); !strings.Contains(text, "502") {
		t.Errorf("the refused read's line names the earlier error %q, want the failed read's 502", text)
	}
}

func readsSharingOneFetch(t *testing.T, rig *discoveryRig) (leader, joiner issueResults, asked map[string]int) {
	t.Helper()
	pulls := pullsKey(parityRepo, unheadedCommit)
	arrived, release := make(chan struct{}), make(chan struct{})
	var first sync.Once
	rig.github.holds(func(_ http.ResponseWriter, r *http.Request, key string) bool {
		leading := false
		if key == pulls {
			first.Do(func() { leading = true })
		}
		if !leading {
			return false
		}
		close(arrived)
		select {
		case <-release:
		case <-r.Context().Done():
		case <-t.Context().Done():
		}
		return false
	})
	gates := newRaceGates(t)
	walking := gates.hold(raceReadingThrough, raceA)
	joining := gates.hold(raceJoining, raceB)
	gates.install(rig.served)
	before := rig.github.snapshot()
	leading := rig.start(t, raceRead(t.Context(), raceA), discoveryWriter)
	testwait.Receive(t, "the leader's fetch of the commit's pull requests to reach GitHub", arrived)
	answered := rig.start(t, raceRead(t.Context(), raceB), discoveryWriter)
	testwait.Receive(t, "the joiner to wait on the leader's fetch", joining.arrived)
	joining.open()
	close(release)
	joiner = rig.finish(t, testwait.Receive(t, "the joiner's answer", answered), discoveryWriter, "the joiner's read")
	walking.open()
	leader = rig.finish(t, testwait.Receive(t, "the leader's answer", leading), discoveryWriter, "the leader's read")
	return leader, joiner, rig.github.since(before)
}

func commitPullsCauseLines(t *testing.T, logged *logtest.Buffer) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, line := range logtest.JSONLines(t, logged.String()) {
		if line["msg"] == "dispatch: a results read could not learn a fact its answer rests on" &&
			line["dependency"] == "a commit's pull requests" && line["commit"] == unheadedCommit {
			lines = append(lines, line)
		}
	}
	return lines
}

func historyCauseLines(t *testing.T, logged *logtest.Buffer, number int) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, line := range logtest.JSONLines(t, logged.String()) {
		if line["msg"] == resultsCauseMessage && line["dependency"] == dependencyHistory && line["number"] == float64(number) {
			lines = append(lines, line)
		}
	}
	return lines
}

func causeChecks(line map[string]any) []string {
	listed, _ := line["checks"].([]any)
	checks := make([]string, len(listed))
	for index, check := range listed {
		checks[index] = fmt.Sprint(check)
	}
	slices.Sort(checks)
	return checks
}

func wantLearnedHead(t *testing.T, rig *discoveryRig, read issueResults, head string) {
	t.Helper()
	learned := fmt.Sprintf("pull request 61 at %.7s", unheadedCommit)
	rig.wantStands(t, read, "k1", passAtUnheaded, model.CommitAtBasis+" "+learned)
	rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+head)
	rig.wantStands(t, read, "k3", failAtHead, model.CommitAtBasis+" "+head)
	wantPass(t, read, "k1", model.PassStandsYes, head+": yes", learned+": yes")
	wantPass(t, read, "k3", model.PassStandsNo, head+": no (fail)", learned+": no (no_result)")
}

func learnedHeadRows(t *testing.T, rig *discoveryRig) int {
	t.Helper()
	var count int
	if err := rig.stack.rig.database.Pool.QueryRow(t.Context(),
		`select count(*) from pull_request_heads where repo = $1 and number = 61`, parityRepo).Scan(&count); err != nil {
		t.Fatalf("count the rows of pull request 61: %v", err)
	}
	return count
}

type raceReadKey struct{}

const (
	raceA = "A"
	raceB = "B"
)

func raceRead(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, raceReadKey{}, name)
}

type racePoint int

const (
	raceReadingThrough racePoint = iota
	raceClaiming
	raceClaimed
	raceJoining
)

type raceGates struct {
	t     *testing.T
	gates map[racePoint]map[string]*claimGate
}

type claimGate struct {
	arrived chan struct{}
	release chan struct{}
	reached sync.Once
	opened  sync.Once
}

func newRaceGates(t *testing.T) *raceGates {
	return &raceGates{t: t, gates: map[racePoint]map[string]*claimGate{}}
}

func (g *raceGates) hold(point racePoint, name string) *claimGate {
	if g.gates[point] == nil {
		g.gates[point] = map[string]*claimGate{}
	}
	gate := &claimGate{arrived: make(chan struct{}), release: make(chan struct{})}
	g.gates[point][name] = gate
	return gate
}

func (g *raceGates) install(served *server) {
	served.resultsReadingThrough = g.hook(raceReadingThrough)
	served.resultsClaiming = g.hook(raceClaiming)
	served.resultsClaimed = g.hook(raceClaimed)
	served.resultsJoined = g.hook(raceJoining)
}

func (g *raceGates) hook(point racePoint) func(ctx context.Context, repo, sha string) {
	return func(ctx context.Context, _, sha string) {
		name, _ := ctx.Value(raceReadKey{}).(string)
		gate := g.gates[point][name]
		if gate == nil || sha != unheadedCommit {
			return
		}
		gate.reached.Do(func() { close(gate.arrived) })
		select {
		case <-gate.release:
		case <-ctx.Done():
		case <-g.t.Context().Done():
		}
	}
}

func (g *claimGate) open() {
	g.opened.Do(func() { close(g.release) })
}
