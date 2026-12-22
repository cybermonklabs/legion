package daemon

import (
	"sync"
	"testing"

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/githubrest"
)

// The boot's read of the pull requests the running issues link (readLinksAtBoot) counts its
// GitHub calls under boot_links, a read inside it that names a narrower kind (the name and default
// branch read, default_branch) under that kind, and none under githubrate.Other. A boot reads the
// links of every running issue in one bounded burst, so a restarted daemon's first minutes are that
// read.
func TestTheBootsLinkReadCountsUnderItsOwnKind(t *testing.T) {
	// Not parallel: it sets the REST client transport of the whole process (githubrest.SetTransport).
	github := newLinkedGitHub(t,
		linkedPull{repo: linkedDeploy, number: 86, branch: "fix/open", base: "main", head: "open-head", state: "open"},
		linkedPull{repo: linkedDeploy, number: 87, branch: "fix/merged", base: "main", head: "merged-head", state: "closed", merged: true})
	rig := newLinkedRig(t, isolatedOutboxPool(t), github)
	rig.seedWebhookIssue(t, 86, 87)
	counter := githubrate.NewCounter()
	var mu sync.Mutex
	kinds := map[string]int{}
	counter.SetRecorder(func(call githubrate.Call) {
		mu.Lock()
		defer mu.Unlock()
		kinds[call.Caller]++
	})
	githubrest.SetTransport(counter.Transport("", nil))
	t.Cleanup(func() { githubrest.SetTransport(nil) })

	if rig.w.readLinksAtBoot(t.Context()) == nil {
		t.Fatal("the boot read no issue's links")
	}
	mu.Lock()
	defer mu.Unlock()
	if kinds["boot_links"] == 0 {
		t.Fatalf("the boot's link read counted its calls under %v, want the pull request reads under boot_links", kinds)
	}
	for kind := range kinds {
		if kind != "boot_links" && kind != callerDefaultBranch {
			t.Fatalf("the boot's link read counted calls under %v, want each under boot_links or default_branch", kinds)
		}
	}
}
