package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/censusstate"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// censusMessageOn is a stored message on subject as a census fetch hands it over, with no
// header: an envelope whose topic is subject, whose source session is source and whose role mark
// is role, empty for none.
func censusMessageOn(t *testing.T, subject, source, role string) bus.CensusMessage {
	t.Helper()
	item := listenerTestEnvelope(subject, "census-"+subject)
	item.SourceSession = source
	item.Role = role
	return censusRecordOn(subject, marshalListenerEnvelope(t, item))
}

// censusRecordOn is a stored message on subject whose body is data, with no header, as a census
// fetch hands it over: a record of the listener's own lanes is no envelope.
func censusRecordOn(subject string, data []byte) bus.CensusMessage {
	return bus.CensusMessage{Sequence: 1, Subject: subject, StoredSize: len(subject) + len(data), Data: data}
}

// readCensusDurables reads the stream's consumer list as the census does
// (bus.SessionConsumers.ListConsumers) and takes it into durables, failing a read that asks
// whether a consumer is gone, which none of these rows leaves one to be. It answers the list.
func readCensusDurables(t *testing.T, rig *knownSessionRig, durables *censusDurables) bus.ConsumerList {
	t.Helper()
	list, err := rig.consumers.ListConsumers(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the stream's consumer list: %v", err)
	}
	durables.read(list, func(name string) bool {
		t.Fatalf("the census asked whether %s is gone after a read that left out no durable it held", name)
		return false
	})
	return list
}

// judgedCensus is the census's judgment of batch on d (judgeCensusBatch), failing a batch it
// judges not ready.
func judgedCensus(t *testing.T, d *listenerDeps, durables *censusDurables, batch ...bus.CensusMessage) []censusCount {
	t.Helper()
	counts, err := judgeCensusBatch(testwait.Context(t), d, durables, batch)
	if err != nil {
		t.Fatalf("the census judged a batch on %v not ready: %v", censusSubjects(batch), err)
	}
	return counts
}

// censusSubjects are the subjects of batch, for a failure message.
func censusSubjects(batch []bus.CensusMessage) []string {
	subjects := make([]string, len(batch))
	for i, message := range batch {
		subjects[i] = message.Subject
	}
	return subjects
}

// recordKnownSession writes sessionID's known-session record naming topics and waits until the
// store holds it.
func recordKnownSession(t *testing.T, rig *knownSessionRig, sessionID string, topics ...string) {
	t.Helper()
	if err := rig.known.RecordWithin(testwait.Context(t), session.KnownSession{SessionID: sessionID, Topics: topics}); err != nil {
		t.Fatalf("write %s's known-session record naming %v: %v", sessionID, topics, err)
	}
	waitFor(t, "the known-session store to hold "+sessionID+"'s record", func() bool {
		record, ok := rig.known.Get(sessionID)
		return ok && !slices.ContainsFunc(topics, func(topic string) bool { return !slices.Contains(record.Topics, topic) })
	})
}

// The census counts each stored message's distinct eligible recipients by kind, from the
// listener's own copies over a real server, by the rules of docs/architecture.md's "Recipients of
// a stored message".
//
// Sessions: each row of the one judgment of a stored topic that the publish route's count and the
// filter built from a stored row share (judgedTopicRows), in both stores, with its premises
// checked as that test checks them, counts what the publish route's count counts: each kind of
// topic the judgment drops counts no session, the lane of a held controller role and a team topic
// one. A narrowed stream's rows are left out: a stream that does not capture the subject stores no
// message for the census to read. A message on a session's own agent subject, in either form,
// counts that session though its topics leave the inbox out, from its known-session record or its
// interest row alone, where the publish route's count, which follows topics, counts none; a
// subject id with neither counts no session, and the envelope's source session is never one.
//
// Roles: a role forward, a message on a session's agent subject marked for a role, counts its role
// and not that session; a kept copy on a role's lane, default or timed, counts its role; a drain
// cursor, an expiry notice, a resume record and a takeover record count no session and no role.
//
// Service durables: each durable of the census's last read of the consumer list whose filter takes
// the subject, or that has none, the listener's own lanes included, and never a session consumer,
// a passed-over counter, an ephemeral consumer or the census itself. A durable a later read names
// missing or offline keeps its entry, and one a read leaves out keeps it until the server answers
// that it holds no such consumer. In the fresh naming mode a durable is one recipient, by its
// logical name, with the filters of the consumer its selection record selects at the read
// (bus.SessionConsumers.ReadSelections): no batch is judged while its record has never answered
// (TestTheCensusWaitsForCompleteEligibilityEvidence), no candidate or predecessor the record does
// not select is one, and its last filters count again at a read whose record proves nothing; a
// fresh session consumer is no service durable, and its session counts as a session recipient by
// its record, as in the fixed mode.
func TestTheCensusCountsRecipientsByKind(t *testing.T) {
	t.Parallel()
	t.Run("the stored-topic judgment's rows", func(t *testing.T) {
		for _, row := range judgedTopicRows() {
			if row.narrowed {
				continue
			}
			for _, store := range judgedTopicStores {
				t.Run(row.name+", in its "+store, func(t *testing.T) {
					rig, _ := newJudgedTopicRig(t, row, store)
					filter := requireJudgedTopicPremises(t, rig, row)
					durables := &censusDurables{}
					readCensusDurables(t, rig, durables)
					count := judgedCensus(t, rig.deps, durables, censusMessageOn(t, row.subject, lostLaneSender, ""))[0]
					published, _ := recipientCounts(t.Context(), rig.deps, row.subject, lostLaneSender, true)
					if count.sessions != row.want || count.roles != 0 || published == nil || *published != count.sessions {
						t.Fatalf("the census counts %d sessions and %d roles for a message on %s with %s's %s naming %v, and the publish route %d; want %d sessions, no role and the publish route's count: the filter built from those topics is %v",
							count.sessions, count.roles, row.subject, judgedTopicSession, store, row.topics, countOrNone(published), row.want, filter)
					}
				})
			}
		}
	})

	t.Run("own agent subjects, senders, roles and the listener's records", func(t *testing.T) {
		rig := newKnownSessionRig(t)
		waitForRegistry(t, rig.harness.registry)
		const (
			recorded  = "ses_census_recorded"
			rowOnly   = "ses_census_row_only"
			unknown   = "ses_census_unknown"
			follower  = "ses_census_follower"
			sender    = "ses_census_sender"
			elsewhere = "ses_census_elsewhere"
			inbox     = "notifications.team.census-inbox"
			team      = "notifications.team.census-sender"
			keptRole  = "census-kept"
			forwarded = "census-forwarded"
		)
		recordKnownSession(t, rig, recorded, inbox)
		recordKnownSession(t, rig, follower, team)
		recordKnownSession(t, rig, sender, team)
		storeRawRow(t, rig.harness.registry, rig.harness.client, rowOnly, inbox)
		if _, known := rig.known.Get(rowOnly); known {
			t.Fatalf("UNKNOWN: %s has a known-session record, so its row is not its one candidate", rowOnly)
		}
		if _, row := rig.harness.registry.Cached(recorded); row {
			t.Fatalf("UNKNOWN: %s has an interest row, so its record is not its one candidate", recorded)
		}
		_, known := rig.known.Get(unknown)
		if _, row := rig.harness.registry.Cached(unknown); known || row {
			t.Fatalf("UNKNOWN: %s has a record (%t) or a row (%t)", unknown, known, row)
		}
		durables := &censusDurables{}
		if list := readCensusDurables(t, rig, durables); len(durables.listed.Load().filters) != 0 {
			t.Fatalf("UNKNOWN: the stream holds service durables before the rows make any: %d consumers listed", len(list.Consumers))
		}
		// A kept copy carries its role's topic in its envelope, as the listener keeps one.
		keptCopy := func(subject string) bus.CensusMessage {
			return censusRecordOn(subject, marshalListenerEnvelope(t, listenerTestEnvelope(contracts.RoleTopicPrefix+keptRole, "census-kept-"+subject)))
		}
		for _, row := range []struct {
			name     string
			message  bus.CensusMessage
			sessions int
			roles    int
			// ownInbox marks a message on a candidate's own agent subject whose topics leave the
			// inbox out, which the publish route's count, following topics alone, counts as none.
			ownInbox bool
		}{
			{"a session's own agent subject in the old form, its record naming no inbox", censusMessageOn(t, contracts.LegacyAgentSubject(recorded), elsewhere, ""), 1, 0, true},
			{"a session's own agent subject in the project form, its record naming no inbox", censusMessageOn(t, contracts.AgentSubject("PRIV", recorded), elsewhere, ""), 1, 0, true},
			{"a session's own agent subject in the old form, its row naming no inbox", censusMessageOn(t, contracts.LegacyAgentSubject(rowOnly), elsewhere, ""), 1, 0, true},
			{"a session's own agent subject in the project form, its row naming no inbox", censusMessageOn(t, contracts.AgentSubject("PRIV", rowOnly), elsewhere, ""), 1, 0, true},
			{"the agent subject of an id with no record and no row, in the old form", censusMessageOn(t, contracts.LegacyAgentSubject(unknown), elsewhere, ""), 0, 0, false},
			{"the agent subject of an id with no record and no row, in the project form", censusMessageOn(t, contracts.AgentSubject("PRIV", unknown), elsewhere, ""), 0, 0, false},
			{"a message a session sent to its own agent subject", censusMessageOn(t, contracts.LegacyAgentSubject(recorded), recorded, ""), 0, 0, false},
			{"a team topic its sender follows", censusMessageOn(t, team, sender, ""), 1, 0, false},
			{"control: a team topic from a session that follows none of it", censusMessageOn(t, team, elsewhere, ""), 2, 0, false},
			{"a role forward to a session's old-form agent subject", censusMessageOn(t, contracts.LegacyAgentSubject(recorded), elsewhere, forwarded), 0, 1, false},
			{"a role forward to a session's project-form agent subject", censusMessageOn(t, contracts.AgentSubject("PRIV", rowOnly), elsewhere, forwarded), 0, 1, false},
			{"a kept copy on a role's default lane", keptCopy(bus.KeptRoleSubject(keptRole)), 0, 1, false},
			{"a kept copy on a role's timed lane", keptCopy(bus.KeptRoleForSubject(5*time.Minute, keptRole)), 0, 1, false},
			{"a drain cursor of a role's default lane", censusRecordOn(bus.KeptRoleCursorSubject(keptRole), []byte(`{"seq":1}`)), 0, 0, false},
			{"a drain cursor of a role's timed lane", censusRecordOn(bus.KeptRoleForCursorSubject(5*time.Minute, keptRole), []byte(`{"seq":1}`)), 0, 0, false},
			{"an expiry notice", censusMessageOn(t, bus.KeptExpiredSubject(keptRole), elsewhere, ""), 0, 0, false},
			{"a resume record of a session with a record", censusRecordOn(bus.SessionResumeSubject(recorded), []byte(`{"floor":1}`)), 0, 0, false},
			{"a takeover record naming a session with a record", censusRecordOn(bus.TakeoverSubject(keptRole, recorded, "attempt-1"), []byte(`{}`)), 0, 0, false},
		} {
			t.Run(row.name, func(t *testing.T) {
				if row.ownInbox {
					if published, _ := recipientCounts(t.Context(), rig.deps, row.message.Subject, elsewhere, true); published == nil || *published != 0 {
						t.Fatalf("UNKNOWN: the publish route counts %d recipients on %s, so the session's topics follow its inbox", countOrNone(published), row.message.Subject)
					}
				}
				count := judgedCensus(t, rig.deps, durables, row.message)[0]
				if count.sessions != row.sessions || count.roles != row.roles || count.serviceDurables != 0 {
					t.Fatalf("the census counts %d sessions, %d roles and %d service durables for a message on %s; want %d sessions, %d roles and none",
						count.sessions, count.roles, count.serviceDurables, row.message.Subject, row.sessions, row.roles)
				}
			})
		}
	})

	t.Run("service durables", func(t *testing.T) {
		rig := newKnownSessionRig(t)
		waitForRegistry(t, rig.harness.registry)
		ctx := testwait.Context(t)
		js, err := jetstream.New(testnats.Connect(t, rig.url))
		if err != nil {
			t.Fatalf("open JetStream: %v", err)
		}
		const (
			filtered  = "census-filtered"
			github    = "census-github"
			whole     = "census-whole"
			passed    = "p-census-counter"
			teamTopic = "notifications.team.census-durables"
		)
		sessionConsumer, _ := bus.SessionConsumerName("ses_census_consumer")
		listener := bus.ListenerDurable("census-machine")
		for _, config := range []jetstream.ConsumerConfig{
			{Durable: filtered, FilterSubject: "notifications.team.>"},
			{Durable: github, FilterSubject: "notifications.github.>"},
			{Durable: whole},
			{Durable: listener, FilterSubjects: bus.StreamSubjects()},
			{Durable: sessionConsumer, FilterSubject: teamTopic},
			{Name: passed, FilterSubject: "notifications.team.>", InactiveThreshold: time.Hour},
		} {
			if _, err := js.CreateOrUpdateConsumer(ctx, bus.Stream, config); err != nil {
				t.Fatalf("make the consumer %+v: %v", config, err)
			}
		}
		ephemeral, err := js.CreateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{FilterSubject: "notifications.team.>", InactiveThreshold: time.Hour})
		if err != nil {
			t.Fatalf("make an ephemeral consumer: %v", err)
		}
		if err := rig.consumers.MakeCensusConsumer(ctx, bus.CensusMinPinnedTTL); err != nil {
			t.Fatalf("make the census durable: %v", err)
		}
		durables := &censusDurables{}
		list := readCensusDurables(t, rig, durables)
		for _, name := range []string{filtered, github, whole, listener, sessionConsumer, passed, ephemeral.CachedInfo().Name, bus.CensusDurable} {
			if !slices.ContainsFunc(list.Consumers, func(info *jetstream.ConsumerInfo) bool { return info.Name == name }) {
				t.Fatalf("UNKNOWN: the consumer list does not hold %s", name)
			}
		}
		for _, info := range list.Consumers {
			if (info.Name == passed || info.Name == ephemeral.CachedInfo().Name) && info.Config.Durable != "" {
				t.Fatalf("UNKNOWN: %s carries the durable name %q", info.Name, info.Config.Durable)
			}
		}
		team := censusMessageOn(t, teamTopic, "ses_census_elsewhere", "")
		pushed := censusMessageOn(t, "notifications.github.census.widgets.push", "ses_census_elsewhere", "")
		resume := censusRecordOn(bus.SessionResumeSubject("ses_census_durables"), []byte(`{"floor":1}`))
		cursor := censusRecordOn(bus.KeptRoleCursorSubject("census-kept"), []byte(`{"seq":1}`))
		requireDurables := func(t *testing.T, what string, want map[string]int, batch ...bus.CensusMessage) {
			t.Helper()
			for i, count := range judgedCensus(t, rig.deps, durables, batch...) {
				if subject := batch[i].Subject; count.serviceDurables != want[subject] {
					t.Fatalf("%s: the census counts %d service durables for a message on %s, want %d", what, count.serviceDurables, subject, want[subject])
				}
			}
		}
		requireDurables(t, "the first read", map[string]int{
			// census-filtered, census-whole and the listener's machine durable.
			team.Subject: 3,
			// census-github, census-whole and the listener's machine durable.
			pushed.Subject: 3,
			// census-whole alone: the machine durable's filters name none of the listener's own lanes.
			resume.Subject: 1,
			cursor.Subject: 1,
		}, team, pushed, resume, cursor)

		others := slices.DeleteFunc(slices.Clone(list.Consumers), func(info *jetstream.ConsumerInfo) bool { return info.Name == filtered })
		durables.read(bus.ConsumerList{Consumers: others, Missing: []string{filtered}}, func(name string) bool {
			t.Fatalf("the census asked whether %s is gone, which the read names missing", name)
			return false
		})
		requireDurables(t, "a read that names census-filtered missing", map[string]int{team.Subject: 3}, team)
		durables.read(bus.ConsumerList{Consumers: others, Missing: []string{filtered}, Offline: map[string]string{filtered: "a configuration only a newer server runs"}}, func(name string) bool {
			t.Fatalf("the census asked whether %s is gone, which the read names offline", name)
			return false
		})
		requireDurables(t, "a read that names census-filtered offline", map[string]int{team.Subject: 3}, team)
		var asked []string
		durables.read(bus.ConsumerList{Consumers: others}, func(name string) bool {
			asked = append(asked, name)
			return false
		})
		if !slices.Equal(asked, []string{filtered}) {
			t.Fatalf("a read that left census-filtered out asked whether %v are gone, want census-filtered alone", asked)
		}
		requireDurables(t, "a read that leaves census-filtered out, the server still holding it", map[string]int{team.Subject: 3}, team)
		durables.read(bus.ConsumerList{Consumers: others}, func(string) bool { return true })
		requireDurables(t, "a read that leaves census-filtered out, the server holding no such consumer", map[string]int{team.Subject: 2}, team)
	})

	t.Run("fresh-named durables", func(t *testing.T) {
		rig := newKnownSessionRig(t)
		waitForRegistry(t, rig.harness.registry)
		ctx := testwait.Context(t)
		conn := testnats.Connect(t, rig.url)
		js, err := jetstream.New(conn)
		if err != nil {
			t.Fatalf("open JetStream: %v", err)
		}
		if _, err := consumernames.CreateSessionBucket(ctx, conn, bus.ConnRequester{Conn: conn}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
			t.Fatalf("create the selection bucket: %v", err)
		}
		selection, err := js.KeyValue(ctx, consumernames.SessionBucket)
		if err != nil {
			t.Fatalf("open the selection bucket: %v", err)
		}
		const (
			teamTopic = "notifications.team.census-fresh"
			pushTopic = "notifications.github.census.fresh.push"
			follower  = "ses_census_fresh"
		)
		listener := bus.ListenerDurable("census-fresh")
		key := consumernames.DurableKey(listener)
		predecessor, candidate := consumernames.FreshName(listener), consumernames.FreshName(listener)
		freshSession := consumernames.FreshName(bus.SessionConsumerNamePrefix)
		for _, config := range []jetstream.ConsumerConfig{
			{Name: predecessor, Durable: predecessor, FilterSubject: "notifications.team.>", Metadata: consumernames.DurableNaming().Metadata(key)},
			{Name: candidate, Durable: candidate, FilterSubject: "notifications.github.>", Metadata: consumernames.DurableNaming().Metadata(key)},
			{Name: freshSession, Durable: freshSession, FilterSubject: teamTopic, Metadata: consumernames.SessionNaming().Metadata(follower)},
		} {
			if _, err := js.CreateConsumer(ctx, bus.Stream, config); err != nil {
				t.Fatalf("make the consumer %s: %v", config.Name, err)
			}
		}
		recordKnownSession(t, rig, follower, teamTopic)
		selects := func(t *testing.T, record consumernames.Record) {
			t.Helper()
			record.Key = key
			data, err := consumernames.EncodeRecord(record)
			if err != nil {
				t.Fatalf("encode the record %+v: %v", record, err)
			}
			if _, err := selection.Put(ctx, key, data); err != nil {
				t.Fatalf("write the record %+v: %v", record, err)
			}
		}
		durables := &censusDurables{}
		read := func(t *testing.T) {
			t.Helper()
			list, err := rig.consumers.ListConsumers(ctx)
			if err != nil {
				t.Fatalf("read the stream's consumer list: %v", err)
			}
			list.Selections = rig.consumers.ReadSelections(ctx, list, nil)
			durables.read(list, func(name string) bool {
				t.Fatalf("the census asked whether %s is gone, which the read holds", name)
				return false
			})
		}
		team := censusMessageOn(t, teamTopic, "ses_census_elsewhere", "")
		pushed := censusMessageOn(t, pushTopic, "ses_census_elsewhere", "")
		requireDurables := func(t *testing.T, what string, onTeam, onPushed int) {
			t.Helper()
			counts := judgedCensus(t, rig.deps, durables, team, pushed)
			if counts[0].serviceDurables != onTeam || counts[1].serviceDurables != onPushed {
				t.Fatalf("%s: the census counts %d service durables on %s and %d on %s, want %d and %d",
					what, counts[0].serviceDurables, team.Subject, counts[1].serviceDurables, pushed.Subject, onTeam, onPushed)
			}
			if counts[0].sessions != 1 {
				t.Fatalf("%s: the census counts %d sessions on %s, want %s alone", what, counts[0].sessions, team.Subject, follower)
			}
		}

		read(t)
		if counts, err := judgeCensusBatch(testwait.Context(t), rig.deps, durables, []bus.CensusMessage{team, pushed}); !errors.Is(err, errCensusNotReady) || counts != nil {
			t.Fatalf("a first read with no record of the durable: the census judged %v with %v, want no count and errCensusNotReady", counts, err)
		}
		selects(t, consumernames.Record{Current: predecessor, Start: 1,
			Op: &consumernames.Op{Kind: consumernames.OpReplace, Candidate: candidate, Old: predecessor, ReservedAt: time.Now()}})
		read(t)
		requireDurables(t, "the record selecting the predecessor, its candidate listed", 1, 0)
		if err := selection.Delete(ctx, key); err != nil {
			t.Fatalf("delete the record of %s: %v", listener, err)
		}
		read(t)
		requireDurables(t, "a read whose record proves nothing", 1, 0)
		selects(t, consumernames.Record{Current: candidate, Start: 1, Retired: []string{predecessor}})
		read(t)
		requireDurables(t, "the record selecting the candidate, its predecessor still held", 0, 1)
	})
}

// censusSeriesOn registers the census's series on a registry of its own over a census store on
// rig's connection, as the listener registers them once its grant is proven, and answers both.
func censusSeriesOn(t *testing.T, rig *knownSessionRig) (*metrics.Registry, *streamCensusSeries) {
	t.Helper()
	store, err := censusstate.New(rig.harness.client.Conn)
	if err != nil {
		t.Fatalf("build the census store: %v", err)
	}
	met := metrics.New()
	return met, registerStreamCensusSeries(met, store)
}

// countCensusBatch is a holder's count of batch: its judgment, and then the observation of every
// count of a batch judged ready, and of no other.
func countCensusBatch(t *testing.T, series *streamCensusSeries, d *listenerDeps, durables *censusDurables, batch ...bus.CensusMessage) ([]censusCount, error) {
	t.Helper()
	counts, err := judgeCensusBatch(testwait.Context(t), d, durables, batch)
	if err == nil {
		series.observe(counts)
	}
	return counts, err
}

// censusSample is the value of the sample line series, its name and its labels as the registry
// writes them, on met, and fails where met writes no such line.
func censusSample(t *testing.T, met *metrics.Registry, name, series string) float64 {
	t.Helper()
	for line := range strings.Lines(string(met.Text(name, name+"_max"))) {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), series+" "); ok {
			parsed, err := strconv.ParseFloat(value, 64)
			if err != nil {
				t.Fatalf("the sample %q: %v", line, err)
			}
			return parsed
		}
	}
	t.Fatalf("the registry writes no sample %s:\n%s", series, met.Text(name, name+"_max"))
	return 0
}

// censusObserved is how many stored messages met's census series observed: the sum of
// envoy_stream_messages_stored_total over every family, which the size histogram's counts must
// match, since a message is observed in both or neither.
func censusObserved(t *testing.T, met *metrics.Registry) int {
	t.Helper()
	stored, sized := 0.0, 0.0
	for _, family := range bus.SubjectFamilies() {
		stored += censusSample(t, met, streamMessagesStoredMetric, fmt.Sprintf("%s{family=%q}", streamMessagesStoredMetric, family))
		sized += censusSample(t, met, streamMessageSizeMetric, fmt.Sprintf("%s_count{family=%q}", streamMessageSizeMetric, family))
	}
	if stored != sized {
		t.Fatalf("the census counted %v stored messages and observed %v sizes", stored, sized)
	}
	return int(stored)
}

// requireNotReady fails unless the count of a batch was judged not ready, with no count, and the
// census series still hold observed messages alone.
func requireNotReady(t *testing.T, what string, met *metrics.Registry, observed int, counts []censusCount, err error) {
	t.Helper()
	if !errors.Is(err, errCensusNotReady) || counts != nil {
		t.Fatalf("%s: the census judged the batch %v with the error %v; want no count and errCensusNotReady", what, counts, err)
	}
	if got := censusObserved(t, met); got != observed {
		t.Fatalf("%s: the census series observed %d stored messages, want the %d observed before", what, got, observed)
	}
}

// censusLaneRead is one read of a controller role's claim from the role bucket's leader that
// censusLaneReads holds: the role, the context the read is bounded by, and answer, which the row
// closes to let the read go on to the leader.
type censusLaneRead struct {
	role   string
	ctx    context.Context
	answer chan struct{}
}

// censusLaneReads is a role bucket handle that holds each read of the claim of one of roles from
// the bucket stream's leader (bus.LeaderReads) until the row answers it or its context ends, and
// hands it to the row on reads; every other read and call is the bucket's own.
type censusLaneReads struct {
	natsgo.KeyValue
	leader bus.KeyValue
	roles  []string
	reads  chan<- censusLaneRead
}

func (kv censusLaneReads) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	if !slices.Contains(kv.roles, key) {
		return kv.leader.NewestFromLeader(ctx, key)
	}
	read := censusLaneRead{role: key, ctx: ctx, answer: make(chan struct{})}
	kv.reads <- read
	select {
	case <-read.answer:
		return kv.leader.NewestFromLeader(ctx, key)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// The census counts nothing of a batch until every input of its eligibility is there, and then
// counts every message of it: a batch judged before any read of the consumer list, while the
// known-session store is not open, or while the interest copy is past its stale bound is judged
// not ready, and so is one whose controller notice lane's holders could not be read, which leaves
// even its team message, judged before the lane, uncounted. So is a batch judged while the list
// holds a fresh-named durable whose selection record proves nothing and whose filters no read
// confirmed, after earlier complete reads too: its eligibility is unknown, never no recipient. Its
// filters once confirmed stand at a later read whose record proves nothing, and a record that
// selects no consumer is a confirmed absence. Each row has no count and no observation, and its
// control, with the input back, counts and observes the batch.
//
// The batch's distinct controller notice lanes are read under one budget of 500 ms
// (recipientLaneReadTimeout) for the whole batch: where the first lane's read answers 400 ms in,
// the second's ends 100 ms later, at the batch's 500 ms, and the batch is judged not ready. A
// budget for each lane would leave the second read waiting 400 ms more.
func TestTheCensusWaitsForCompleteEligibilityEvidence(t *testing.T) {
	t.Parallel()
	const (
		team     = "notifications.team.census-evidence"
		follower = "ses_census_evidence"
	)
	t.Run("the copies, the consumer list and a failed lane read", func(t *testing.T) {
		rig := newRecipientRig(t)
		listened := &listenerClock{now: time.Now()}
		copies := rig.watchCopiesOn(t, listened)
		claimRoles(t, rig.harness.registry, follower, lostLaneRole)
		recordKnownSession(t, rig.knownSessionRig, follower, team, lostLane)
		met, series := censusSeriesOn(t, rig.knownSessionRig)
		durables := &censusDurables{}
		message := censusMessageOn(t, team, lostLaneSender, "")

		counts, err := countCensusBatch(t, series, rig.deps, durables, message)
		requireNotReady(t, "before any read of the consumer list", met, 0, counts, err)
		readCensusDurables(t, rig.knownSessionRig, durables)
		if counts, err := countCensusBatch(t, series, rig.deps, durables, message); err != nil || len(counts) != 1 || counts[0].sessions != 1 || censusObserved(t, met) != 1 {
			t.Fatalf("control: once the consumer list is read the census judged %v with %v, want one session and the message observed", counts, err)
		}

		known := rig.deps.known
		rig.deps.known = nil
		counts, err = countCensusBatch(t, series, rig.deps, durables, message)
		requireNotReady(t, "with no known-session store open", met, 1, counts, err)
		rig.deps.known = known

		copies["interest"].Disconnected()
		listened.Advance(staleBound + time.Second)
		if copies["interest"].Servable() == nil {
			t.Fatal("UNKNOWN: the interest copy is still served past its stale bound")
		}
		counts, err = countCensusBatch(t, series, rig.deps, durables, message)
		requireNotReady(t, "with the interest copy past its stale bound", met, 1, counts, err)
		if err := copies["interest"].Rewatch(testwait.Context(t), rig.harness.client.Conn); err != nil {
			t.Fatalf("read the interest bucket again: %v", err)
		}
		awaitCopiesServable(t, copies, "the interest copy to be served once it read its bucket again")
		if counts, err := countCensusBatch(t, series, rig.deps, durables, message); err != nil || len(counts) != 1 || counts[0].sessions != 1 || censusObserved(t, met) != 2 {
			t.Fatalf("control: once the interest copy is served again the census judged %v with %v, want one session and the message observed", counts, err)
		}

		notice := censusMessageOn(t, lostLane, lostLaneSender, "")
		if counts, err := countCensusBatch(t, series, rig.deps, durables, message, notice); err != nil || len(counts) != 2 || counts[1].sessions != 1 || censusObserved(t, met) != 4 {
			t.Fatalf("control: with the lane's holder read the census judged %v with %v, want the holder counted for the notice and both messages observed", counts, err)
		}
		reads := failRoleClaimReads(t, rig.harness.registry)
		counts, err = countCensusBatch(t, series, rig.deps, durables, message, notice)
		requireNotReady(t, "with the read of the lane's holder failed", met, 4, counts, err)
		if reads.Load() == 0 {
			t.Fatal("UNKNOWN: the census made no read of the lane's holder, so none failed")
		}
	})

	t.Run("a fresh-named durable whose selection record proves nothing", func(t *testing.T) {
		rig := newKnownSessionRig(t)
		waitForRegistry(t, rig.harness.registry)
		recordKnownSession(t, rig, follower, team)
		met, series := censusSeriesOn(t, rig)
		ctx := testwait.Context(t)
		conn := testnats.Connect(t, rig.url)
		js, err := jetstream.New(conn)
		if err != nil {
			t.Fatalf("open JetStream: %v", err)
		}
		if _, err := consumernames.CreateSessionBucket(ctx, conn, bus.ConnRequester{Conn: conn}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
			t.Fatalf("create the selection bucket: %v", err)
		}
		selection, err := js.KeyValue(ctx, consumernames.SessionBucket)
		if err != nil {
			t.Fatalf("open the selection bucket: %v", err)
		}
		fresh := func(t *testing.T, machine string) (logical, name string) {
			t.Helper()
			logical = bus.ListenerDurable(machine)
			name = consumernames.FreshName(logical)
			if _, err := js.CreateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{Name: name, Durable: name, FilterSubject: "notifications.team.>",
				Metadata: consumernames.DurableNaming().Metadata(consumernames.DurableKey(logical))}); err != nil {
				t.Fatalf("make the consumer %s: %v", name, err)
			}
			return logical, name
		}
		selects := func(t *testing.T, logical string, record consumernames.Record) {
			t.Helper()
			record.Key = consumernames.DurableKey(logical)
			data, err := consumernames.EncodeRecord(record)
			if err != nil {
				t.Fatalf("encode the record %+v: %v", record, err)
			}
			if _, err := selection.Put(ctx, record.Key, data); err != nil {
				t.Fatalf("write the record %+v: %v", record, err)
			}
		}
		logs := &cmdtest.LockedBuffer{}
		durables := &censusDurables{logger: logging.NewWithWriter("census", logs)}
		requireLoggedOnce := func(t *testing.T, what, logical string) {
			t.Helper()
			if got := strings.Count(logs.String(), logical); got != 1 {
				t.Fatalf("%s: the census logged %d lines naming %s, want one:\n%s", what, got, logical, logs.String())
			}
		}
		read := func(t *testing.T) {
			t.Helper()
			list, err := rig.consumers.ListConsumers(ctx)
			if err != nil {
				t.Fatalf("read the stream's consumer list: %v", err)
			}
			list.Selections = rig.consumers.ReadSelections(ctx, list, durables.tracked())
			durables.read(list, func(name string) bool {
				t.Fatalf("the census asked whether %s is gone, which the read holds", name)
				return false
			})
		}
		message := censusMessageOn(t, team, "ses_census_elsewhere", "")
		requireCounted := func(t *testing.T, what string, durablesWant, observed int) {
			t.Helper()
			counts, err := countCensusBatch(t, series, rig.deps, durables, message)
			if err != nil || len(counts) != 1 || counts[0].sessions != 1 || counts[0].serviceDurables != durablesWant || censusObserved(t, met) != observed {
				t.Fatalf("%s: the census judged %+v with %v, want one session, %d service durables and %d messages observed", what, counts, err, durablesWant, observed)
			}
		}

		read(t)
		requireCounted(t, "control: a complete read with no fresh-named durable", 0, 1)
		first, firstName := fresh(t, "evidence-a")
		read(t)
		counts, err := countCensusBatch(t, series, rig.deps, durables, message)
		requireNotReady(t, "a listed fresh-named durable whose record was never written, after a complete read", met, 1, counts, err)
		read(t)
		counts, err = countCensusBatch(t, series, rig.deps, durables, message)
		requireNotReady(t, "the next read, its record still never written", met, 1, counts, err)
		requireLoggedOnce(t, "two reads of a durable whose first record cannot be read", first)
		selects(t, first, consumernames.Record{Current: firstName, Start: 1})
		read(t)
		requireCounted(t, "control: once its record selects it", 1, 2)
		if err := selection.Delete(ctx, consumernames.DurableKey(first)); err != nil {
			t.Fatalf("delete the record of %s: %v", first, err)
		}
		read(t)
		requireCounted(t, "a read whose record proves nothing, the durable's filters confirmed before", 1, 3)

		second, secondName := fresh(t, "evidence-b")
		read(t)
		counts, err = countCensusBatch(t, series, rig.deps, durables, message)
		requireNotReady(t, "a newly listed fresh-named durable whose record was never written, beside one whose filters stand", met, 3, counts, err)
		requireLoggedOnce(t, "a newly listed durable whose first record cannot be read", second)
		requireLoggedOnce(t, "a durable whose confirmed filters stand at a read whose record proves nothing", first)
		selects(t, second, consumernames.Record{Start: 1, Op: &consumernames.Op{Kind: consumernames.OpCreate, Candidate: secondName, ReservedAt: time.Now()}})
		read(t)
		requireCounted(t, "control: its record selecting no consumer yet, a confirmed absence", 1, 4)
	})

	t.Run("a held fresh batch remains visible and recovers", func(t *testing.T) {
		rig := newFrontierRig(t)
		conn := testnats.Connect(t, rig.url)
		selection, err := consumernames.CreateSessionBucket(rig.ctx, conn, bus.ConnRequester{Conn: conn}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1})
		if err != nil {
			t.Fatalf("create the selection bucket: %v", err)
		}
		logical := bus.ListenerDurable("evidence-held")
		key := consumernames.DurableKey(logical)
		name := consumernames.FreshName(logical)
		if _, err := rig.js.CreateConsumer(rig.ctx, bus.Stream, jetstream.ConsumerConfig{Name: name, Durable: name, FilterSubject: frontierSubject,
			Metadata: consumernames.DurableNaming().Metadata(key)}); err != nil {
			t.Fatalf("make the fresh durable: %v", err)
		}
		fake := clocktest.New(time.Now())
		a := rig.newHolder(t, "fresh-held", listingOn(fake))
		fetch := a.hold(barrierCensusBeforeFetch)
		a.start(t)
		fetch.await(t)
		message := rig.stored(t)
		left := a.hold(barrierCensusBeforeFetch)
		fetch.open()
		if end := a.settled(t); end.End != censusEndLeft || end.LastSeq != message {
			t.Fatalf("the unready batch settled as %+v, want it left through %d", end, message)
		}
		left.await(t)
		if got := a.observed(t); got != 0 {
			t.Fatalf("the unready batch observed %d messages, want none", got)
		}
		read := rig.frontierRecord(t)
		if !slices.Contains(read.Record.Awaited, message) {
			t.Fatalf("the unready message %d was committed as counted: %+v", message, read.Record)
		}
		if got := censusSample(t, a.met, streamCensusPendingMetric, streamCensusPendingMetric); got != 1 {
			t.Fatalf("the unready batch's pending gauge = %v, want the 1 held message", got)
		}
		if got := strings.Count(a.logs.String(), `"durable":"`+logical+`"`); got != 1 {
			t.Fatalf("the census logged the unread first selection %d times, want once:\n%s", got, a.logs.String())
		}
		if _, err := selection.Write(rig.ctx, key, consumernames.Record{Current: name, Start: 1}, 0); err != nil {
			t.Fatalf("select the durable: %v", err)
		}
		a.listDueNow(t, fake)
		left.open()
		a.acknowledged(t, message)
		if got := a.observed(t); got != 1 {
			t.Fatalf("the recovered batch observed %d messages, want one", got)
		}
		recipients := fmt.Sprintf("%s_sum{family=%q,kind=%q}", streamMessageRecipientsMetric, "team", censusKindServiceDurable)
		if got := censusSample(t, a.met, streamMessageRecipientsMetric, recipients); got != 1 {
			t.Fatalf("the recovered batch counted %v service recipients, want the selected durable alone", got)
		}
		requireCensusRecord(t, "once the selection answered", rig.frontierRecord(t), message, nil, 0)
	})

	t.Run("two lanes share one budget", func(t *testing.T) {
		rig := newKnownSessionRig(t)
		waitForRegistry(t, rig.harness.registry)
		first, second := lostLaneRole, contracts.ControllerRoleToken("cen")
		secondLane, ok := bus.ControllerNoticeLane(second)
		if !ok {
			t.Fatalf("UNKNOWN: %s names no controller notice lane", second)
		}
		durables := &censusDurables{}
		readCensusDurables(t, rig, durables)
		reads := make(chan censusLaneRead, 2)
		swapRegistryRoleHandle(t, rig.harness.registry, func(old bus.KeyValue) bus.KeyValue {
			return bus.NewKeyValue(censusLaneReads{KeyValue: old.Legacy(), leader: old, roles: []string{first, second}, reads: reads}, old.WatchHandle(), old.Streams())
		})
		fake := clocktest.New(time.Now())
		rig.deps.clock = fake
		start := fake.Now()
		judged := make(chan error, 1)
		go func() {
			_, err := judgeCensusBatch(testwait.Context(t), rig.deps, durables, []bus.CensusMessage{
				censusMessageOn(t, lostLane, lostLaneSender, ""),
				censusMessageOn(t, secondLane, lostLaneSender, ""),
			})
			judged <- err
		}()
		fake.AwaitArmedAt(t, "the budget of the batch's lane reads", start.Add(recipientLaneReadTimeout))
		read := testwait.Receive(t, "the read of the first lane's holder", reads)
		if read.role != first {
			t.Fatalf("the census read the holder of %s first, want %s, the lane of the batch's first message", read.role, first)
		}
		fake.Advance(400 * time.Millisecond)
		close(read.answer)
		read = testwait.Receive(t, "the read of the second lane's holder", reads)
		t.Cleanup(func() {
			select {
			case <-read.answer:
			default:
				close(read.answer)
			}
		})
		if read.role != second || read.ctx.Err() != nil {
			t.Fatalf("the census's second lane read is of %s with %v, want %s with budget left", read.role, read.ctx.Err(), second)
		}
		fake.Advance(100 * time.Millisecond)
		if read.ctx.Err() == nil {
			t.Fatalf("at %s past the batch's first lane read the second lane's read still waits: each lane took a budget of its own", fake.Now().Sub(start))
		}
		if err := testwait.Receive(t, "the census's judgment of the batch", judged); !errors.Is(err, errCensusNotReady) {
			t.Fatalf("the census judged the batch whose second lane read ran out of the budget with %v, want errCensusNotReady", err)
		}
	})
}

// The census observes each stored message's size, its subject, its headers and its data as the
// stream stores them, by the family of its subject, read through the census durable's own fetch
// (bus.CensusPull.Fetch): each family's size histogram counts its messages and sums their sizes,
// its maximum gauge holds the largest, envoy_stream_messages_stored_total counts each message once,
// and envoy_stream_message_recipients observes each message once for each kind; a family that
// stored nothing observes nothing.
func TestTheCensusMeasuresTheStoredSizeByFamily(t *testing.T) {
	t.Parallel()
	rig := newKnownSessionRig(t)
	waitForRegistry(t, rig.harness.registry)
	ctx := testwait.Context(t)
	if err := rig.consumers.MakeCensusConsumer(ctx, bus.CensusMinPinnedTTL); err != nil {
		t.Fatalf("make the census durable: %v", err)
	}
	pull, err := rig.consumers.OpenCensus(ctx)
	if err != nil {
		t.Fatalf("open the census: %v", err)
	}
	js, err := jetstream.New(testnats.Connect(t, rig.url))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	const msgID = "census-size-with-header"
	envelope := func(subject, summary string) []byte {
		item := listenerTestEnvelope(subject, "census-size-"+summary)
		item.PayloadSummary = summary
		return marshalListenerEnvelope(t, item)
	}
	stored := []struct {
		family string
		msg    *natsgo.Msg
		size   int
	}{
		{"team", &natsgo.Msg{Subject: "notifications.team.census-size", Data: envelope("notifications.team.census-size", "short")}, 0},
		{"team", &natsgo.Msg{Subject: "notifications.team.census-size", Header: natsgo.Header{"Nats-Msg-Id": []string{msgID}},
			Data: envelope("notifications.team.census-size", strings.Repeat("a longer team message ", 40))}, len("NATS/1.0\r\n") + len("Nats-Msg-Id: "+msgID+"\r\n") + len("\r\n")},
		{"agent", &natsgo.Msg{Subject: contracts.LegacyAgentSubject("ses_census_size"), Data: envelope(contracts.LegacyAgentSubject("ses_census_size"), "direct")}, 0},
		{"envoy_kept", &natsgo.Msg{Subject: bus.KeptRoleCursorSubject("census-size"), Data: []byte(`{"seq":7}`)}, 0},
		{"envoy_resume", &natsgo.Msg{Subject: bus.SessionResumeSubject("ses_census_size"), Data: []byte(`{"floor":3}`)}, 0},
	}
	type family struct {
		count int
		sum   int
		max   int
	}
	want := map[string]family{}
	for i := range stored {
		stored[i].size += len(stored[i].msg.Subject) + len(stored[i].msg.Data)
		if _, err := js.PublishMsg(ctx, stored[i].msg); err != nil {
			t.Fatalf("store a message on %s: %v", stored[i].msg.Subject, err)
		}
		f := want[stored[i].family]
		f.count++
		f.sum += stored[i].size
		f.max = max(f.max, stored[i].size)
		want[stored[i].family] = f
	}
	var fetched []bus.CensusMessage
	testwait.Until(t, "the census's fetches to hand over every stored message", func() (int, bool) {
		batch, err := pull.Fetch(ctx)
		if err != nil {
			t.Fatalf("fetch the census: %v", err)
		}
		fetched = append(fetched, batch...)
		return len(fetched), len(fetched) >= len(stored)
	})
	durables := &censusDurables{}
	readCensusDurables(t, rig, durables)
	met, series := censusSeriesOn(t, rig)
	series.observe(judgedCensus(t, rig.deps, durables, fetched...))

	for _, name := range bus.SubjectFamilies() {
		f := want[name]
		label := fmt.Sprintf("{family=%q}", name)
		for _, sample := range []struct {
			series string
			metric string
			want   int
		}{
			{streamMessagesStoredMetric + label, streamMessagesStoredMetric, f.count},
			{streamMessageSizeMetric + "_count" + label, streamMessageSizeMetric, f.count},
			{streamMessageSizeMetric + "_sum" + label, streamMessageSizeMetric, f.sum},
			{streamMessageSizeMetric + "_max" + label, streamMessageSizeMetric, f.max},
		} {
			if got := censusSample(t, met, sample.metric, sample.series); got != float64(sample.want) {
				t.Errorf("%s = %v, want %d", sample.series, got, sample.want)
			}
		}
		for _, kind := range []string{censusKindSession, censusKindRole, censusKindServiceDurable, metrics.Other} {
			observed := f.count
			if kind == metrics.Other {
				observed = 0
			}
			line := fmt.Sprintf("%s_count{family=%q,kind=%q}", streamMessageRecipientsMetric, name, kind)
			if got := censusSample(t, met, streamMessageRecipientsMetric, line); got != float64(observed) {
				t.Errorf("%s = %v, want %d", line, got, observed)
			}
		}
	}
}

// startGrantedServer starts a NATS server with JetStream whose user listener may publish only to
// the subjects grant names, as a per-client grant makes it, beside a user admin that may do
// anything; each user's password is its name (asUser). The admin provisions it with the buckets a
// listener copies (listenertest.Provision), since no grant reaches the fixture's marker stream, so
// a listener connecting as the user listener starts on it as the admin left it (Unprovisioned). It
// answers the server, whose own record of the publishes it refused a row reads
// (testnats.Server.PermissionViolations), and its URL.
func startGrantedServer(t *testing.T, grant natsgrant.Permissions) (*testnats.Server, string) {
	t.Helper()
	allowed := make([]string, len(grant.Publish))
	for i, subject := range grant.Publish {
		allowed[i] = strconv.Quote(subject)
	}
	server, uri := testnats.StartConfig(t, fmt.Sprintf(`jetstream {}
authorization {
  users = [
    { user: admin, password: admin },
    { user: listener, password: listener, permissions: { publish: { allow: [%s] }, subscribe: { allow: [">"] } } }
  ]
}
`, strings.Join(allowed, ", ")), []string{"-js"}, false)
	listenertest.Provision(t, asUser(t, uri, "admin"), nil)
	return server, uri
}

// censusRefusals is each publish server refused whose subject names the census durable or the
// census bucket: the make, the info, the pull and the acknowledgements of the durable, and the
// bucket's calls and writes. The stream's consumer list and its stored-message gets are calls the
// listener makes for other work too, its grant probe among them, so they are not told apart here.
func censusRefusals(server *testnats.Server) []string {
	var refused []string
	for _, violation := range server.PermissionViolations() {
		if strings.Contains(violation.Subject, bus.CensusDurable) || strings.Contains(violation.Subject, bus.CensusBucket) {
			refused = append(refused, violation.Subject)
		}
	}
	return refused
}

// A listener whose NATS user holds a host's grant (natsgrant.Host), which carries none of the
// session consumers' calls, runs as a host's listener (ENVOY_LISTENER_ROLE=host), since that grant
// holds no create or update of the stream either. It serves no line of any census series, not a
// TYPE line either, once its probe of that grant was refused and it holds its binding, and it
// neither makes nor pulls the census durable: the stream holds no census durable, and the server
// refused it no call of the census, since it sent none. One whose user holds the listener's grant
// (natsgrant.Listener) serves every one of the series, makes the durable, and counts and
// acknowledges a stored message.
func TestAListenerWithoutTheConsumerCallsRunsNoCensus(t *testing.T) {
	t.Parallel()
	const machineID = "census-grant"
	scrape := func(t *testing.T, port int) string {
		t.Helper()
		status, body := callListener(t, port, http.MethodGet, "/metrics", "")
		if status != http.StatusOK {
			t.Fatalf("/metrics answered %d: %s", status, body)
		}
		return body
	}
	t.Run("a host's grant", func(t *testing.T) {
		t.Parallel()
		server, uri := startGrantedServer(t, natsgrant.Host(machineID))
		// A host's grant creates neither the notification stream nor a bucket's stream: the shared
		// listener's user makes them, here the admin, as the stream's owner and with the spent-proof
		// bucket every listener opens at its start.
		owner, err := bus.ConnectOwningStream([]string{asUser(t, uri, "admin")}, bus.WithReplicas(1))
		if err != nil {
			t.Fatalf("make the notification stream as the user that owns it: %v", err)
		}
		_, spentErr := ensureSpentProofBucket(testwait.Context(t), owner.Conn, owner.JS(), 1)
		owner.Close()
		if spentErr != nil {
			t.Fatalf("make the spent-proof bucket as the stream's owner: %v", spentErr)
		}
		listener := listenertest.Start(t, listenertest.Options{Binary: censusListenerBinary(t), NATSURL: asUser(t, uri, "listener"), MachineID: machineID, Token: listenerTestToken, Unprovisioned: true,
			Env: []string{bus.ListenerRoleEnvVar + "=" + bus.ListenerRoleHost}})
		t.Cleanup(func() {
			if t.Failed() {
				t.Logf("listener %s:\n%s", machineID, listener.Output.String())
			}
		})
		listener.WaitForOutput(t, readyLine)
		listener.WaitForOutput(t, "the NATS user may not manage session consumers")
		for line := range strings.Lines(scrape(t, listener.Port)) {
			if strings.Contains(line, "envoy_stream_") {
				t.Fatalf("a listener whose grant holds no session consumer call serves the census line %q", strings.TrimSpace(line))
			}
		}
		js, err := jetstream.New(testnats.Connect(t, asUser(t, uri, "admin")), testnats.RequestTimeout(t))
		if err != nil {
			t.Fatalf("open JetStream as the admin: %v", err)
		}
		if _, err := js.Consumer(testwait.Context(t), bus.Stream, bus.CensusDurable); !errors.Is(err, jetstream.ErrConsumerNotFound) {
			t.Fatalf("the stream's census durable reads %v under a listener whose grant holds no session consumer call; want none", err)
		}
		if refused := censusRefusals(server); len(refused) != 0 {
			t.Fatalf("a listener whose grant holds no session consumer call sent the census's calls %v", refused)
		}
	})
	t.Run("control: the listener's grant", func(t *testing.T) {
		t.Parallel()
		_, uri := startGrantedServer(t, natsgrant.Listener(machineID))
		listener := startCensusListenerAs(t, listenertest.Options{NATSURL: asUser(t, uri, "listener"), MachineID: machineID, Unprovisioned: true})
		testwait.Until(t, "the listener to serve every census series", func() ([]string, bool) {
			body := scrape(t, listener.Port)
			missing := slices.DeleteFunc(slices.Clone(censusSeriesNames), func(name string) bool { return strings.Contains(body, "# TYPE "+name+" ") })
			return missing, len(missing) == 0
		})
		wire := newCensusWire(t, asUser(t, uri, "admin"), nil)
		wire.caughtUp(t)
		wire.stored(t)
		listener.awaitCounted(t, 1)
		last := wire.caughtUp(t)
		requireCensusRecord(t, "after the granted listener's count", wire.frontierRecord(t), last, nil, 0)
	})
}

// A listener process whose NATS user holds exactly the listener's grant (natsgrant.Listener) runs
// the whole census under it: it writes the record, makes and pulls the durable, reads the
// stream's consumer list and its stored messages, commits and acknowledges, and the server
// refuses it none of those calls.
func TestTheCensusRunsUnderTheListenerGrant(t *testing.T) {
	t.Parallel()
	const machineID = "census-under-grant"
	server, uri := startGrantedServer(t, natsgrant.Listener(machineID))
	listener := startCensusListenerAs(t, listenertest.Options{NATSURL: asUser(t, uri, "listener"), MachineID: machineID, Unprovisioned: true})
	wire := newCensusWire(t, asUser(t, uri, "admin"), nil)
	wire.caughtUp(t)
	hold := listener.Control.Arm(t, listenertest.BarrierCensusBeforeFetch, listenertest.Selector{})
	listener.Control.AwaitReached(t, 0, hold)
	stored := wire.storedN(t, 3)
	wire.deleted(t, stored[1])
	listener.Control.Release(t, hold.ID)

	listener.awaitCounted(t, 2)
	last := wire.caughtUp(t)
	requireCensusRecord(t, "after the granted listener's count", wire.frontierRecord(t), last, nil, 1)
	if reads, _ := listener.Sample(t, streamCensusListReadsMetric); reads < 1 {
		t.Fatalf("the granted listener counted %v reads of the consumer list, want one or more", reads)
	}
	if refused := server.PermissionViolations(); len(refused) != 0 {
		t.Fatalf("the server refused the listener under its grant %d publishes, want none: %+v", len(refused), refused)
	}
	if made := listener.Output.Lines("the census durable is made"); made == "" {
		t.Fatalf("the granted listener logged no make of the census durable:\n%s", listener.Output.String())
	}
}

// Two listeners pull the census durable and one of them counts: each stored message is counted
// once across both, and when the counting listener stops in order, the other counts what is
// stored from then on and nothing the first had counted.
func TestTheCensusCountsEachStoredMessageOnceAcrossTwoListeners(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	a := startCensusListener(t, uri, "census-once-a")
	b := startCensusListener(t, uri, "census-once-b")
	wire := newCensusWire(t, uri, nil)
	wire.caughtUp(t)

	first := wire.storedN(t, 5)
	testwait.Until(t, "the two listeners to have counted the 5 stored messages between them", func() (string, bool) {
		x, y := a.counted(t), b.counted(t)
		return fmt.Sprintf("%d and %d", x, y), x+y == len(first)
	})
	wire.caughtUp(t)
	holder, other := a, b
	if b.counted(t) > a.counted(t) {
		holder, other = b, a
	}
	stopped, before := holder.counted(t), other.counted(t)
	if stopped+before != len(first) {
		t.Fatalf("the listeners counted %d and %d of the %d stored messages", stopped, before, len(first))
	}

	holder.Signal(t, syscall.SIGTERM)
	testwait.Receive(t, "the counting listener to exit", holder.Exited)
	second := wire.storedN(t, 5)
	other.awaitCounted(t, before+len(second))
	last := wire.caughtUp(t)
	requireCensusRecord(t, "after both sets were counted", wire.frontierRecord(t), last, nil, 0)
	if uncounted, served := other.Sample(t, censusstate.UncountedSeries); !served || uncounted != 0 {
		t.Fatalf("the surviving listener serves an uncounted total of %v (served: %t), want 0", uncounted, served)
	}
	if got := other.counted(t); stopped+got != len(first)+len(second) {
		t.Fatalf("the listeners counted %d and %d team messages, want the %d stored once each", stopped, got, len(first)+len(second))
	}
}

// When the pinned listener stops, here killed with a batch of nothing in hand, a second listener
// takes the census over: the server pins it at the next stored message, and it counts that
// message and none the first had counted.
func TestASecondListenerTakesOverTheCensusWhenThePinnedOneStops(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	a := startCensusListener(t, uri, "census-takeover-a")
	wire := newCensusWire(t, uri, nil)
	first := wire.stored(t)
	a.awaitCounted(t, 1)
	wire.caughtUp(t)
	pinned := wire.info(t).PinnedClientID
	if pinned == "" {
		t.Fatalf("UNKNOWN: the durable pins no client though the first listener counted the message %d", first)
	}

	b := startCensusListener(t, uri, "census-takeover-b")
	wire.caughtUp(t)
	if got := b.counted(t); got != 0 {
		t.Fatalf("the second listener counted %d team messages while the first held the pin", got)
	}
	if info := wire.info(t); info.PinnedClientID != pinned {
		t.Fatalf("the durable pins %q once the second listener pulls, want the first listener's %q still", info.PinnedClientID, pinned)
	}
	a.Signal(t, syscall.SIGKILL)
	testwait.Receive(t, "the killed listener to exit", a.Exited)

	wire.stored(t)
	b.awaitCounted(t, 1)
	last := wire.caughtUp(t)
	requireCensusRecord(t, "after the takeover", wire.frontierRecord(t), last, nil, 0)
	if info := wire.info(t); info.PinnedClientID == "" || info.PinnedClientID == pinned {
		t.Fatalf("the durable pins %q after the takeover, want another client than the first listener's %q", info.PinnedClientID, pinned)
	}
	// The second listener ran the start rule at its pin gain, and reported it.
	started := b.Control.Await(t, 0, "the second listener's report of census-after-start", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventPassed && event.Barrier == listenertest.BarrierCensusAfterStart
	})
	if started.Census == nil || started.Census.Nonce == "" || started.Census.LastSeq != last {
		t.Fatalf("census-after-start reports %+v, want the start commit's nonce and the batch through %d", started.Census, last)
	}
}

// The census durable has no filter subject, so the census counts a message on a subject the
// deployed stream carries beyond this build's list, in the family other, and a record on a lane of
// the listener's own, which no other consumer carries.
func TestTheCensusHasNoFilterAndCountsASubjectOutsideTheCompiledList(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	listener := startCensusListener(t, uri, "census-no-filter")
	wire := newCensusWire(t, uri, nil)
	durable, err := wire.stream.Consumer(wire.ctx, bus.CensusDurable)
	if err != nil {
		t.Fatalf("read the census durable: %v", err)
	}
	if config := durable.CachedInfo().Config; config.FilterSubject != "" || len(config.FilterSubjects) != 0 {
		t.Fatalf("the census durable filters on %q and %v, want no filter", config.FilterSubject, config.FilterSubjects)
	}

	const outside = "census.outside.compiled"
	if family := bus.SubjectFamily(outside); family != metrics.Other || slices.ContainsFunc(bus.StreamCarriedSubjects(), func(subject string) bool { return bus.SubjectContains(subject, outside) }) {
		t.Fatalf("UNKNOWN: %s is of the family %s or inside this build's stream subjects, so it is no subject beyond the compiled list", outside, family)
	}
	info, err := wire.stream.Info(wire.ctx)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	widened := info.Config
	widened.Subjects = append(slices.Clone(widened.Subjects), "census.outside.>")
	if _, err := wire.js.UpdateStream(wire.ctx, widened); err != nil {
		t.Fatalf("add a subject beyond the compiled list to the stream: %v", err)
	}
	wire.storedOn(t, outside)
	if _, err := wire.js.Publish(wire.ctx, bus.SessionResumeSubject("ses_census_no_filter"), []byte(`{"floor":3}`)); err != nil {
		t.Fatalf("store a record on a lane of the listener's own: %v", err)
	}

	for _, family := range []string{metrics.Other, "envoy_resume"} {
		series := fmt.Sprintf("%s{family=%q}", streamMessagesStoredMetric, family)
		testwait.Until(t, "the census to count one stored message of the family "+family, func() (float64, bool) {
			counted, _ := listener.Sample(t, series)
			return counted, counted == 1
		})
	}
	wire.caughtUp(t)
}

// The census hands no frame to a session and runs no delivery handler: a session receives the one
// frame its own consumer delivers for a message on a topic it follows, and none for the messages
// the census read meanwhile, a message on a topic it does not follow and a record on a lane of
// the listener's own. A later message on its topic is its very next frame.
func TestTheCensusHandsNoMessageToASession(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	listener := startCensusListener(t, uri, "census-hands-none")
	wire := newCensusWire(t, uri, nil)
	const sessionID, topic = "ses_census_hands_none", "notifications.team.census-hands-none"
	standIn := listenertest.StartStandIn(t, testnats.Connect(t, uri), sessionID, listenertest.Done)
	registerAsTheClientDoes(t, listener.Port, consumerRegistration(sessionID, "epoch-1", topic))
	followed := func(key string) uint64 {
		t.Helper()
		ack, err := wire.js.Publish(wire.ctx, topic, marshalListenerEnvelope(t, listenerTestEnvelope(topic, key)))
		if err != nil {
			t.Fatalf("store the message %s on %s: %v", key, topic, err)
		}
		return ack.Sequence
	}
	requireFrame := func(key string) {
		t.Helper()
		if frame := standIn.Next(t); !strings.Contains(string(frame.Msg.Data), key) {
			t.Fatalf("the session's frame %d is %s, want the message %s on its topic", frame.Number, frame.Msg.Data, key)
		}
	}

	followed("census-hands-none-first")
	requireFrame("census-hands-none-first")
	wire.storedOn(t, "notifications.team.census-hands-none-unfollowed")
	if _, err := wire.js.Publish(wire.ctx, bus.SessionResumeSubject("ses_census_hands_none_elsewhere"), []byte(`{"floor":3}`)); err != nil {
		t.Fatalf("store a record on a lane of the listener's own: %v", err)
	}
	testwait.Until(t, "the census to count the message on the session's topic, the one beside it and the lane's record", func() (string, bool) {
		body := listener.Metrics(t)
		team, _ := listenertest.SampleOf(t, body, fmt.Sprintf("%s{family=%q}", streamMessagesStoredMetric, "team"))
		resume, _ := listenertest.SampleOf(t, body, fmt.Sprintf("%s{family=%q}", streamMessagesStoredMetric, "envoy_resume"))
		return fmt.Sprintf("team %v, envoy_resume %v", team, resume), team == 2 && resume >= 1
	})
	wire.caughtUp(t)

	followed("census-hands-none-later")
	requireFrame("census-hands-none-later")
	if frames := standIn.Frames(); frames != 2 {
		t.Fatalf("the session received %d frames, want the 2 its own consumer delivered", frames)
	}
}

// A message the stream removed before the census read it counts in
// envoy_stream_messages_uncounted_total, once, and in no histogram: the listener is held before a
// fetch while three messages are stored and the middle one deleted, and its next batch holds the
// other two. Held at census-after-commit, the batch is recorded, with its hole, and not yet
// acknowledged, and the listener serves that record, as its control server reports it; once
// released, the batch settles acknowledged.
func TestAMessageTheStreamRemovedBeforeTheCensusReadItIsCountedUncounted(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	listener := startCensusListener(t, uri, "census-uncounted")
	wire := newCensusWire(t, uri, nil)
	wire.caughtUp(t)
	control := listener.Control
	hold := control.Arm(t, listenertest.BarrierCensusBeforeFetch, listenertest.Selector{})
	control.AwaitReached(t, 0, hold)
	stored := wire.storedN(t, 3)
	wire.deleted(t, stored[1])
	recorded := control.Arm(t, listenertest.BarrierCensusAfterCommit, listenertest.Selector{})
	seq := control.Seq(t)
	control.Release(t, hold.ID)

	reached := control.AwaitReached(t, seq, recorded)
	read := wire.frontierRecord(t)
	requireCensusRecord(t, "at census-after-commit", read, stored[2], nil, 1)
	if reached.Census == nil || reached.Census.Nonce != read.Record.Nonce || reached.Census.FirstSeq != stored[0] || reached.Census.LastSeq != stored[2] {
		t.Fatalf("census-after-commit reports %+v, want the batch %d to %d and the commit's nonce %s", reached.Census, stored[0], stored[2], read.Record.Nonce)
	}
	if info := wire.info(t); info.NumAckPending != 2 {
		t.Fatalf("at census-after-commit the durable holds %d unacknowledged, want the batch's 2", info.NumAckPending)
	}
	testwait.Until(t, "the control server to report the record the listener serves", func() (string, bool) {
		served := control.CensusRecord(t)
		return fmt.Sprintf("%+v, record %+v", served, served.Record), served.Served && served.Record != nil &&
			served.Record.Nonce == read.Record.Nonce && served.Record.Revision == read.Revision && served.Record.Frontier == stored[2] && served.Record.Uncounted == 1
	})
	control.Release(t, recorded.ID)
	settled := control.Await(t, reached.Seq, "the batch's census-batch-settled", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventCensusBatchSettled
	})
	if settled.Census == nil || settled.Census.End != listenertest.CensusEndAcknowledged || settled.Census.LastSeq != stored[2] || settled.Census.Nonce != read.Record.Nonce {
		t.Fatalf("census-batch-settled reports %+v, want the batch through %d acknowledged under the nonce %s", settled.Census, stored[2], read.Record.Nonce)
	}

	listener.awaitCounted(t, 2)
	listener.AwaitSample(t, censusstate.UncountedSeries, 1)
	last := wire.caughtUp(t)
	requireCensusRecord(t, "after the batch with a hole", wire.frontierRecord(t), last, nil, 1)
	if got := listener.counted(t); got != 2 {
		t.Fatalf("the census counted %d stored team messages, want the 2 the stream still held", got)
	}
}

// The session consumer sweep lists session consumers alone, so a pass that deletes the consumer
// of a session that has ended leaves the census alone: its durable stands as the census made it,
// and the listener that holds the count goes on counting under the same pin.
func TestTheSweepLeavesTheStreamCensusAlone(t *testing.T) {
	t.Parallel()
	rig := newFrontierRig(t)
	a, first := rig.holding(t, "a")
	census := func() *jetstream.ConsumerInfo {
		t.Helper()
		list, err := rig.consumers.ListConsumers(rig.ctx)
		if err != nil {
			t.Fatalf("read the stream's consumer list: %v", err)
		}
		i := slices.IndexFunc(list.Consumers, func(info *jetstream.ConsumerInfo) bool { return info.Name == bus.CensusDurable })
		if i < 0 {
			t.Fatalf("the stream's consumer list holds no census durable")
		}
		return list.Consumers[i]
	}
	made, pinned := census(), rig.info(t).PinnedClientID

	// A session consumer with no registration behind it is an ended session's: the pass deletes it.
	const sessionID = "ses_sweep_beside_census"
	if _, err := rig.consumers.Ensure(rig.ctx, sessionID, []string{frontierSubject}, 0); err != nil {
		t.Fatalf("make the consumer of %s: %v", sessionID, err)
	}
	rig.requireConsumer(t, sessionID)
	relays := &sessionRelays{}
	relays.owned.Store(true)
	sweep := &sessionConsumerSweep{delivery: rig.deps.consumers, sessions: rig.harness.sessions, deps: rig.deps, relays: relays, logger: rig.harness.config.logger}
	sweep.pass(context.Background())
	rig.requireNoConsumer(t, sessionID)

	if left := census(); !left.Created.Equal(made.Created) || left.Config.PriorityPolicy != made.Config.PriorityPolicy || left.Config.FilterSubject != "" || len(left.Config.FilterSubjects) != 0 {
		t.Fatalf("after the sweep's pass the census durable is %+v, want the one made at %s, as it was", left.Config, made.Created)
	}
	// The pass's delete stored the ended session's resume record, which the census counts as
	// every stored message: the holder's first, that record and the one stored now.
	later := rig.stored(t)
	a.acknowledged(t, later)
	if got := a.observed(t); got != int(later-first)+1 {
		t.Fatalf("the holder counted %d messages, want each of the %d stored from sequence %d to %d once", got, later-first+1, first, later)
	}
	if info := rig.info(t); info.PinnedClientID != pinned {
		t.Fatalf("the durable pins %q after the sweep's pass, want the holder's %q still", info.PinnedClientID, pinned)
	}
}

// An idle pinned listener pulls well within the durable's PinnedTTL, so it keeps its pin past
// several of them: each of its pull requests follows the one before within the PinnedTTL, the
// durable pins the same client throughout, and the message stored after the idle time counts
// under that same pin, with no second pin gain.
func TestThePinnedCensusPullsWellWithinItsPinnedTTL(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	listener := startCensusListener(t, uri, "census-pulls")
	wire := newCensusWire(t, uri, nil)
	first := wire.stored(t)
	listener.awaitCounted(t, 1)
	wire.caughtUp(t)
	pinned := wire.info(t).PinnedClientID
	if pinned == "" {
		t.Fatalf("UNKNOWN: the durable pins no client though the listener counted the message %d", first)
	}

	tap := tapPullRequests(t, uri, bus.CensusDurable)
	began := time.Now()
	last, longest := began, time.Duration(0)
	for time.Since(began) < 3*frontierTTL+time.Second {
		tap.next(t, "the idle holder's next pull request")
		now := time.Now()
		last, longest = now, max(longest, now.Sub(last))
	}
	if longest >= frontierTTL {
		t.Fatalf("the idle holder left %s between two of its pull requests, want each within the PinnedTTL of %s", longest, frontierTTL)
	}
	if info := wire.info(t); info.PinnedClientID != pinned {
		t.Fatalf("after %s idle the durable pins %q, want the holder's %q still", time.Since(began), info.PinnedClientID, pinned)
	}

	wire.stored(t)
	listener.awaitCounted(t, 2)
	wire.caughtUp(t)
	if info := wire.info(t); info.PinnedClientID != pinned {
		t.Fatalf("the durable pins %q once the later message was counted, want the holder's %q still", info.PinnedClientID, pinned)
	}
	if gains := strings.Count(listener.Output.Lines("the census holds the count"), "\n"); gains != 1 {
		t.Fatalf("the listener logged %d pin gains, want 1:\n%s", gains, listener.Output.Lines("the census"))
	}
}

// The census's PinnedTTL is 30 s in a build that sets none, and a test build's own where it sets
// one at or above the census durable's shortest (bus.CensusMinPinnedTTL); a value below it, or one
// that is no positive duration, stops the binary naming main.censusPinnedTTLBuild.
func TestTheCensusPinnedTTLIsThirtySecondsOrATestBuildsOwnAtLeastTheFloor(t *testing.T) {
	t.Parallel()
	if listenerCensusPinnedTTL != 30*time.Second {
		t.Fatalf("this test binary, which sets no censusPinnedTTLBuild, runs the census at a PinnedTTL of %s, want 30s", listenerCensusPinnedTTL)
	}
	for value, want := range map[string]time.Duration{bus.CensusMinPinnedTTL.String(): bus.CensusMinPinnedTTL, "5s": 5 * time.Second} {
		if got := censusPinnedTTLOf(value); got != want {
			t.Errorf("censusPinnedTTLOf(%q) = %s, want %s", value, got, want)
		}
	}
	for _, value := range []string{(bus.CensusMinPinnedTTL - time.Millisecond).String(), "0s", "-3s", "soon"} {
		func() {
			defer func() {
				if stopped := fmt.Sprint(recover()); !strings.Contains(stopped, "main.censusPinnedTTLBuild") {
					t.Errorf("censusPinnedTTLOf(%q) stopped with %q, want a stop naming main.censusPinnedTTLBuild", value, stopped)
				}
			}()
			got := censusPinnedTTLOf(value)
			t.Errorf("censusPinnedTTLOf(%q) = %s, want the build stopped", value, got)
		}()
	}
}
