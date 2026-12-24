package workspace

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

// jjBeforeOptionTargets wraps jj as one before 0.48: it refuses a template that filters a bookmark's
// targets by presence as jj 0.46 does, since its targets are commits, and runs every other command.
func jjBeforeOptionTargets(t *testing.T, jj string) string {
	t.Helper()
	wrapper := filepath.Join(t.TempDir(), "jj")
	script := "#!/bin/sh\nfor arg in \"$@\"; do\n  case \"$arg\" in\n    *'.filter(|c| c)'*)\n" +
		"      echo 'Error: Failed to parse template: Expected expression of type `Boolean`, but actual type is `Commit`' >&2\n      exit 1 ;;\n  esac\ndone\n" +
		"exec " + shellprefix.Literal(jj) + " \"$@\"\n"
	if err := execfile.Write(wrapper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return wrapper
}

func TestProvisionReadsItsBookmarkWithAJJBeforeOptionTargets(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	run.tools["jj"] = jjBeforeOptionTargets(t, run.tools["jj"])
	working, err := Provision(context.Background(), run, provisionRequest(t))
	if err != nil {
		t.Fatalf("provision with a jj before 0.48: %v", err)
	}
	var filtered, unfiltered int
	for _, call := range run.Calls() {
		if at := slices.Index(call.Argv, "-T"); at >= 0 && at+1 < len(call.Argv) && slices.Contains(call.Argv, "bookmark") {
			if strings.Contains(call.Argv[at+1], ".filter(|c| c)") {
				filtered++
			} else if strings.Contains(call.Argv[at+1], "added_targets") {
				unfiltered++
			}
		}
	}
	if filtered == 0 || unfiltered == 0 {
		t.Fatalf("provisioning listed the bookmark %d times with the template that filters absent targets and %d with the one a jj before 0.48 reads, want both", filtered, unfiltered)
	}
	if whole, err := CheckedOut(context.Background(), run, working); err != nil || !whole {
		t.Errorf("CheckedOut of the provisioned workspace %s = %t, %v, want true", working.Dir, whole, err)
	}
}
