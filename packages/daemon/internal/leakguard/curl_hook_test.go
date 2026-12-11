package leakguard

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
)

func TestCurlRequestHookSeesActualAnswersAndTransportFailures(t *testing.T) {
	for _, row := range []struct {
		name, output string
		status, exit int
		cancel       bool
		unreached    bool
	}{
		{name: "200", output: curlAnswers("private"), status: 200},
		{name: "304", output: curlPrints("HTTP/2 304", []string{"etag: fixture"}, ""), status: 304},
		{name: "404", output: curlNotFound, status: 404},
		{name: "rate limit", output: curlRateLimited, status: 403},
		{name: "no answer", output: curlTimesOut, exit: 28, unreached: true},
		{name: "no status despite exit zero", output: "exit 0\n"},
		{name: "body connection failure", output: curlHeardThenFailed, status: 200, exit: 56},
		{name: "cancel after headers", output: printsResponse("HTTP/2 200", []string{"etag: fixture"}, ""), status: 200, cancel: true},
		{name: "cancel before answer", cancel: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			markers := t.TempDir()
			bin, started, ready := t.TempDir(), filepath.Join(markers, "started"), filepath.Join(markers, "ready")
			body := "cat >/dev/null\n" + row.output
			if row.cancel {
				// Flush the counted start line before creating the marker cancelsOnceWritten polls,
				// so cancellation cannot kill the shell between O_CREAT on started and echo writing it.
				body += "echo ran > " + shQuote(started) + "\n: > " + shQuote(ready) + "\nexec sleep 30\n"
			} else {
				body = "echo ran > " + shQuote(started) + "\n" + body
			}
			writeProgram(t, bin, "curl", body)
			ctx := bound(t)
			if row.cancel {
				ctx = cancelsOnceWritten(t, ready)
			}
			before, finished := 0, 0
			var observed CurlResponse
			var observedErr error
			guard := New(Options{
				Curl: filepath.Join(bin, "curl"), Env: fixtureenv.Isolated(t.TempDir()),
				BeforeCurl: func(gotCtx context.Context, path string) (func(CurlResponse, error), error) {
					before++
					if gotCtx != ctx || path != "repos/"+theRepo {
						t.Errorf("hook received context %v, path %q; want the request's context and path", gotCtx, path)
					}
					if _, err := os.Stat(started); !os.IsNotExist(err) {
						t.Errorf("curl started before its hook: %v", err)
					}
					return func(response CurlResponse, err error) {
						finished++
						observed, observedErr = response, err
					}, nil
				},
			})
			response, err := guard.CurlGet(ctx, "repos/"+theRepo, theToken, DirectoryToken)
			if before != 1 || finished != 1 || countLines(t, started) != 1 {
				t.Fatalf("before=%d, finished=%d, child starts=%d; want one each", before, finished, countLines(t, started))
			}
			status, headers := observed.Status()
			if status != row.status {
				t.Errorf("observed HTTP %d, want %d: %+v", status, row.status, observed)
			}
			if row.cancel {
				var stopped *stoppedError
				if !errors.As(observedErr, &stopped) || err == nil || observed.Exit < 0 {
					t.Errorf("cancelled read observed exit %d, error %v; caller error %v", observed.Exit, observedErr, err)
				}
			} else if observedErr != nil || err != nil || observed.Exit != row.exit || response != observed {
				t.Errorf("observed %+v, %v; caller %+v, %v; want exit %d and the same response", observed, observedErr, response, err, row.exit)
			}
			if row.name == "cancel after headers" && headers["etag"] != "fixture" {
				t.Errorf("cancel lost the printed headers: %v", headers)
			}
			if !row.cancel && (observed.Unreached() != nil) != row.unreached {
				t.Errorf("transport failure=%v, want %v", observed.Unreached(), row.unreached)
			}
		})
	}
}

func TestCurlRequestHookDoesNotRunBeforeLocalChecks(t *testing.T) {
	for _, name := range []string{"no deadline", "too little time", "expired", "cancelled", "missing curl", "token newline", "token carriage return"} {
		t.Run(name, func(t *testing.T) {
			bin, started := t.TempDir(), filepath.Join(t.TempDir(), "started")
			writeProgram(t, bin, "curl", "echo ran > "+shQuote(started)+"\n")
			ctx, token, curl := bound(t), theToken, filepath.Join(bin, "curl")
			switch name {
			case "no deadline":
				ctx = context.Background()
			case "too little time", "expired":
				left := time.Second
				if name == "expired" {
					left = -time.Second
				}
				var cancel context.CancelFunc
				ctx, cancel = context.WithDeadline(context.Background(), time.Now().Add(left))
				t.Cleanup(cancel)
			case "cancelled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			case "missing curl":
				curl = filepath.Join(bin, "missing")
			case "token newline":
				token += "\nheader: value"
			case "token carriage return":
				token += "\rheader: value"
			}
			called := 0
			guard := New(Options{
				Curl: curl, Env: fixtureenv.Isolated(t.TempDir()),
				BeforeCurl: func(context.Context, string) (func(CurlResponse, error), error) {
					called++
					return func(CurlResponse, error) { called++ }, nil
				},
			})
			if _, err := guard.CurlGet(ctx, "repos/"+theRepo, token, DirectoryToken); err == nil {
				t.Error("invalid read succeeded")
			}
			if called != 0 || countLines(t, started) != 0 {
				t.Errorf("local failure invoked hook %d times or started curl", called)
			}
		})
	}
}

func TestCurlRequestHookCanRefuseBeforeStartingTheChild(t *testing.T) {
	bin, started := t.TempDir(), filepath.Join(t.TempDir(), "started")
	writeProgram(t, bin, "curl", "echo ran > "+shQuote(started)+"\n")
	refused := errors.New("request refused before curl")
	before, finished := 0, 0
	guard := New(Options{
		Curl: filepath.Join(bin, "curl"), Env: fixtureenv.Isolated(t.TempDir()),
		BeforeCurl: func(context.Context, string) (func(CurlResponse, error), error) {
			before++
			return func(CurlResponse, error) { finished++ }, refused
		},
	})
	if _, err := guard.CurlGet(bound(t), "repos/"+theRepo, theToken, DirectoryToken); !errors.Is(err, refused) {
		t.Errorf("refusal returned %v, want %v", err, refused)
	}
	if before != 1 || finished != 0 || countLines(t, started) != 0 {
		t.Errorf("before=%d, finished=%d, child starts=%d; want 1, 0, 0", before, finished, countLines(t, started))
	}
}

func TestCurlRequestHookFinishesAReadThatNeverStarts(t *testing.T) {
	curl := filepath.Join(t.TempDir(), "curl")
	if err := os.WriteFile(curl, []byte("not executable"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, finished := 0, 0
	guard := New(Options{
		Curl: curl, Env: fixtureenv.Isolated(t.TempDir()),
		BeforeCurl: func(context.Context, string) (func(CurlResponse, error), error) {
			before++
			return func(response CurlResponse, err error) {
				finished++
				status, _ := response.Status()
				if response.Exit != -1 || status != 0 || err == nil {
					t.Errorf("failed start observed %+v, %v; want exit -1, no answer and a process error", response, err)
				}
			}, nil
		},
	})
	if _, err := guard.CurlGet(bound(t), "repos/"+theRepo, theToken, DirectoryToken); err == nil {
		t.Error("unexecutable curl succeeded")
	}
	if before != 1 || finished != 1 {
		t.Errorf("before=%d, finished=%d; want one each", before, finished)
	}
}
