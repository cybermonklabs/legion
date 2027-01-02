package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"reflect"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const raiseWaitReads = 50

var infoLogLine = regexp.MustCompile(`^\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2} INFO `)

var errResultLineRefused = errors.New("standard output refuses every write")

type refusingWriter struct{}

func (refusingWriter) Write([]byte) (int, error) { return 0, errResultLineRefused }

func raiseLine(raised, changed, unreadable, failed int) string {
	return fmt.Sprintf("raised %d; left %d that a write changed first; left %d unreadable; failed %d", raised, changed, unreadable, failed)
}

func runRaiseCommand(t *testing.T, binary string, env []string, args ...string) (stdout, stderr string, exit int) {
	t.Helper()
	cmd := exec.CommandContext(testwait.Context(t), binary, append([]string{"raise-holder-epochs"}, args...)...)
	cmd.Env = env
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	var exited *exec.ExitError
	if err := cmd.Run(); err != nil && !errors.As(err, &exited) {
		t.Fatalf("run %s raise-holder-epochs %v: %v", binary, args, err)
	}
	t.Logf("raise-holder-epochs %v exited %d; standard output:\n%s\nstandard error:\n%s", args, cmd.ProcessState.ExitCode(), out.String(), errOut.String())
	return out.String(), errOut.String(), cmd.ProcessState.ExitCode()
}

func grantRaiseRoles(t *testing.T, registry *store.Registry, roles ...string) map[string]store.RoleClaim {
	t.Helper()
	claims := make(map[string]store.RoleClaim, len(roles))
	for _, role := range roles {
		claims[role] = mustGrantEpochRole(t, registry, "ses_"+strings.ReplaceAll(role, "-", "_"), holdingProcess, role)
	}
	return claims
}

func requireRaised(t *testing.T, registry *store.Registry, before map[string]store.RoleClaim) {
	t.Helper()
	for role, claim := range before {
		after := epochLeaderClaim(t, registry, role)
		if after.HolderSessionID != claim.HolderSessionID || after.ClientInstanceID != claim.ClientInstanceID || after.HolderEpoch() <= claim.HolderEpoch() {
			t.Fatalf("after the raise the leader holds %+v for %s, want %s's claim at an epoch above %d", after, role, claim.HolderSessionID, claim.HolderEpoch())
		}
	}
}

func TestTheRaiseNamesEachFailedRoleThroughTheListenersLog(t *testing.T) {
	t.Parallel()
	const failed = 400
	raise := store.HolderEpochRaise{}
	for i := range failed {
		raise.Failures = append(raise.Failures, fmt.Errorf("raise role raise-failed-%03d's holder epoch: %w", i, context.DeadlineExceeded))
	}
	var out, errOut bytes.Buffer
	code := writeEpochRaise(raise, &out, logging.MaskText(&errOut))
	requireRaiseAnswer(t, &out, code, raiseLine(0, 0, 0, failed), 1)
	for i := range failed {
		if role := fmt.Sprintf("raise-failed-%03d", i); !strings.Contains(errOut.String(), role) {
			t.Fatalf("standard error names no %s, one of the %d roles whose raise failed, in its %d bytes", role, failed, errOut.Len())
		}
	}
}

func requireRaiseAnswer(t *testing.T, out *bytes.Buffer, code int, want string, wantCode int) {
	t.Helper()
	if out.String() != want+"\n" || code != wantCode {
		t.Fatalf("the raise printed %q and answered %d, want the one line %q and %d", out.String(), code, want, wantCode)
	}
}

func requireOnlyInfoLogLines(t *testing.T, stderr string) {
	t.Helper()
	for line := range strings.Lines(stderr) {
		if !infoLogLine.MatchString(line) {
			t.Fatalf("the raise wrote %q to standard error, and %q is no log line at INFO", stderr, line)
		}
	}
}

func requireNothingOnStderr(t *testing.T, stderr *bytes.Buffer) {
	t.Helper()
	if stderr.Len() != 0 {
		t.Fatalf("the raise wrote %q to standard error, want nothing", stderr.String())
	}
}

func TestTheRaiseFailsAndNamesAClaimThatTheServerCannotRead(t *testing.T) {
	t.Parallel()
	standing := func(grant string) string {
		value, err := json.Marshal(store.RoleClaim{HolderSessionID: "ses_raise", ClientInstanceID: holdingProcess, ClaimedAt: time.Now().UnixMilli(), GrantID: grant})
		if err != nil {
			t.Fatalf("encode the %s claim: %v", grant, err)
		}
		return string(value)
	}
	damaged := standing("damaged")
	conn := kvwatchtest.StartDamagedBucket(t, bus.RoleClaimBucket, damaged,
		[2]string{"raise-before", standing("before")}, [2]string{"raise-damaged", damaged}, [2]string{"raise-after", standing("after")})
	idle := clocktest.New(time.Now())
	registry, err := store.OpenRoleClaims(testwait.Context(t), conn, store.WithTimerClock(idle))
	if err != nil {
		t.Fatalf("open the raise's role bucket: %v", err)
	}
	var out, errOut bytes.Buffer
	ended := make(chan int, 1)
	go func() { ended <- raiseHolderEpochs(testwait.Context(t), registry, &out, &errOut) }()
	testwait.Until(t, "the raise's scan to arm its idle wait after the two healthy claims", func() (int, bool) { return idle.Arms(), idle.Arms() > 2 })
	idle.Advance(kvwatch.ScanIdleTimeout)
	if code := testwait.Receive(t, "the raise to end", ended); code == 0 || out.Len() != 0 || !strings.Contains(errOut.String(), `"raise-damaged"`) {
		t.Fatalf("the raise answered %d, printed %q and wrote %q to standard error; want a failure that names raise-damaged and no count", code, out.String(), errOut.String())
	}
}

func TestTheRaiseOperationRaisesEveryStandingClaimAndCountsWhatItLeft(t *testing.T) {
	t.Parallel()

	t.Run("every claim raised: exit 0", func(t *testing.T) {
		t.Parallel()
		url := testnats.URL(t)
		registry := openEpochListenerStore(t, setupPublishTestClient(t))
		before := grantRaiseRoles(t, registry, "raise-every-a", "raise-every-b", "raise-every-c")

		stdout, stderr, exit := runRaiseCommand(t, cmdtest.Build(t, "envoy-listener"), []string{
			"NATS_URLS=" + url,
			"ENVOY_MACHINE_ID=raise-holder-epochs",
		})

		if want := raiseLine(len(before), 0, 0, 0) + "\n"; stdout != want || exit != 0 {
			t.Fatalf("the raise printed %q and exited %d, want the one line %q and 0", stdout, exit, want)
		}
		requireOnlyInfoLogLines(t, stderr)
		requireRaised(t, registry, before)
	})

	t.Run("the scan's watch is slow to stop: the raise waits for it", func(t *testing.T) {
		t.Parallel()
		url := testnats.URL(t)
		before := grantRaiseRoles(t, openEpochListenerStore(t, setupPublishTestClient(t)), "raise-slow-stop")
		proxy := testnats.StartProxy(t, url)
		client, err := bus.Connect([]string{proxy.URL()})
		if err != nil {
			t.Fatalf("connect the raise: %v", err)
		}
		defer client.Close()
		registry, err := store.OpenRoleClaims(testwait.Context(t), client.Conn)
		if err != nil {
			t.Fatalf("open the raise's role bucket: %v", err)
		}
		stop := proxy.WithholdDelivery("", "consumer_delete_response")
		var out, errOut bytes.Buffer
		ended := make(chan int, 1)
		go func() { ended <- raiseHolderEpochs(testwait.Context(t), registry, &out, &errOut) }()
		testwait.Receive(t, "the scan's watch to begin to stop", stop.Held())
		testwait.Quiet(t, "the raise to end while its scan's watch stops, which its caller answers by closing the connection", ended, 500*time.Millisecond,
			"a raise that does not wait ends once its one claim is written, some milliseconds after the scan")
		stop.Release()
		requireRaiseAnswer(t, &out, testwait.Receive(t, "the raise to end", ended), raiseLine(len(before), 0, 0, 0), 0)
		requireNothingOnStderr(t, &errOut)
	})

	for _, row := range []struct{ repair, want, never string }{
		{"", "run as a listener's NATS user (NATS_NKEY_SEED_FILE)", "Recovery of the hub"},
		{"restore", "packages/envoy/infra/docs/nats-hub.md#recovery-of-the-hub", "envoy-infra buckets"},
	} {
		t.Run("no role bucket, repair "+row.repair+": the repair named, exit 1", func(t *testing.T) {
			t.Parallel()
			stdout, stderr, exit := runRaiseCommand(t, cmdtest.Build(t, "envoy-listener"), []string{
				"NATS_URLS=" + testnats.URL(t),
				"ENVOY_MACHINE_ID=raise-holder-epochs",
				"ENVOY_COPIED_BUCKET_REPAIR=" + row.repair,
			})

			if stdout != "" || exit != 1 || !strings.Contains(stderr, row.want) || strings.Contains(stderr, row.never) {
				t.Fatalf("the raise printed %q, reported %q and exited %d, want no line, a report with %q and without %q, and 1", stdout, stderr, exit, row.want, row.never)
			}
		})
	}

	t.Run("a write changed a claim first: counted, exit 1", func(t *testing.T) {
		t.Parallel()
		const changed, raised = "raise-changed-a", "raise-changed-b"
		registry := openEpochListenerStore(t, setupPublishTestClient(t))
		before := grantRaiseRoles(t, registry, changed, raised)
		var renewal atomic.Uint64
		racing := &racingRoleClaimUpdate{KeyValue: registryRoleKV(t, registry)}
		racing.beforeFirstUpdate = func(kv natsgo.KeyValue) {
			entry, err := kv.Get(changed)
			if err != nil {
				t.Errorf("read %s's claim to renew it under the raise: %v", changed, err)
				return
			}
			claim, err := store.DecodeRoleClaim(entry.Value())
			if err != nil {
				t.Errorf("decode %s's claim: %v", changed, err)
				return
			}
			claim.RenewedAt++
			record, err := json.Marshal(claim)
			if err != nil {
				t.Errorf("encode %s's renewed claim: %v", changed, err)
				return
			}
			revision, err := kv.Update(changed, record, entry.Revision())
			if err != nil {
				t.Errorf("renew %s's claim under the raise: %v", changed, err)
				return
			}
			renewal.Store(revision)
		}
		setRegistryRoleKV(t, registry, racing)
		var out, errOut bytes.Buffer

		code := raiseHolderEpochs(testwait.Context(t), registry, &out, &errOut)

		requireRaiseAnswer(t, &out, code, raiseLine(1, 1, 0, 0), 1)
		requireNothingOnStderr(t, &errOut)
		if racing.updates != 2 {
			t.Fatalf("the raise made %d conditional updates, want one for each claim: a claim a write changed first is left, not written again", racing.updates)
		}
		after := epochLeaderClaim(t, registry, changed)
		if renewal.Load() == 0 || after.Revision != renewal.Load() || after.HolderEpoch() != before[changed].HolderEpoch() {
			t.Fatalf("after the raise the leader holds %+v for %s, want the renewal that landed first at revision %d, at the epoch %d it had", after, changed, renewal.Load(), before[changed].HolderEpoch())
		}
		requireRaised(t, registry, map[string]store.RoleClaim{raised: before[raised]})
	})

	t.Run("a claim whose lookup failed: counted as failed, named, exit 1, and raised by the next run", func(t *testing.T) {
		t.Parallel()
		const failed, raised = "raise-lookup-a", "raise-lookup-b"
		lookups := testnats.StartFailedLookups(t, testnats.URL(t), "$KV."+bus.RoleClaimBucket+"."+failed)
		registry := openEpochListenerStore(t, setupPublishTestClientOn(t, lookups.URL()))
		before := grantRaiseRoles(t, registry, failed, raised)
		var out, errOut, nextOut, nextErrOut bytes.Buffer

		lookups.Fail()
		code := raiseHolderEpochs(testwait.Context(t), registry, &out, &errOut)
		lookups.Mend(t)

		requireRaiseAnswer(t, &out, code, raiseLine(1, 0, 0, 1), 1)
		if named := errOut.String(); !strings.Contains(named, "raise role "+failed+"'s holder epoch") || !strings.Contains(named, testnats.LookupFailed) {
			t.Fatalf("the raise wrote %q to standard error, want %s and %q", named, failed, testnats.LookupFailed)
		}

		code = raiseHolderEpochs(testwait.Context(t), registry, &nextOut, &nextErrOut)

		requireRaiseAnswer(t, &nextOut, code, raiseLine(2, 0, 0, 0), 0)
		requireNothingOnStderr(t, &nextErrOut)
		requireRaised(t, registry, before)
	})

	t.Run("an unreadable record: counted, left, exit 1", func(t *testing.T) {
		t.Parallel()
		const unreadable = "raise-unreadable-c"
		client := setupPublishTestClient(t)
		registry := openEpochListenerStore(t, client)
		before := grantRaiseRoles(t, registry, "raise-unreadable-a", "raise-unreadable-b")
		record := []byte(`{"holder_session_id":7}`)
		if _, err := store.DecodeRoleClaim(record); !errors.Is(err, store.ErrMalformedRoleClaim) {
			t.Fatalf("UNKNOWN: the record %s decodes (%v), so the row tests nothing", record, err)
		}
		roles, err := client.JS().KeyValue(bus.RoleClaimBucket)
		if err != nil {
			t.Fatalf("open the role bucket: %v", err)
		}
		stored, err := roles.Put(unreadable, record)
		if err != nil {
			t.Fatalf("store the unreadable record under %s: %v", unreadable, err)
		}
		var out, errOut bytes.Buffer

		code := raiseHolderEpochs(testwait.Context(t), registry, &out, &errOut)

		requireRaiseAnswer(t, &out, code, raiseLine(2, 0, 1, 0), 1)
		requireNothingOnStderr(t, &errOut)
		entry, err := roles.Get(unreadable)
		if err != nil || entry.Revision() != stored || !bytes.Equal(entry.Value(), record) {
			t.Fatalf("after the raise %s holds %v (%v), want the unreadable record %s left at revision %d", unreadable, entry, err, record, stored)
		}
		requireRaised(t, registry, before)
	})

	t.Run("a raise that cannot wait: counted as failed, exit 1", func(t *testing.T) {
		t.Parallel()
		const aheadFirst, aheadSecond = "raise-wait-y", "raise-wait-z"
		client := setupPublishTestClient(t)
		held := &listenerClock{now: time.Now().Add(-time.Second)}
		var armed atomic.Bool
		var reads atomic.Int64
		waiting := make(chan struct{})
		registry := openEpochListenerStore(t, client, store.WithEpochClock(func() time.Time {
			if armed.Load() && reads.Add(1) == raiseWaitReads {
				close(waiting)
			}
			return held.Now()
		}))
		before := grantRaiseRoles(t, registry, "raise-wait-a", "raise-wait-b")
		held.Advance(time.Second)
		other := openEpochListenerStore(t, client, store.WithEpochClock(func() time.Time { return held.Now().Add(time.Hour) }))
		standing := grantRaiseRoles(t, other, aheadFirst, aheadSecond)
		for role, claim := range standing {
			if claim.HolderEpoch() <= uint64(held.Now().UnixMicro()) {
				t.Fatalf("UNKNOWN: the claim of %s carries epoch %d, not one ahead of the raising registry's clock, so the row tests nothing", role, claim.HolderEpoch())
			}
		}
		ctx, cancel := context.WithCancel(testwait.Context(t))
		defer cancel()
		go func() {
			select {
			case <-waiting:
				cancel()
			case <-ctx.Done():
			}
		}()
		var out, errOut bytes.Buffer
		armed.Store(true)

		code := raiseHolderEpochs(ctx, registry, &out, &errOut)

		armed.Store(false)
		if reads.Load() < raiseWaitReads {
			t.Fatalf("the raise read its registry's clock %d times, want at least %d: it never waited on %s's claim ahead of the clock", reads.Load(), raiseWaitReads, aheadFirst)
		}
		requireRaiseAnswer(t, &out, code, raiseLine(2, 0, 0, 2), 1)
		const prefix = "envoy-listener " + raiseHolderEpochsCommand + ": "
		if !strings.HasPrefix(errOut.String(), prefix) {
			t.Fatalf("the raise wrote %q to standard error, want its failures after %q", errOut.String(), prefix)
		}
		for role, claim := range standing {
			failure := fmt.Sprintf("raise role %s's holder epoch: %v", role, context.Canceled)
			if n := strings.Count(errOut.String(), failure); n != 1 {
				t.Fatalf("the raise wrote %q to standard error, naming %q %d times, want once", errOut.String(), failure, n)
			}
			if after := epochLeaderClaim(t, registry, role); !reflect.DeepEqual(after, claim) {
				t.Fatalf("after the raise the leader holds %+v for %s, want the claim ahead of the clock %+v left as it was", after, role, claim)
			}
		}
		requireRaised(t, registry, before)
	})

	t.Run("a result line it cannot write: exit 1", func(t *testing.T) {
		t.Parallel()
		registry := openEpochListenerStore(t, setupPublishTestClient(t))
		before := grantRaiseRoles(t, registry, "raise-unwritten-a")
		var errOut bytes.Buffer

		code := raiseHolderEpochs(testwait.Context(t), registry, refusingWriter{}, &errOut)

		if code != 1 || !strings.Contains(errOut.String(), errResultLineRefused.Error()) {
			t.Fatalf("the raise whose result line was refused answered %d and wrote %q to standard error, want 1 and the refusal %q", code, errOut.String(), errResultLineRefused)
		}
		requireRaised(t, registry, before)
	})

	t.Run("its help prints once on standard output and exits 0", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, exit := runRaiseCommand(t, cmdtest.Build(t, "envoy-listener"), []string{}, "--help")

		if exit != 0 || stderr != "" || stdout != raiseHolderEpochsHelp {
			t.Fatalf("raise-holder-epochs --help exited %d and wrote %q to standard output and %q to standard error, want 0, the help %q on standard output and nothing on standard error", exit, stdout, stderr, raiseHolderEpochsHelp)
		}
	})
}
