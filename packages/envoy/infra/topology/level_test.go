//go:build unix

package topology_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	command "github.com/sjawhar/envoy/infra/topology"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const (
	neededLevel     = 2
	authorityFamily = "notifications.envoy.authority.>"
	fixtureCapacity = 64 << 20
)

// protectedStreams are the streams whose create captures a protected family, in the table's order.
var protectedStreams = []string{topology.Stream, topology.MailboxStream, topology.ControlStream}

func hubLevels(levels ...int) func(context.Context, int) (map[string]int, error) {
	return func(context.Context, int) (map[string]int, error) {
		servers := map[string]int{}
		for i, level := range levels {
			servers["hub-"+strconv.Itoa(i)] = level
		}
		return servers, nil
	}
}

func atLevel(setting int, servers func(context.Context, int) (map[string]int, error)) command.Levels {
	return command.Levels{Denying: neededLevel, Setting: setting, Servers: servers}
}

func unreadLevels(context.Context, int) (map[string]int, error) {
	return nil, errors.New("a client of an older login service is open")
}

func familyPublisher(family string) string {
	return command.GrantedUser("edge-b", otherKey, natsgrant.Permissions{Publish: []string{family}})
}

// momentaryClock takes the pauses of an apply that goes again after a momentary answer of the hub,
// and fails the test on any longer wait.
type momentaryClock struct {
	clock.Clock
	t *testing.T
}

func (c momentaryClock) Sleep(ctx context.Context, d time.Duration) error {
	if d > command.MomentaryPause {
		c.t.Errorf("the run waited %s on a clustered hub", d)
		return errors.New("the test takes no such wait")
	}
	return c.Clock.Sleep(ctx, d)
}

func levelFixture(t *testing.T, levels command.Levels, users ...string) command.Fixture {
	fixture := denyFixture(users...)
	fixture.Levels, fixture.Clock = levels, momentaryClock{clock.Real(), t}
	return fixture
}

func fixtureSizeArgs(streams ...string) []string {
	var args []string
	for _, store := range topology.Declared() {
		if !slices.Contains(streams, store.Name()) {
			continue
		}
		if store.Config().MaxBytes <= 0 {
			args = append(args, "--fixture-capacity", store.Name()+"="+strconv.Itoa(fixtureCapacity))
		}
		if store.MaxMsgSizeOwed != nil {
			args = append(args, "--fixture-msg-size", store.Name()+"="+strconv.Itoa(fixtureMsgSize))
		}
	}
	return args
}

type levelRun struct {
	code           int
	stdout, stderr string
	record         readRecord
}

func (h *commandHub) runAtLevel(t *testing.T, fixture command.Fixture, args []string) levelRun {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := fixture.Command(testwait.Context(t), args, &stdout, &stderr)
	run := levelRun{code: code, stdout: stdout.String(), stderr: stderr.String()}
	if args[0] == "apply" {
		run.record = readRecordOf(t, fixture.ConfigMaps["envoy/envoy-topology-report"])
	}
	return run
}

// of is the record's entries of stream itself and its subjects, by their reason or by a refusal.
func (r readRecord) of(stream string) (owed, refused []string) {
	for _, entry := range r.owed {
		if entry["store"] == stream && entry["consumer"] == "" && (entry["field"] == "" || entry["field"] == "subjects") && entry["reason"] != "lane key" {
			owed = append(owed, entry["reason"])
		}
	}
	for _, entry := range r.refused {
		if entry["store"] == stream && entry["consumer"] == "" && (entry["field"] == "" || entry["field"] == "subjects") {
			refused = append(refused, entry["hub"])
		}
	}
	return owed, refused
}

func (h *commandHub) deleteProtected(t *testing.T) {
	t.Helper()
	for _, name := range protectedStreams {
		if _, there := h.streamOf(t, name); there {
			h.delete(t, name)
		}
	}
}

// Before a stack's cut, apply makes a stream whose create captures protected families as soon as
// each of the hub's servers is at the login level those families need, and waits for nothing. With
// the stack's setting below that level it leaves the stream owed, and its record reads passed; with
// the setting high enough and a server below, or no reading, it leaves the stream owed and the
// record lists it as refused too, which holds the lift. At the level, a static user that can
// publish on one family bars that family's stream alone, and an accounts block that the layout
// record does not name bars each of them: the run exits 1 and lists the streams it did not make as
// refused, never as owed. A family that no row of the run adds bars nothing. In every case the row
// with no protected family is made. The breaks it catches are a wait on a clustered hub, a stream
// made below the level or over a fault, a fault that exits 0 or reads as owed, an awaited stream
// that reads as passed, and a withheld stream that stops another row.
func applyJudgesAFirstCreationByTheLoginLevel(t *testing.T, h *commandHub) {
	const waiting = "waiting for the auth service"
	t.Cleanup(func() { h.deleteProtected(t) })
	reached := atLevel(neededLevel, hubLevels(neededLevel, neededLevel+1, neededLevel))
	for _, row := range []struct {
		name          string
		fixture       command.Fixture
		block         string
		given         []string
		made          []string
		owed, refused []string
		code          int
		result        string
		says          string
	}{
		{name: "the setting below the level", fixture: levelFixture(t, atLevel(neededLevel-1, hubLevels(neededLevel, neededLevel, neededLevel))),
			given: protectedStreams, owed: protectedStreams, result: "passed"},
		{name: "a server below the level", fixture: levelFixture(t, atLevel(neededLevel, hubLevels(neededLevel, neededLevel-1, neededLevel))),
			given: protectedStreams, owed: protectedStreams, refused: protectedStreams, result: "refused"},
		{name: "no reading of the servers", fixture: levelFixture(t, atLevel(neededLevel, unreadLevels)),
			given: protectedStreams, owed: protectedStreams, refused: protectedStreams, result: "refused"},
		{name: "a static user that can publish on one family", fixture: levelFixture(t, reached, barrierPublisher()),
			given: protectedStreams, made: protectedStreams[1:], refused: protectedStreams[:1], code: 1, result: "refused",
			says: "no capture of notifications.envoy.hold.barrier: the static user edge-b"},
		{name: "a block whose layout record is absent", fixture: levelFixture(t, reached), block: strings.Repeat("a", 64),
			given: protectedStreams, refused: protectedStreams, code: 1, result: "refused", says: "the layout gate refuses"},
		{name: "a static user that can publish on a family the run does not add", fixture: levelFixture(t, reached, familyPublisher("notifications.envoy.control.>")),
			given: protectedStreams[:2], made: protectedStreams[:2], result: "passed"},
		{name: "every server at the level", fixture: levelFixture(t, reached), given: protectedStreams, made: protectedStreams, result: "passed"},
	} {
		t.Run(row.name, func(t *testing.T) {
			h.deleteProtected(t)
			h.delete(t, topology.MeasureStream)
			denyInput(t, "reserved")
			if row.block != "" {
				t.Setenv("ENVOY_TOPOLOGY_ACCOUNTS_BLOCK", row.block)
				row.fixture.ConfigMaps["envoy/envoy-deny-proofs"] = &command.FakeRecord{}
			}
			run := h.runAtLevel(t, row.fixture, h.args("apply", fixtureSizeArgs(row.given...)...))
			require.Equal(t, row.code, run.code, run.stderr)
			require.Equal(t, row.result, run.record.result)
			if row.says == "" {
				require.Empty(t, run.stderr)
			}
			require.Contains(t, run.stderr, row.says)
			_, there := h.streamOf(t, topology.MeasureStream)
			require.True(t, there, "apply left a row with no protected family unmade")
			for _, stream := range row.given {
				_, there := h.streamOf(t, stream)
				require.Equal(t, slices.Contains(row.made, stream), there, "%s stands", stream)
				owed, refused := run.record.of(stream)
				require.Equal(t, slices.Contains(row.owed, stream), slices.Equal(owed, []string{waiting}), "%s is owed as %v", stream, owed)
				require.Equal(t, slices.Contains(row.refused, stream), slices.Equal(refused, []string{"absent"}), "%s is refused as %v", stream, refused)
			}
		})
	}
	h.settle(t)
	theStreamsMadeAtTheLevelKeepTheirRows(t, h)
}

// The streams that the run at the level made hold their rows, the fields of the held update aside,
// and check finds nothing that is not owed. No stream but ENVOY_NOTIFICATIONS captures a
// notification of another's: a CI event stays out of it, and once ENVOY_CI_EVENTS is full it stores
// a notification still. ENVOY_NOTIFICATIONS and ENVOY_CONTROL each store their own pair of
// catch-up's records, by their own age, with no per-message TTL.
func theStreamsMadeAtTheLevelKeepTheirRows(t *testing.T, h *commandHub) {
	run := h.runAtLevel(t, levelFixture(t, atLevel(neededLevel, hubLevels(neededLevel))), h.args("check"))
	require.Equal(t, 0, run.code, run.stdout+run.stderr)
	requireOwedOnly(t, run.stdout)
	require.Contains(t, run.stdout, "stream ENVOY_NOTIFICATIONS: allow_batched is ")
	require.False(t, h.takesFastBatches(t, topology.Stream), "the create turned on fast batches, which only the held update does")
	made, _ := h.streamOf(t, topology.Stream)
	for _, lane := range rowOf(t, topology.Stream).HeldSubjects {
		require.NotContains(t, made.Subjects, lane, "the create captured a keyed lane, which only the held update adds")
	}

	lanes := map[string]string{topology.MailboxStream: "notifications.envoy.mailbox.", topology.ControlStream: "notifications.envoy.control.", topology.CIEventsStream: "notifications.ci."}
	for name := range h.admin.StreamNames(nats.Context(testwait.Context(t))) {
		config, there := h.streamOf(t, name)
		require.True(t, there)
		if name == topology.Stream {
			continue
		}
		for _, subject := range config.Subjects {
			lane, has := lanes[name]
			require.True(t, !strings.HasPrefix(subject, "notifications.") || has && strings.HasPrefix(subject, lane), "%s captures the notification subject %s", name, subject)
		}
	}

	for stream, want := range map[string]struct {
		age    time.Duration
		prefix string
	}{topology.Stream: {72 * time.Hour, "notifications.envoy.catchup."}, topology.ControlStream: {48 * time.Hour, "notifications.envoy.control.catchup."}} {
		config, _ := h.streamOf(t, stream)
		require.Equal(t, want.age, config.MaxAge, stream)
		require.False(t, config.AllowMsgTTL, stream)
		for _, record := range []string{"visibility", "witness"} {
			require.Equal(t, stream, h.stores(t, want.prefix+record))
		}
	}

	h.update(t, topology.CIEventsStream, func(config *nats.StreamConfig) { config.MaxBytes = 16 << 10 })
	t.Cleanup(func() { h.delete(t, topology.CIEventsStream) })
	const event = "notifications.ci.acme.widgets.workflow_job"
	for stored := 0; ; stored++ {
		ack, err := h.admin.Publish(event, bytes.Repeat([]byte("x"), 1<<10), nats.Context(testwait.Context(t)))
		if err != nil {
			require.ErrorContains(t, err, "maximum bytes exceeded")
			require.Positive(t, stored)
			break
		}
		require.Equal(t, topology.CIEventsStream, ack.Stream)
		require.Less(t, stored, 32, "ENVOY_CI_EVENTS takes more than its byte limit")
	}
	require.Equal(t, topology.Stream, h.stores(t, "notifications.agent.ses_full_ci_lane"))
}

func (h *commandHub) stores(t *testing.T, subject string) string {
	t.Helper()
	ack, err := h.admin.Publish(subject, []byte("record"), nats.Context(testwait.Context(t)))
	require.NoError(t, err, subject)
	return ack.Stream
}

func (h *commandHub) takesFastBatches(t *testing.T, stream string) bool {
	t.Helper()
	answer, err := h.adminConn.RequestWithContext(testwait.Context(t), "$JS.API.STREAM.INFO."+stream, nil)
	require.NoError(t, err)
	var info struct {
		Config *struct {
			AllowBatched bool `json:"allow_batched"`
		} `json:"config"`
	}
	require.NoError(t, json.Unmarshal(answer.Data, &info))
	require.NotNil(t, info.Config, "%s", answer.Data)
	return info.Config.AllowBatched
}

// apply reads the servers' level right before each create that adds a protected capture: a server
// that comes back below the level after the first create leaves the next stream unmade, awaited. The
// break it catches is one reading for the whole run.
func applyReadsTheLoginLevelBeforeEachCreate(t *testing.T, h *commandHub) {
	h.deleteProtected(t)
	t.Cleanup(func() { h.deleteProtected(t) })
	denyInput(t, "reserved")
	readings := 0
	levels := atLevel(neededLevel, func(ctx context.Context, needed int) (map[string]int, error) {
		readings++
		if _, made := h.streamOf(t, topology.Stream); made {
			return hubLevels(neededLevel, neededLevel, neededLevel-1)(ctx, needed)
		}
		return hubLevels(neededLevel, neededLevel, neededLevel)(ctx, needed)
	})
	run := h.runAtLevel(t, levelFixture(t, levels), h.args("apply", fixtureSizeArgs(protectedStreams...)...))
	require.Equal(t, 0, run.code, run.stderr)
	require.GreaterOrEqual(t, readings, len(protectedStreams))
	for i, stream := range protectedStreams {
		_, there := h.streamOf(t, stream)
		require.Equal(t, i == 0, there, "%s stands", stream)
	}
	require.Contains(t, run.stdout, "left stream ENVOY_MAILBOXES unmade: waiting for the auth service: of the hub's servers, hub-2 enforces login level 1")
}

// A standing stream that lacks one protected capture of its row is widened by an apply without the
// hold at the level, and is sent no update otherwise: owed below the setting, owed and refused in
// the record while the servers are not there, and barred with exit 1 where a static user can publish
// on the family. Under the hold, at the level, the missing capture is a refused difference as any
// other of a held row, fault or not, and exits 0; below the setting it is owed. check names the same
// outcome for the row, and sends no write. The breaks it catches are a capture added below the level
// or over a fault, a missing subject excused at the level, and a check that judges by another rule
// than apply.
func aStandingStreamIsWidenedByTheLoginLevel(t *testing.T, h *commandHub) {
	reached := atLevel(neededLevel, hubLevels(neededLevel, neededLevel, neededLevel))
	below := atLevel(neededLevel-1, hubLevels(neededLevel, neededLevel, neededLevel))
	for _, row := range []struct {
		name, hold    string
		levels        command.Levels
		users         []string
		code          int
		result        string
		owed, refused bool
		widened       bool
		checkCode     int
		checkSays     string
	}{
		{name: "under off, the setting below the level", hold: "off", levels: below, result: "passed", owed: true,
			checkSays: ": owed, waiting for the auth service: the stack's setting names login level 1"},
		{name: "under off, no reading", hold: "off", levels: atLevel(neededLevel, unreadLevels), result: "refused", owed: true, refused: true,
			checkSays: ": owed, waiting for the auth service: no reading of the login level"},
		{name: "under off, a fault", hold: "off", levels: reached, users: []string{familyPublisher(authorityFamily)}, code: 1, result: "refused", refused: true,
			checkCode: 1, checkSays: ": refused, no capture of " + authorityFamily + ": the static user edge-b"},
		{name: "under the hold, the setting below the level", hold: "reserved", levels: below, result: "passed", owed: true,
			checkSays: ": owed, waiting for the auth service: "},
		{name: "under the hold, a fault", hold: "reserved", levels: reached, users: []string{familyPublisher(authorityFamily)}, result: "refused", refused: true,
			checkCode: 1, checkSays: ": refused, no capture of " + authorityFamily},
		{name: "under the hold, at the level", hold: "reserved", levels: reached, result: "refused", refused: true, checkCode: 1},
		{name: "under off, at the level", hold: "off", levels: reached, result: "passed", widened: true, checkCode: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			h.update(t, topology.Stream, func(config *nats.StreamConfig) {
				config.Subjects = slices.DeleteFunc(config.Subjects, func(subject string) bool { return subject == authorityFamily })
			})
			denyInput(t, row.hold)
			watch := h.watchWrites(t)
			check := h.runAtLevel(t, levelFixture(t, row.levels, row.users...), h.args("check"))
			require.Equal(t, row.checkCode, check.code, check.stdout+check.stderr)
			lacks := slices.IndexFunc(lines(check.stdout), func(line string) bool {
				return strings.HasPrefix(line, "stream ENVOY_NOTIFICATIONS: subjects is ") && strings.Contains(line, `"`+authorityFamily+`"`)
			})
			require.GreaterOrEqual(t, lacks, 0, check.stdout)
			require.Contains(t, lines(check.stdout)[lacks], row.checkSays)
			require.Empty(t, watch.take(t), "check sent a write")

			run := h.runAtLevel(t, levelFixture(t, row.levels, row.users...), h.args("apply"))
			require.Equal(t, row.code, run.code, run.stderr)
			require.Equal(t, row.result, run.record.result, "%+v", run.record)
			owed, refused := run.record.of(topology.Stream)
			require.Equal(t, row.owed, slices.Equal(owed, []string{"waiting for the auth service"}), "%v", owed)
			require.Equal(t, row.refused, len(refused) == 1, "%v", refused)
			config, _ := h.streamOf(t, topology.Stream)
			require.Equal(t, row.widened, slices.Contains(config.Subjects, authorityFamily), "%v", config.Subjects)
			require.Equal(t, row.widened, len(watch.take(t)) > 0, "the writes apply sent")
		})
	}
}

// On a cut stack's hub that lacks ENVOY_NOTIFICATIONS the topology Job makes none of it, whatever the
// level: with no reading it leaves the stream owed and its record passed; at the level the record
// names the stream and its declared consumer refused, since only held provisioning makes them then,
// and a fault of the deny read, which bars a capture this run does not add, changes neither that nor
// the exit. The breaks it catches are a stream made after the cut, a cut stack whose lift a missing
// reading holds, and a missing reserved stream left out of the record.
func applyMakesNoProtectedStreamOnACutStack(t *testing.T, h *commandHub) {
	h.delete(t, topology.Stream)
	reached := atLevel(neededLevel, hubLevels(neededLevel, neededLevel, neededLevel))
	args := append([]string{"apply", "--servers", h.url, "--seed-file", h.postCutSeedFile}, fixtureMsgSizeArgs()...)
	for _, row := range []struct {
		name          string
		levels        command.Levels
		users         []string
		result        string
		owed, refused bool
	}{
		{"no reading", atLevel(neededLevel, unreadLevels), nil, "passed", true, false},
		{"a server below the level", atLevel(neededLevel, hubLevels(neededLevel-1)), nil, "refused", true, true},
		{"at the level", reached, nil, "refused", false, true},
		{"at the level with a fault", reached, []string{barrierPublisher()}, "refused", false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			recordInput(t, "reserved")
			denyInput(t, "reserved")
			t.Setenv("ENVOY_TOPOLOGY_AUTH_SWITCH", "on")
			run := h.runAtLevel(t, levelFixture(t, row.levels, row.users...), args)
			require.Equal(t, 0, run.code, run.stderr)
			require.Equal(t, row.result, run.record.result)
			owed, refused := run.record.of(topology.Stream)
			require.Equal(t, row.owed, slices.Equal(owed, []string{"waiting for the auth service"}), "%v", owed)
			require.Equal(t, row.refused, slices.Equal(refused, []string{"absent"}), "%v", refused)
			consumer := map[string]string{"store": topology.Stream, "consumer": topology.ClickHouseNotificationsDurable, "field": "", "hub": "absent", "row": "declared"}
			require.Equal(t, row.refused && !row.owed, slices.ContainsFunc(run.record.refused, func(entry map[string]string) bool {
				return maps.Equal(entry, consumer)
			}), "%v", run.record.refused)
			_, there := h.streamOf(t, topology.Stream)
			require.False(t, there, "apply made ENVOY_NOTIFICATIONS after the cut")
		})
	}
}

// deny-check names each family the run would add by the same judgement: denied, with exit 0, where
// the servers are at the level and the deny read finds no fault, and not judged, with what it waits
// for and exit 0, below it. A fault refuses whatever the level. The break it catches is a deny-check
// that still calls a family unread once the level is known.
func denyCheckNamesWhatTheLevelReaches(t *testing.T, h *commandHub) {
	h.delete(t, topology.Stream)
	denyInput(t, "reserved")
	args := h.args("deny-check", fixtureMsgSizeArgs()...)
	reached := h.runAtLevel(t, levelFixture(t, atLevel(neededLevel, hubLevels(neededLevel))), args)
	require.Equal(t, 0, reached.code, reached.stderr)
	require.Equal(t, familyLines("family <family> of stream ENVOY_NOTIFICATIONS: denied to each client that is no writer of it", notificationFamilies), lines(reached.stdout))

	awaited := h.runAtLevel(t, levelFixture(t, atLevel(neededLevel, hubLevels(neededLevel-1)), barrierPublisher()), args)
	require.Equal(t, 1, awaited.code)
	require.Len(t, lines(awaited.stdout), len(notificationFamilies)-1)
	for _, line := range lines(awaited.stdout) {
		require.Contains(t, line, ": not judged: waiting for the auth service: of the hub's servers, hub-0 enforces login level 1")
	}
	require.Len(t, lines(awaited.stderr), 1)
	require.Contains(t, awaited.stderr, "family notifications.envoy.hold.barrier of stream ENVOY_NOTIFICATIONS refused: the static user edge-b")
}
