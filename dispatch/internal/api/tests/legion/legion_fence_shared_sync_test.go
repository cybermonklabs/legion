//go:build testhooks

package legion_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/testkit/githubtest"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

// TestASyncThatADeposedDaemonStartedAnswersNoOtherCaller starts a sync of FENCEA's source as the
// daemon of FENCEB, a private project, and holds it before the run reads the branch's head, so that
// each caller who asks meanwhile would take the run's answer. FENCEB's fence rises above that
// daemon's epoch. The callers wait for the held run, or ask while it runs and look for it once it
// has ended. The refused run stores nothing of what it read: the next run is held before it reads
// GitHub, and the database is as it was before the first, but for the mark and the claim that each
// run writes on the source before it reads GitHub. Each caller gets the answer of its own epoch, and
// no caller but FENCEB's daemons reads of FENCEB.
func TestASyncThatADeposedDaemonStartedAnswersNoOtherCaller(t *testing.T) {
	t.Parallel()
	const repo, stranger = "legion/arch", "bob"
	for _, route := range []struct {
		name, path string
		body       any
	}{
		{"v1", apitest.SourceSyncPath(fenceTestProject, repo), nil},
		{"v2", "/api/v2/projects/" + fenceTestProject + "/architecture-syncs", map[string]any{"repos": []string{repo}}},
	} {
		for _, shared := range []struct {
			name  string
			ended bool
		}{{"joined while it runs", false}, {"looked up once it ended", true}} {
			t.Run(route.name+"/"+shared.name, func(t *testing.T) {
				t.Parallel()
				fake, installation := apitest.TwoSourceFake(), &fenceBarrier{}
				github, serving := fake.Handler(t), testserver.ArchitectureAppOptions(t, fake)
				serving.GithubAPIBase = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
					if strings.HasSuffix(r.URL.Path, "/"+repo+"/installation") {
						installation.pass()
					}
					github.ServeHTTP(w, r)
				}})
				rig := newFenceRigOn(t, serving)
				testserver.PutSource(t, rig.Handler, fenceTestProject, repo, "main")
				rig.makePrivate(t, fenceOtherProject)
				requireFenceAnswer(t, "the raise to 2", rig.Serve(rig.raiseBy(t, fenceOtherProject, 2)), fenceOtherProject, 2)
				requireFenceAnswer(t, "the source's project's raise to 5", rig.Serve(rig.raiseBy(t, fenceTestProject, 5)), fenceTestProject, 5)

				var stamped, taken atomic.Int32
				lookAgain, releaseCallers := apitest.HeldUntilReleased(t)
				rig.Deps.Architecture.AfterFlightTakenForTest(func() { taken.Add(1) })
				rig.Deps.Architecture.AfterCalledAtForTest(func() {
					if stamped.Add(1) > 1 && shared.ended {
						<-lookAgain
					}
				})
				before := storedApartFromReadClaims(t, rig)
				reached, release := installation.arm(t)
				starter := rig.sent(rig.daemonWriteOf(t, fenceOtherProject, http.MethodPost, route.path, 2, route.body))
				testwait.UntilBeforeAnswer(t, "the starter's run looks up its installation", "the starter", starter, func() (bool, bool) {
					select {
					case <-reached:
						return true, true
					default:
						return false, false
					}
				})
				requireFenceAnswer(t, "the raise to 3 while the run is held", rig.Serve(rig.raiseBy(t, fenceOtherProject, 3)), fenceOtherProject, 3)

				callers := []struct {
					name     string
					reads    bool
					answered <-chan *httptest.ResponseRecorder
				}{
					{"the new leader", true, rig.sent(rig.daemonWriteOf(t, fenceOtherProject, http.MethodPost, route.path, 3, route.body))},
					{"the daemon of the source's project", false, rig.sent(rig.daemonWrite(t, http.MethodPost, route.path, 5, route.body))},
					{"a person who may not read the starter's project", false, rig.sent(apitest.NewDispatchRequest(t, http.MethodPost, route.path, route.body, stranger))},
				}
				waiting := &taken
				if shared.ended {
					waiting = &stamped
				}
				testwait.Until(t, "every later caller to wait", func() (int32, bool) {
					held := waiting.Load()
					return held, held >= int32(len(callers)+1)
				})
				nextReached, releaseNext := installation.arm(t)
				release()

				refused := testwait.Receive(t, "the starter's answer", starter)
				if refused.Code != http.StatusConflict || apitest.DecodeBody[apitest.RefusalAnswer](t, refused).Code != contracts.StaleEpochCode {
					t.Errorf("the deposed daemon that started the run was answered %d %s, want 409 %s", refused.Code, refused.Body, contracts.StaleEpochCode)
				}
				releaseCallers()
				followed := testwait.Until(t, "the next run to look up its installation, or every caller's answer", func() (bool, bool) {
					select {
					case <-nextReached:
						return true, true
					default:
					}
					for _, caller := range callers {
						if len(caller.answered) == 0 {
							return false, false
						}
					}
					return false, true
				})
				if followed {
					apitest.AssertUnchanged(t, "the refused run", before, storedApartFromReadClaims(t, rig))
				} else {
					t.Error("no run of a later caller followed the refused one")
				}
				releaseNext()
				for _, caller := range callers {
					answer := testwait.Receive(t, caller.name+"'s answer", caller.answered)
					if answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), apitest.ShaArch) {
						t.Errorf("%s was answered %d %s, want 200 and the source at commit %s", caller.name, answer.Code, answer.Body, apitest.ShaArch)
					}
					if strings.Contains(answer.Body.String(), "epoch") {
						t.Errorf("%s reads of another caller's epoch in its answer %s", caller.name, answer.Body)
					}
					if !caller.reads && strings.Contains(answer.Body.String(), fenceOtherProject) {
						t.Errorf("%s reads of %s in its answer %s", caller.name, fenceOtherProject, answer.Body)
					}
				}
				for _, source := range apitest.ListSources(t, rig.Handler, fenceTestProject) {
					if source.LastError != nil || source.LastCommit == nil || *source.LastCommit != apitest.ShaArch || source.Components == 0 {
						t.Errorf("the source is stored as %s, want commit %s with its components and no error", source, apitest.ShaArch)
					}
				}
				if events := architectureEvents(t, rig); events != 1 {
					t.Errorf("the runs stored %d architecture events, want the one of the first run that was not refused", events)
				}
			})
		}
	}
}

func storedApartFromFences(t *testing.T, rig *fenceRig) map[string]string {
	t.Helper()
	stored := apitest.DatabaseFingerprint(t, rig.Database)
	delete(stored, "dpop_proofs")
	delete(stored, "legion_fences")
	return stored
}

func storedApartFromReadClaims(t *testing.T, rig *fenceRig) map[string]string {
	t.Helper()
	stored := storedApartFromFences(t, rig)
	stored["architecture_sources"] = apitest.StoredText(t, rig.Database, "the architecture sources apart from their marks and claims", `
		select jsonb_agg(to_jsonb(s) - array['read_owed_at', 'read_marks', 'read_claim', 'read_claim_until'] order by project_key, id)::text
		from architecture_sources s`)
	return stored
}

func architectureEvents(t *testing.T, rig *fenceRig) int64 {
	t.Helper()
	return apitest.CountRows(t, rig.Database, `select count(*) from events where type like 'architecture.sync%'`)
}
