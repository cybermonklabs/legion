package launcher

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/vwsclient"
	"github.com/sjawhar/legion/daemon/internal/vwsclient/vwstest"
	"github.com/sjawhar/legion/daemon/internal/vwsclient/vwsv1"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestAuxiliaryWorktreeBrokerBoundsRequests(t *testing.T) {
	root := t.TempDir()
	repo, err := ghrepo.Parse("fixture repository", "example/project")
	if err != nil {
		t.Fatal(err)
	}
	primary, err := workspace.LocationIn(filepath.Join(root, "workspaces"), root, repo, "TEST-1")
	if err != nil {
		t.Fatal(err)
	}
	var mounted []*vwsv1.MountStatus
	server := vwstest.Serve(t, func(req *vwsv1.Request) *vwsv1.Envelope {
		if mount := req.GetMount(); mount != nil {
			mounted = append(mounted, &vwsv1.MountStatus{WorkspacePath: mount.GetWorkspacePath(), CommitId: mount.GetCommitId()})
			return vwstest.Mounted("fixture")
		}
		if unmount := req.GetUnmount(); unmount != nil {
			mounted = slices.DeleteFunc(mounted, func(row *vwsv1.MountStatus) bool { return row.GetWorkspacePath() == unmount.GetWorkspacePath() })
			return vwstest.Response(&vwsv1.Response{Member: &vwsv1.Response_Unmount{Unmount: &vwsv1.UnmountResult{}}})
		}
		return vwstest.Response(&vwsv1.Response{Member: &vwsv1.Response_Status{Status: &vwsv1.StatusResult{State: vwsv1.StatusResult_READY, Mounts: mounted}}})
	})
	dirty := true
	broker := worktreeBroker{
		primary: primary, dir: root, vws: vwsclient.New(server.Run),
		clean: func(context.Context, workspace.GitWorktreeRecord) (bool, error) { return !dirty, nil },
	}
	post := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)).WithContext(t.Context())
		w := httptest.NewRecorder()
		broker.ServeHTTP(w, r)
		return w
	}
	commit := strings.Repeat("a", 40)
	for _, body := range []string{
		`{"operation":"add","commit":"HEAD","alias":"/requested"}`,
		`{"operation":"add","commit":"` + commit + `","alias":"/requested","path":"` + primary.Dir + `"}`,
		`{"operation":"remove","id":"` + primary.Dir + `"}`,
	} {
		if w := post(body); w.Code < 400 {
			t.Fatalf("invalid request %s answered %d: %s", body, w.Code, w.Body)
		}
	}
	if got := len(server.Requests()); got != 0 {
		t.Fatalf("invalid requests reached vwsd %d times", got)
	}
	var first workspace.GitWorktreeRecord
	for i := range maxVirtualGitWorktrees {
		alias := filepath.Join(root, string(rune('a'+i)))
		w := post(`{"operation":"add","commit":"` + commit + `","alias":"` + alias + `"}`)
		row := decodeWorktreeTestReply(t, w)
		if w.Code != http.StatusOK || len(row.Trees) != 1 {
			t.Fatalf("add %s answered %d: %s", alias, w.Code, w.Body)
		}
		added := row.Trees[0]
		if added.Alias != alias || added.Mount == alias || added.Mount == primary.Dir || filepath.Dir(added.Mount) != filepath.Dir(primary.Dir) {
			t.Fatalf("broker allocated %+v for %s beside %s", added, alias, primary.Dir)
		}
		if i == 0 {
			first = added
		}
	}
	over := `{"operation":"add","commit":"` + commit + `","alias":"/overflow"}`
	assertCap := func() {
		t.Helper()
		if w := post(over); w.Code != http.StatusConflict {
			t.Fatalf("cap request returned %d: %s", w.Code, w.Body)
		}
	}
	assertCap()
	held, err := broker.load()
	if err != nil {
		t.Fatal(err)
	}
	if err := broker.save(held[:1]); err != nil {
		t.Fatal(err)
	}
	assertCap()
	remove := `{"operation":"remove","id":"` + first.ID + `"}`
	observed := len(server.Requests())
	if w := post(remove); w.Code < 400 || len(server.Requests()) != observed+1 || server.Requests()[observed].GetStatus() == nil {
		t.Fatalf("dirty remove returned %d, want only a vwsd status read", w.Code)
	}
	dirty = false
	if w := post(remove); w.Code != http.StatusOK {
		t.Fatalf("clean remove returned %d: %s", w.Code, w.Body)
	}
	reqs := server.Requests()
	if len(reqs) != observed+3 || reqs[len(reqs)-1].GetUnmount().GetWorkspacePath() != first.Mount {
		t.Fatalf("clean release did not unmount exactly %q: %v", first.Mount, reqs)
	}
}

func decodeWorktreeTestReply(t *testing.T, response *httptest.ResponseRecorder) workspace.GitWorktreeReply {
	t.Helper()
	var reply workspace.GitWorktreeReply
	if err := json.Unmarshal(response.Body.Bytes(), &reply); err != nil {
		t.Fatalf("read worktree response: %v: %s", err, response.Body)
	}
	return reply
}
