package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testbin"
)

func TestEveryOhMyPiResumeOfAPodRunsInItsLaunchDirectory(t *testing.T) {
	t.Parallel()
	omp := testbin.OMP(t)
	for _, tc := range []struct {
		name       string
		launch     func(id, file string) launch
		words      func(id, file string) []string
		controlled bool
	}{
		{"a reviewer by the file",
			func(_, file string) launch {
				return launch{spec: runtime.SpawnSpec{Role: claim.RoleReviewer, ResumeSessionFile: file}}
			},
			func(_, file string) []string { return []string{"--resume=" + file} }, true},
		{"a tester by the file",
			func(_, file string) launch {
				return launch{spec: runtime.SpawnSpec{Role: claim.RoleTester, ResumeSessionFile: file}}
			},
			func(_, file string) []string { return []string{"--resume=" + file} }, false},
		{"a reviewer by the id Oh My Pi resolves",
			func(id, _ string) launch {
				return launch{spec: runtime.SpawnSpec{Role: claim.RoleReviewer, ResumeSession: id, ResumeByAgent: true}}
			},
			func(id, _ string) []string { return []string{"--resume=" + id} }, true},
		{"a reviewer by the id of a launch that trades",
			func(id, file string) launch {
				return launch{spec: runtime.SpawnSpec{Role: claim.RoleReviewer, ResumeSessionFile: file, ResumeSessionID: id}, omp: ompInputs{session: id, resume: true}}
			},
			func(id, _ string) []string { return []string{"--resume", id} }, true},
	} {
		controls := []bool{false}
		if tc.controlled {
			controls = append(controls, true)
		}
		for _, control := range controls {
			name := tc.name
			if control {
				name = tc.name + ", the control without --resume-in-cwd"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				o := newOmpResumeRig(t, omp)
				want := o.launchDir
				if control {
					want = o.recorded
				}
				id, file := o.save(t)
				args := o.argv(t, tc.launch(id, file))
				flagged := append(tc.words(id, file), "--resume-in-cwd")
				at := -1
				for i := 0; i+len(flagged) <= len(args); i++ {
					if slices.Equal(args[i:i+len(flagged)], flagged) {
						at = i
					}
				}
				if at < 0 {
					t.Fatalf("agentArgv %q does not follow %q with --resume-in-cwd", args, tc.words(id, file))
				}
				if control {
					args = slices.Delete(args, at+len(flagged)-1, at+len(flagged))
				}
				resumed := askOmp(t, args, o.launchDir, o.environ)
				if resumed.workingDir != want || resumed.procDir != want {
					t.Errorf("the resumed agent's bash ran in %q and /proc gives %q; want %s", resumed.workingDir, resumed.procDir, want)
				}
				if resumed.sessionID != id {
					t.Errorf("the resumed agent runs session %q; want the saved %s", resumed.sessionID, id)
				}
				if info, err := os.Stat(o.recorded); err != nil || !info.IsDir() {
					t.Errorf("the saved directory %s after the resume: %v; want it still there, or the case proves nothing of a directory that exists", o.recorded, err)
				}
			})
		}
	}
	for _, tc := range []struct {
		name string
		omp  ompInputs
	}{
		{"a fresh reviewer under an id the launch chose", ompInputs{session: "11111111-2222-4333-8444-999999999999"}},
		{"a fresh reviewer with no session word", ompInputs{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			o := newOmpResumeRig(t, omp)
			args := o.argv(t, launch{spec: runtime.SpawnSpec{Role: claim.RoleReviewer}, omp: tc.omp})
			if slices.Contains(args, "--resume-in-cwd") {
				t.Errorf("the fresh launch's agentArgv %q carries --resume-in-cwd; want none", args)
			}
			if fresh := askOmp(t, args, o.launchDir, o.environ); fresh.workingDir != o.launchDir || fresh.procDir != o.launchDir {
				t.Errorf("the fresh agent's bash ran in %q and /proc gives %q; want %s", fresh.workingDir, fresh.procDir, o.launchDir)
			}
		})
	}
}

type ompResumeRig struct {
	omp, dir, recorded, launchDir string
	environ                       []string
}

func newOmpResumeRig(t *testing.T, omp string) ompResumeRig {
	t.Helper()
	dir := t.TempDir()
	o := ompResumeRig{omp: omp, dir: dir, recorded: filepath.Join(dir, "recorded"), launchDir: filepath.Join(dir, "launch")}
	for _, path := range []string{o.recorded, o.launchDir} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	home := filepath.Join(dir, "home")
	testbin.OMPHome(t, omp, home)
	testbin.WriteOMPProfile(t, home,
		"providers:\n  operator:\n    baseUrl: http://127.0.0.1:9\n    auth: apiKey\n    api: anthropic-messages\n"+
			"    apiKey: unused\n    models:\n      - id: resume-test\n        name: Resume test\n",
		"modelRoles:\n  default: operator/resume-test\n")
	o.environ = testbin.OMPEnviron(home)
	return o
}

func (o ompResumeRig) argv(t *testing.T, l launch) []string {
	t.Helper()
	args := withPromptFile(t, l.agentArgv([]string{o.omp}), "Review the fixture.\n")
	for _, root := range []string{envoyPlugin, legionPlugin} {
		at := slices.Index(args, root)
		if at < 0 {
			t.Fatalf("agentArgv %q names no %s", args, root)
		}
		args[at] = filepath.Join(o.dir, "absent-"+filepath.Base(root))
	}
	return args
}

func (o ompResumeRig) save(t *testing.T) (id, file string) {
	t.Helper()
	id = "11111111-2222-4333-8444-000000000001"
	saved := askOmp(t, o.argv(t, launch{spec: runtime.SpawnSpec{Role: claim.RoleReviewer}, omp: ompInputs{session: id}}), o.recorded, o.environ)
	if saved.workingDir != o.recorded || saved.sessionID != id || saved.sessionFile == "" {
		t.Fatalf("the saving run answered %+v; want session %s saved in %s", saved, id, o.recorded)
	}
	return id, saved.sessionFile
}

type ompAnswer struct{ workingDir, procDir, sessionFile, sessionID string }

func askOmp(t *testing.T, argv []string, dir string, environ []string) ompAnswer {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = dir, environ
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	lines := bufio.NewScanner(out)
	lines.Buffer(nil, 16<<20)
	type answer struct {
		Type    string `json:"type"`
		ID      string `json:"id"`
		Success bool   `json:"success"`
		Error   string `json:"error"`
		Data    struct {
			WorkingDir  string `json:"workingDir"`
			SessionFile string `json:"sessionFile"`
			SessionID   string `json:"sessionId"`
		} `json:"data"`
	}
	ask := func(id, frame string) answer {
		t.Helper()
		if _, err := in.Write([]byte(frame + "\n")); err != nil {
			t.Fatal(err)
		}
		for lines.Scan() {
			var got answer
			if json.Unmarshal(lines.Bytes(), &got) == nil && got.Type == "response" && got.ID == id {
				if !got.Success {
					t.Fatalf("omp %q refused %s: %s\nstderr: %s", argv, frame, got.Error, stderr.String())
				}
				return got
			}
		}
		t.Fatalf("omp %q did not answer %s: %v\nstderr: %s", argv, frame, lines.Err(), stderr.String())
		return answer{}
	}
	var result ompAnswer
	result.workingDir = ask("b1", `{"type":"bash","id":"b1","command":"pwd -P"}`).Data.WorkingDir
	if result.procDir, err = os.Readlink(fmt.Sprintf("/proc/%d/cwd", cmd.Process.Pid)); err != nil {
		t.Fatal(err)
	}
	state := ask("s1", `{"type":"get_state","id":"s1"}`)
	result.sessionFile, result.sessionID = state.Data.SessionFile, state.Data.SessionID
	if err := in.Close(); err != nil {
		t.Fatal(err)
	}
	for lines.Scan() {
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("omp %q, its input closed: %v\nstderr: %s", argv, err, stderr.String())
	}
	return result
}
