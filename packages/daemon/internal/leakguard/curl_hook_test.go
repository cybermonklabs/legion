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

func TestTheCurlObserverSeesActualAnswersAndTransportFailures(t *testing.T) {
	t.Parallel()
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
			bin, started := t.TempDir(), filepath.Join(t.TempDir(), "started")
			ready := filepath.Join(filepath.Dir(started), "ready")
			body := "cat >/dev/null\n" + row.output
			if row.cancel {
				// The cancel waits for ready, not started, since the redirection creates started
				// before echo writes its line.
				body += "echo ran > " + shQuote(started) + "\n: > " + shQuote(ready) + "\nexec sleep 30\n"
			} else {
				body = "echo ran > " + shQuote(started) + "\n" + body
			}
			writeProgram(t, bin, "curl", body)
			ctx := bound(t)
			if row.cancel {
				ctx = cancelsOnceWritten(t, ready)
			}
			observed, calls := CurlResponse{}, 0
			guard := New(Options{
				Curl: filepath.Join(bin, "curl"), Env: fixtureenv.Isolated(t.TempDir()),
				OnCurl: func(path string, response CurlResponse) {
					calls++
					if path != "repos/"+theRepo {
						t.Errorf("observer received path %q; want the request's path", path)
					}
					observed = response
				},
			})
			response, err := guard.CurlGet(ctx, "repos/"+theRepo, theToken, DirectoryToken)
			if calls != 1 || countLines(t, started) != 1 {
				t.Fatalf("observer calls=%d, child starts=%d; want one each", calls, countLines(t, started))
			}
			status, headers := observed.Status()
			if status != row.status {
				t.Errorf("observed HTTP %d, want %d: %+v", status, row.status, observed)
			}
			if row.cancel {
				var stopped *stoppedError
				if !errors.As(err, &stopped) || observed.Exit < 0 {
					t.Errorf("cancelled read observed exit %d; caller error %v", observed.Exit, err)
				}
			} else if err != nil || observed.Exit != row.exit || response != observed {
				t.Errorf("observed %+v; caller %+v, %v; want exit %d and the same response", observed, response, err, row.exit)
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

func TestTheCurlObserverIsNotCalledWhenALocalCheckRefusesTheRead(t *testing.T) {
	t.Parallel()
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
				OnCurl: func(string, CurlResponse) { called++ },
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

func TestTheCurlObserverSeesAReadThatNeverStarts(t *testing.T) {
	t.Parallel()
	curl := filepath.Join(t.TempDir(), "curl")
	if err := os.WriteFile(curl, []byte("not executable"), 0o600); err != nil {
		t.Fatal(err)
	}
	finished := 0
	guard := New(Options{
		Curl: curl, Env: fixtureenv.Isolated(t.TempDir()),
		OnCurl: func(_ string, response CurlResponse) {
			finished++
			if status, _ := response.Status(); response.Exit != -1 || status != 0 {
				t.Errorf("failed start observed %+v; want exit -1 and no answer", response)
			}
		},
	})
	if _, err := guard.CurlGet(bound(t), "repos/"+theRepo, theToken, DirectoryToken); err == nil {
		t.Error("unexecutable curl succeeded")
	}
	if finished != 1 {
		t.Errorf("observer calls=%d; want one", finished)
	}
}
