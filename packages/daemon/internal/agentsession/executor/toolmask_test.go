package executor

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/toolwrap"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestToolwrapMasksRegisteredCredentialsBeforeSpooling(t *testing.T) {
	work := t.TempDir()
	spec := toolwrap.Spec{
		Session: uuid.New(), Call: "secret-output", Epoch: 1,
		Record: filepath.Join(work, "record"), Output: filepath.Join(work, "output"), Dir: work,
		Argv:      []string{"/bin/sh", "-c", `printf 'ok:%s' "$CRED"; printf '|%s|%s|%s|%s' "$B64" "$URL64" "$PERCENT" "$SHORT" >&2`},
		Env:       []string{"CRED=/>ab+cde?", "B64=Lz5hYitjZGU/", "URL64=Lz5hYitjZGU_", "PERCENT=%2f%3Eab%2bcde%3F", "SHORT=normal"},
		SecretEnv: []string{"CRED", "SHORT"},
	}
	_, got := runToolwrapCapture(t, spec, nil)
	const want = "ok:[redacted:CRED]|[redacted:CRED]|[redacted:CRED]|[redacted:CRED]|normal"
	if got != want {
		t.Fatalf("private spool = %q; want %q", got, want)
	}
}

func TestToolwrapPreservesDetachedOutputTail(t *testing.T) {
	testToolwrapDetachedCapture(t, "")
}

func TestToolwrapDiscardsDetachedOutputTailOnAbnormalCutoff(t *testing.T) {
	for _, ending := range []toolwrap.Ending{toolwrap.EndedCancelled, toolwrap.EndedTimeout} {
		t.Run(string(ending), func(t *testing.T) {
			testToolwrapDetachedCapture(t, ending)
		})
	}
}

func testToolwrapDetachedCapture(t *testing.T, ending toolwrap.Ending) {
	t.Helper()
	work := t.TempDir()
	spec := toolwrap.Spec{
		Session: uuid.New(), Call: "detached-output", Epoch: 1,
		Record: filepath.Join(work, "record"), Output: filepath.Join(work, "output"), Dir: work,
		Argv: []string{"/bin/sh", "-ec", `
			setsid /bin/sh -ec 'echo $$ > detached; exec sleep 10' &
			while [ ! -s detached ]; do sleep 0.01; done
			printf '%0128d' 0
			if [ -z "$ENDING" ]; then
				printf '|%s|ordinary tail\n' "$CRED"
				exit 0
			fi
			printf '|%s' "${CRED%-secret}"
			: > tail-ready
			exec sleep 10
		`},
		Env:       []string{"PATH=/usr/bin:/bin", "CRED=private-canary-secret", "ENDING=" + string(ending)},
		SecretEnv: []string{"CRED"},
	}
	if ending == toolwrap.EndedTimeout {
		spec.Deadline = 1000
	}
	var pid int
	var start uint64
	rec, got := runToolwrapCapture(t, spec, func(proc *os.Process) {
		testwait.Eventually(t, "detached pipe holder", func() bool {
			data, err := os.ReadFile(filepath.Join(work, "detached"))
			if err != nil {
				return false
			}
			pid, err = strconv.Atoi(strings.TrimSpace(string(data)))
			return err == nil && pid > 0
		})
		var live bool
		start, live = toolwrap.StartTime(pid)
		if !live {
			t.Fatal("the detached pipe holder exited before the cutoff")
		}
		t.Cleanup(func() { _ = toolwrap.SignalKnown(pid, start, syscall.SIGKILL) })
		if ending != "" {
			testwait.Eventually(t, "partial credential to reach the pipe before cutoff", func() bool {
				_, err := os.Stat(filepath.Join(work, "tail-ready"))
				return err == nil
			})
		}
		if ending == toolwrap.EndedCancelled {
			if err := proc.Signal(syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
		}
	})
	if !toolwrap.Alive(pid, start) {
		t.Fatal("the detached pipe holder did not outlive capture")
	}
	if rec.Ended != ending || rec.OutputIncomplete != (ending != "") {
		t.Fatalf("ended = %q, output incomplete = %v; want %q, %v", rec.Ended, rec.OutputIncomplete, ending, ending != "")
	}
	if ending == "" {
		want := strings.Repeat("0", 128) + "|[redacted:CRED]|ordinary tail\n"
		if got != want {
			t.Fatalf("private spool = %q; want %q", got, want)
		}
	} else if want := strings.Repeat("0", 128) + "|"; got != want {
		t.Fatalf("private spool = %q; want %q: every ordinary byte, without the partial credential", got, want)
	}
}

// TestToolwrapDropsACredentialCutAtTheDrain: the leader prints part of a credential and exits; a
// detached process prints the rest after the drain deadline. The spool keeps no part of it.
func TestToolwrapDropsACredentialCutAtTheDrain(t *testing.T) {
	work := t.TempDir()
	spec := toolwrap.Spec{
		Session: uuid.New(), Call: "cut-credential", Epoch: 1,
		Record: filepath.Join(work, "record"), Output: filepath.Join(work, "output"), Dir: work,
		Argv: []string{"/bin/sh", "-ec", `
			setsid /bin/sh -ec 'echo $$ > detached; sleep 0.5; printf "%s end\n" "${CRED#private-canary}"; exec sleep 10' &
			while [ ! -s detached ]; do sleep 0.01; done
			printf 'token=%s' "${CRED%-secret}"
		`},
		Env:       []string{"PATH=/usr/bin:/bin", "CRED=private-canary-secret"},
		SecretEnv: []string{"CRED"},
	}
	rec, got := runToolwrapCapture(t, spec, nil)
	if data, err := os.ReadFile(filepath.Join(work, "detached")); err == nil {
		if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
			if start, live := toolwrap.StartTime(pid); live {
				t.Cleanup(func() { _ = toolwrap.SignalKnown(pid, start, syscall.SIGKILL) })
			}
		}
	}
	if rec.Ended != "" || rec.OutputIncomplete || got != "token=" {
		t.Fatalf("ended %q, output incomplete %v, private spool %q; want a normal end and %q", rec.Ended, rec.OutputIncomplete, got, "token=")
	}
}

func runToolwrapCapture(t *testing.T, spec toolwrap.Spec, afterRelease func(*os.Process)) (*toolwrap.Record, string) {
	t.Helper()
	cmd := exec.CommandContext(testwait.Context(t), toolwrapBin)
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	answers, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Wait()
	defer in.Close()
	if err := json.NewEncoder(in).Encode(spec); err != nil {
		t.Fatal(err)
	}
	replies := json.NewDecoder(answers)
	var ready toolwrap.Ready
	if err := replies.Decode(&ready); err != nil || ready.PID <= 0 || ready.Error != "" {
		t.Fatalf("ready: %+v, %v", ready, err)
	}
	if _, err := in.Write([]byte(toolwrap.GoLine)); err != nil {
		t.Fatal(err)
	}
	var running toolwrap.Ready
	if err := replies.Decode(&running); err != nil || !running.Running {
		t.Fatalf("running: %+v, %v", running, err)
	}
	if afterRelease != nil {
		afterRelease(cmd.Process)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	rec, err := toolwrap.ReadRecord(spec.Record)
	if err != nil || rec == nil || rec.State != toolwrap.StateExited {
		t.Fatalf("final record: %+v, %v", rec, err)
	}
	got, err := os.ReadFile(spec.Output)
	if err != nil {
		t.Fatal(err)
	}
	return rec, string(got)
}

func TestMaskedOutputReachesChunksAndModelPreview(t *testing.T) {
	r := newRig(t)
	const call, value, marker = "masked", "internal-canary-+/", "[redacted:CRED]"
	run := r.command(call, shellArgs{Command: `
		printf '%065533d' 0
		printf '%s' "${CRED%??}"
		printf '+/' >&2
		printf '|safe-end'
	`})
	run.Env["CRED"] = value
	run.SecretEnv = []string{"CRED"}
	ctx := testwait.Context(t)
	if err := r.e.Run(ctx, run); err != nil {
		t.Fatal(err)
	}
	res := r.result(call)
	if !strings.Contains(text(res), marker+"|safe-end") || strings.Contains(text(res), value) {
		t.Fatalf("model preview did not mask the credential")
	}
	if res.OutputRef == nil || res.OutputRef.To < 2 {
		t.Fatalf("the witness did not cross a persisted chunk boundary: %+v", res.OutputRef)
	}
	chunks, err := r.log.Chunks(ctx, r.sid, call, res.OutputRef.From, res.OutputRef.To)
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Repeat("0", 65533) + marker + "|safe-end"
	if string(chunks) != want {
		t.Fatalf("persisted output = %d bytes, want %d bytes with one marker in place of the credential", len(chunks), len(want))
	}
}
