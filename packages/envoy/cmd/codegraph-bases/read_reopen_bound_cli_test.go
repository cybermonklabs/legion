package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	tokenRigRepo           = "github.com/example/widgets"
	tokenRigEngine         = "c27407fd350b437894d7a8675827a2f40254bd50ab30623078e207586903ba2c"
	tokenRigValue          = "fixture-token-value"
	markerBoundCeiling     = 8
	markerBoundPair        = "west=" + guardContractWest + ",central=" + guardContractCentral
	markerBoundOutage      = "two_unavailable_then_one_mid_body_cut"
	markerBoundUnavailable = "every_response_unavailable"
	markerBoundRefused     = "connection_refused"
)

type tokenRig struct {
	storage, registration atomic.Int32
	dockerLog             string
}

func newTokenRig(t *testing.T) *tokenRig {
	t.Helper()
	rig := &tokenRig{dockerLog: filepath.Join(t.TempDir(), "docker.log")}
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		rig.storage.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"error":{"code":403,"message":"fixture refuses every storage call"}}`)
	}))
	t.Cleanup(storage.Close)
	registration := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rig.registration.Add(1)
		http.NotFound(w, r)
	}))
	t.Cleanup(registration.Close)
	bin := t.TempDir()
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >>'" + rig.dockerLog + "'\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("STORAGE_EMULATOR_HOST", storage.URL)
	t.Setenv("GCE_METADATA_HOST", storage.Listener.Addr().String())
	t.Setenv("CODEGRAPH_BASES_REGISTRATION_URL", registration.URL+"/registrations")
	return rig
}

func (rig *tokenRig) run(t *testing.T, command string) (string, error) {
	t.Helper()
	args := []string{"lag", "--buckets", markerBoundPair, "--repo", tokenRigRepo, "--engine", tokenRigEngine}
	if command == "ready" {
		envFile := filepath.Join(t.TempDir(), "consumer.env")
		if err := os.WriteFile(envFile, nil, 0600); err != nil {
			t.Fatal(err)
		}
		args = []string{"ready", "--buckets", markerBoundPair, "--image", "registry.example/consumer@sha256:" + strings.Repeat("a", 64), "--env-file", envFile}
	}
	var out, diag bytes.Buffer
	err := run(t.Context(), args, &out, &diag)
	return out.String() + diag.String(), err
}

func (rig *tokenRig) dockerRuns(t *testing.T) int {
	t.Helper()
	log, err := os.ReadFile(rig.dockerLog)
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(log), "\n")
}

// TestTokenlessLagAndReadyRefuseBeforeAnyCall fails if lag or ready, with neither
// GH_TOKEN nor GITHUB_TOKEN set, does not refuse with an error that names both
// variables, or makes any storage, registration or docker call first.
func TestTokenlessLagAndReadyRefuseBeforeAnyCall(t *testing.T) {
	for _, command := range []string{"lag", "ready"} {
		t.Run(command, func(t *testing.T) {
			t.Setenv("GH_TOKEN", "")
			t.Setenv("GITHUB_TOKEN", "")
			rig := newTokenRig(t)
			_, err := rig.run(t, command)
			named := err != nil && strings.Contains(err.Error(), "GH_TOKEN") && strings.Contains(err.Error(), "GITHUB_TOKEN")
			if storage, registration, docker := rig.storage.Load(), rig.registration.Load(), rig.dockerRuns(t); !named || storage != 0 || registration != 0 || docker != 0 {
				t.Errorf("%s without a GitHub token = %v after %d storage, %d registration and %d docker calls, want a refusal naming GH_TOKEN and GITHUB_TOKEN before any call",
					command, err, storage, registration, docker)
			}
		})
	}
}

// TestGitHubTokenReachesLagAndReady fails if lag or ready refuses when only
// GH_TOKEN or only GITHUB_TOKEN is set, or prints the token value.
func TestGitHubTokenReachesLagAndReady(t *testing.T) {
	for _, command := range []string{"lag", "ready"} {
		for _, variable := range []string{"GH_TOKEN", "GITHUB_TOKEN"} {
			t.Run(command+"/"+variable, func(t *testing.T) {
				t.Setenv("GH_TOKEN", "")
				t.Setenv("GITHUB_TOKEN", "")
				t.Setenv(variable, tokenRigValue)
				rig := newTokenRig(t)
				printed, err := rig.run(t, command)
				refused := err != nil && strings.Contains(err.Error(), "GH_TOKEN")
				reached := rig.storage.Load() > 0 || rig.dockerRuns(t) > 0
				if refused || !reached || strings.Contains(fmt.Sprint(err)+printed, tokenRigValue) {
					t.Errorf("%s with only %s set = %v, reached storage or docker = %t, output %q; want no refusal, a storage or docker call and no token value",
						command, variable, err, reached, printed)
				}
			})
		}
	}
}

func runGuardMarker(t *testing.T, ctx context.Context, mode string) (int32, error) {
	t.Helper()
	guard, requests := startGuardMarker(t, mode)
	err := guard(ctx)
	return requests.Load(), err
}

func startGuardMarker(t *testing.T, mode string) (func(context.Context) error, *atomic.Int32) {
	t.Helper()
	requests := new(atomic.Int32)
	marker := []byte(`{"role":"test"}`)
	if mode != "normal" && mode != "one_mid_body_cut" && mode != markerBoundOutage {
		marker = bytes.Repeat([]byte("x"), 64<<10)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bucket, marked := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/storage/v1/b/"), "/o/v1/bucket-role.json")
		if r.Method != http.MethodGet || !marked || r.URL.Query().Get("alt") != "media" || (bucket != guardContractWest && bucket != guardContractCentral) {
			t.Errorf("unexpected storage request %s %s", r.Method, r.URL.RequestURI())
			http.Error(w, "unexpected fixture request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Goog-Generation", "1")
		if bucket == guardContractCentral {
			_, _ = io.WriteString(w, `{"role":"test"}`)
			return
		}
		serving := mode
		if mode == markerBoundOutage {
			serving = "one_mid_body_cut"
		}
		if n := requests.Add(1); mode == markerBoundUnavailable || n <= 2 && mode == markerBoundOutage {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":{"code":503,"message":"fixture outage"}}`)
			return
		}
		serveMarkerBoundBody(w, r, serving, marker)
	}))
	t.Cleanup(server.Close)
	emulator := server.URL
	if mode == markerBoundRefused {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		emulator = "http://" + listener.Addr().String()
		if err := listener.Close(); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("STORAGE_EMULATOR_HOST", emulator)
	t.Setenv("GCE_METADATA_HOST", server.Listener.Addr().String())
	return func(ctx context.Context) error {
		return run(ctx, []string{"guard", "--buckets", markerBoundPair, "--test-buckets", markerBoundPair, "--production-buckets", "west=" + guardContractProd + ",central=" + guardContractProdAlt}, io.Discard, io.Discard)
	}, requests
}

func serveMarkerBoundBody(w http.ResponseWriter, r *http.Request, mode string, raw []byte) {
	start := 0
	if spec, ranged := strings.CutPrefix(r.Header.Get("Range"), "bytes="); ranged {
		first, _, _ := strings.Cut(spec, "-")
		offset, err := strconv.Atoi(first)
		if err != nil || offset < 0 || offset >= len(raw) {
			http.Error(w, "fixture cannot serve the requested range", http.StatusRequestedRangeNotSatisfiable)
			return
		}
		start = offset
	}
	body := raw[start:]
	status := http.StatusOK
	if start > 0 {
		status = http.StatusPartialContent
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(raw)-1, len(raw)))
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	switch mode {
	case "cut_before_first_byte":
		body = nil
	case "repeated_mid_body_cut":
		body = body[:1]
	case "one_mid_body_cut":
		if start == 0 {
			body = body[:len(body)/2]
		}
	}
	w.WriteHeader(status)
	_, _ = w.Write(body)
	_ = http.NewResponseController(w).Flush()
}

// TestGuardMarkerReadStopsAfterFewRequests fails if guard keeps reading a bucket role
// marker until its deadline when each response ends before its first body byte, or
// after one more body byte: the request count must be the same small number at a 1 s
// and a 3 s deadline, and guard must fail on its own before either deadline.
func TestGuardMarkerReadStopsAfterFewRequests(t *testing.T) {
	deadlines := []time.Duration{time.Second, 3 * time.Second}
	for _, mode := range []string{"cut_before_first_byte", "repeated_mid_body_cut"} {
		t.Run(mode, func(t *testing.T) {
			var counts []int32
			var failures []error
			for _, deadline := range deadlines {
				ctx, cancel := context.WithTimeout(t.Context(), deadline)
				requests, err := runGuardMarker(t, ctx, mode)
				cancel()
				counts = append(counts, requests)
				failures = append(failures, err)
			}
			t.Logf("guard: %d marker requests before a %s deadline, %d before a %s deadline: %v", counts[0], deadlines[0], counts[1], deadlines[1], failures[1])
			alone := func(err error) bool { return err != nil && !errors.Is(err, context.DeadlineExceeded) }
			if counts[0] != counts[1] || counts[1] > markerBoundCeiling || !alone(failures[0]) || !alone(failures[1]) {
				t.Errorf("guard sent %d marker requests before a %s deadline (%v) and %d before a %s deadline (%v); want the same small count, at most %d, and a failure before each deadline",
					counts[0], deadlines[0], failures[0], counts[1], deadlines[1], failures[1], markerBoundCeiling)
			}
		})
	}
}

// TestGuardMarkerReadControl fails if guard does not accept a bucket role marker in
// one request when the response is whole, in two requests when the first response
// breaks off in the middle of the body and the resumed range read returns the rest,
// or in four requests when two 503 responses come before that cut response.
func TestGuardMarkerReadControl(t *testing.T) {
	for _, control := range []struct {
		mode     string
		requests int32
	}{{"normal", 1}, {"one_mid_body_cut", 2}, {markerBoundOutage, 4}} {
		t.Run(control.mode, func(t *testing.T) {
			requests, err := runGuardMarker(t, t.Context(), control.mode)
			if err != nil || requests != control.requests {
				t.Errorf("guard with a %s marker response = %v after %d marker requests, want success after %d", control.mode, err, requests, control.requests)
			}
		})
	}
}

// TestGuardMarkerOutageEndsWithoutDeadline fails if guard, which reads the bucket role
// markers under a context with no deadline, keeps retrying an outage: when every marker
// response is a 503, or every connection is refused, guard must fail on its own within
// 20 s, after at most a few marker requests. The context is cancelled only after the
// 20 s wait.
func TestGuardMarkerOutageEndsWithoutDeadline(t *testing.T) {
	const wait = 20 * time.Second
	for _, mode := range []string{markerBoundUnavailable, markerBoundRefused} {
		t.Run(mode, func(t *testing.T) {
			guard, requests := startGuardMarker(t, mode)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			began := time.Now()
			go func() { done <- guard(ctx) }()
			half := time.NewTimer(wait / 2)
			defer half.Stop()
			midway := int32(-1)
			var err error
			ended := true
		waiting:
			for {
				select {
				case err = <-done:
					break waiting
				case <-half.C:
					if midway < 0 {
						midway = requests.Load()
						half.Reset(wait / 2)
						continue
					}
					ended = false
					cancel()
					err = <-done
					break waiting
				}
			}
			count := requests.Load()
			t.Logf("guard with %s and no deadline: ended on its own=%t after %s; %d marker requests at %s (-1 = ended before), %d in all: %v",
				mode, ended, time.Since(began).Round(time.Millisecond), midway, wait/2, count, err)
			if !ended || err == nil || count > markerBoundCeiling {
				t.Errorf("guard with %s and no deadline ended on its own=%t after %d marker requests (%v); want a failure on its own within %s after at most %d requests",
					mode, ended, count, err, wait, markerBoundCeiling)
			}
		})
	}
}
