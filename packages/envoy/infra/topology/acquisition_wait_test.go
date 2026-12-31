//go:build unix

package topology_test

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	command "github.com/cybermonklabs/legion/packages/envoy/infra/topology"
	"github.com/cybermonklabs/legion/packages/envoy/internal/googleidentity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

const acquisitionAudience = "https://topology.example/acquisition"

type identityAcquisition struct {
	answer   chan string
	canceled chan struct{}
}

func holdIdentityAcquisition(t *testing.T, before ...string) <-chan *identityAcquisition {
	t.Helper()
	waiting := make(chan *identityAcquisition, 1)
	release := make(chan struct{})
	var calls atomic.Int32
	metadata := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/computeMetadata/v1/instance/service-accounts/default/identity" ||
			r.Header.Get("Metadata-Flavor") != "Google" || r.URL.Query().Get("audience") != acquisitionAudience ||
			r.URL.Query().Get("format") != "full" {
			http.Error(w, "wrong Google metadata request", http.StatusBadRequest)
			return
		}
		n := int(calls.Add(1)) - 1
		token := listedToken
		if n < len(before) {
			token = before[n]
		} else if n == len(before) {
			read := &identityAcquisition{answer: make(chan string, 1), canceled: make(chan struct{})}
			waiting <- read
			select {
			case token = <-read.answer:
			case <-r.Context().Done():
				close(read.canceled)
				return
			case <-release:
				return
			}
		}
		_, _ = fmt.Fprintln(w, token)
	}))
	t.Cleanup(metadata.Close)
	t.Cleanup(func() { close(release) })
	t.Setenv(googleidentity.MetadataHostVar, metadata.Listener.Addr().String())
	return waiting
}

type acquisitionCommandResult struct {
	code                    int
	stdout, stderr, subject string
}

func startAcquisitionApply(t *testing.T, args []string, fake *admissionClock) <-chan acquisitionCommandResult {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	t.Cleanup(cancel)
	returned := make(chan acquisitionCommandResult, 1)
	go func() {
		defer cancel()
		var stdout bytes.Buffer
		var subject string
		stderr := &grantLog{on: func(refused string) {
			if refused != serverAuthorizationRefusal {
				subject = refused
			}
		}}
		code := command.CommandWithClock(ctx, args, &stdout, stderr, fake)
		returned <- acquisitionCommandResult{code: code, stdout: stdout.String(), stderr: stderr.buffer.String(), subject: subject}
	}()
	return returned
}

const halfTheNativeTimeout = 5 * time.Second

func acquisitionStops(t *testing.T, what string, stopped <-chan struct{}) {
	t.Helper()
	meter := testwait.StartStallMeter(t)
	testwait.EndsByItsDeadline(t, meter, what+" after the shared acquisition bound", testwait.Now(), halfTheNativeTimeout, stopped)
}

func checkAcquisitionResult(t *testing.T, result acquisitionCommandResult) {
	t.Helper()
	t.Logf("apply exited %d; stdout:\n%s\nstderr:\n%s", result.code, result.stdout, result.stderr)
	assert.NotContains(t, result.stdout+result.stderr, listedToken)
	assert.NotContains(t, result.stdout+result.stderr, unlistedToken)
}

func checkExpiredAcquisition(t *testing.T, result acquisitionCommandResult, bound time.Duration, c grantCase, grantRefused bool) {
	t.Helper()
	checkAcquisitionResult(t, result)
	assert.Equal(t, 1, result.code, result.stderr)
	if grantRefused {
		if assert.True(t, c.namesRow(result.subject), "last grant refusal: %q", result.subject) {
			assert.Contains(t, result.stderr, "grant wait of "+bound.String()+" ended; last refused subject: "+result.subject)
		}
		made := slices.DeleteFunc(madeLines(), func(line string) bool { return strings.HasSuffix(line, " "+c.last) })
		assert.Equal(t, made, lines(result.stdout))
	} else {
		assert.Contains(t, result.stderr, "admission wait of "+bound.String()+" ended; last refusal: "+serverAuthorizationRefusal)
		assert.NotContains(t, result.stderr, "grant wait of")
		assert.Empty(t, result.stdout)
	}
}

//nolint:paralleltest // each three-member cluster runs alone in the shared issue pod.
func TestTopologyRetryCredentialAcquisitionStopsAtSharedBound(t *testing.T) {
	binary := calloutBinary(t)
	for _, row := range []struct {
		name         string
		before       []string
		grantRefused bool
		bound        time.Duration
		advance      time.Duration
		wantCode     int
	}{
		{"grant/within", []string{listedToken}, true, 11 * time.Second, 500 * time.Millisecond, 0},
		{"grant/exact", []string{listedToken}, true, 11 * time.Second, time.Second, 1},
		{"grant/past", []string{listedToken}, true, 11 * time.Second, 2 * time.Second, 1},
		{"admission/exact", []string{unlistedToken}, false, 11 * time.Second, time.Second, 1},
		{"admission-then-grant/exact", []string{unlistedToken, listedToken}, true, 21 * time.Second, time.Second, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := newGrantCase(t)
			grant := c.full
			if row.grantRefused {
				grant = c.short
			}
			h, file := startGrantHub(t, binary, grant)
			watch := h.watchWrites(t)
			waiting := holdIdentityAcquisition(t, row.before...)
			start := time.Unix(0, 0).UTC()
			fake := &admissionClock{Fake: clocktest.New(start)}
			args := []string{"apply", "--servers", h.url, "--google-audience", acquisitionAudience, "--admit-wait", row.bound.String()}
			returned := startAcquisitionApply(t, args, fake)
			read := testwait.Receive(t, "the retry's metadata acquisition to start", waiting)
			require.Equal(t, time.Duration(len(row.before))*grantRetry, fake.Now().Sub(start))
			require.NoError(t, file.write(c.full))
			watch.take(t)
			fake.Advance(row.advance)
			if row.wantCode == 1 {
				acquisitionStops(t, "the retry's metadata HTTP request", read.canceled)
			}
			read.answer <- listedToken
			result := testwait.Receive(t, "apply to finish after the metadata acquisition", returned)
			if row.wantCode == 0 {
				checkAcquisitionResult(t, result)
				assert.Zero(t, result.code, result.stderr)
				assert.Equal(t, madeLines(), lines(result.stdout))
				_, err := h.admin.StreamInfo(c.last)
				assert.NoError(t, err)
			} else {
				checkExpiredAcquisition(t, result, row.bound, c, row.grantRefused)
				assert.Empty(t, watch.take(t), "an expired acquisition must send no topology write")
				_, err := h.admin.StreamInfo(c.last)
				assert.ErrorIs(t, err, nats.ErrStreamNotFound)
			}
		})
	}
}

//nolint:paralleltest // each three-member cluster runs alone in the shared issue pod.
func TestTopologyRetryConnectionAcquisitionStopsAtSharedBound(t *testing.T) {
	binary := calloutBinary(t)
	for _, row := range []struct {
		name         string
		grantRefused bool
		advance      time.Duration
		wantCode     int
	}{
		{"grant/within", true, 500 * time.Millisecond, 0},
		{"grant/exact", true, time.Second, 1},
		{"admission/past", false, 2 * time.Second, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := newGrantCase(t)
			grant := c.full
			token := unlistedToken
			if row.grantRefused {
				grant, token = c.short, listedToken
			}
			h, file := startGrantHub(t, binary, grant)
			watch := h.watchWrites(t)
			relay := testnats.StartHandshakeHold(t, h.url)
			t.Cleanup(relay.Release)
			path := writeFile(t, t.TempDir(), "token", token)
			gates := make(chan (<-chan struct{}), 1)
			fake := &admissionClock{Fake: clocktest.New(time.Unix(0, 0).UTC())}
			fake.onWait = func(_ context.Context, attempt int) {
				if attempt != 1 {
					t.Errorf("unexpected additional acquisition retry %d", attempt)
					return
				}
				if err := file.write(c.full); err != nil {
					t.Errorf("widen the grant: %v", err)
				}
				if err := os.WriteFile(path, []byte(listedToken+"\n"), 0o600); err != nil {
					t.Errorf("replace the retry credential: %v", err)
				}
				gates <- relay.Hold()
			}
			args := []string{"apply", "--servers", relay.URL(), "--token-file", path, "--admit-wait", "11s"}
			returned := startAcquisitionApply(t, args, fake)
			held := testwait.Receive(t, "the refused attempt to install the handshake hold", gates)
			testwait.Receive(t, "the retry's NATS CONNECT to reach the held handshake", held)
			watch.take(t)
			fake.Advance(row.advance)
			if row.wantCode == 1 {
				acquisitionStops(t, "the retry's NATS handshake socket", relay.Ended())
			}
			relay.Release()
			result := testwait.Receive(t, "apply to finish after the NATS handshake", returned)
			if row.wantCode == 0 {
				checkAcquisitionResult(t, result)
				assert.Zero(t, result.code, result.stderr)
				assert.Equal(t, madeLines(), lines(result.stdout))
			} else {
				checkExpiredAcquisition(t, result, 11*time.Second, c, row.grantRefused)
				assert.Empty(t, watch.take(t), "an expired acquisition must send no topology write")
				_, err := h.admin.StreamInfo(c.last)
				assert.ErrorIs(t, err, nats.ErrStreamNotFound)
			}
		})
	}
}

//nolint:paralleltest // each three-member cluster runs alone in the shared issue pod.
func TestTopologyFirstAcquisitionHasNoAdmissionDeadline(t *testing.T) {
	binary := calloutBinary(t)
	for _, stage := range []string{"credential", "connection"} {
		for _, bound := range []time.Duration{0, 11 * time.Second} {
			t.Run(stage+"/"+bound.String(), func(t *testing.T) {
				h := startHub(t, binary, false, "")
				fake := &admissionClock{Fake: clocktest.New(time.Unix(0, 0).UTC())}
				var returned <-chan acquisitionCommandResult
				if stage == "credential" {
					waiting := holdIdentityAcquisition(t)
					args := []string{"apply", "--servers", h.url, "--google-audience", acquisitionAudience, "--admit-wait", bound.String()}
					returned = startAcquisitionApply(t, args, fake)
					read := testwait.Receive(t, "the first metadata acquisition to start", waiting)
					fake.Advance(12 * time.Second)
					read.answer <- listedToken
				} else {
					relay := testnats.StartHandshakeHold(t, h.url)
					t.Cleanup(relay.Release)
					held := relay.Hold()
					args := []string{"apply", "--servers", relay.URL(), "--token-file", h.tokenFile, "--admit-wait", bound.String()}
					returned = startAcquisitionApply(t, args, fake)
					testwait.Receive(t, "the first NATS CONNECT to reach the held handshake", held)
					fake.Advance(12 * time.Second)
					relay.Release()
				}
				result := testwait.Receive(t, "the first unrefused acquisition to apply", returned)
				checkAcquisitionResult(t, result)
				assert.Zero(t, result.code, result.stderr)
				assert.Empty(t, result.stderr)
				assert.Equal(t, madeLines(), lines(result.stdout))
				assert.Empty(t, fake.waits)
			})
		}
	}
}

//nolint:paralleltest // each three-member cluster runs alone in the shared issue pod.
func TestTopologyAdmittedApplyOutlivesAcquisitionBound(t *testing.T) {
	binary := calloutBinary(t)
	for _, retry := range []bool{false, true} {
		t.Run(fmt.Sprintf("retry=%t", retry), func(t *testing.T) {
			c := newGrantCase(t)
			grant := natsgrant.Topology()
			stream := "KV_envoy_listener"
			if retry {
				grant, stream = c.short, c.last
			}
			h, file := startGrantHub(t, binary, grant)
			proxy := testnats.StartProxy(t, h.url)
			held := proxy.Withhold("$JS.API.STREAM.CREATE."+stream, "")
			t.Cleanup(held.Release)
			start := time.Unix(0, 0).UTC()
			fake := &admissionClock{Fake: clocktest.New(start)}
			fake.onWait = func(_ context.Context, _ int) {
				if err := file.write(c.full); err != nil {
					t.Errorf("widen the grant: %v", err)
				}
			}
			args := []string{"apply", "--servers", proxy.URL(), "--token-file", h.tokenFile, "--admit-wait", "11s"}
			returned := startAcquisitionApply(t, args, fake)
			testwait.Receive(t, "the admitted apply to send its held create", held.Held())
			fake.Set(start.Add(12 * time.Second))
			held.Release()
			result := testwait.Receive(t, "the admitted apply to complete past the acquisition bound", returned)
			checkAcquisitionResult(t, result)
			assert.Zero(t, result.code, result.stderr)
			assert.Equal(t, madeLines(), lines(result.stdout))
			assert.NotContains(t, result.stderr, "wait of 11s ended")
			if retry {
				assert.True(t, c.namesRow(result.subject), "the retry must follow a real grant refusal")
				assert.Equal(t, []time.Duration{grantRetry}, fake.waits)
			} else {
				assert.Empty(t, result.stderr)
				assert.Empty(t, fake.waits)
			}
		})
	}
}
