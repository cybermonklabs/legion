package shim_test

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/modelfake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ompsessions"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testbin"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testport"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestAStoppedOhMyPiStoresItsLastTurnInASessionStoreThatAnswersLate(t *testing.T) {
	t.Parallel()
	const first, last = "the first answer", "the last answer before the stop"
	const late = 5300 * time.Millisecond
	omp := testbin.OMP(t)
	dsn, dsnFile := testdb.DSNFile(t, "legion_shim_exit_store")
	provider := modelfake.Start(t, modelfake.Options{})
	provider.Script(
		modelfake.Rule{Contains: []string{"Say the last one."}, Turn: modelfake.Turn{Text: last}},
		modelfake.Rule{Contains: []string{"Say the first one."}, Turn: modelfake.Turn{Text: first}},
	)
	dir := testbin.OMPDirForChild(t)
	home := filepath.Join(dir, "home")
	testbin.OMPHome(t, omp, home)
	testbin.WriteOMPFakeModel(t, home, provider.BaseURL(modelfake.Chat, ""), "")
	elsewhere := "http://" + testport.Refused(t)
	path := socketPath(t)
	daemon := listen(t, path)
	log := newSyncBuffer()
	running, stop := context.WithCancel(context.Background())
	exited := make(chan int, 1)
	var endedAt time.Time
	go func() {
		code, err := shim.Run(running, shim.Config{
			Network: "unix", Address: path, BootToken: bootToken, Log: log,
			Argv: []string{omp, "--mode", "rpc", "--model", testbin.OMPFakeModel, "--session-dir", filepath.Join(dir, "sessions"),
				"--no-skills", "--no-rules", "--no-context-files", "--no-lsp"},
			Env: slices.Concat(testbin.OMPEnviron(home), []string{"TMPDIR=" + dir, "PI_NO_TITLE=1",
				"HTTP_PROXY=" + elsewhere, "HTTPS_PROXY=" + elsewhere, "NO_PROXY=127.0.0.1",
				ompsessions.StorageVariable + "=" + ompsessions.SQLStorage, ompsessions.DSNFileVariable + "=" + dsnFile}),
		})
		if err != nil {
			t.Errorf("shim.Run: %v", err)
		}
		endedAt = time.Now()
		exited <- code
	}()
	ended := false
	t.Cleanup(func() {
		stop()
		if !ended {
			testwait.Receive(t, "the shim to exit", exited)
		}
	})

	ctx := testwait.Context(t)
	store, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close(context.Background()) })
	stored := func(text string) bool {
		var found bool
		if err := store.QueryRow(ctx, `SELECT EXISTS (SELECT FROM public.omp_session_files WHERE content LIKE $1)
			OR EXISTS (SELECT FROM public.omp_session_files_parts WHERE content LIKE $1)`, "%"+text+"%").Scan(&found); err != nil {
			t.Fatal(err)
		}
		return found
	}
	p := daemon.accept(t)
	p.expectHello(t)
	p.send(t, shimwire.HelloAck{})
	await := func(event string) {
		t.Helper()
		for {
			line, ok := p.readLine(t)
			if !ok {
				t.Fatalf("the shim closed the stream before Oh My Pi's %s; log:\n%s", event, log)
			}
			var head struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(line, &head) == nil && head.Type == event {
				return
			}
		}
	}
	await("ready")
	p.send(t, shimwire.Prompt{ID: "p1", DeliveryID: "d1", Message: "Say the first one."})
	await("agent_end")
	testwait.Eventually(t, "the first turn in the session store", func() bool { return stored(first) })

	if _, err := store.Exec(ctx, "BEGIN"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Exec(ctx, "LOCK TABLE public.omp_session_files, public.omp_session_files_parts IN EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	p.send(t, shimwire.Prompt{ID: "p2", DeliveryID: "d2", Message: "Say the last one."})
	await("agent_end")
	stop()
	log.await(t, "sending SIGTERM to the wrapped process", 1)
	signalled := time.Now()
	if _, err := store.PgConn().Exec(ctx, fmt.Sprintf("SELECT pg_sleep(%g); COMMIT", late.Seconds())).ReadAll(); err != nil {
		t.Fatal(err)
	}
	code := testwait.Receive(t, "the shim to exit", exited)
	ended = true
	if waited := endedAt.Sub(signalled); waited < late {
		t.Errorf("the shim exited %s after the SIGTERM, before the session store answered, so this test shows nothing", waited)
	}
	if want := 128 + int(syscall.SIGTERM); code != want || strings.Contains(log.String(), "killing it") {
		t.Errorf("Oh My Pi's exit gave the shim the status %d, want its own end on SIGTERM, %d; log:\n%s", code, want, log)
	}
	if !stored(last) {
		t.Errorf("the session store holds no %q after the stop; log:\n%s", last, log)
	}
}
