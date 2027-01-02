package main

import (
	"errors"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fixturegit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/redact"
	"github.com/cybermonklabs/legion/packages/daemon/internal/vwsclient/vwstest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/vwsclient/vwsv1"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

func TestWorkspaceInitKeepsAReadyVirtualCheckoutWhenItsCreationRecordCannotBeRead(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("this test needs the worker's unprivileged user to witness permission denied")
	}
	v := newIssueVolume(t).withRemote(t, "main")
	v.provisionEnv()
	v.onGitCache(t)
	v.git(t, "--git-dir="+v.env["WINIT_REMOTE"], "config", "uploadpack.allowFilter", "true")
	vwsd := vwstest.Serve(t, func(request *vwsv1.Request) *vwsv1.Envelope {
		if request.GetStatus() != nil {
			return vwstest.Status(vwsv1.StatusResult_READY, "")
		}
		if mount := request.GetMount(); mount != nil {
			if err := os.MkdirAll(mount.GetWorkspacePath(), 0o755); err != nil {
				return vwstest.Failure(vwsv1.Error_INTERNAL, err.Error())
			}
			return vwstest.Mounted("fixture-ready")
		}
		return vwstest.Failure(vwsv1.Error_INVALID, "the fixture serves status and mount alone")
	})
	v.proc.vwsRun = vwsd.Run
	v.proc.virtualRoot = filepath.Join(t.TempDir(), "vws", "workspaces")
	dir := filepath.Join(v.proc.virtualRoot, "acme", "widgets", "legion-42")
	record := filepath.Join(dir, ".jj", "legion-created")
	args := append(v.args("LEGION-42"), "--virtual")
	if exit, stdout, stderr := v.run(args); exit != 0 {
		t.Fatalf("initial virtual init exit %d, stdout %q, stderr %q", exit, stdout, stderr)
	}
	metadata, err := os.Stat(filepath.Join(dir, ".jj"))
	if err != nil {
		t.Fatal(err)
	}
	localFile := filepath.Join(dir, "unpublished.txt")
	const localContents = "unpublished fixture work\n"
	if err := os.WriteFile(localFile, []byte(localContents), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(record)
	if err != nil || len(before) == 0 {
		t.Fatalf("the initial virtual init must register and record the checkout: %q, %v", before, err)
	}
	runGit := func(argv ...string) string {
		return v.git(t, slices.Concat([]string{"-C", v.clone(), "config", "--local"}, argv)...)
	}
	runGit("--unset", "legion.agentMaintenanceMigration")
	runGit("gc.auto", "0")
	runGit("maintenance.auto", "false")
	if err := os.Chmod(record, 0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := workspace.Created(dir); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("control: workspace's creation record is readable or failed for another reason: %v", err)
	}
	exit, stdout, stderr := v.run(args)
	t.Logf("workspace-init observed exit %d, stderr %q", exit, stderr)
	if exit != 3 || !strings.Contains(stderr, "permission denied") || !strings.Contains(stderr, record) {
		t.Errorf("ready virtual init exit %d, stderr %q, stdout %q, want the record permission failure with exit 3", exit, stderr, stdout)
	}
	if decision := runGit("--get", "legion.agentMaintenanceMigration"); decision != "complete" {
		t.Errorf("the clone must have completed migration before the later read failure, decision %q", decision)
	}
	if err := os.Chmod(record, 0o644); err != nil {
		t.Fatal(err)
	}
	if again, err := os.ReadFile(record); err != nil || string(again) != string(before) {
		t.Fatalf("the failed provision must keep the exact existing creation record: %q, %v", again, err)
	}
	if exit, stdout, stderr := v.run(args); exit != 0 {
		t.Fatalf("virtual init retry exit %d, stdout %q, stderr %q", exit, stdout, stderr)
	}
	for _, interrupted := range [][]byte{nil, before[:len(before)/2]} {
		if err := os.WriteFile(record, interrupted, 0o644); err != nil {
			t.Fatal(err)
		}
		exit, stdout, stderr := v.run(args)
		if exit != 0 {
			t.Fatalf("retry with a %d-byte interrupted creation record: exit %d, stdout %q, stderr %q", len(interrupted), exit, stdout, stderr)
		}
		if _, recorded, err := workspace.Created(dir); err != nil || !recorded {
			t.Fatalf("retry should write a valid creation record: present %v, error %v", recorded, err)
		}
		t.Logf("workspace-init repaired a %d-byte interrupted creation record at exit %d", len(interrupted), exit)
	}
	if after, err := os.Stat(filepath.Join(dir, ".jj")); err != nil || !os.SameFile(metadata, after) {
		t.Fatalf("retry replaced the registered workspace metadata: %v", err)
	}
	if after, err := os.ReadFile(localFile); err != nil || string(after) != localContents {
		t.Fatalf("retry did not preserve unpublished file contents: %q, %v", after, err)
	}
}

func (v *issueVolume) onGitCache(t *testing.T) *fixturegit.GitCache {
	t.Helper()
	cache := fixturegit.ServeGitCache(t, "ghs_test", map[string]string{winitRepo: v.env["WINIT_REMOTE"]})
	v.env[workspace.GitCacheURLVariable] = cache.URL + "/" + winitRepo
	v.env[workspace.GitCacheCAFileVariable] = cache.CAFile
	return cache
}

func writeGitCacheCA(t *testing.T) string {
	t.Helper()
	return fixturegit.ServeGitCache(t, "ghs_test", nil).CAFile
}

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

func TestWorkspaceInitHoldsTheGitCacheAddressToTheCharacterRule(t *testing.T) {
	t.Parallel()
	repository := ghrepo.MustParse(winitRepo)
	ca := writeGitCacheCA(t)
	for _, tc := range []struct {
		base string
		ok   bool
	}{
		{"https://git-cache.example.test", true},
		{"https://host:8443/mirror", true},
		{"https://git-cache.example:65535", true},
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
		{"https://git-cache.example:0/mirror", false},
		{"https://git-cache.example:65536/mirror", false},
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
		case !tc.ok && (err == nil || !strings.HasPrefix(err.Error(), workspace.GitCacheURLVariable+" ")):
			t.Errorf("the address %s of base %s: %v, want it refused as no git cache address", address, tc.base, err)
		}
	}
}
