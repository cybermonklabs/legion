package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAScheduledArchitecturePassEndsAndFreesItsLeaseWhileStandardErrorIsHeld(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	github := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(github.Close)
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatalf("make Dispatch's standard-error pipe: %v", err)
	}
	t.Cleanup(func() { _ = read.Close() })
	filler, err := syscall.Open(fmt.Sprintf("/proc/self/fd/%d", write.Fd()), syscall.O_WRONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		_ = write.Close()
		t.Fatalf("open Dispatch's standard-error pipe to fill it: %v", err)
	}
	t.Cleanup(func() { _ = syscall.Close(filler) })
	env := githubAppEnv(t, github.URL)
	env["DISPATCH_TEST_LEASE_INTERVAL"] = "2s"
	p := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: env, Stderr: write})
	copied := copyStandardError(p, read)
	p.waitHealthy(t)

	if err := read.SetReadDeadline(time.Now()); err != nil {
		t.Fatalf("stop reading Dispatch's standard error: %v", err)
	}
	testwait.Receive(t, "the last read of Dispatch's standard error before the hold", copied)
	fillPipe(t, filler)
	held := time.Now()
	reading := testwait.ReadingContext(t)
	testwait.Until(t, "an architecture pass due after standard error was held to end and free its lease", func() (string, bool) {
		var recorded bool
		if err := database.Pool.QueryRow(reading, `select exists (
			select from duty_passes where lease = 'architecture-import' and boundary > $1)`, held).Scan(&recorded); err != nil {
			t.Fatalf("read the architecture pass's record: %v", err)
		}
		leased, err := duty.LeaseHeld(reading, database.Pool, "architecture-import")
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("pass recorded=%t, lease held=%t", recorded, leased), recorded && !leased
	})
	if took := fillPipe(t, filler); took != 0 {
		t.Fatalf("Dispatch's standard error took %d more bytes by the pass's end, want it held throughout", took)
	}
	released := time.Now()

	if err := read.SetReadDeadline(time.Time{}); err != nil {
		t.Fatalf("read Dispatch's standard error again: %v", err)
	}
	copyStandardError(p, read)
	type finishedPass struct {
		Level   string    `json:"level"`
		PassAt  time.Time `json:"pass_at"`
		Sources *int      `json:"sources"`
	}
	var finished finishedPass
	testwait.Until(t, "the JSON line of a pass that ran while standard error was held", func() ([]string, bool) {
		lines := p.logLines(`"msg":"dispatch architecture: scheduled pass finished"`)
		return lines, slices.ContainsFunc(lines, func(line string) bool {
			finished = finishedPass{}
			return json.Unmarshal([]byte(line), &finished) == nil && finished.PassAt.After(held) && finished.PassAt.Before(released)
		})
	})
	if finished.Level != "INFO" || finished.Sources == nil || *finished.Sources != 0 {
		t.Errorf("the held pass logged %+v, want level INFO and sources 0", finished)
	}
}

func fillPipe(t *testing.T, fd int) (took int) {
	t.Helper()
	for {
		_, err := syscall.Write(fd, []byte("\n"))
		switch {
		case err == nil:
			took++
		case errors.Is(err, syscall.EAGAIN):
			return took
		case !errors.Is(err, syscall.EINTR):
			t.Fatalf("fill Dispatch's standard-error pipe: %v", err)
		}
	}
}
