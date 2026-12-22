package daemon

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAnOpenProductionLookRequiresOnlyItsReportPluginContract(t *testing.T) {
	t.Parallel()
	floor, ok := api.ContractNumber(20261127185859) // report-gives-its-look-id
	if !ok || floor >= api.DaemonAPIVersion() {
		t.Fatalf("the look report's contract must predate the daemon: floor %d found=%t, daemon %d", floor, ok, api.DaemonAPIVersion())
	}
	for _, source := range []string{"repaired at boot", "durable start row", "durable pending delivery"} {
		for _, contract := range []int{floor - 1, floor} {
			t.Run(fmt.Sprintf("%s/contract_%d", source, contract), func(t *testing.T) {
				r := newPauseDaemonRig(t, func(cfg *config.Config) {
					cfg.Runtime.Kubernetes.Plugins = &config.PluginsConfig{PiLegion: "9.7.0", PiEnvoy: "9.6.1"}
					cfg.WorkerWakesPerMinute = 0
				})
				root := r.root(r.issue(1), phase.Verifying)
				root.Status, root.DispatchStatus = "testing", "testing"
				old := r.running(root.Key, claim.RoleImplementer, supervise.StateIdle)
				old.PluginContract = contract
				r.seed(root, old)
				check := openCheck(root, "a1b2c3d4")
				check.Repo, check.OpenedGeneration = root.Repo, root.Generation
				const task = "the open production look's recorded task"
				switch source {
				case "repaired at boot":
					check.LookID = ""
				case "durable start row":
					r.enqueue(root.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: old.Role, Claim: old.Token,
						Generation: root.Generation, CheckLook: check.Looks, CheckOpenedAt: check.OpenedAt, LookID: check.LookID, Task: task})
				case "durable pending delivery":
					if err := r.st.PutDelivery(t.Context(), old.Token, supervise.Delivery{ID: "outbox:60", Task: task,
						Generation: root.Generation, CheckLook: supervise.CheckLook{Look: check.Looks, OpenedAt: check.OpenedAt},
						LookID: check.LookID, QueuedAt: r.dueNow()}); err != nil {
						t.Fatal(err)
					}
				}
				putProductionCheck(t, r.pool, r.records, check)
				r.boot()
				testwait.Eventually(t, "the open check's look task durably reaching its worker", func() bool {
					p := r.claim(old.Token).Pending
					return p != nil && p.CheckLook.Look == check.Looks && p.LookID != ""
				})
				r.machine(old.Token).Wait()
				current, found, err := r.st.ClaimOfProject(t.Context(), r.project, old.Token)
				if err != nil || !found || current.Pending == nil {
					t.Fatalf("read the look's pending work: claim found=%t, delivery=%+v, error=%v", found, current.Pending, err)
				}
				if source == "durable pending delivery" && current.Pending.ID != "outbox:60" {
					t.Fatalf("boot replaced the pending delivery with %s instead of keeping outbox:60", current.Pending.ID)
				}
				if current.Pending.MinPluginContract != floor {
					t.Fatalf("production look is owed without its report's plugin contract: need %d, recorded %d", floor, current.Pending.MinPluginContract)
				}
				if contract < floor {
					testwait.Eventually(t, "one replacement for the older look worker", func() bool { return len(r.rt.launchesOf(old.Token)) == 1 })
					launch := lastLaunch(t, r.rt.Runtime, old.Token)
					shim := r.dialShim(launch.BootToken)
					readyPluginFloorAttempt(t, r, old, launch.BootToken, launch.Generation, floor)
					if p := shim.prompt(); p.DeliveryID != current.Pending.ID || !strings.HasSuffix(p.Message, "\n\n"+current.Pending.Task) {
						t.Fatalf("replacement did not get the original look after its relaunch record: %+v", p)
					}
					return
				}
				shim := r.dialShim(pauseRigBootToken(old.Token))
				if p := shim.prompt(); p.DeliveryID != current.Pending.ID || p.Message != current.Pending.Task {
					t.Fatalf("the worker that supports look reports did not get its look directly: %+v", p)
				}
				if got := r.claim(old.Token); got.Generation != old.Generation || got.Locator == nil || got.Locator.Incarnation != old.Locator.Incarnation || len(r.rt.launchesOf(old.Token)) != 0 {
					t.Fatalf("the existing process at the report floor was replaced: %+v", got)
				}
			})
		}
	}
}
