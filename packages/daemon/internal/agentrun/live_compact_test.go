package agentrun_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
)

func TestAJobEndsAroundACompactionOfCodex(t *testing.T) {
	install, gateway, tokenFile := os.Getenv("LEGION_TEST_CODEX_ACP"), os.Getenv("LEGION_TEST_MODEL_URL"), os.Getenv("LEGION_TEST_MODEL_TOKEN_FILE")
	if install == "" || gateway == "" || tokenFile == "" {
		t.Skip("no codex-acp and no model")
	}
	token, err := os.ReadFile(tokenFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, model := range []string{"gpt-5.4-nano", "gpt-6-luna"} {
		t.Run(model, func(t *testing.T) {
			t.Parallel()
			r := liveCodex(t, install, gateway, strings.TrimSpace(string(token)), cmp.Or(os.Getenv("LEGION_TEST_MODEL_ROUTE"), "openai")+"/"+model)
			for round := range 3 {
				t.Run(fmt.Sprintf("before, round %d", round+1), func(t *testing.T) { r.compactsAround(t, false, 0) })
				t.Run(fmt.Sprintf("during, round %d", round+1), func(t *testing.T) {
					r.compactsAround(t, true, time.Duration(100+400*round)*time.Millisecond)
				})
			}
		})
	}
}

func (r *liveRun) compactsAround(t *testing.T, during bool, after time.Duration) {
	free := func() bool { return r.daemon.last().Turn == "" }
	eventually(t, 2*time.Minute, "the turn of the round before did not end", free)
	before := len(r.daemon.ends())
	kept, gate := filepath.Join(r.dir, uuid.NewString()), filepath.Join(r.settings.Directory, uuid.NewString()+".go")
	file := filepath.Join(r.settings.Directory, uuid.NewString()+".txt")
	command := "until [ -e " + gate + " ]; do sleep 0.1; done; tee " + kept + " < /proc/sys/kernel/random/uuid"
	r.liveTurn(t, fmt.Sprintf("Call your tool exec_command once, with exactly the cmd `%s` and with yield_time_ms 1000. Add nothing to the cmd: "+
		"no `&`, no nohup, no disown and no redirection. The call returns while the command still runs, and that is right. Do not wait for it, "+
		"do not ask for its output, and never look for it in a file. When its output reaches you later, write exactly that output into the file %s "+
		"with one call of exec_command with yield_time_ms 30000, and then end your turn. Now end your turn at once.", command, file))
	eventually(t, 3*time.Minute, "the turn did not end", func() bool { return len(r.daemon.ends()) > before && free() })
	if !r.seen.command(command) {
		t.Fatal("the model did not leave the job running when its turn ended")
	}
	old := len(rowsOf(t, r.rig, r.opened))

	clock := func() string { return time.Now().UTC().Format("15:04:05.000") }
	open := func() {
		if err := os.WriteFile(gate, []byte("go"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	output := func() string { made, _ := os.ReadFile(kept); return strings.TrimSpace(string(made)) }
	ended := func() string {
		for deadline := time.Now().Add(time.Minute); output() == ""; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("the job did not end in a minute")
			}
		}
		return clock()
	}
	answer := make(chan string, 1)
	order := func() {
		for busy := 0; ; busy++ {
			asked := clock()
			got, err := r.daemon.orders().Compact(context.Background(), r.opened, "")
			if !errors.Is(err, agentrun.ErrBusy) {
				answer <- fmt.Sprintf("the compaction: asked %s after %d busy, answered %s: %+v, %v", asked, busy, clock(), got, err)
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	if during {
		go order()
		eventually(t, time.Minute, "the compaction did not begin", func() bool { return !free() })
		time.Sleep(after)
		open()
		t.Log("the job ended", ended())
	} else {
		open()
		t.Log("the job ended", ended())
		go order()
	}
	select {
	case got := <-answer:
		t.Log(got)
		if !strings.Contains(got, "Done:true") {
			t.Error("the compaction is not done")
		}
	case <-time.After(3 * time.Minute):
		t.Fatal("the compaction has no answer")
	}
	rows := func() []codexRow { return rowsOf(t, r.rig, r.opened)[old:] }
	eventually(t, 3*time.Minute, "the model did not get the job's output", func() bool { return len(given(rows(), output())) > 0 && free() })
	time.Sleep(15 * time.Second)
	eventually(t, 2*time.Minute, "a further turn did not end", free)
	r.marksOf(t, old)
	ends := r.daemon.ends()[before:]
	for _, end := range ends {
		t.Logf("the turn %s: %s", end.Turn, end.Reason)
	}
	if len(ends) != 3 {
		t.Errorf("%d turns, want 3: the one that started the job, the compaction, and one for the result", len(ends))
	}
	if got := given(rows(), output()); len(got) != 1 {
		t.Errorf("the model got the result %d times, want once: %+v", len(got), got)
	}
	wrote, _ := os.ReadFile(file)
	t.Logf("the agent wrote the result into its file: %v", strings.Contains(string(wrote), output()))
}

func (r *liveRun) marksOf(t *testing.T, old int) {
	t.Helper()
	found, _ := filepath.Glob(filepath.Join(r.dir, "codex/sessions/*/*/*/rollout-*-"+r.opened+".jsonl"))
	raw, err := os.ReadFile(found[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n")[old:] {
		var row struct {
			Timestamp, Type string
			Payload         struct{ Type, Role string }
		}
		if json.Unmarshal([]byte(line), &row) == nil && row.Payload.Type != "token_count" {
			t.Log("row", row.Timestamp[11:23], row.Type, row.Payload.Type, row.Payload.Role)
		}
	}
}
