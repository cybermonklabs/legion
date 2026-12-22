//go:build e2e

package daemon

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func composedViews(t *testing.T) {
	chromium := os.Getenv("LEGION_E2E_COMPOSED_CHROMIUM")
	if chromium == "" {
		t.Fatal("the views driver requires the pinned Chromium executable")
	}
	w := newBoundWorkflow(t, os.Getenv(liveNATSURLEnv), nil, "", nil)
	w.selectParent(true, true)
	w.startChild()
	root, evidence := liveCLICheckout(t), composedEvidence(t)
	command := exec.CommandContext(t.Context(), "bun", "run", "e2e/canonical-workflow.e2e.ts", w.r.dispatch.base, w.parent, w.child, evidence, chromium)
	command.Dir = filepath.Join(root, "packages", "dispatch")
	log := evidenceFile(t, filepath.Join(evidence, "browser.log"))
	command.Stdout, command.Stderr = log, log
	if err := command.Start(); err != nil {
		t.Fatalf("start the canonical workflow browser: %v", err)
	}
	done := make(chan struct{})
	var exit error
	go func() {
		exit = command.Wait()
		close(done)
	}()
	t.Cleanup(func() {
		_ = command.Process.Kill()
		<-done
	})
	waitForBrowser := func(stage string) {
		t.Helper()
		testwait.WithinPolling(t, 90*time.Second, 100*time.Millisecond, "both pages to show "+stage, func() bool {
			if _, err := os.Stat(filepath.Join(evidence, "browser-"+stage)); err == nil {
				return true
			}
			select {
			case <-done:
				body, _ := os.ReadFile(filepath.Join(evidence, "browser.log"))
				t.Fatalf("canonical workflow browser exited before %s: %v\n%s", stage, exit, body)
			default:
			}
			return false
		})
	}
	observe := func(stage string) {
		t.Helper()
		if stage == "pending" {
			for _, place := range []int{1, 2} {
				if n := w.r.workflowCount(`select count(*) from step_starts
					where issue=$1 and task='work' and kind='step' and place=$2`, w.child, place); n != 2 {
					t.Fatalf("canonical child %s/work step %d had %d starts; want the first and one replacement", w.child, place, n)
				}
			}
		}
		if err := os.WriteFile(filepath.Join(evidence, "daemon-"+stage), []byte(stage+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		waitForBrowser(stage)
	}
	waitForBrowser("mounted")
	w.runChild(nonMergingChildPlan(), true, observe)
	w.beforeContainingMerge(observe)
	w.passVerification()
	observe("verified")
	<-done
	if exit != nil {
		t.Fatalf("canonical workflow browser did not finish: %v", exit)
	}
	composedCapture(t, "views-complete.json", map[string]any{
		"case": "views", "complete": true, "parent": w.parent, "child": w.child,
		"screenshots": "parent-*.png and child-*.png",
	})
}
