package main

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// keptLaneCountedCallers includes the kept lane and the senders it uses, whose own counts it must
// leave unchanged. SDK requests still count under none; lane discovery's operation, unlike its
// SDK request, belongs to the kept lane rather than stream_subjects.
var keptLaneCountedCallers = []string{`caller="kept_lane"`, `caller="stored_read"`, `caller="stream_state"`, `caller="stored_publish"`, `caller="stream_subjects"`}

// keptLaneBankCounts reads the sender callers from one scrape of the bank's cut. includeSDK also
// checks SDK requests, whose caller stays none; other rows exclude the holder resolution's
// independent bucket requests.
func keptLaneBankCounts(t *testing.T, registry *metrics.Registry, includeSDK bool) map[string]uint64 {
	t.Helper()
	counts := map[string]uint64{}
	text := registry.Text(bus.JetStreamAPIAttemptsMetric, bus.JetStreamAPIAnswersMetric, bus.JetStreamAPIRawRefusalsMetric, bus.JetStreamOperationOutcomesMetric)
	for line := range strings.Lines(string(text)) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		series, value, ok := strings.Cut(line, " ")
		if !ok {
			t.Fatalf("the bank's scrape holds a line with no value: %q", line)
		}
		if !(includeSDK && strings.Contains(series, `caller="none"`)) &&
			!slices.ContainsFunc(keptLaneCountedCallers, func(caller string) bool { return strings.Contains(series, caller) }) {
			continue
		}
		n, err := strconv.ParseUint(value, 10, 64)
		if err != nil {
			t.Fatalf("the bank's scrape holds a count that is no whole number: %q", line)
		}
		counts[series] = n
	}
	return counts
}

// keptLaneRead is one raw request of family the kept lane made, answered with code, and its
// operation's outcome.
func keptLaneRead(family, code string) map[string]uint64 {
	outcome := "success"
	if code != "none" {
		outcome = "coded_error"
	}
	return map[string]uint64{
		bus.JetStreamAPIAttemptsMetric + `{family="` + family + `",origin="raw",caller="kept_lane"}`:                           1,
		bus.JetStreamAPIAnswersMetric + `{family="` + family + `",origin="raw",caller="kept_lane",code="` + code + `"}`:        1,
		bus.JetStreamOperationOutcomesMetric + `{caller="kept_lane",kind="api",outcome="` + outcome + `",code="` + code + `"}`: 1,
	}
}

// keptLanePublish is n publishes of the kept lane that returned outcome with code.
func keptLanePublish(outcome, code string, n uint64) map[string]uint64 {
	return map[string]uint64{bus.JetStreamOperationOutcomesMetric + `{caller="kept_lane",kind="publish",outcome="` + outcome + `",code="` + code + `"}`: n}
}

// keptLaneCounts is parts added up, series by series.
func keptLaneCounts(parts ...map[string]uint64) map[string]uint64 {
	counts := map[string]uint64{}
	for _, part := range parts {
		for series, n := range part {
			counts[series] += n
		}
	}
	return counts
}

// keptLaneCountsText is counts one to a line, in the order of their series.
func keptLaneCountsText(counts map[string]uint64) string {
	var b strings.Builder
	for _, series := range slices.Sorted(maps.Keys(counts)) {
		fmt.Fprintf(&b, "  %s = %d\n", series, counts[series])
	}
	return b.String()
}

// Each JetStream API request the kept lane makes, each error it gets, and each of its publishes
// counts under the caller kept_lane, and under no caller of the senders it goes through, which
// gain nothing (docs/architecture.md, "JetStream API families and callers"): the sweep's read of
// the stream's state and its lane-head read of a lane with no copy, which JetStream answers 10037
// (no message), the keep onto the lane with its read back, the walk's reads, cursor writes and
// forward to the role's holder, a takeover's copy onto the lane (keepTakenRoleFrame), a takeover's
// handover copy onto the successor's agent subject (handOverDirectFrame), and a cursor write the
// stream refuses, 10071 (wrong last sequence). Each row reads the bank's own cut, as a scrape
// serves it, before and after its call; a row fails where a request counts under stored_read,
// stream_state or stored_publish, as each did before the kept lane passed its caller.
func TestTheKeptLanesRequestsCountUnderKeptLaneAlone(t *testing.T) {
	t.Parallel()
	bank := bus.NewJetStreamAPIBank(metrics.NewProcessIdentity())
	registry := metrics.New()
	bank.Register(registry)
	harness := newListenerDeliveryHarnessOn(t, setupPublishTestClient(t, bus.WithJetStreamAPIBank(bank),
		bus.WithKeepInterval(time.Hour), bus.WithStreamSubjectsRefresh(time.Hour)))
	cfg := harness.config
	holdDeliveryBounds(&cfg)
	ctx := testwait.Context(t)
	const (
		role     = "kept-lane-jsapi"
		holder   = "ses_kept_lane_jsapi_holder"
		previous = "ses_kept_lane_jsapi_previous"
	)
	lane := keptLane{role: role}

	row := func(name string, want map[string]uint64, call func(t *testing.T)) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			includeSDK := false
			for series := range want {
				includeSDK = includeSDK || strings.Contains(series, `origin="sdk"`)
			}
			before := keptLaneBankCounts(t, registry, includeSDK)
			call(t)
			after := keptLaneBankCounts(t, registry, includeSDK)
			moved := map[string]uint64{}
			for series, n := range after {
				if d := n - before[series]; d != 0 {
					moved[series] = d
				}
			}
			if !maps.Equal(moved, want) {
				t.Errorf("the bank counted\n%swant\n%sthe listener log:\n%s", keptLaneCountsText(moved), keptLaneCountsText(want), harness.logs.String())
			}
		})
	}

	row("the sweep's read of the stream's identity and last sequence", keptLaneRead("STREAM.INFO", "none"), func(t *testing.T) {
		if _, ok := newKeptRoleSweep().begin(ctx, cfg); !ok {
			t.Fatalf("the sweep could not read the stream's identity; the listener log says why:\n%s", harness.logs.String())
		}
	})
	row("lane discovery keeps its SDK request anonymous but attributes its operation", map[string]uint64{
		bus.JetStreamAPIAttemptsMetric + `{family="STREAM.INFO",origin="sdk",caller="none"}`:                   1,
		bus.JetStreamAPIAnswersMetric + `{family="STREAM.INFO",origin="sdk",caller="none",code="none"}`:        1,
		bus.JetStreamOperationOutcomesMetric + `{caller="kept_lane",kind="api",outcome="success",code="none"}`: 1,
	}, func(t *testing.T) {
		if _, err := keptRoleLanes(ctx, cfg, role, &keptRoleGuard{}); err != nil {
			t.Fatalf("discover the role's keep-time lanes: %v", err)
		}
	})
	row("the sweep's lane-head read of a lane with no copy", keptLaneRead("STREAM.MSG.GET", "10037"), func(t *testing.T) {
		var hold keptSweepHold
		if laneHasCopiesLeft(ctx, cfg, lane, []walkedKeptCopy{{seq: 1}}, &hold, &keptRoleGuard{}) {
			t.Fatalf("a lane with no copy reads as one with copies left")
		}
	})
	row("the keep onto the lane and its read back", keptLaneCounts(keptLanePublish("success", "none", 1), keptLaneRead("STREAM.MSG.GET", "none")), func(t *testing.T) {
		if _, err := keepRoleMessage(cfg, role, listenerTestEnvelope(contracts.RoleTopicPrefix+role, "kept-lane-jsapi-keep"), bus.Keep{}); err != nil {
			t.Fatalf("keep a copy on the lane: %v; the listener log says why:\n%s", err, harness.logs.String())
		}
	})

	claimRoleWith(t, harness, holder, role, liveRoleActEntry)
	head, err := readKeptLaneHead(ctx, harness.client, lane)
	if err != nil || !head.left {
		t.Fatalf("read the lane's head: %+v, %v; want the kept copy left on it", head, err)
	}
	// The walk reads the copy and, past it, finds nothing (10037); it writes the cursor's claim,
	// forwards the copy to the holder and confirms the cursor: three publishes.
	row("the walk's reads, cursor writes and forward to the holder", keptLaneCounts(keptLaneRead("STREAM.MSG.GET", "none"), keptLaneRead("STREAM.MSG.GET", "10037"),
		keptLanePublish("success", "none", 3)), func(t *testing.T) {
		result, err := walkKeptRole(ctx, cfg, lane, holder, liveRoleActEntry, head, time.Now)
		if err != nil || result.forwarded != 1 {
			t.Fatalf("walk the lane for its holder: %+v, %v; want its one copy forwarded; the listener log says why:\n%s", result, err, harness.logs.String())
		}
	})
	row("a takeover's copy onto the lane", keptLanePublish("success", "none", 1), func(t *testing.T) {
		item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "kept-lane-jsapi-taken")
		if _, err := keepTakenRoleFrame(ctx, cfg, role, item, 7, bus.Keep{}); err != nil {
			t.Fatalf("copy a frame onto the lane: %v", err)
		}
	})
	row("a takeover's handover copy onto the successor's agent subject", keptLanePublish("success", "none", 1), func(t *testing.T) {
		data := marshalListenerEnvelope(t, listenerTestEnvelope(contracts.LegacyAgentSubject(previous), "kept-lane-jsapi-handed"))
		frame, kind := takenFrame(data, role, previous, true)
		if kind != takenDirectCopy {
			t.Fatalf("a handover pass takes a message to %s as %v; want a direct copy", previous, kind)
		}
		if err := handOverDirectFrame(ctx, cfg, previous, holder, frame, 9); err != nil {
			t.Fatalf("hand the message over: %v", err)
		}
	})
	row("a cursor write the stream refuses", keptLanePublish("coded_error", "10071", 1), func(t *testing.T) {
		stale := &roleKeepLaneCursor{cfg: cfg, role: role, subject: lane.cursorSubject()}
		if err := stale.write(ctx, bus.KeptRoleCursor{Kept: 1}); err == nil {
			t.Fatalf("a cursor write that names no cursor where the walk wrote one landed")
		}
	})
	row("a lane-head request whose send proves a max-payload refusal", map[string]uint64{
		bus.JetStreamAPIAttemptsMetric + `{family="STREAM.MSG.GET",origin="raw",caller="kept_lane"}`:                  1,
		bus.JetStreamAPIRawRefusalsMetric + `{family="STREAM.MSG.GET",caller="kept_lane",cause="max_payload"}`:        1,
		bus.JetStreamOperationOutcomesMetric + `{caller="kept_lane",kind="api",outcome="returned_error",code="none"}`: 1,
	}, func(t *testing.T) {
		// The role filter is JSON in a STREAM.MSG.GET body, not the API subject. nats.go refuses
		// that body at the raw sender; no request reaches JetStream and no answer counts.
		tooLarge := keptLane{role: strings.Repeat("r", int(harness.client.Connection().MaxPayload())+1)}
		if _, err := readKeptLaneHead(ctx, harness.client, tooLarge); !errors.Is(err, bus.ErrTooLarge) {
			t.Fatalf("the oversized lane-head request did not return ErrTooLarge")
		}
	})
}
