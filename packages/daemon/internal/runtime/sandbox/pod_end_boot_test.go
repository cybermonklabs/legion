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

func TestAPodEndReadAtBootIsLoggedOnceItsClaimsAreAdopted(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	name, uid := loc.Sandbox.Name, loc.Sandbox.PodUID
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
