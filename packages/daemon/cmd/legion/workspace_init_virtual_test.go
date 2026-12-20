package main

import (
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/repocache"
	"github.com/sjawhar/legion/daemon/internal/vwsclient/vwstest"
	"github.com/sjawhar/legion/daemon/internal/vwsclient/vwsv1"
)

// `provision --virtual` asks vwsd for its state on the step clock (step vws-status); a sidecar
// that answers UNAVAILABLE gets the checkout at the issue volume's workspace, the virtual
// workspace's path a symlink to it, and the miss logged by the sidecar's reason, so the pod starts
// as a fallback. The control is the same volume provisioned without --virtual, which asks vwsd nothing
// and makes no virtual path.
func TestWorkspaceInitVirtualChecksOutWhenTheSidecarIsUnavailable(t *testing.T) {
	t.Parallel()
	for _, virtual := range []bool{true, false} {
		t.Run(map[bool]string{true: "--virtual", false: "control without --virtual"}[virtual], func(t *testing.T) {
			t.Parallel()
			v := newIssueVolume(t).withRemote(t, "main")
			cache, _ := v.narrowedCacheTarServer(t)
			v.provisionEnv()
			v.env[cacheURLEnv] = cache
			v.env[repocache.CacheTokenFileEnv] = writeCacheToken(t, cmdCacheToken)
			const reason = "mknod /dev/fuse: operation not permitted"
			vwsd := vwstest.Serve(t, func(*vwsv1.Request) *vwsv1.Envelope {
				return vwstest.Status(vwsv1.StatusResult_UNAVAILABLE, reason)
			})
			v.proc.vwsRun = vwsd.Run
			v.proc.virtualRoot = filepath.Join(t.TempDir(), "vws", "workspaces")
			link := filepath.Join(v.proc.virtualRoot, "acme", "widgets", "legion-42")
			args := v.args("LEGION-42")
			if virtual {
				args = append(args, "--virtual")
			}

			code, stdout, stderr := v.run(args)
			if code != 0 {
				t.Fatalf("exit %d, stderr %q", code, stderr)
			}
			lines := strings.Split(strings.TrimSpace(stdout), "\n")
			if last, want := lines[len(lines)-1], "workspace-init: "+v.workspace("LEGION-42")+" on legion/LEGION-42 from main"; last != want {
				t.Errorf("the last line is %q, want %q", last, want)
			}
			// A --virtual provision, its fallback checkout included, sets no file monitor; the
			// control, without --virtual, sets watchman's (workspace.UseWatchman).
			calls := v.jjCalls(t)
			if sets := slices.ContainsFunc(calls, func(call string) bool { return strings.Contains(call, "fsmonitor") }); sets == virtual {
				t.Errorf("the provision (--virtual %t) set the file monitor: %t; want it set only without --virtual. Its jj commands:\n%s", virtual, sets, strings.Join(calls, "\n"))
			}
			if !virtual {
				if len(vwsd.Requests()) != 0 || slices.ContainsFunc(lines, func(line string) bool { return strings.Contains(line, "vws-status") }) {
					t.Errorf("a provision without --virtual asked vwsd %v and logged %q", vwsd.Requests(), lines)
				}
				if _, err := os.Lstat(link); err == nil {
					t.Errorf("a provision without --virtual made %s", link)
				}
				return
			}
			// A step's line is written as the next step begins, so vws-status's comes once the
			// checkout begins its first.
			order := []string{
				"workspace-init: virtual workspace unavailable (" + reason + "); checking out",
				"workspace-init: step vws-status took ",
				"workspace-init: virtual-miss reason=" + reason,
			}
			at := 0
			for _, line := range lines {
				if at < len(order) && strings.HasPrefix(line, order[at]) {
					at++
				}
			}
			if at != len(order) {
				t.Errorf("stdout %q, want in order the lines beginning %q", stdout, order)
			}
			if requests := vwsd.Requests(); len(requests) != 1 || requests[0].GetStatus() == nil {
				t.Errorf("vwsd read %v, want one status request", requests)
			}
			if target, err := os.Readlink(link); err != nil || target != v.workspace("LEGION-42") {
				t.Errorf("the virtual workspace %s links to %q (%v), want the checkout %s", link, target, err, v.workspace("LEGION-42"))
			}
		})
	}
}

// `provision --virtual` reads the cache its address names, by the rule the vws sidecar's token
// follows (stockgit.IsGitServer): a git+https address is the git cache, which the fallback
// checkout fetches the default branch from with git, sending the provisioning token as Basic auth
// and never the repository cache's bearer, which no run here is told; https://HOST:PORT is the
// repository cache, whose stream (/tar, with its bearer) fills the checkout as before. The
// sidecar answers UNAVAILABLE, so each run is the checkout that reads the cache, and the git cache
// is served for every row: the repository cache's row reaches it never. An https address with a
// path, which the cluster admits for neither, is refused (TestWorkspaceInitRefusesBeforeTouchingTheVolume).
func TestWorkspaceInitVirtualReadsTheCacheItsAddressNames(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		store func(cache *fixturegit.GitCache) string
	}{
		{"git+https", func(cache *fixturegit.GitCache) string { return "git+" + cache.URL + "/acme/widgets" }},
		{"the repository cache", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := newIssueVolume(t).withRemote(t, "main")
			v.provisionEnv()
			cache := fixturegit.ServeGitCache(t, "ghs_test", map[string]string{winitRepo: v.env["WINIT_REMOTE"]})
			var store string
			if tc.store != nil {
				store = tc.store(cache)
				v.env[repocache.CacheCAFileEnv] = cache.CAFile
			} else {
				store, _ = v.narrowedCacheTarServer(t)
				v.env[repocache.CacheTokenFileEnv] = writeCacheToken(t, cmdCacheToken)
			}
			v.env[cacheURLEnv] = store
			vwsd := vwstest.Serve(t, func(*vwsv1.Request) *vwsv1.Envelope {
				return vwstest.Status(vwsv1.StatusResult_UNAVAILABLE, "mknod /dev/fuse: operation not permitted")
			})
			v.proc.vwsRun = vwsd.Run
			v.proc.virtualRoot = filepath.Join(t.TempDir(), "vws", "workspaces")

			code, stdout, stderr := v.run(append(v.args("LEGION-42"), "--virtual"))
			if code != 0 {
				t.Fatalf("exit %d, stderr %q, stdout %q", code, stderr, stdout)
			}
			lines := strings.Split(strings.TrimSpace(stdout), "\n")
			if last, want := lines[len(lines)-1], "workspace-init: "+v.workspace("LEGION-42")+" on legion/LEGION-42 from main"; last != want {
				t.Errorf("the last line is %q, want %q", last, want)
			}
			if tc.store == nil {
				if requests := cache.Requests(); len(requests) != 0 {
					t.Errorf("a provision from the repository cache asked the git cache %+v", requests)
				}
				if want := " bytes from the repository cache " + store + " in "; !strings.Contains(stdout, want) {
					t.Errorf("stdout %q, want the repository cache's line %q", stdout, want)
				}
				return
			}
			cache.Admitted(t, "/acme/widgets/")
			for _, request := range cache.Requests() {
				if path.Base(request.Path) == "healthz" || path.Base(request.Path) == "tar" || path.Base(request.Path) == "packs" {
					t.Errorf("the git cache was asked the repository cache's %s", request.Path)
				}
			}
			if want := " bytes from the git cache " + cache.URL + "/acme/widgets in "; !strings.Contains(stdout, want) {
				t.Errorf("stdout %q, want the git cache's line %q", stdout, want)
			}
		})
	}
}

// A refusal of the cache's address quotes it as the URL rule writes it (redact.URLCredentials),
// its user information, which can be a credential, withheld, whatever form the address has, with
// --virtual and without, before stderr's own URL rule sees it.
func TestACacheAddressRefusalWithholdsItsUserInformation(t *testing.T) {
	t.Parallel()
	repository := ghrepo.MustParse(winitRepo)
	for _, tc := range []struct {
		address string
		virtual bool
	}{
		{"git+https://x-access-token:secret@git-cache.example/acme/widgets", true},
		{"https://x-access-token:secret@git-cache.example/acme/widgets", true},
		{"http://x-access-token:secret@10.0.0.5:8418", false},
	} {
		inputs := provisionInput{repository: repository, cacheURL: tc.address}
		err := inputs.cacheInputs(workspaceProcess{}, tc.virtual)
		if err == nil || strings.Contains(err.Error(), "secret") || !strings.Contains(err.Error(), redact.URLCredentials(tc.address)) {
			t.Errorf("the refusal of %s (--virtual %v) = %v, want one that quotes the address as the URL rule writes it", strings.Replace(tc.address, "secret", "<secret>", 1), tc.virtual, err)
		}
	}
}
