package workflow

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

const evictionMessage = "The node was low on resource: ephemeral-storage. Container roles was using 48Gi, which exceeds its request of 0."

const evictedPodEnd = "Evicted: " + evictionMessage

const budgetRanOut = "deaths with work outstanding ran out"

// ranOutRootStatus parks LEGION-208 in the cases whose tree architect's failure ran out a budget. The architect of a
// root in the workflow whose claim runs out asks a person and sends no worker-died (askRootRanOut); a parked root's
// architect still ends in the worker-died whose reason and failure record these cases read.
const ranOutRootStatus = "backlog"

// rootStartsAgain is the sentence a worker-died of LEGION-208's architect ends with when its claim failed for a cause
// no failure budget counts: the daemon starts the root's architect again wherever the root stands.
const rootStartsAgain = " The daemon starts it again now. Where it fails at each start for a cause that stays, ask whether to park LEGION-208."

const roleLogTail = "   Compiling widgets v0.4.1 (/legion/workspaces/acme/widgets/legion-208)\n" +
	"error: failed to write /legion/scratch/target/debug/deps/libwidgets-3f2a9c.rlib: No space left on device (os error 28)\n" +
	"error: could not compile `widgets` (lib) due to 1 previous error\n" +
	"the container's own last lines, no role's:\n" +
	"volume trim: the volume is 97.2% full (used 50331648000 B, free 1073741824 B): at or above the high mark 85%, sweeping to 70%"

func evictedDeath(role claim.Role) string {
	return "gone: pod legion-legion-208 (uid 8a1f) Failed: " + evictedPodEnd +
		": container roles terminated (Error, exit code 137); last lines of " + string(role) + ":\n" + roleLogTail
}

func oomKilledDeath(role claim.Role) string {
	return "gone: pod legion-legion-208 (uid 8a1f) container roles terminated (OOMKilled, exit code 137); last lines of " +
		string(role) + ":\n" + roleLogTail
}

func TestATreeArchitectsFailedClaimNamesWhatEndedIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Planning, Generation: 1, Status: ranOutRootStatus, Rank: "U"}, phase.Planning)

	if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "supervise", "architect-failed",
		intake.ClaimFailed{Issue: "LEGION-208", Role: claim.RoleArchitect, Reason: budgetRanOut, PodEnd: evictedPodEnd},
		testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("ApplyFact the architect's failed claim: %v", err)
	}
	notices := noticesOfKind(t, pool, "LEGION-208", "worker-died")
	if len(notices) != 1 {
		t.Fatalf("the outbox holds %d worker-died notices for the architect, want one", len(notices))
	}
	for _, want := range []string{budgetRanOut, evictedPodEnd} {
		if !strings.Contains(notices[0].Reason, want) {
			t.Errorf("the tree architect's worker-died does not name %q: %q", want, notices[0].Reason)
		}
	}
}

func TestATreeArchitectsFailedClaimNamesTheSentenceWithNoPodEnd(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Planning, Generation: 1, Status: ranOutRootStatus, Rank: "U"}, phase.Planning)

	if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "supervise", "architect-failed",
		intake.ClaimFailed{Issue: "LEGION-208", Role: claim.RoleArchitect, Reason: budgetRanOut, Cause: supervise.CauseDied},
		testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("ApplyFact the architect's failed claim: %v", err)
	}
	notice := requireWorkerDeathNotice(t, pool, "LEGION-208", claim.RoleArchitect, phase.Planning)
	requireWorkerDeathFault(t, notice, record.NoticeFailure{
		Cause: string(supervise.CauseDied), Detail: budgetRanOut,
	})
}

func TestAPhaseWorkersWorkerDiedNamesWhatEndedIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)

	if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "supervise", "implementer-failed",
		intake.ClaimFailed{Issue: "LEGION-208", Role: claim.RoleImplementer, Reason: budgetRanOut, PodEnd: evictedPodEnd},
		testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("ApplyFact the implementer's failed claim: %v", err)
	}
	var at phase.Phase
	if err := pool.QueryRow(context.Background(), "select phase from issues where key = 'LEGION-208'").Scan(&at); err != nil {
		t.Fatalf("read the root: %v", err)
	}
	if at != phase.Implementing {
		t.Fatalf("the issue stands at %s, want implementing: a failed worker holds nothing", at)
	}
	notices := noticesOfKind(t, pool, "LEGION-208", "worker-died")
	if len(notices) != 1 {
		t.Fatalf("the outbox holds %d worker-died notices, want one", len(notices))
	}
	for _, want := range []string{budgetRanOut, evictedPodEnd} {
		if !strings.Contains(notices[0].Reason, want) {
			t.Errorf("the phase worker's worker-died does not name %q: %q", want, notices[0].Reason)
		}
	}
}

func TestAPhaseWorkersWorkerDiedNamesTheSentenceOnceWithNoPodEnd(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		cause      supervise.FailureCause
		wantReason string
	}{
		{"a fact with a cause, whose failure record carries the sentence", supervise.CauseDied, ""},
		{"a fact with no cause, which carries no failure record", "", strconv.Quote(budgetRanOut)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)

			if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "supervise", "implementer-failed",
				intake.ClaimFailed{Issue: "LEGION-208", Role: claim.RoleImplementer, Reason: budgetRanOut, Cause: tc.cause},
				testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
				t.Fatalf("ApplyFact the implementer's failed claim: %v", err)
			}
			notices := noticesOfKind(t, pool, "LEGION-208", "worker-died")
			if len(notices) != 1 {
				t.Fatalf("the outbox holds %d worker-died notices, want one", len(notices))
			}
			if notices[0].Reason != tc.wantReason {
				t.Errorf("the phase worker's worker-died reads %q, want %q", notices[0].Reason, tc.wantReason)
			}
			detail := ""
			if notices[0].Failure != nil {
				detail = notices[0].Failure.Detail
			}
			if said := strings.Count(notices[0].Reason+"\n"+detail, budgetRanOut); said != 1 {
				t.Errorf("the phase worker's worker-died names the sentence %d times across its reason %q and its failure detail %q, want once",
					said, notices[0].Reason, detail)
			}
		})
	}
}

func TestAPhaseWorkersWorkerDiedNamesTheSentenceOnceWithAPodEnd(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)

	death := evictedDeath(claim.RoleImplementer)
	if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "supervise", "implementer-failed",
		intake.ClaimFailed{Issue: "LEGION-208", Role: claim.RoleImplementer, Reason: budgetRanOut, PodEnd: evictedPodEnd,
			Death: death, Cause: supervise.CauseDied},
		testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("ApplyFact the implementer's failed claim: %v", err)
	}
	notices := noticesOfKind(t, pool, "LEGION-208", "worker-died")
	if len(notices) != 1 {
		t.Fatalf("the outbox holds %d worker-died notices, want one", len(notices))
	}
	failure := notices[0].Failure
	if failure == nil {
		t.Fatalf("the phase worker's worker-died carries no failure record, want one: its fact names a cause")
	}
	if !strings.Contains(notices[0].Reason, evictedPodEnd) {
		t.Errorf("the phase worker's worker-died reads %q, want the pod end the failure record has no field for", notices[0].Reason)
	}
	if said := strings.Count(notices[0].Reason+"\n"+failure.Detail, budgetRanOut); said != 1 {
		t.Errorf("the phase worker's worker-died names the sentence %d times across its reason %q and its failure detail %q, want once",
			said, notices[0].Reason, failure.Detail)
	}
	if said := strings.Count(notices[0].Reason+"\n"+failure.Death, death); said != 1 {
		t.Errorf("the phase worker's worker-died names the death %d times across its reason %q and its failure death %q, want once",
			said, notices[0].Reason, failure.Death)
	}
}

func TestATreeArchitectsFailedClaimKeepsItsLastObservedDeath(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Planning, Generation: 1, Status: ranOutRootStatus, Rank: "U"}, phase.Planning)

	death := oomKilledDeath(claim.RoleArchitect)
	if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "supervise", "claim-failed",
		intake.ClaimFailed{Issue: "LEGION-208", Role: claim.RoleArchitect, Reason: budgetRanOut, Death: death, Cause: supervise.CauseDied},
		testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("ApplyFact the failed claim: %v", err)
	}
	notice := requireWorkerDeathNotice(t, pool, "LEGION-208", claim.RoleArchitect, phase.Planning)
	requireWorkerDeathFault(t, notice, record.NoticeFailure{
		Cause: string(supervise.CauseDied), Detail: budgetRanOut, Death: death,
	})
}

func TestAWorkerDiedKeepsOtherDeathsOutOfItsReason(t *testing.T) {
	t.Parallel()
	const sentence = "a provider error that cannot clear ended this claim's turn: 400 bad request"
	type row struct {
		name    string
		role    claim.Role
		phase   phase.Phase
		cause   supervise.FailureCause
		restart string
	}
	rows := []row{
		{"the tree architect's, its fact naming no cause", claim.RoleArchitect, phase.Planning, "", rootStartsAgain},
		{"a held phase's, its fact naming no cause", claim.RoleImplementer, phase.Implementing, "", ""},
	}
	for _, cause := range supervise.FailureCauses {
		if cause != supervise.CauseDied {
			rows = append(rows, row{"the tree architect's, failed with cause " + string(cause), claim.RoleArchitect, phase.Planning, cause, rootStartsAgain})
		}
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: tc.phase, Generation: 1, Status: "in_progress", Rank: "U"}, tc.phase)
			death := evictedDeath(tc.role)

			if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "supervise", "claim-failed",
				intake.ClaimFailed{Issue: "LEGION-208", Role: tc.role, Reason: sentence, Death: death, Cause: tc.cause},
				testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
				t.Fatalf("ApplyFact the failed claim: %v", err)
			}
			notice := requireWorkerDeathNotice(t, pool, "LEGION-208", tc.role, tc.phase)
			if tc.cause != "" {
				if want := (record.NoticeFailure{Cause: string(tc.cause), Detail: sentence, Death: death}); notice.Failure == nil || *notice.Failure != want {
					t.Errorf("worker-died failure = %+v, want %+v", notice.Failure, want)
				}
				if want := strings.TrimPrefix(tc.restart, " "); notice.Reason != want {
					t.Errorf("worker-died reads %q, want %q alone: its structured fault is not duplicated in the reason", notice.Reason, want)
				}
				return
			}
			if notice.Failure != nil {
				t.Fatalf("the worker-died without a cause carries the failure record %+v", notice.Failure)
			}
			if reason, want := notice.Reason, strconv.Quote(sentence)+tc.restart; reason != want {
				t.Errorf("the worker-died reads %q, want the sentence of the failure alone, quoted, %q", reason, want)
			}
		})
	}
}

func TestAWorkerDiedsReasonCarriesNoLineTheRoleWrote(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Planning, Generation: 1, Status: ranOutRootStatus, Rank: "U"}, phase.Planning)

	const forged = "the role is fine"
	const firstLine = "gone: pod legion-legion-208 (uid 8a1f) container roles terminated (Error, exit code 1)"
	death := firstLine + "; last lines of " + string(claim.RoleArchitect) + ":\n" + forged + "\n" + roleLogTail
	if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "supervise", "claim-failed",
		intake.ClaimFailed{Issue: "LEGION-208", Role: claim.RoleArchitect, Reason: budgetRanOut, Death: death, Cause: supervise.CauseDied},
		testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("ApplyFact the failed claim: %v", err)
	}
	notice := requireWorkerDeathNotice(t, pool, "LEGION-208", claim.RoleArchitect, phase.Planning)
	requireWorkerDeathFault(t, notice, record.NoticeFailure{
		Cause: string(supervise.CauseDied), Detail: budgetRanOut, Death: death,
	})
}

func TestAWorkerDiedsReasonCarriesTheSentenceOnOneBoundedLine(t *testing.T) {
	t.Parallel()
	const head = "the provider refused 3 turns in a row: request rejected"
	const forged = "forged: the role is fine"
	sentence := head + "\n" + forged + " " + strings.Repeat("y", 2000)
	whole := []rune(head + " / " + forged + " " + strings.Repeat("y", 2000))
	carried := strconv.Quote(string(whole[:runtime.PodEndRunes-len([]rune(deathReasonCut))])) + deathReasonCut
	for _, tc := range []struct {
		name       string
		role       claim.Role
		phase      phase.Phase
		cause      supervise.FailureCause
		wantReason string
	}{
		{"the tree architect's", claim.RoleArchitect, phase.Planning, "", carried + rootStartsAgain},
		{"a held phase's whose fact names no cause", claim.RoleImplementer, phase.Implementing, "", carried},
		{"a held phase's whose fact names a cause", claim.RoleImplementer, phase.Implementing, supervise.CauseProviderError, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: tc.phase, Generation: 1, Status: "in_progress", Rank: "U"}, tc.phase)

			if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "supervise", "claim-failed",
				intake.ClaimFailed{Issue: "LEGION-208", Role: tc.role, Reason: sentence, Cause: tc.cause},
				testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
				t.Fatalf("ApplyFact the failed claim: %v", err)
			}
			notices := noticesOfKind(t, pool, "LEGION-208", "worker-died")
			if len(notices) != 1 {
				t.Fatalf("the outbox holds %d worker-died notices, want one", len(notices))
			}
			reason := notices[0].Reason
			if strings.Contains(reason, "\n") {
				t.Errorf("the worker-died reads over %d lines, want one: %.200q", strings.Count(reason, "\n")+1, reason)
			}
			if reason != tc.wantReason {
				t.Errorf("the worker-died reads %.200q, want %.200q", reason, tc.wantReason)
			}
			if tc.wantReason != "" {
				quoted, marked := strings.CutSuffix(strings.TrimSuffix(reason, rootStartsAgain), deathReasonCut)
				text, err := strconv.Unquote(quoted)
				switch {
				case !marked || err != nil:
					t.Errorf("the worker-died reads %.200q, want the cut sentence quoted and %q after its closing quote", reason, deathReasonCut)
				case len([]rune(text))+len([]rune(deathReasonCut)) > runtime.PodEndRunes:
					t.Errorf("the worker-died carries %d runes of the sentence and the mark, want at most the %d the pod end is cut to",
						len([]rune(text))+len([]rune(deathReasonCut)), runtime.PodEndRunes)
				}
			}
			if tc.cause != "" && (notices[0].Failure == nil || notices[0].Failure.Detail != sentence) {
				t.Errorf("the held phase's worker-died carries the failure record %+v, want the sentence whole in its detail", notices[0].Failure)
			}
		})
	}
}

func TestAWorkerDiedsReasonCutsTheSentenceBetweenCharacters(t *testing.T) {
	t.Parallel()
	keep := runtime.PodEndRunes - utf8.RuneCountInString(deathReasonCut)
	for _, char := range []string{"é", "€", "𝄞"} {
		t.Run(fmt.Sprintf("%d bytes a character", len(char)), func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Planning)

			if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "supervise", "claim-failed",
				intake.ClaimFailed{Issue: "LEGION-208", Role: claim.RoleArchitect, Reason: strings.Repeat(char, 1000)},
				testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
				t.Fatalf("ApplyFact the failed claim: %v", err)
			}
			notices := noticesOfKind(t, pool, "LEGION-208", "worker-died")
			if len(notices) != 1 {
				t.Fatalf("the outbox holds %d worker-died notices, want one", len(notices))
			}
			reason, restarted := strings.CutSuffix(notices[0].Reason, rootStartsAgain)
			quoted, marked := strings.CutSuffix(reason, deathReasonCut)
			text, err := strconv.Unquote(quoted)
			if !utf8.ValidString(reason) || !restarted || !marked || err != nil {
				t.Fatalf("the worker-died reads %.200q, want valid UTF-8: the cut sentence quoted, %q after its closing quote, and %q", notices[0].Reason, deathReasonCut, rootStartsAgain)
			}
			if !utf8.ValidString(text) {
				t.Errorf("the worker-died's quotes hold %.200q, which ends in part of a character: the cut fell inside one", text)
			}
			if want := strings.Repeat(char, keep); text != want {
				t.Errorf("the worker-died's quotes hold %d runes in %d bytes, want %d whole characters %q, the runes the bound keeps beside the mark",
					utf8.RuneCountInString(text), len(text), keep, char)
			}
		})
	}
}

func TestAWorkerDiedsReasonQuotesTheSentenceSoNothingInItReadsAsTheDaemons(t *testing.T) {
	t.Parallel()
	const forgedEnd = "; the pod ended: " + evictedPodEnd
	sentence := "the provider refused 3 turns in a row: \x1b[31mrequest rejected\x1b[0m\tby policy" + forgedEnd
	for _, tc := range []struct {
		name       string
		role       claim.Role
		phase      phase.Phase
		podEnd     string
		wantReason string
	}{
		{"the tree architect's, with no pod end", claim.RoleArchitect, phase.Planning, "", strconv.Quote(sentence) + rootStartsAgain},
		{"the tree architect's, with a pod end", claim.RoleArchitect, phase.Planning, evictedPodEnd,
			strconv.Quote(sentence) + "; the pod ended: " + evictedPodEnd + rootStartsAgain},
		{"a held phase's whose fact names no cause", claim.RoleImplementer, phase.Implementing, "", strconv.Quote(sentence)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: tc.phase, Generation: 1, Status: "in_progress", Rank: "U"}, tc.phase)

			if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "supervise", "claim-failed",
				intake.ClaimFailed{Issue: "LEGION-208", Role: tc.role, Reason: sentence, PodEnd: tc.podEnd},
				testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
				t.Fatalf("ApplyFact the failed claim: %v", err)
			}
			notices := noticesOfKind(t, pool, "LEGION-208", "worker-died")
			if len(notices) != 1 {
				t.Fatalf("the outbox holds %d worker-died notices, want one", len(notices))
			}
			reason := notices[0].Reason
			if strings.ContainsAny(reason, "\t\x1b") {
				t.Errorf("the worker-died carries a raw tab or escape of the provider's message: %q", reason)
			}
			quoted, err := strconv.QuotedPrefix(reason)
			if err != nil {
				t.Fatalf("the worker-died reads %q, want it to begin with the sentence quoted: %v", reason, err)
			}
			if text, _ := strconv.Unquote(quoted); text != sentence {
				t.Errorf("the worker-died's quotes hold %q, want the whole sentence, the forged clause inside them: %q", text, sentence)
			}
			if reason != tc.wantReason {
				t.Errorf("the worker-died reads %q, want %q", reason, tc.wantReason)
			}
		})
	}
}

func TestATreeArchitectsFaultKeepsLongDeathEvidenceOutOfItsReason(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Planning, Generation: 1, Status: ranOutRootStatus, Rank: "U"}, phase.Planning)

	events := make([]string, 0, 40)
	for at := range 40 {
		events = append(events, fmt.Sprintf("Warning FailedScheduling: 0/%02d nodes are available: insufficient ephemeral-storage, retry %02d of the scheduler", at, at))
	}
	firstLine := "gone: pod legion-legion-208 (uid 8a1f) unscheduled for 10m0s, past the boot timeout 10m0s (PodScheduled=False Unschedulable: 0/3 nodes are available); events: " +
		strings.Join(events, " | ")
	if len([]rune(firstLine)) <= runtime.PodEndRunes {
		t.Fatalf("the case's first line is %d runes, want it past the %d bound", len([]rune(firstLine)), runtime.PodEndRunes)
	}
	if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "supervise", "claim-failed",
		intake.ClaimFailed{Issue: "LEGION-208", Role: claim.RoleArchitect, Reason: budgetRanOut, Death: firstLine, Cause: supervise.CauseDied},
		testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("ApplyFact the failed claim: %v", err)
	}
	notice := requireWorkerDeathNotice(t, pool, "LEGION-208", claim.RoleArchitect, phase.Planning)
	requireWorkerDeathFault(t, notice, record.NoticeFailure{
		Cause: string(supervise.CauseDied), Detail: budgetRanOut, Death: firstLine,
	})
}

func requireWorkerDeathNotice(t *testing.T, pool *pgxpool.Pool, issue string, role claim.Role, at phase.Phase) record.Notice {
	t.Helper()
	requireNoControllerWorkerDeath(t, pool, issue)
	notices := noticesOfKind(t, pool, issue, "worker-died")
	if len(notices) != 1 || notices[0].Role != role || notices[0].Phase != at {
		t.Fatalf("worker-died notices of %s = %+v, want one for role %s in %s", issue, notices, role, at)
	}
	return notices[0]
}

func requireWorkerDeathFault(t *testing.T, notice record.Notice, want record.NoticeFailure) {
	t.Helper()
	if notice.Failure == nil || *notice.Failure != want {
		t.Errorf("worker-died failure = %+v, want %+v", notice.Failure, want)
	}
	if notice.Reason != "" {
		t.Errorf("worker-died duplicated its structured fault in the reason %q", notice.Reason)
	}
}

func TestAWorkerDiedWithNoFailureRecordNamesAnEvictionOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		role   claim.Role
		phase  phase.Phase
		status string
	}{
		{"the tree architect's", claim.RoleArchitect, phase.Planning, ranOutRootStatus},
		{"a held phase's whose fact names no cause", claim.RoleImplementer, phase.Implementing, "in_progress"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: tc.phase, Generation: 1, Status: tc.status, Rank: "U"}, tc.phase)

			if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "supervise", "claim-failed",
				intake.ClaimFailed{Issue: "LEGION-208", Role: tc.role, Reason: budgetRanOut, PodEnd: evictedPodEnd, Death: evictedDeath(tc.role)},
				testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
				t.Fatalf("ApplyFact the failed claim: %v", err)
			}
			notices := noticesOfKind(t, pool, "LEGION-208", "worker-died")
			if len(notices) != 1 {
				t.Fatalf("the outbox holds %d worker-died notices, want one", len(notices))
			}
			if notices[0].Failure != nil {
				t.Fatalf("the worker-died carries the failure record %+v, want none: its reason is where the pod end goes", notices[0].Failure)
			}
			reason := notices[0].Reason
			if said := strings.Count(reason, evictionMessage); said != 1 {
				t.Errorf("the worker-died names the kubelet's message %d times, want once: %q", said, reason)
			}
			if strings.Contains(reason, "\n") {
				t.Errorf("the worker-died reads over %d lines, want one: %q", strings.Count(reason, "\n")+1, reason)
			}
			if want := strconv.Quote(budgetRanOut) + "; the pod ended: " + evictedPodEnd; reason != want {
				t.Errorf("the worker-died reads %q, want %q", reason, want)
			}
		})
	}
}

func TestAFailedClaimWithALookThatIsNotCurrentTellsNobody(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208",
		Project: "LEGION", Title: "root", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U"}, phase.Testing)
	var log strings.Builder
	failed := intake.ClaimFailed{Issue: "LEGION-208", Role: claim.RoleTester, Reason: "the budget ran out", Cause: supervise.CauseDied,
		PendingLook: &supervise.CheckLook{Look: 3, OpenedAt: time.Date(2026, 9, 22, 0, 0, 0, 0, time.UTC)}}
	if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "supervise", "stale-look-failed", failed,
		testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(&log, nil))), admissionStub{}); err != nil {
		t.Fatalf("ApplyFact the failed claim: %v", err)
	}
	if got := noticeRows(t, pool); len(got) != 0 {
		t.Errorf("notice rows = %+v, want none: the failure ends no look and holds no phase", got)
	}
	if at := storedIssue(t, pool, "LEGION-208"); at.Phase != phase.Testing || at.Hold != nil {
		t.Errorf("the issue stands in %s with hold %+v, want testing and no hold", at.Phase, at.Hold)
	}
	for _, want := range []string{"is not a current look it works on", "issue=LEGION-208", "role=tester", "look=3", `reason="the budget ran out"`} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("the log lacks %q:\n%s", want, log.String())
		}
	}
}

func TestAProductionCheckLooksWorkerDiedReasonIsOneBoundedLine(t *testing.T) {
	t.Parallel()
	const forged = "forged: the role is fine"
	sentence := "the provider refused 3 turns in a row: request rejected\n" + forged + " " + strings.Repeat("y", 2000)
	rig := childCheckRig(t)
	rig.apply("tester-failed", intake.ClaimFailed{Issue: "LEGION-209", Role: claim.RoleTester, Reason: sentence, Cause: supervise.CauseProviderError,
		Budgets: supervise.Budgets{LaunchFailures: 3}, Limits: supervise.Limits{LaunchFailures: 3, PromptFailures: 3, PromptRetires: 2}})

	notices := noticesOfKind(t, rig.pool, "LEGION-209", "worker-died")
	if len(notices) != 1 {
		t.Fatalf("the outbox holds %d worker-died notices of the ended look, want one", len(notices))
	}
	reason := notices[0].Reason
	if !strings.HasPrefix(reason, "production check look 1 lost its tester: ") {
		t.Errorf("the look's worker-died reads %.120q, want it to name the look and the role", reason)
	}
	if strings.Contains(reason, "\n") {
		t.Errorf("the look's worker-died reads over %d lines, want one: %.200q", strings.Count(reason, "\n")+1, reason)
	}
	head, tail, ok := strings.Cut(reason, "; its cause is provider_error; the check closed as not run, since Legion starts no production look")
	if !ok || tail != "" {
		t.Fatalf("the look's worker-died reads %q, want the cause and the check's not-run close after the sentence, and nothing after them", reason)
	}
	if limit := len([]rune("production check look 1 lost its tester: ")) + runtime.PodEndRunes + len([]rune(deathReasonCut)) + 2; len([]rune(head)) > limit {
		t.Errorf("the look's worker-died is %d runes before its cause, want no more than %d: the sentence and its cut mark, quoted", len([]rune(head)), limit)
	}
}
