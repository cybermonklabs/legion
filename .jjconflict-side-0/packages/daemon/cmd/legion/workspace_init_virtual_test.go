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
	"github.com/sjawhar/legion/daemon/internal/vwsclient/vwstest"
	"github.com/sjawhar/legion/daemon/internal/vwsclient/vwsv1"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// onGitCache serves the volume's remote as a git cache (fixturegit.ServeGitCache), which admits
// the provisioning token alone, and points the volume's environment at it as a virtual pod's
// launch does: its repository's address there (workspace.GitCacheURLVariable) and the file of its
// CA (workspace.GitCacheCAFileVariable).
func (v *issueVolume) onGitCache(t *testing.T) *fixturegit.GitCache {
	t.Helper()
	cache := fixturegit.ServeGitCache(t, "ghs_test", map[string]string{winitRepo: v.env["WINIT_REMOTE"]})
	v.env[workspace.GitCacheURLVariable] = cache.URL + "/" + winitRepo
	v.env[workspace.GitCacheCAFileVariable] = cache.CAFile
	return cache
}

// writeGitCacheCA writes a git cache's CA, the certificate of a fake git cache, to a file of its
// own and answers the file.
func writeGitCacheCA(t *testing.T) string {
	t.Helper()
	return fixturegit.ServeGitCache(t, "ghs_test", nil).CAFile
}

// `provision --virtual` asks vwsd for its state on the step clock (step vws-status); a sidecar
// that answers UNAVAILABLE gets the checkout at the issue volume's workspace, filled from the git
// cache, the virtual workspace's path a symlink to it, and the miss logged by the sidecar's reason,
// so the pod starts as a fallback. The control is the same volume provisioned without --virtual,
// which asks vwsd nothing and makes no virtual path.
func TestWorkspaceInitVirtualChecksOutWhenTheSidecarIsUnavailable(t *testing.T) {
	t.Parallel()
	for _, virtual := range []bool{true, false} {
		t.Run(map[bool]string{true: "--virtual", false: "control without --virtual"}[virtual], func(t *testing.T) {
			t.Parallel()
			v := newIssueVolume(t).withRemote(t, "main")
			v.provisionEnv()
			if virtual {
				v.onGitCache(t)
			}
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

// `provision --virtual` reads the git cache at the address its launch names
// (workspace.GitCacheURLVariable): the fallback checkout fetches the default branch from it with
// git, sending the provisioning token as Basic auth, which the cache admits alone, and trusting the
// CA the launch names. The cache is asked nothing but git's smart HTTP protocol under the
// repository's path, no repository cache's /healthz, /tar or /packs. The sidecar answers
// UNAVAILABLE, so the run is the checkout that reads the cache.
func TestWorkspaceInitVirtualReadsTheGitCache(t *testing.T) {
	t.Parallel()
	v := newIssueVolume(t).withRemote(t, "main")
	v.provisionEnv()
	cache := v.onGitCache(t)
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
	cache.Admitted(t, "/acme/widgets/")
	for _, request := range cache.Requests() {
		if path.Base(request.Path) == "healthz" || path.Base(request.Path) == "tar" || path.Base(request.Path) == "packs" {
			t.Errorf("the git cache was asked the repository cache's %s", request.Path)
		}
	}
	if want := " bytes from the git cache " + cache.URL + "/acme/widgets in "; !strings.Contains(stdout, want) {
		t.Errorf("stdout %q, want the git cache's line %q", stdout, want)
	}
}

// A refusal of a cache's address quotes it as the URL rule writes it (redact.URLCredentials), its
// user information, which can be a credential, withheld: the git cache's with --virtual and the
// repository cache's without, before stderr's own URL rule sees it.
func TestACacheAddressRefusalWithholdsItsUserInformation(t *testing.T) {
	t.Parallel()
	repository := ghrepo.MustParse(winitRepo)
	for _, tc := range []struct {
		address string
		virtual bool
	}{
		{"https://x-access-token:secret@git-cache.example/acme/widgets", true},
		{"https://x-access-token:secret@10.0.0.5:8418", false},
	} {
		inputs := provisionInput{repository: repository}
		ws := workspaceProcess{}
		if tc.virtual {
			ws.environ = []string{workspace.GitCacheURLVariable + "=" + tc.address}
		} else {
			inputs.cacheURL = tc.address
		}
		err := inputs.cacheInputs(ws, tc.virtual)
		if err == nil || strings.Contains(err.Error(), "secret") || !strings.Contains(err.Error(), redact.URLCredentials(tc.address)) {
			t.Errorf("the refusal of %s (--virtual %v) = %v, want one that quotes the address as the URL rule writes it", strings.Replace(tc.address, "secret", "<secret>", 1), tc.virtual, err)
		}
	}
}

// workspace-init takes the address a virtual pod's launch derives from each git_cache base the
// character rule takes (config.GitCacheAddress), the base with /<owner>/<repo> appended as the
// runtime appends it, and refuses it for each other base, before it reads the CA. The bases are
// the loader's table's (internal/config's gitCacheBases) but for a trailing '/', which the runtime
// trims; the controls are the cluster's own git-cache-serving address and a base with a port and a
// path.
func TestWorkspaceInitHoldsTheGitCacheAddressToTheCharacterRule(t *testing.T) {
	t.Parallel()
	repository := ghrepo.MustParse(winitRepo)
	ca := writeGitCacheCA(t)
	for _, tc := range []struct {
		base string
		ok   bool
	}{
		{"https://git-cache-serving.git-cache.svc.cluster.local", true},
		{"https://host:8443/mirror", true},
		{"https://GIT-CACHE.example/Mirror_1.2~x", true},
		{"HTTPS://git-cache.example/mirror", false},
		{"HtTpS://git-cache.example/mirror", false},
		{"https://git-cache.example/%23", false},
		{"https://git-cache.example/mirror%23", false},
		{"https://git-cache.example/a%20b", false},
		{"https://git-cache.example/%C3%A9", false},
		{"https://git-cache.example/%6dirror", false},
		{"https://git-cache.example#", false},
		{"https://git-cache.example/mirror#", false},
		{"https://git-cache.example?", false},
		{"https://git-cache.example/mirror?", false},
		{"https://user@git-cache.example/mirror", false},
		{"https://git-cache.example//mirror", false},
		{"https://git-cache.example:/mirror", false},
		{"https://git-cache_example/mirror", false},
		{"http://git-cache.example", false},
		{"https://git-cache.example?x=1", false},
	} {
		address := strings.TrimSuffix(tc.base, "/") + "/" + winitRepo
		inputs := provisionInput{repository: repository}
		ws := workspaceProcess{environ: []string{workspace.GitCacheURLVariable + "=" + address, workspace.GitCacheCAFileVariable + "=" + ca}}
		err := inputs.cacheInputs(ws, true)
		switch {
		case tc.ok && (err != nil || inputs.gitCache.URL != address):
			t.Errorf("the address %s of base %s: %v (kept %q), want it taken as written", address, tc.base, err, inputs.gitCache.URL)
		case !tc.ok && (err == nil || !strings.Contains(err.Error(), "is not the address of "+winitRepo+" on a git cache")):
			t.Errorf("the address %s of base %s: %v, want it refused as no git cache address", address, tc.base, err)
		}
	}
}
