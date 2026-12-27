package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const closeRecoveryChildEnv = "LEGION_CLOSE_RECOVERY_CHILD"

type closeRecoveryChildInput struct {
	DSN, Dispatch, Token, Project string
	Row                           int64
}

type closeRecoveryChildReport struct {
	PID   int
	Lease string
	Guard dispatch.ExactCloseGuard
}

func init() {
	if os.Getenv(closeRecoveryChildEnv) == "1" {
		if err := closeRecoveryChild(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		os.Exit(0)
	}
}

func closeRecoveryChild() error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var input closeRecoveryChildInput
	if err := json.NewDecoder(os.Stdin).Decode(&input); err != nil {
		return errors.New("read the close-recovery child fixture")
	}
	st, err := store.Open(ctx, input.DSN)
	if err != nil {
		return errors.New("open the disposable daemon database in the child")
	}
	defer st.Close()
	pool, records := st.Pool(), record.NewStore()
	pool.UseProject(input.Project)
	var row record.OutboxRow
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var claimed bool
		var err error
		row, claimed, err = records.ClaimRow(ctx, tx, input.Row, time.Now().UTC(), outboxLease)
		if err != nil || !claimed || row.LeaseToken == "" {
			return errors.New("claim the due close row in the child")
		}
		return nil
	}); err != nil {
		return errors.New("commit the child's lease")
	}
	worker := closeRecoveryWorker(pool, records, input.Dispatch, input.Token)
	var held *heldExactClose
	if err := worker.execute(ctx, row); !errors.As(err, &held) {
		return errors.New("the child's real outbox execute did not decode a held exact close")
	}
	report, gate := os.NewFile(3, "close-recovery-report"), os.NewFile(4, "close-recovery-stop")
	defer report.Close()
	defer gate.Close()
	if err := json.NewEncoder(report).Encode(closeRecoveryChildReport{
		PID: os.Getpid(), Lease: row.LeaseToken, Guard: held.wait.Guard,
	}); err != nil {
		return errors.New("report the decoded guard before settlement")
	}
	_, _ = io.Copy(io.Discard, gate)
	return errors.New("the child's stop gate closed before it was killed")
}

func stopCloseRecoveryChild(t *testing.T, pool *store.Pool, base, token string, row int64, guard dispatch.ExactCloseGuard) closeRecoveryChildReport {
	t.Helper()
	input, err := json.Marshal(closeRecoveryChildInput{DSN: pool.Config().ConnString(), Dispatch: base, Token: token, Project: pool.Project(), Row: row})
	if err != nil {
		t.Fatal("encode the disposable child fixture")
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	read, report, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	defer report.Close()
	gate, hold, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Close()
	defer hold.Close()
	cmd := exec.CommandContext(t.Context(), executable, "-test.run=^$")
	cmd.Env = []string{closeRecoveryChildEnv + "=1"}
	cmd.Stdin, cmd.ExtraFiles = bytes.NewReader(input), []*os.File{report, gate}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start the isolated close worker: %v", err)
	}
	reaped := false
	defer func() {
		if !reaped {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	_ = report.Close()
	_ = gate.Close()
	if err := read.SetReadDeadline(time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	var reached closeRecoveryChildReport
	if err := json.NewDecoder(read).Decode(&reached); err != nil {
		t.Fatalf("the isolated child did not report a decoded refusal: %v", err)
	}
	if reached.PID != cmd.Process.Pid || reached.PID == os.Getpid() || reached.Lease == "" || reached.Guard != guard {
		t.Fatal("the child did not report its own held guard and lease")
	}
	var current string
	var saved bool
	if err := pool.QueryRow(t.Context(), `select lease_token, payload ? 'exactClose' from outbox where id=$1`, row).Scan(&current, &saved); err != nil {
		t.Fatal(err)
	}
	if current != reached.Lease || saved {
		t.Fatal("the child decoded the refusal without the durable lease or had already saved the hold")
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatalf("kill the decoded child before settle: %v", err)
	}
	err = cmd.Wait()
	reaped = true
	var exited *exec.ExitError
	if !errors.As(err, &exited) {
		t.Fatalf("wait for the killed close worker: %v", err)
	}
	if status, ok := exited.ProcessState.Sys().(syscall.WaitStatus); !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
		t.Fatalf("the close worker did not exit by SIGKILL: %v", exited)
	}
	t.Logf("worker PID %d decoded the refusal for %s and was killed and reaped before settlement", reached.PID, guard.AskID)
	return reached
}
