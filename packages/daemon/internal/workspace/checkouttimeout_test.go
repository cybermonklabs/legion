package workspace

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	checkoutDelay  = 2 * time.Second
	checkoutBudget = 500 * time.Millisecond
)

func slowCheckoutTools(t *testing.T, delay time.Duration) map[string]string {
	t.Helper()
	tools := testTools(t)
	wrapper := filepath.Join(t.TempDir(), "jj")
	script := "#!/bin/sh\ncase \" $* \" in *' sparse reset '*) sleep " + strconv.FormatFloat(delay.Seconds(), 'f', -1, 64) + " ;; esac\nexec " + shellprefix.Literal(tools["jj"]) + " \"$@\"\n"
	if err := execfile.Write(wrapper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	tools["jj"] = wrapper
	return tools
}

func slowCheckoutRunner(t *testing.T, delay, budget time.Duration) *recordingRunner {
	t.Helper()
	run := newLocalRunner(t)
	run.timeout = budget
	run.othersBound = testwait.Remaining(t)
	run.tools = slowCheckoutTools(t, delay)
	return run
}

func TestProvisionBoundsEachCommandByItsOwnBudget(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	req := provisionRequest(t)
	checkouts, stale := 0, 0
	var working Workspace
	for _, round := range []string{"a fresh workspace", "a stale workspace"} {
		if working.Dir != "" {
			rewriteWorkspaceParent(t, parentWriter(t, working))
		}
		before := len(run.Calls())
		var err error
		if working, err = Provision(context.Background(), run, req); err != nil {
			t.Fatalf("provision %s: %v", round, err)
		}
		for _, call := range run.Calls()[before:] {
			if isSharedCloneStep(call.Argv) {
				continue
			}
			if isCheckout(call.Argv) {
				checkouts++
				if call.Timeout != CheckoutTimeout {
					t.Errorf("%s: the checkout %q was given %s, want CheckoutTimeout %s", round, call.Argv, call.Timeout, CheckoutTimeout)
				}
				continue
			}
			if slices.Contains(call.Argv, "--ignore-working-copy") && slices.Contains(call.Argv, "edit") {
				stale++
			}
			if call.Timeout != testTimeout {
				t.Errorf("%s: %q was given %s, want the runner's budget %s", round, call.Argv, call.Timeout, testTimeout)
			}
		}
	}
	if checkouts != 1 {
		t.Errorf("provisioning ran %d checkouts over the two rounds, want the fresh workspace's one", checkouts)
	}
	if stale != 1 {
		t.Errorf("provisioning edited the working-copy revision %d times over the two rounds, want one edit for the stale workspace", stale)
	}
}

func TestProvisionChecksOutPastTheRunnersBudget(t *testing.T) {
	t.Parallel()
	run := slowCheckoutRunner(t, checkoutDelay, checkoutBudget)
	pushRemoteBranch(t, run.remote, "main", "history.txt")
	working, err := Provision(testwait.Context(t), run, provisionRequest(t))
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	requireCheckedOut(t, working)
	files := strings.Fields(runSetup(t, working.Dir, "jj", "file", "list", "-R", working.Dir))
	for _, file := range files {
		if _, err := os.Stat(filepath.Join(working.Dir, file)); err != nil {
			t.Errorf("the checkout left %s unwritten: %v", file, err)
		}
	}
}

func TestProvisionFailsWhenTheCheckoutOutlivesItsBound(t *testing.T) {
	t.Parallel()
	run := slowCheckoutRunner(t, checkoutDelay, checkoutBudget)
	req := provisionRequest(t)
	req.CheckoutBound = time.Second
	working, err := Location(req.StateDir, req.Repo, req.Issue)
	if err != nil {
		t.Fatal(err)
	}
	_, err = Provision(testwait.Context(t), run, req)
	want := "check out workspace " + working.Dir + ": command timed out: jj sparse reset"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("Provision whose checkout outlived its one-second bound = %v, want an error holding %q", err, want)
	}
	var given []time.Duration
	for _, call := range run.Calls() {
		if isCheckout(call.Argv) {
			given = append(given, call.Timeout)
		}
	}
	if len(given) != 1 || given[0] != req.CheckoutBound {
		t.Fatalf("the checkouts were given %v, want the one checkout given its CheckoutBound %s", given, req.CheckoutBound)
	}
}
