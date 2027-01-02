package dispatchlauncher

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
)

func saveListen(t *testing.T, opts *WriteOptions) *net.UnixListener {
	t.Helper()
	dir, err := os.MkdirTemp("", "dl-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(dir) })
	opts.SocketPath = filepath.Join(dir, "sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: opts.SocketPath, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	return listener
}

func saveNoConnection(t *testing.T, listener *net.UnixListener) {
	t.Helper()
	raw, err := listener.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var fd int
	var acceptErr error
	if err := raw.Control(func(sock uintptr) {
		fd, _, acceptErr = syscall.Accept(int(sock))
	}); err != nil {
		t.Fatal(err)
	}
	if acceptErr == nil {
		_ = syscall.Close(fd)
		t.Error("unexpected connection to the launcher")
	} else if !errors.Is(acceptErr, syscall.EAGAIN) {
		t.Fatalf("could not check the launcher listener: %v", acceptErr)
	}
}

func saveServeWait(t *testing.T, listener *net.UnixListener, trace *saveTrace, mode string) (<-chan launcherwire.DeclareWaitRequest, <-chan struct{}) {
	t.Helper()
	noticed := make(chan launcherwire.DeclareWaitRequest, 1)
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		conn, err := listener.AcceptUnix()
		if err != nil {
			return
		}
		defer conn.Close()
		line, err := bufio.NewReader(conn).ReadBytes('\n')
		if err != nil {
			t.Errorf("read wait notice: %v", err)
			return
		}
		trace.add("notice")
		var request launcherwire.DeclareWaitRequest
		if err := json.Unmarshal(line, &request); err != nil || request.ID == "" || request.ID == request.Key {
			t.Errorf("invalid declare-wait notice %s: %v", line, err)
		}
		noticed <- request
		switch mode {
		case "drop":
		case "silent":
			_, _ = io.Copy(io.Discard, conn)
		case "malformed":
			_, _ = io.WriteString(conn, "[invalid\n")
		case "partial":
			_, _ = io.WriteString(conn, `{"id":`)
		case "wrong_id":
			_, _ = io.WriteString(conn, "{\"id\":\"other\",\"state\":\"saved\"}\n")
		case "refused":
			_ = json.NewEncoder(conn).Encode(launcherwire.WaitRefused{ID: request.ID})
		default:
			_ = json.NewEncoder(conn).Encode(launcherwire.WaitSaved{ID: request.ID})
		}
	}()
	return noticed, closed
}

func TestWaitSavesThenNotifiesThenSends(t *testing.T) {
	opts, clock, trace := saveSetup(t)
	var previousKey string
	wake := saveTime.Add(time.Hour)
	for i, ownJob := range []bool{true, false} {
		listener := saveListen(t, &opts)
		noticed, closed := saveServeWait(t, listener, trace, "saved")
		opts.Doer = saveDoer(func(req *http.Request) (*http.Response, error) {
			key, saved := saveReadAtSend(t, trace, opts.SavedDir, req)
			r, ok := saved.(launcherwire.SavedWait)
			if !ok {
				t.Error("saved request was not a wait")
				return nil, io.ErrUnexpectedEOF
			}
			checkSavedUUID(t, key, clock.Now())
			if key != r.Key || r.Number != uint64(i+1) {
				t.Errorf("invalid wait key or sequence: %q, saved %q number %d", key, r.Key, r.Number)
			}
			if r.Issue != saveIssue || r.Attempt != saveAttempt || r.Launch != 2 || r.Session != saveSession || r.BindingID != saveBinding || r.OwnJob != ownJob {
				t.Errorf("saved wait identity %+v", r)
			}
			if req.Method != "PUT" || req.URL.RequestURI() != saveWaitPath+key || r.Path != saveWaitPath+key {
				t.Errorf("wait route %s %s, saved %s", req.Method, req.URL, r.Path)
			}
			body, err := io.ReadAll(req.Body)
			var got struct {
				Wait map[string]json.RawMessage `json:"task_wait"`
			}
			if err != nil || string(body) != r.Body || json.Unmarshal(body, &got) != nil {
				t.Errorf("wait has different or invalid body: %q, %v", body, err)
			}
			want := map[string]string{"task_key": `"build"`, "attempt": `"` + saveAttempt + `"`, "launch": "2", "session": `"` + saveSession + `"`, "team_run": `"` + saveTeam + `"`, "binding_id": `"` + saveBinding + `"`, "waiting_on": `"job finished"`, "wake_at": `"2027-01-01T02:02:03.456Z"`}
			want["own_job"] = strconv.FormatBool(ownJob)
			if len(got.Wait) != len(want) {
				t.Errorf("task_wait fields: %s", body)
			}
			for name, value := range want {
				if string(got.Wait[name]) != value {
					t.Errorf("task_wait.%s = %s, want %s", name, got.Wait[name], value)
				}
			}
			return saveResponse(200, key, `{"task_wait":{}}`), nil
		})
		result, err := Wait(t.Context(), opts, "job finished", wake, ownJob)
		if err != nil || result.State != SendFinal {
			t.Fatalf("wait %+v, err %v", result, err)
		}
		if request := saveReceive(t, noticed); request.Key != result.Key {
			t.Errorf("notice key %q differs from %q", request.Key, result.Key)
		}
		saveReceive(t, closed)
		if result.Key <= previousKey {
			t.Errorf("later wait key %q must sort after %q", result.Key, previousKey)
		}
		previousKey = result.Key
		clock.advance(time.Millisecond)
	}
	trace.check(t, "file-sync", "dir-sync", "notice", "http", "file-sync", "dir-sync", "file-sync", "dir-sync", "notice", "http", "file-sync", "dir-sync")
}

func TestWaitNoticeOutcomes(t *testing.T) {
	for _, mode := range []string{"drop", "silent", "malformed", "partial", "wrong_id", "refused", "503"} {
		t.Run(mode, func(t *testing.T) {
			opts, clock, trace := saveSetup(t)
			listener := saveListen(t, &opts)
			noticed, closed := saveServeWait(t, listener, trace, mode)
			var output bytes.Buffer
			opts.Output = &output
			var sent string
			opts.Doer = saveDoer(func(req *http.Request) (*http.Response, error) {
				key, _ := saveReadAtSend(t, trace, opts.SavedDir, req)
				sent = strings.TrimPrefix(req.URL.RequestURI(), saveWaitPath)
				if mode == "503" {
					return saveResponse(503, key, `{"error":"unavailable"}`), nil
				}
				return nil, fmt.Errorf("connection lost with %s", saveToken)
			})
			done := saveRun(t.Context(), func(ctx context.Context) (SendResult, error) {
				return Wait(ctx, opts, "job finished", saveTime.Add(time.Hour), true)
			})
			select {
			case result := <-done:
				t.Fatalf("wait ended before sending notice: %+v", result)
			case request := <-noticed:
				if mode == "silent" {
					if d := saveReceive(t, clock.registered); d != 5*time.Second {
						t.Errorf("notice deadline %s", d)
					}
					clock.advance(5 * time.Second)
				}
				result := saveReceive(t, done)
				if mode == "drop" || mode == "silent" || mode == "503" {
					if result.err != nil || result.result.State != SendPending || request.Key != result.result.Key || request.Key != sent || !strings.Contains(output.String(), request.Key) || !strings.Contains(output.String(), "unconfirmed") || !strings.Contains(output.String(), "end the turn") || strings.Contains(output.String(), saveToken) {
						t.Errorf("notice key %q, wait route key %q, result %+v, output %q", request.Key, sent, result, output.String())
					}
					trace.check(t, "file-sync", "dir-sync", "notice", "http")
				} else {
					var exited interface{ ExitCode() int }
					if !errors.As(result.err, &exited) || exited.ExitCode() != 1 || sent != "" {
						t.Errorf("invalid launcher answer ended as %+v, sent key %s", result, sent)
					}
					trace.check(t, "file-sync", "dir-sync", "notice")
				}
			}
			saveReceive(t, closed)
			saveNoConnection(t, listener)
		})
	}
}

func TestSavedCommandsDryRun(t *testing.T) {
	for _, verb := range []string{"report", "wait"} {
		t.Run(verb, func(t *testing.T) {
			opts, _, trace := saveSetup(t)
			listener := saveListen(t, &opts)
			opts.DryRun = true
			opts.Doer = saveDoer(func(*http.Request) (*http.Response, error) { trace.add("http"); return nil, io.ErrUnexpectedEOF })
			var err error
			if verb == "report" {
				_, err = Report(t.Context(), opts, []byte(saveReportJSON))
			} else {
				_, err = Wait(t.Context(), opts, "job finished", saveTime.Add(time.Hour), true)
			}
			if err != nil {
				t.Error(err)
			}
			saveNoConnection(t, listener)
			trace.check(t)
			saveNoRequests(t, opts.SavedDir)
		})
	}
}
