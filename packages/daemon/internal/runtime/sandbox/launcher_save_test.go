package sandbox

import (
	"bufio"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The daemon saves an issue's workspace through a launcher of its pod once no role's process runs
// there (Runtime.launcherWorkspaceSave), and asks only a launcher whose hello said it saves one: a
// pod whose launchers all read and none saves answers no saver, never a read taken for a save. The
// launcher is sent the save with origin's URL and the token, and its answer — the refs it pushed —
// comes back as the save, naming the pod; a launcher that refuses is a save that failed, which the
// caller keeps the slot counted for and asks again.
func TestOnlyALauncherThatSaysItSavesIsAskedToSaveAndItsAnswerIsTheSave(t *testing.T) {
	t.Parallel()
	const pushURL, token = "https://github.com/acme/widgets.git", "ghs_minted"
	saved := shimwire.SavedRef{Ref: "refs/heads/legion-saved/" + testTree + "/legion-208", Commit: strings.Repeat("a", 40)}
	for _, tc := range []struct {
		name    string
		saves   bool
		answer  shimwire.WorkspaceWorkResult
		refusal string
	}{
		{name: "a launcher that saves", saves: true,
			answer: shimwire.WorkspaceWorkResult{OK: true, Save: true, Head: strings.Repeat("b", 40), Saved: []shimwire.SavedRef{saved}}},
		{name: "a launcher that refuses the save", saves: true,
			answer: shimwire.WorkspaceWorkResult{Error: "git push: the remote refused"}, refusal: "the remote refused"},
		{name: "a launcher that reads and does not save", refusal: "no launcher of pod pod-a saves a workspace"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			launchers := testLaunchers()
			session := launchers.accept(claim.Token("legion-legion-legion-208-planner"), testTree, time.Time{},
				shimwire.LauncherHello{PodUID: "pod-a", LauncherID: "launcher", ReadsWorkspace: true, SavesWorkspace: tc.saves})
			server, peer := net.Pipe()
			t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
			go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
			if err := shimwire.NewWriter(peer).WriteFrame(shimwire.LauncherState{}); err != nil {
				t.Fatalf("write the launcher's state: %v", err)
			}
			testwait.Eventually(t, "pod-a's launcher ready", func() bool {
				reader, _ := launchers.podLaunchers(testTree, "pod-a")
				return reader != nil
			})
			asked := make(chan shimwire.WorkspaceWork, 1)
			if tc.saves {
				go func() {
					line, err := shimwire.NewReader(bufio.NewReader(peer)).ReadLine()
					if err != nil {
						close(asked)
						return
					}
					frame, _ := shimwire.Decode(line)
					request, _ := frame.(shimwire.WorkspaceWork)
					asked <- request
					result := tc.answer
					result.ID = request.ID
					_ = shimwire.NewWriter(peer).WriteFrame(result)
				}()
			}
			got, err := (&Runtime{launchers: launchers, slowCommandTimeout: testSlowCommandTimeout}).launcherWorkspaceSave(testwait.Context(t), testTree, "pod-a", pushURL, token, nil)
			if tc.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), tc.refusal) {
					t.Fatalf("the save = %+v, %v; want an error naming %q", got, err, tc.refusal)
				}
				return
			}
			if err != nil {
				t.Fatalf("the save through the launcher: %v", err)
			}
			request := <-asked
			if !request.Save || request.PushURL != pushURL || request.Token != token {
				t.Fatalf("the launcher was asked %+v, want a save to %s with the minted token", request, pushURL)
			}
			if got.PodUID != "pod-a" || len(got.Copies) != 1 || got.Copies[0].Ref != saved.Ref || got.Copies[0].Commit != saved.Commit {
				t.Fatalf("the save answered %+v, want pod-a and the launcher's one saved ref", got)
			}
		})
	}
}
