package workflow

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// heldLine is the line the daemon logs for each send it holds while the tree waits on a person.
const heldLine = "workflow: push held, tree waits on a person"

// personAsk is the question LEGION-208's tree asks the person in these tests.
const personAsk = "ask-person"

// implementerToken is the claim token of LEGION-208's implementer (claim.NewToken).
const implementerToken = "legion-legion-legion-208-implementer"

// waitsOnThePerson records an open question of LEGION-208's tree that waits on the person: the
// tree waits on that person until the question is closed (waitSubject).
func waitsOnThePerson(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedQuestion(t, pool, personAsk, 3)
}

// closesTheQuestion is the person's answer to personAsk, applied through engine.
func closesTheQuestion(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
	t.Helper()
	applyRefusingNothing(t, pool, engine, intake.DispatchAskClosed{Key: "LEGION-208", Ask: personAsk, Kind: record.AskQuestion,
		State: "answered", Actor: askPerson, Mark: askSeq(9)})
}

// loggingEngine is readsAfter(d) with its log written to logged.
func loggingEngine(d time.Duration, logged *bytes.Buffer) *Engine {
	engine := readsAfter(d)
	engine.log = slog.New(slog.NewJSONHandler(logged, nil))
	return engine
}

// heldLines counts the lines in logged that hold a send for the person's wait, and fails the test
// on one that names no ask or another ask.
func heldLines(t *testing.T, logged *bytes.Buffer) int {
	t.Helper()
	count := 0
	for line := range strings.Lines(logged.String()) {
		if !strings.Contains(line, heldLine) {
			continue
		}
		if !strings.Contains(line, `"ask":"`+personAsk+`"`) {
			t.Fatalf("held line %s does not name ask %s", line, personAsk)
		}
		count++
	}
	return count
}

// waitEndedLine is the line the daemon logs once for each end of a tree's wait on a person
// (resumePushes).
const waitEndedLine = "workflow: the tree no longer waits on a person, so its pull requests are brought current"

// waitEnds is the issue of each pull request that a line in logged ending a tree's wait on a
// person (waitEndedLine) brings current, in order: an end of a wait whose tree holds one open pull
// request names it once, and a second end of that wait would name it again.
func waitEnds(t *testing.T, logged *bytes.Buffer) []string {
	t.Helper()
	brought := []string{}
	for line := range strings.Lines(logged.String()) {
		if !strings.Contains(line, waitEndedLine) {
			continue
		}
		var entry struct {
			PullRequests []string `json:"pullRequests"`
		}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("decode the wait's end %s: %v", line, err)
		}
		brought = append(brought, entry.PullRequests...)
	}
	return brought
}

// conflictNotices is the recipient token of every conflict notice the outbox holds.
func conflictNotices(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	tokens := []string{}
	for _, row := range queuedRows(t, pool) {
		if message, ok := row.payload.(record.RoleMessage); ok && message.Conflict != nil {
			tokens = append(tokens, message.Role)
		}
	}
	return tokens
}

// seedLaunch records the implementer's claim of LEGION-208 at launch, working.
func seedLaunch(t *testing.T, pool *pgxpool.Pool, launch uint64) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'LEGION', 'LEGION-208', 'LEGION-208', 'implementer', $2, 'ses-implementer', '', 'working', 0, 0, 0, 0)
		on conflict (token) do update set generation = excluded.generation`, implementerToken, launch); err != nil {
		t.Fatalf("seed the implementer's claim: %v", err)
	}
}

// While the tree waits on a person, a confirmed conflict in implementing asks the implementer
// nothing: the record holds the ask, told to no launch (record.MergeForward.SentLaunch 0), and one
// log line names the question. When the person closes the question, the wait's end sends the ask
// once to the implementer's live launch (resumePushes), and the reads that confirm the conflict
// again add nothing. The control, the same conflict with no question open, asks at once.
func TestAPersonsWaitHoldsTheMergeForwardAsk(t *testing.T) {
	t.Parallel()
	requiresCI := &record.BaseRules{Required: []string{"ci"}}
	t.Run("with the question open", func(t *testing.T) {
		t.Parallel()
		pool := seedConflictIssue(t, phase.Implementing, "in_progress", settledGreen("lint"))
		seedLaunch(t, pool, 1)
		waitsOnThePerson(t, pool)
		var logged bytes.Buffer
		applyRefusingNothing(t, pool, loggingEngine(0, &logged), conflictingRead(requiresCI))
		applyRefusingNothing(t, pool, loggingEngine(conflictConfirmWait, &logged), conflictingRead(requiresCI))
		if messages := mergeForwardMessages(t, pool); len(messages) != 0 {
			t.Fatalf("merge-forward messages %+v while the tree waits on a person, want none", messages)
		}
		if asked := recordedPR(t, pool, "LEGION-208").MergeForward; asked == nil || asked.Head != conflictHead ||
			asked.Role != claim.RoleImplementer || asked.SentLaunch != 0 {
			t.Fatalf("the record holds the merge forward %+v while the tree waits on a person, want the implementer's ask of %s told to no launch", asked, conflictHead)
		}
		if notices := conflictNotices(t, pool); len(notices) != 0 {
			t.Fatalf("conflict notices to %v while the tree waits on a person, want none", notices)
		}
		if held := heldLines(t, &logged); held == 0 {
			t.Fatalf("log %s, want a line %q naming %s", logged.String(), heldLine, personAsk)
		}

		var ended bytes.Buffer
		closesTheQuestion(t, pool, loggingEngine(2*conflictConfirmWait, &ended))
		if reads := waitEnds(t, &ended); !reflect.DeepEqual(reads, []string{"LEGION-208"}) {
			t.Fatalf("closing the question asks reads of %v, want one of LEGION-208", reads)
		}
		ask := withChecks(implementerAsked(phase.Implementing, record.ConflictCheckNotGreen), "ci")
		ask.SentLaunch = 1
		want := []record.MergeForwardMessage{ask}
		if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, want) {
			t.Fatalf("merge-forward messages %+v once the question closed, want the one ask %+v to launch 1", got, want)
		}
		applyRefusingNothing(t, pool, readsAfter(3*conflictConfirmWait), conflictingRead(requiresCI))
		applyRefusingNothing(t, pool, readsAfter(4*conflictConfirmWait), conflictingRead(requiresCI))
		if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, want) {
			t.Fatalf("merge-forward messages %+v after the reads that confirm the conflict again, want the one ask %+v", got, want)
		}
	})
	t.Run("control: no question open", func(t *testing.T) {
		t.Parallel()
		pool := seedConflictIssue(t, phase.Implementing, "in_progress", settledGreen("lint"))
		var logged bytes.Buffer
		applyRefusingNothing(t, pool, loggingEngine(0, &logged), conflictingRead(requiresCI))
		applyRefusingNothing(t, pool, loggingEngine(conflictConfirmWait, &logged), conflictingRead(requiresCI))
		askedOnce(t, pool, phase.Implementing, "in_progress", record.ConflictCheckNotGreen, "", "ci")
		if held := heldLines(t, &logged); held != 0 {
			t.Fatalf("log %s holds %d sends with no question open, want none", logged.String(), held)
		}
	})
}

// While the tree waits on a person, a confirmed conflict that needs no merge sends the
// implementer no conflict notice. When the question closes, the read that confirms the conflict
// again sends the one notice. The control sends it at once.
func TestAPersonsWaitHoldsTheConflictNotice(t *testing.T) {
	t.Parallel()
	green := &record.BaseRules{Required: []string{"ci"}}
	t.Run("with the question open", func(t *testing.T) {
		t.Parallel()
		pool := seedConflictIssue(t, phase.Implementing, "in_progress", settledGreen("ci"))
		waitsOnThePerson(t, pool)
		var logged bytes.Buffer
		applyRefusingNothing(t, pool, loggingEngine(0, &logged), conflictingRead(green))
		applyRefusingNothing(t, pool, loggingEngine(conflictConfirmWait, &logged), conflictingRead(green))
		if notices := conflictNotices(t, pool); len(notices) != 0 {
			t.Fatalf("conflict notices to %v while the tree waits on a person, want none", notices)
		}
		if notice := recordedPR(t, pool, "LEGION-208").ConflictNotice; notice != nil {
			t.Fatalf("the record assigns the conflict notice %+v while the tree waits on a person, want none", notice)
		}
		if held := heldLines(t, &logged); held == 0 {
			t.Fatalf("log %s, want a line %q naming %s", logged.String(), heldLine, personAsk)
		}

		closesTheQuestion(t, pool, readsAfter(2*conflictConfirmWait))
		applyRefusingNothing(t, pool, readsAfter(3*conflictConfirmWait), conflictingRead(green))
		if notices := conflictNotices(t, pool); !reflect.DeepEqual(notices, []string{implementerToken}) {
			t.Fatalf("conflict notices to %v once the question closed, want one to %s", notices, implementerToken)
		}
	})
	t.Run("control: no question open", func(t *testing.T) {
		t.Parallel()
		pool := seedConflictIssue(t, phase.Implementing, "in_progress", settledGreen("ci"))
		confirmsConflict(t, pool, green)
		if notices := conflictNotices(t, pool); !reflect.DeepEqual(notices, []string{implementerToken}) {
			t.Fatalf("conflict notices to %v, want one to %s", notices, implementerToken)
		}
	})
	t.Run("the reviewer, which pushes nothing, is told with the question open", func(t *testing.T) {
		t.Parallel()
		pool := seedConflictIssue(t, phase.Reviewing, PhaseStatus(phase.Reviewing), settledGreen("ci"))
		waitsOnThePerson(t, pool)
		confirmsConflict(t, pool, green)
		if notices, want := conflictNotices(t, pool), treeRoleToken(t, "LEGION-208", claim.RoleReviewer); !reflect.DeepEqual(notices, []string{want}) {
			t.Fatalf("conflict notices to %v while the tree waits on a person, want one to %s", notices, want)
		}
	})
}

// A tree waits on a person too while its root's standing gate has its approval request on the
// person's turn. The conflict is held, the record holding the ask told to no launch, and the
// person's approval of that version ends the wait: the ask is sent once to the implementer's live
// launch (resumePushes), and the reads that confirm the conflict again add nothing.
func TestAnApprovalEndsTheWaitAndAsksOnce(t *testing.T) {
	t.Parallel()
	requiresCI := &record.BaseRules{Required: []string{"ci"}}
	pool := seedConflictIssue(t, phase.Implementing, "in_progress", settledGreen("lint"))
	seedLaunch(t, pool, 1)
	seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 2})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutRootAsk(t.Context(), tx, record.RootAsk{Issue: "LEGION-208", Ask: "ask-approval",
			Kind: record.AskApproval, Artifact: "artifact-208", Open: true, WaitingOn: "human", WaitingOnSeq: 3, Seq: 3})
	})
	var logged bytes.Buffer
	applyRefusingNothing(t, pool, loggingEngine(0, &logged), conflictingRead(requiresCI))
	applyRefusingNothing(t, pool, loggingEngine(conflictConfirmWait, &logged), conflictingRead(requiresCI))
	if messages := mergeForwardMessages(t, pool); len(messages) != 0 {
		t.Fatalf("merge-forward messages %+v while the request is with the person, want none", messages)
	}
	if !strings.Contains(logged.String(), `"artifact":"artifact-208"`) || !strings.Contains(logged.String(), heldLine) {
		t.Fatalf("log %s, want a line %q naming artifact-208", logged.String(), heldLine)
	}

	var ended bytes.Buffer
	applyRefusingNothing(t, pool, loggingEngine(2*conflictConfirmWait, &ended), approvalOf(askPerson, nil))
	if reads := waitEnds(t, &ended); !reflect.DeepEqual(reads, []string{"LEGION-208"}) {
		t.Fatalf("the approval asks reads of %v, want one of LEGION-208", reads)
	}
	applyRefusingNothing(t, pool, readsAfter(3*conflictConfirmWait), conflictingRead(requiresCI))
	applyRefusingNothing(t, pool, readsAfter(4*conflictConfirmWait), conflictingRead(requiresCI))
	ask := withChecks(implementerAsked(phase.Implementing, record.ConflictCheckNotGreen), "ci")
	ask.SentLaunch = 1
	want := []record.MergeForwardMessage{ask}
	if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, want) {
		t.Fatalf("merge-forward messages %+v after the approval's read, want the one ask %+v", got, want)
	}
}

// A merge-forward ask the record holds from before the wait is not sent again while the tree
// waits on a person, at a launch's ready. When the question closes, the ask is sent once to the
// role's current launch, and a later ready of that launch sends nothing more.
func TestAPersonsWaitHoldsAnOwedAskUntilItEnds(t *testing.T) {
	t.Parallel()
	requiresCI := &record.BaseRules{Required: []string{"ci"}}
	pool := seedConflictIssue(t, phase.Implementing, "in_progress", settledGreen("lint"))
	confirmsConflict(t, pool, requiresCI)
	askedOnce(t, pool, phase.Implementing, "in_progress", record.ConflictCheckNotGreen, "", "ci")
	asksDelivered(t, pool, 1)
	waitsOnThePerson(t, pool)
	seedLaunch(t, pool, 2)

	var logged bytes.Buffer
	applyRefusingNothing(t, pool, loggingEngine(2*conflictConfirmWait, &logged), implementerReady(2))
	if messages := mergeForwardMessages(t, pool); len(messages) != 0 {
		t.Fatalf("merge-forward messages %+v at a launch's ready while the tree waits on a person, want none", messages)
	}
	if held := heldLines(t, &logged); held == 0 {
		t.Fatalf("log %s, want a line %q naming %s", logged.String(), heldLine, personAsk)
	}

	closesTheQuestion(t, pool, readsAfter(3*conflictConfirmWait))
	want := []record.MergeForwardMessage{sentAgain(withChecks(implementerAsked(phase.Implementing, record.ConflictCheckNotGreen), "ci"), 2)}
	if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, want) {
		t.Fatalf("merge-forward messages %+v once the question closed, want %+v", got, want)
	}
	applyRefusingNothing(t, pool, readsAfter(4*conflictConfirmWait), implementerReady(2))
	if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, want) {
		t.Fatalf("merge-forward messages %+v after the ready again, want %+v: the row queued is the ask", got, want)
	}
}

// While the tree waits on a person, a red settlement of the head tells the architect and, of the
// other roles a CI message tells, the reviewer alone, which pushes nothing: the planner, the
// implementer, the tester and the merger push to the pull request and are told nothing. The
// control tells every one of them.
func TestAPersonsWaitHoldsTheCIMessageOfEachRoleThatPushes(t *testing.T) {
	t.Parallel()
	token := func(role claim.Role) string { return treeRoleToken(t, "LEGION-208", role) }
	architect, reviewer := token(claim.RoleArchitect), token(claim.RoleReviewer)
	for _, tc := range []struct {
		at      phase.Phase
		waiting []string
		control []string
	}{
		{phase.Planning, []string{architect}, []string{architect, token(claim.RolePlanner), implementerToken}},
		{phase.Implementing, []string{architect}, []string{architect, implementerToken}},
		{phase.Testing, []string{architect}, []string{architect, token(claim.RoleTester), implementerToken}},
		{phase.Reviewing, []string{architect, reviewer}, []string{architect, reviewer, implementerToken}},
		{phase.Merging, []string{architect}, []string{architect, token(claim.RoleMerger)}},
	} {
		for _, waits := range []bool{true, false} {
			name, want := string(tc.at)+", with the question open", tc.waiting
			if !waits {
				name, want = string(tc.at)+", control: no question open", tc.control
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				pool := seedConflictIssue(t, tc.at, PhaseStatus(tc.at), settledGreen("lint"))
				if waits {
					waitsOnThePerson(t, pool)
				}
				var logged bytes.Buffer
				applyRefusingNothing(t, pool, loggingEngine(0, &logged), redSettlement)
				if got := checksMessages(t, pool); !reflect.DeepEqual(got, want) {
					t.Fatalf("the checks message went to %v, want %v", got, want)
				}
				if held := heldLines(t, &logged); waits != (held > 0) {
					t.Fatalf("log %s holds %d sends, want a held line %t", logged.String(), held, waits)
				}
			})
		}
	}
}

// redSettlement is a settlement of #42 at conflictHead that finds lint red.
var redSettlement = intake.PullRequestChecks{Repo: "sjawhar/legion", Number: 42, HeadSHA: conflictHead, Generation: 1,
	Snapshot: "red", CheckRuns: []record.AttemptRun{{Name: "lint", ID: 7}}, Failing: []string{"lint"}}

// When the wait ends, each role that pushes, of those a CI message tells, is told the settlement
// standing for its head, once: a merger whose required check settled during the wait hears it
// then and not before; a reviewer, told during the wait, is told nothing again, while the
// implementer beside it, held, is told; and a head no settlement stands for tells nobody.
func TestThePersonsWaitEndTellsEachHeldRoleTheStandingSettlement(t *testing.T) {
	t.Parallel()
	token := func(role claim.Role) string { return treeRoleToken(t, "LEGION-208", role) }
	architect := token(claim.RoleArchitect)
	for _, tc := range []struct {
		name    string
		at      phase.Phase
		settled record.PullRequest
		red     bool
		waiting []string
		ended   []string
	}{
		{"a merger whose required check settles during the wait", phase.Merging, settledGreen("lint"), true,
			[]string{architect}, []string{architect, token(claim.RoleMerger)}},
		{"a reviewer told during the wait, beside the implementer held", phase.Reviewing, settledGreen("lint"), true,
			[]string{architect, token(claim.RoleReviewer)}, []string{architect, token(claim.RoleReviewer), implementerToken}},
		{"a merger whose head no settlement stands for", phase.Merging, record.PullRequest{}, false, []string{}, []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := seedConflictIssue(t, tc.at, PhaseStatus(tc.at), tc.settled)
			waitsOnThePerson(t, pool)
			if tc.red {
				applyRefusingNothing(t, pool, readsAfter(0), redSettlement)
			}
			if got := checksMessages(t, pool); !reflect.DeepEqual(got, tc.waiting) {
				t.Fatalf("the checks message went to %v while the tree waits on a person, want %v", got, tc.waiting)
			}
			closesTheQuestion(t, pool, readsAfter(time.Minute))
			if got := checksMessages(t, pool); !reflect.DeepEqual(got, tc.ended) {
				t.Fatalf("the checks messages went to %v once the question closed, want %v", got, tc.ended)
			}
			for _, row := range queuedRows(t, pool) {
				if message, ok := row.payload.(record.RoleMessage); ok && strings.HasPrefix(message.Body, "Pull request sjawhar/legion#42: ") &&
					!strings.Contains(message.Body, "CI settled at "+conflictHead) {
					t.Fatalf("the checks message to %s says %q, want the settlement standing for %s", message.Role, message.Body, conflictHead)
				}
			}
		})
	}
}

// checksMessages is the recipient token of every CI message the outbox holds.
func checksMessages(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	tokens := []string{}
	for _, row := range queuedRows(t, pool) {
		if message, ok := row.payload.(record.RoleMessage); ok && strings.HasPrefix(message.Body, "Pull request sjawhar/legion#42: ") {
			tokens = append(tokens, message.Role)
		}
	}
	return tokens
}

// A settlement wakes no released role that pushes while the tree waits on a person: the
// implementer, the tester and the merger stay released. The reviewer, which pushes nothing, is
// woken as ever. The control wakes each of them.
func TestAPersonsWaitWakesNoReleasedRoleThatPushes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		at     phase.Phase
		role   claim.Role
		pushes bool
	}{
		{phase.Implementing, claim.RoleImplementer, true},
		{phase.Testing, claim.RoleTester, true},
		{phase.Merging, claim.RoleMerger, true},
		{phase.Reviewing, claim.RoleReviewer, false},
	} {
		for _, waits := range []bool{true, false} {
			name := string(tc.role) + ", with the question open"
			if !waits {
				name = string(tc.role) + ", control: no question open"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				rig := newWakeRig(t)
				setWakeIssuePhase(t, rig.pool, tc.at)
				if tc.role != claim.RoleImplementer {
					seedReleasedClaim(t, rig.pool, tc.role, "session-"+string(tc.role))
				}
				if waits {
					waitsOnThePerson(t, rig.pool)
				}
				rig.apply("settled", settlement("head1", "build"))
				if waits && tc.pushes {
					if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
						t.Fatalf("wake starts %+v while the tree waits on a person, want none", starts)
					}
					if resumes := wakeResumes(t, rig.pool); len(resumes) != 0 {
						t.Fatalf("pod resumes %v while the tree waits on a person, want none", resumes)
					}
					if !strings.Contains(rig.logged.String(), heldLine) {
						t.Fatalf("log %s, want a line %q", rig.logged.String(), heldLine)
					}
					return
				}
				oneWake(t, rig.pool, tc.role, pods.WakeChecks, "head1", "build")
				if strings.Contains(rig.logged.String(), "send=\"settlement wake\"") {
					t.Fatalf("log %s holds the settlement's wake, want the %s woken", rig.logged.String(), tc.role)
				}
			})
		}
	}
}
