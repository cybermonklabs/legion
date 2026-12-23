package sandbox

import (
	"log/slog"
	"strconv"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/envoy/logtest"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// A pod the cluster ended while no daemon ran is read at the next boot, when the informers sync,
// and that is before the boot's reconciliation adopts the claims that ran in it (ReconcileOrphans):
// the reading is made with no claim of the pod watched, which writes no line (logEndReading). The
// reconciliation writes the line once it has adopted those claims (tellEndReadings), naming the
// pod, the reading and the roles the end ended, once: a second reconciliation writes nothing more.
//
// The control is ReconcileOrphans without tellEndReadings: the end of that pod is then in no line
// at all, and the test fails at the line it wants after the reconciliation.
func TestAPodEndReadAtBootIsLoggedOnceItsClaimsAreAdopted(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	name, uid := loc.Sandbox.Name, loc.Sandbox.PodUID
	// The cluster ends the pod while the daemon is down.
	g.update(g.pod(name), func(p *corev1.Pod) {
		p.Status = endedPodStatus(evictedReason, disruptionTarget("TerminationByKubelet"))
	})
	logs := &logtest.Buffer{}
	secondRuntime(t, g, func(o *Options) {
		o.Log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	})()
	if end := g.awaitEndReading(uid); end.reading != runtime.PodEndNotOurs {
		t.Fatalf("the restarted runtime read %+v of the pod's end, want it read as %s", end, runtime.PodEndNotOurs)
	}
	if lines := linesHolding(logs.String(), endReadingLine); len(lines) != 0 {
		t.Fatalf("the end was logged %q before any claim of its pod was watched, want no line yet", lines)
	}

	for range 2 {
		if err := g.r.ReconcileOrphans(g.ctx, []runtime.Known{{Claim: workerToken, Locator: &loc}}, 0); err != nil {
			t.Fatal(err)
		}
	}

	lines := linesHolding(logs.String(), endReadingLine)
	slot, _ := workerToken.Slot()
	if len(lines) != 1 || !strings.Contains(lines[0], "uid="+uid) ||
		!strings.Contains(lines[0], "reading="+string(runtime.PodEndNotOurs)) || !strings.Contains(lines[0], string(slot)) {
		t.Fatalf("the boot's reconciliation logged the pod's end %q, want one line naming the pod, the reading %s and the %s:\n%s",
			lines, runtime.PodEndNotOurs, slot, logs.String())
	}
}

// A pod that ran two roles and ended while no daemon ran gets, at the next boot, one line naming
// every role of it the boot's reconciliation adopts (ReconcileOrphans, adopt), written once, after
// all of them are adopted: a second reconciliation writes nothing more. The reconciliation is
// handed the tester's claim before the reviewer's, so a reconciliation that wrote the line after
// adopting each claim would write it once the tester alone was adopted, naming the tester alone,
// and the test fails at the line's ended field.
func TestAPodEndReadAtBootNamesEveryRoleOfThePodInItsOneLine(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	tester := g.spawn(workerSpec(t))
	reviewer := g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
	if reviewer.Sandbox.PodUID != tester.Sandbox.PodUID {
		t.Fatalf("the two roles run in pods %s and %s; this case is about the one pod they share",
			tester.Sandbox.PodUID, reviewer.Sandbox.PodUID)
	}
	uid := tester.Sandbox.PodUID
	// The cluster ends the pod while the daemon is down.
	g.update(g.pod(tester.Sandbox.Name), func(p *corev1.Pod) {
		p.Status = endedPodStatus(evictedReason, disruptionTarget(corev1.PodReasonTerminationByKubelet))
	})
	logs := &logtest.Buffer{}
	secondRuntime(t, g, func(o *Options) {
		o.Log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	})()
	if end := g.awaitEndReading(uid); end.reading != runtime.PodEndNotOurs {
		t.Fatalf("the restarted runtime read %+v of the pod's end, want it read as %s", end, runtime.PodEndNotOurs)
	}
	if lines := linesHolding(logs.String(), endReadingLine); len(lines) != 0 {
		t.Fatalf("the end was logged %q before any claim of its pod was watched, want no line yet", lines)
	}

	known := []runtime.Known{{Claim: tester.Claim, Locator: &tester}, {Claim: reviewer.Claim, Locator: &reviewer}}
	for range 2 {
		if err := g.r.ReconcileOrphans(g.ctx, known, 0); err != nil {
			t.Fatal(err)
		}
	}

	lines := linesHolding(logs.String(), endReadingLine)
	if len(lines) != 1 {
		t.Fatalf("the boot's reconciliations logged the pod's end %d times, want one line:\n%s", len(lines), logs.String())
	}
	want := map[string]string{
		"uid":     uid,
		"reading": string(runtime.PodEndNotOurs),
		"ended":   "[" + string(claim.RoleReviewer) + " " + string(claim.RoleTester) + "]",
	}
	for key, value := range want {
		if got, ok := loggedValue(lines[0], key); !ok || got != value {
			t.Errorf("the boot's line for the pod's end is %q, want %s=%s in it, every role of the pod it adopted", lines[0], key, value)
		}
	}
}

// loggedValue is the value slog's text handler wrote under key in line, unquoted where the handler
// quoted it, and whether line holds key at all.
func loggedValue(line, key string) (string, bool) {
	_, rest, ok := strings.Cut(line, " "+key+"=")
	if !ok {
		return "", false
	}
	if quoted, err := strconv.QuotedPrefix(rest); err == nil {
		value, err := strconv.Unquote(quoted)
		return value, err == nil
	}
	value, _, _ := strings.Cut(rest, " ")
	return value, true
}
