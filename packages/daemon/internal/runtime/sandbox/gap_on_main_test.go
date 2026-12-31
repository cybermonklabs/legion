package sandbox

// CTL ONLY, not for merge: the scenario of part two's
// TestAWriteThatCommitsAfterTheHomeReadMeetsNoDeleteDecidedOnThatRead on main's own rig and code. Main's cleanup
// reads the home only for a Sandbox with a scoped volume, so the child here has one.

import (
	"strings"
	"sync"
	"testing"

	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"
)

func TestAWriteThatCommitsAfterTheHomeReadMeetsNoDeleteDecidedOnThatReadOnMain(t *testing.T) {
	t.Parallel()
	for _, end := range []string{"cleanup", "sweep"} {
		t.Run(end+", the child moves into a tree of its own", func(t *testing.T) {
			t.Parallel()
			c := newTreeCleanupRig(t, true)
			c.store.close(testTree)
			c.store.mu.Lock()
			c.store.homes[childIssue] = ""
			c.store.mu.Unlock()
			var mu sync.Mutex
			var deletedWhileKept []string
			c.dyn.PrependReactor("delete", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				if a.(k8stesting.DeleteAction).GetName() == c.child {
					c.store.mu.Lock()
					home := c.store.homes[childIssue]
					live := home != "" && !c.store.closed[home]
					c.store.mu.Unlock()
					if live {
						mu.Lock()
						deletedWhileKept = append(deletedWhileKept, "the child's home is live tree "+home)
						mu.Unlock()
					}
				}
				return false, nil, nil
			})
			written := false
			c.store.mu.Lock()
			c.store.homeReadOf = map[string]func(){childIssue: func() {
				c.store.mu.Lock()
				c.store.homes[childIssue] = childIssue
				c.store.mu.Unlock()
				mu.Lock()
				written = true
				mu.Unlock()
			}}
			c.store.mu.Unlock()
			var err error
			if end == "cleanup" {
				err = c.r.CleanupTree(c.ctx, testTree)
			} else {
				err = c.r.ReconcileOrphans(c.ctx, nil, 0)
			}
			if err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			defer mu.Unlock()
			if !written {
				t.Fatalf("the %s of tree %s read no home of the child, so the write never committed", end, testTree)
			}
			if len(deletedWhileKept) != 0 {
				t.Fatalf("the %s's delete of the child's Sandbox reached the API server after the write committed, while %s: the delete was decided on a read that no longer held, and takes the child's unpushed work",
					end, strings.Join(deletedWhileKept, "; "))
			}
		})
	}
}
