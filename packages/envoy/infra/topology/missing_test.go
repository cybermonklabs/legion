//go:build unix

package topology_test

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	command "github.com/sjawhar/envoy/infra/topology"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

const (
	interestsStream = "KV_" + topology.InterestBucket
	rolesStream     = "KV_" + topology.RoleClaimBucket
	answerStream    = "KV_" + bus.PrivacyAnswerBucket
	answerSubject   = "$KV." + bus.PrivacyAnswerBucket + "." + bus.PrivacyAnswerKey
)

// applyUnder runs apply under the hold with repair as ENVOY_COPIED_BUCKET_REPAIR, unset where it is empty.
func (h *commandHub) applyUnder(t *testing.T, repair string, record *command.FakeRecord) (int, string, string) {
	t.Helper()
	recordInput(t, "reserved")
	if repair == "" {
		unsetenv(t, "ENVOY_COPIED_BUCKET_REPAIR")
	} else {
		t.Setenv("ENVOY_COPIED_BUCKET_REPAIR", repair)
	}
	var stdout, stderr bytes.Buffer
	code := command.CommandWithRecord(testwait.Context(t), h.args("apply"), &stdout, &stderr, record)
	return code, stdout.String(), stderr.String()
}

func (h *commandHub) requireStream(t *testing.T, name string, want bool) {
	t.Helper()
	_, there := h.streamOf(t, name)
	require.Equal(t, want, there, "whether the hub holds %s", name)
}

// privacyAnswer is the answer the bucket's leader holds, empty where it holds none.
func (h *commandHub) privacyAnswer(t *testing.T) string {
	t.Helper()
	held, err := h.admin.GetLastMsg(answerStream, answerSubject, nats.Context(testwait.Context(t)))
	if err != nil {
		require.ErrorIs(t, err, nats.ErrMsgNotFound)
		return ""
	}
	return string(held.Data)
}

func createdRecord(t *testing.T, held createdStores) *command.FakeRecord {
	t.Helper()
	text, err := json.Marshal(held)
	require.NoError(t, err)
	return &command.FakeRecord{Data: map[string]string{"created": string(text)}}
}

// A create word makes each store it names again, once: the same word names a store that is lost after it
// as missing, and a run without a word drops the list. The break it catches is a word left in a
// deployment that makes a later loss again, empty, with nobody told.
func aWordMakesWhatItNamesOnce(t *testing.T, h *commandHub) {
	const word = "create:" + bus.PrivacyAnswerBucket + "," + topology.InterestBucket
	h.without(t, interestsStream, answerStream)
	record := &command.FakeRecord{}
	code, stdout, stderr := h.applyUnder(t, word, record)
	require.Equal(t, 0, code, stderr)
	require.Contains(t, lines(stdout), "made stream "+interestsStream)
	require.Contains(t, lines(stdout), "made stream "+answerStream)
	made := readRecordOf(t, record).created
	require.NotNil(t, made)
	require.Equal(t, word, made.Word)
	require.ElementsMatch(t, []string{bus.PrivacyAnswerBucket, topology.InterestBucket}, made.Made)
	require.True(t, made.Done)
	require.Equal(t, bus.PrivacyAnswerRestricted, h.privacyAnswer(t))

	h.delete(t, interestsStream)
	code, _, stderr = h.applyUnder(t, word, record)
	require.Equal(t, 1, code, "a word that is done made a store that was lost after it")
	require.Contains(t, stderr, "stream "+interestsStream+" is missing")
	h.requireStream(t, interestsStream, false)
	require.Equal(t, made, readRecordOf(t, record).created)

	code, _, stderr = h.applyUnder(t, "", record)
	require.Equal(t, 1, code)
	require.Contains(t, stderr, "stream "+interestsStream+" is missing")
	require.Nil(t, readRecordOf(t, record).created)
}

// A run notes each name before it sends the create, so a run that cannot note one leaves that store
// unmade, and the next run of the word goes on from there.
func aWordGoesOnAfterAnInterruptedRun(t *testing.T, h *commandHub) {
	const word = "create:" + topology.InterestBucket + "," + topology.RoleClaimBucket
	h.without(t, interestsStream, rolesStream)
	record := &command.FakeRecord{BeforeWrite: func(f *command.FakeRecord, write int) {
		if write == 3 {
			f.Version++
		}
	}}
	code, _, stderr := h.applyUnder(t, word, record)
	require.Equal(t, 1, code)
	require.Contains(t, stderr, topology.RoleClaimBucket+" is not made")
	h.requireStream(t, interestsStream, true)
	h.requireStream(t, rolesStream, false)
	require.Equal(t, &createdStores{Word: word, Made: []string{topology.InterestBucket}}, readRecordOf(t, record).created)

	record.BeforeWrite = nil
	code, _, stderr = h.applyUnder(t, word, record)
	require.Equal(t, 0, code, stderr)
	h.requireStream(t, rolesStream, true)
	require.Equal(t, &createdStores{Word: word, Made: []string{topology.InterestBucket, topology.RoleClaimBucket}, Done: true},
		readRecordOf(t, record).created)
}

// The privacy answer that a word's run made again and left empty becomes restricted, and one that
// Dispatch has written since stays. A first creation writes none.
func aRestoredPrivacyAnswerStartsRestricted(t *testing.T, h *commandHub) {
	const word = "create:" + bus.PrivacyAnswerBucket
	for _, row := range []struct{ name, held, want string }{
		{"an answer of Dispatch's", bus.PrivacyAnswerOpen, bus.PrivacyAnswerOpen},
		{"an empty store", "", bus.PrivacyAnswerRestricted},
	} {
		t.Run(row.name, func(t *testing.T) {
			h.without(t, answerStream)
			h.makeReserved(t, rowOf(t, answerStream))
			if row.held != "" {
				_, err := h.admin.Publish(answerSubject, []byte(row.held), nats.Context(testwait.Context(t)))
				require.NoError(t, err)
			}
			code, _, stderr := h.applyUnder(t, word, createdRecord(t, createdStores{Word: word, Made: []string{bus.PrivacyAnswerBucket}}))
			require.Equal(t, 0, code, stderr)
			require.Equal(t, row.want, h.privacyAnswer(t))
		})
	}
	for _, repair := range []string{"", "create"} {
		t.Run("a first creation under "+repair, func(t *testing.T) {
			h.without(t, answerStream)
			code, _, stderr := h.applyUnder(t, repair, &command.FakeRecord{})
			require.Equal(t, 0, code, stderr)
			h.requireStream(t, answerStream, true)
			require.Empty(t, h.privacyAnswer(t))
		})
	}
}

// A word names a reader by its durable name. It makes the reader on a stream that stands, and never the
// stream that the reader needs.
func aWordNamesAReader(t *testing.T, h *commandHub) {
	const ci = "create:" + topology.ClickHouseCIDurable
	require.NoError(t, h.admin.DeleteConsumer(topology.CIEventsStream, topology.ClickHouseCIDurable, nats.Context(testwait.Context(t))))
	record := &command.FakeRecord{}
	code, stdout, stderr := h.applyUnder(t, ci, record)
	require.Equal(t, 0, code, stderr)
	require.Contains(t, lines(stdout), "made consumer "+topology.ClickHouseCIDurable+" on stream "+topology.CIEventsStream)
	require.Equal(t, &createdStores{Word: ci, Made: []string{topology.ClickHouseCIDurable}, Done: true}, readRecordOf(t, record).created)

	const notifications = "create:" + topology.ClickHouseNotificationsDurable
	h.delete(t, topology.Stream)
	record = &command.FakeRecord{}
	code, _, stderr = h.applyUnder(t, notifications, record)
	require.Equal(t, 1, code)
	require.Contains(t, stderr, "stream "+topology.Stream+" is missing")
	h.requireStream(t, topology.Stream, false)
	require.Equal(t, &createdStores{Word: notifications, Made: []string{}}, readRecordOf(t, record).created)
}

// A word that names ENVOY_NOTIFICATIONS makes it under the hold with its consumer, without the captures
// that wait for the auth service, and is done with that. create:all makes every store that is missing.
func aWordMakesAReservedStream(t *testing.T, h *commandHub) {
	const word = "create:" + topology.Stream
	h.delete(t, topology.Stream)
	record := &command.FakeRecord{}
	code, stdout, stderr := h.applyUnder(t, word, record)
	require.Equal(t, 0, code, stderr)
	require.ElementsMatch(t, notificationFamilies, withheldBy(stdout))
	made, there := h.streamOf(t, topology.Stream)
	require.True(t, there)
	require.False(t, slices.ContainsFunc(made.Subjects, func(subject string) bool { return slices.Contains(notificationFamilies, subject) }), "%v", made.Subjects)
	require.Contains(t, lines(stdout), "made consumer "+topology.ClickHouseNotificationsDurable+" on stream "+topology.Stream)
	withReaders := append([]string{topology.Stream}, durablesOf(rowOf(t, topology.Stream))...)
	require.Equal(t, &createdStores{Word: word, Made: withReaders, Done: true},
		readRecordOf(t, record).created)

	lost := []string{topology.Stream, topology.MeasureStream, interestsStream, rolesStream}
	h.without(t, lost...)
	record = &command.FakeRecord{}
	code, _, stderr = h.applyUnder(t, "create:all", record)
	require.Equal(t, 0, code, stderr)
	for _, name := range lost {
		h.requireStream(t, name, true)
	}
	all := readRecordOf(t, record).created
	require.ElementsMatch(t, append(withReaders, topology.MeasureStream, topology.InterestBucket, topology.RoleClaimBucket), all.Made)
	require.True(t, all.Done)
}

// With the hold off, create:all makes each store of the run's set on a hub that holds none, the
// notification stream and every copied bucket among them, and names each in its output and in the record.
// The break it catches is a lost hub that one run does not bring back.
func aWordFillsAnEmptyHubWithoutTheHold(t *testing.T, h *commandHub) {
	const word = "create:all"
	h.without(t, h.streamNames(t)...)
	recordInput(t, "off")
	t.Setenv("ENVOY_COPIED_BUCKET_REPAIR", word)
	record := &command.FakeRecord{}
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, command.CommandWithRecord(testwait.Context(t), h.args("apply"), &stdout, &stderr, record), stderr.String())

	printed := lines(stdout.String())
	var streams, names []string
	for _, store := range defaultRows() {
		stream := store.Name()
		require.Contains(t, printed, "made stream "+stream)
		streams = append(streams, stream)
		switch {
		case store.Bucket != nil:
			names = append(names, store.Bucket.Bucket)
		case store.Object != nil:
			names = append(names, store.Object.Bucket)
		default:
			names = append(names, stream)
		}
		for _, durable := range durablesOf(store) {
			require.Contains(t, printed, "made consumer "+durable+" on stream "+stream)
			names = append(names, durable)
		}
	}
	require.ElementsMatch(t, streams, h.streamNames(t))
	made := readRecordOf(t, record).created
	require.NotNil(t, made)
	require.Equal(t, word, made.Word)
	require.ElementsMatch(t, names, made.Made)
	require.True(t, made.Done)
}

// A release that no longer declares a name takes the word that an earlier release has done.
func aDoneWordMayNameARowOfAnotherRelease(t *testing.T, h *commandHub) {
	done := createdStores{Word: "create:envoy_absent", Made: []string{"envoy_absent"}, Done: true}
	record := createdRecord(t, done)
	code, _, stderr := h.applyUnder(t, done.Word, record)
	require.Equal(t, 0, code, stderr)
	require.Equal(t, &done, readRecordOf(t, record).created)
}

//nolint:paralleltest // it sets the environment, and each three-member cluster runs alone in the shared issue pod.
func TestTopologyApplyMakesWhatItMayOnOneHub(t *testing.T) {
	h := startHub(t, calloutBinary(t), false, "")
	// It runs before the first prepare, while the hub holds few streams that it has to delete.
	t.Run("a word fills an empty hub without the hold", func(t *testing.T) { aWordFillsAnEmptyHubWithoutTheHold(t, h) })
	for _, row := range []struct {
		name string
		run  func(t *testing.T, h *commandHub)
	}{
		{"a word makes what it names once", aWordMakesWhatItNamesOnce},
		{"a word goes on after an interrupted run", aWordGoesOnAfterAnInterruptedRun},
		{"a restored privacy answer starts restricted", aRestoredPrivacyAnswerStartsRestricted},
		{"a word names a reader", aWordNamesAReader},
		{"a word makes a reserved stream", aWordMakesAReservedStream},
		{"a done word may name a row of another release", aDoneWordMayNameARowOfAnotherRelease},
	} {
		t.Run(row.name, func(t *testing.T) {
			h.prepare(t)
			row.run(t, h)
		})
	}
}

// On the native servers the release's own gate withholds both captures of ENVOY_MAILBOXES, whatever
// ENVOY_COPIED_BUCKET_REPAIR says: apply names the stream that the hub lacks as owed to the auth service,
// sends no write, exits 0 and records the stream owed. The breaks it catches are a stream made before its
// captures are denied to other clients, and a wait that fails the topology Job as a lost store.
//
//nolint:paralleltest // it sets the environment, and each three-member cluster runs alone in the shared issue pod.
func TestTopologyApplyOwesTheMailboxStreamToTheAuthService(t *testing.T) {
	h := startNamedHub(t, "envoy-native-test")
	apply := []string{"apply", "--set", "native", "--servers", h.url, "--seed-file", h.seedFile}
	t.Setenv("ENVOY_COPIED_BUCKET_REPAIR", "create")
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, command.Command(testwait.Context(t), apply, &stdout, &stderr), stderr.String())
	h.settle(t, madeOn(topology.NativeServers)...)
	recordInput(t, "reserved")
	watch := h.watchWrites(t)
	owed := "left stream ENVOY_MAILBOXES unmade: " +
		waitingFor("notifications.envoy.mailbox.>, notifications.envoy.mailbox.session.>")
	for _, repair := range []string{"", "create"} {
		t.Run("repair "+repair, func(t *testing.T) {
			if repair == "" {
				unsetenv(t, "ENVOY_COPIED_BUCKET_REPAIR")
			} else {
				t.Setenv("ENVOY_COPIED_BUCKET_REPAIR", repair)
			}
			record := &command.FakeRecord{}
			var stdout, stderr bytes.Buffer
			code := command.CommandWithRecord(testwait.Context(t), apply, &stdout, &stderr, record)
			require.Equal(t, 0, code, stderr.String())
			require.Empty(t, stderr.String())
			require.Contains(t, lines(stdout.String()), owed)
			require.Empty(t, watch.take(t), "apply sent a write")
			h.requireStream(t, topology.MailboxStream, false)
			read := readRecordOf(t, record)
			require.Equal(t, "passed", read.result)
			require.Contains(t, read.owed, map[string]string{"store": topology.MailboxStream, "reason": "waiting for the auth service"})
		})
	}
}

// A word that names nothing of the table exits 2, and one whose record cannot be read exits 1, before
// apply connects.
//
//nolint:paralleltest // it sets the environment.
func TestTopologyApplyReadsItsCreateWordBeforeItConnects(t *testing.T) {
	for _, row := range []struct {
		name, word string
		fixture    command.Fixture
		code       int
	}{
		{"no name", "create:", command.Fixture{ConfigMaps: map[string]*command.FakeRecord{"envoy/envoy-topology-report": {}}}, 2},
		{"an undeclared name", "create:envoy_interests,envoy_absent", command.Fixture{ConfigMaps: map[string]*command.FakeRecord{"envoy/envoy-topology-report": {}}}, 2},
		{"an unreadable record", "create:envoy_interests", command.Fixture{}, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			recordInput(t, "reserved")
			t.Setenv("ENVOY_COPIED_BUCKET_REPAIR", row.word)
			url, finish := connectionProbe(t)
			var stdout, stderr bytes.Buffer
			code := row.fixture.Command(testwait.Context(t), []string{"apply", "--servers", url, "--token-file", "unread-token"}, &stdout, &stderr)
			require.Equal(t, row.code, code, stderr.String())
			require.Empty(t, stdout.String())
			require.Contains(t, stderr.String(), row.word)
			finish()
		})
	}
}
