package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
)

// update has the recipient-count, listener-answer and too-large-notice fixture tests write what they
// computed rather than compare it. Their commands name the test with -run, so each writes its own
// fixture: TestRecipientCountsEqualMainsOverOneThousandPublishes writes
// testdata/recipient-counts-at-main.json, run at the baseline commit testdata/README.md names with
// the files it names copied in, since the file holds main's counts;
// TestASendWhosePublishWasNeverAcknowledgedIsReadAsMaybeStored and
// TestDispatchRefusesABroadcastWhenASessionReadDoesNotAnswer write the listener's answers to
// Dispatch, testdata/send-maybe-stored-answers.json and testdata/stalled-session-read-answer.json,
// and TestTheTooLargeNoticeFixtureIsTheBuildersOwn writes
// packages/contracts/fixtures/relay-too-large-notice.json, each run at this tree. testdata/README.md
// has the command of each but TestTheTooLargeNoticeFixtureIsTheBuildersOwn, whose comment has its
// own.
var update = flag.Bool("update", false, "write the fixture of the test -run names instead of comparing with it: testdata/recipient-counts-at-main.json, at the baseline commit testdata/README.md names, or testdata/send-maybe-stored-answers.json, testdata/stalled-session-read-answer.json or packages/contracts/fixtures/relay-too-large-notice.json, at this tree")

// recipientCountsAtMain holds the recipient counts the listener's main branch answered, at the
// commit testdata/README.md names, for the publishes of recipientCountCases.
const recipientCountsAtMain = "testdata/recipient-counts-at-main.json"

const (
	// countSessions is how many sessions the test's records are of, and countPublishes how many
	// publishes it counts the recipients of.
	countSessions  = 600
	countPublishes = 1000
	// countProject is the project of the agent subjects the test writes in their new form.
	countProject = "INFRA"
	// countOutsider is a sender that no record names.
	countOutsider = "ses_count_outsider"
)

// countMachines are the machines the test's interest rows and session entries name.
var countMachines = []string{"count-machine-a", "count-machine-b", "count-machine-c", "count-machine-d"}

// countFollowedTopics are the topics the test's sessions follow, drawn for each session: team,
// GitHub, Slack and issue topics named as they are spelled and through wildcards, an issue's topic
// in its old form and in its new, and topics a stored row can name that the count drops for every
// session but one or for all of them: another session's inbox, wildcards that reach every inbox, a
// failed-delivery lane, a role lane and a topic outside notifications.
var countFollowedTopics = []string{
	"notifications.team.alpha",
	"notifications.team.beta",
	"notifications.team.gamma",
	"notifications.team.*",
	"notifications.team.>",
	"notifications.github.legion.pr.1",
	"notifications.github.legion.pr.2",
	"notifications.github.legion.>",
	"notifications.github.*.pr.1",
	"notifications.slack.channel.c-1",
	"notifications.slack.>",
	"notifications.dispatch.issue.INFRA-1.>",
	"notifications.dispatch.issue.INFRA.INFRA-2.>",
	"notifications.dispatch.issue.INFRA.>",
	"notifications.agent.ses_count_007",
	"notifications.agent.>",
	"notifications.>",
	"notifications.envoy.exceptions.notifications.team.alpha",
	"notifications.role.INFRA.lead",
	"github.legion.pr.1",
}

// countPublishTopics are the topics a publish of the test is drawn from, beside the agent subject
// of one of its sessions in either form. None is a controller notice lane: a count on one reads the
// lane's role claim from the role bucket's stream leader (store.Registry.ReadLaneHolders), a read
// a loaded server can leave unanswered past its bound, and the counts that read leaves out would be
// the machine's answer and not the count's.
var countPublishTopics = []string{
	"notifications.team.alpha",
	"notifications.team.beta",
	"notifications.team.gamma",
	"notifications.team.delta",
	"notifications.team.alpha.thread",
	"notifications.github.legion.pr.1",
	"notifications.github.legion.pr.2",
	"notifications.github.legion.push",
	"notifications.github.other.pr.1",
	"notifications.slack.channel.c-1",
	"notifications.slack.channel.c-2",
	"notifications.dispatch.issue.INFRA-1.comment.created",
	"notifications.dispatch.issue.INFRA.INFRA-1.comment.created",
	"notifications.dispatch.issue.INFRA-2.comment.created",
	"notifications.dispatch.issue.INFRA.INFRA-2.comment.created",
	"notifications.dispatch.issue.INFRA.INFRA-3.comment.created",
	"notifications.agent.ses_count_007",
	"notifications.agent.INFRA.ses_count_007",
	"notifications.legion.INFRA.INFRA-5",
	"notifications.whatsapp.chat.1",
}

// countedPublish is one publish of the test, and the two counts recipientCounts answered for it as
// listenerwire.PublishResponse carries them: a count left out is nil, and is left out of the
// fixture too, where a count of none is the number 0.
type countedPublish struct {
	Topic               string `json:"topic"`
	Sender              string `json:"sender"`
	JetStream           bool   `json:"jetstream"`
	Recipients          *int   `json:"recipients,omitempty"`
	RecipientsConnected *int   `json:"recipients_connected,omitempty"`
}

// TestRecipientCountsEqualMainsOverOneThousandPublishes holds this tree's recipient counts
// (recipientCounts) to the ones the listener's main branch answered for the same 1,000 publishes
// over the same records (recipientCountsAtMain). The records are of sessions on four machines:
// live, unresponsive and gone sessions, sessions remembered by their known-session record alone,
// records past their retention, stopped interest rows with a record and without one, sessions that
// registered through a listener older than the records, and sessions whose row and record name
// different topics, each following topics the count keeps and topics it drops. The publishes come
// from senders among those sessions and from one outside them, and some take core NATS, which
// leaves both counts out. The stores are filled as BenchmarkRecipientCountsOnBroadTopics fills its
// own (openFilledStores), on a clock that stands still, so a count does not turn on how long the
// test runs. With -update the test writes the fixture from this tree's counts instead.
func TestRecipientCountsEqualMainsOverOneThousandPublishes(t *testing.T) {
	t.Parallel()
	now := time.Now()
	records, publishes := recipientCountCases(now)
	deps := openFilledStores(t, testnats.URL(t), now, records)
	for i, publish := range publishes {
		publishes[i].Recipients, publishes[i].RecipientsConnected = recipientCounts(t.Context(), deps, publish.Topic, publish.Sender, publish.JetStream)
	}
	// A store that stopped answering while the counts were made leaves counts out that no rule of
	// the count's does, and the fixture must not record those as main's answer.
	if !deps.known.Opened() || deps.registry.Servable() != nil || deps.sessions.Servable() != nil {
		t.Fatalf("a store the counts read stopped answering while they were made: known-session store open %t, interest copy %v, session copy %v",
			deps.known.Opened(), deps.registry.Servable(), deps.sessions.Servable())
	}
	requireCountsCoverEachAnswer(t, publishes)
	if *update {
		writeRecipientCounts(t, publishes)
		return
	}
	compareRecipientCounts(t, publishes)
}

// recipientCountCases is the test's records and its publishes, drawn from PCG(8474, 1000), the
// records' times measured back from now. Each session follows one to three of countFollowedTopics
// and its own agent subject or not (followedTopics), and is one of eight kinds, which decide the
// records it has and their times. Each publish is on one of countPublishTopics or on a session's
// agent subject, from a session or from countOutsider, and takes core NATS one time in twenty.
func recipientCountCases(now time.Time) (storedRecords, []countedPublish) {
	r := rand.New(rand.NewPCG(8474, 1000))
	ids := make([]string, countSessions)
	for i := range ids {
		ids[i] = fmt.Sprintf("ses_count_%03d", i)
	}
	// Each time lies far from every bound a store judges it by: the session registry's live
	// window and gone horizon (session.StateOf), and the known-session records' retention.
	live := now.Add(-time.Minute)
	unresponsive := now.Add(-(session.LiveWindow + session.GoneHorizon) / 2)
	gone := now.Add(-3 * session.GoneHorizon)
	expired := now.Add(-2 * session.KnownSessionRetention)
	var records storedRecords
	for _, id := range ids {
		topics := followedTopics(r, id)
		machine := pickFrom(r, countMachines)
		remembered := now.Add(-time.Duration(1+r.IntN(20)) * 24 * time.Hour)
		switch kind := r.IntN(20); {
		case kind < 6: // registered now
			records.follows(id, topics, live)
			records.row(id, machine, topics, live)
			records.entry(id, machine, live)
		case kind < 8: // stopped answering: a recipient, and not connected
			records.follows(id, topics, unresponsive)
			records.row(id, machine, topics, unresponsive)
			records.entry(id, machine, unresponsive)
		case kind < 9: // gone past the horizon, its entry not yet reaped
			records.follows(id, topics, gone)
			records.row(id, machine, topics, gone)
			records.entry(id, machine, gone)
		case kind < 14: // stopped cleanly: its record alone
			records.follows(id, topics, remembered)
		case kind < 15: // a record past its retention, which no count reads
			records.follows(id, topics, expired)
		case kind < 17: // a row the interest reaper stopped, with the session's record or without it
			records.row(id, "", topics, remembered)
			if r.IntN(2) == 0 {
				records.follows(id, topics, remembered)
			}
		case kind < 19: // registered through a listener older than the records: a row and an entry
			records.row(id, machine, topics, live)
			records.entry(id, machine, live)
		default: // a row that lost a topic of the record and gained one the record lacks
			records.follows(id, topics, live)
			records.row(id, machine, sortedTopics(append(slices.Clone(topics[1:]), pickFrom(r, countFollowedTopics))), live)
			records.entry(id, machine, live)
		}
	}
	publishes := make([]countedPublish, countPublishes)
	for i := range publishes {
		topic := pickFrom(r, countPublishTopics)
		switch r.IntN(10) {
		case 0:
			topic = contracts.LegacyAgentSubject(pickFrom(r, ids))
		case 1:
			topic = contracts.AgentSubject(countProject, pickFrom(r, ids))
		}
		sender := countOutsider
		if r.IntN(5) != 0 {
			sender = pickFrom(r, ids)
		}
		publishes[i] = countedPublish{Topic: topic, Sender: sender, JetStream: r.IntN(20) != 0}
	}
	return records, publishes
}

// followedTopics is a draw from r of one to three of countFollowedTopics for sessionID, with the
// session's own agent subject in its old form, in its new form or not at all.
func followedTopics(r *rand.Rand, sessionID string) []string {
	topics := make([]string, 0, 4)
	for range 1 + r.IntN(3) {
		topics = append(topics, pickFrom(r, countFollowedTopics))
	}
	switch r.IntN(4) {
	case 0, 1:
		topics = append(topics, contracts.LegacyAgentSubject(sessionID))
	case 2:
		topics = append(topics, contracts.AgentSubject(countProject, sessionID))
	}
	return sortedTopics(topics)
}

// sortedTopics is topics sorted and each once, as a write of a row stores them.
func sortedTopics(topics []string) []string {
	slices.Sort(topics)
	return slices.Compact(topics)
}

// pickFrom is one of pool, drawn from r.
func pickFrom(r *rand.Rand, pool []string) string {
	return pool[r.IntN(len(pool))]
}

// requireCountsCoverEachAnswer fails t unless publishes hold each answer a count can give, so the
// fixture holds main's answer of each: no recipient, recipients some of whom are connected,
// recipients more than are connected, and both counts left out.
func requireCountsCoverEachAnswer(t *testing.T, publishes []countedPublish) {
	t.Helper()
	var none, connected, notConnected, leftOut bool
	for _, publish := range publishes {
		switch {
		case publish.Recipients == nil:
			leftOut = true
		case *publish.Recipients == 0:
			none = true
		case publish.RecipientsConnected != nil:
			connected = connected || *publish.RecipientsConnected > 0
			notConnected = notConnected || *publish.RecipientsConnected < *publish.Recipients
		}
	}
	if !none || !connected || !notConnected || !leftOut {
		t.Fatalf("the %d publishes leave out an answer a count can give, so the fixture would not hold main's answer of it: no recipient %t, some connected %t, some not connected %t, both counts left out %t",
			len(publishes), none, connected, notConnected, leftOut)
	}
}

// writeRecipientCounts writes publishes to recipientCountsAtMain, one publish to a line, so two
// runs over one tree write the same bytes and a count that moves changes one line.
func writeRecipientCounts(t *testing.T, publishes []countedPublish) {
	t.Helper()
	var out bytes.Buffer
	out.WriteString("[\n")
	for i, publish := range publishes {
		line, err := json.Marshal(publish)
		if err != nil {
			t.Fatalf("encode publish %d: %v", i, err)
		}
		out.Write(line)
		if i < len(publishes)-1 {
			out.WriteByte(',')
		}
		out.WriteByte('\n')
	}
	out.WriteString("]\n")
	if err := os.WriteFile(recipientCountsAtMain, out.Bytes(), 0o644); err != nil {
		t.Fatalf("write %s: %v", recipientCountsAtMain, err)
	}
	t.Logf("wrote %s: %d publishes", recipientCountsAtMain, len(publishes))
}

// compareRecipientCounts fails t unless counted, publish for publish, are the publishes
// recipientCountsAtMain holds with the counts it holds, naming the first publishes whose counts
// differ.
func compareRecipientCounts(t *testing.T, counted []countedPublish) {
	t.Helper()
	data, err := os.ReadFile(recipientCountsAtMain)
	if err != nil {
		t.Fatalf("read %s: %v", recipientCountsAtMain, err)
	}
	var atMain []countedPublish
	if err := json.Unmarshal(data, &atMain); err != nil {
		t.Fatalf("decode %s: %v", recipientCountsAtMain, err)
	}
	if len(atMain) != len(counted) {
		t.Fatalf("%s holds %d publishes, and this test counts %d", recipientCountsAtMain, len(atMain), len(counted))
	}
	var differ []string
	for i, here := range counted {
		there := atMain[i]
		if here.Topic != there.Topic || here.Sender != there.Sender || here.JetStream != there.JetStream {
			t.Fatalf("publish %d is on %s from %s (JetStream %t) here, and on %s from %s (JetStream %t) in %s: the test draws other publishes than the ones main counted",
				i, here.Topic, here.Sender, here.JetStream, there.Topic, there.Sender, there.JetStream, recipientCountsAtMain)
		}
		if !sameCount(here.Recipients, there.Recipients) || !sameCount(here.RecipientsConnected, there.RecipientsConnected) {
			differ = append(differ, fmt.Sprintf("publish %d on %s from %s: %s recipients, %s connected; main counted %s and %s",
				i, here.Topic, here.Sender, countText(here.Recipients), countText(here.RecipientsConnected),
				countText(there.Recipients), countText(there.RecipientsConnected)))
		}
	}
	if len(differ) > 0 {
		t.Fatalf("%d of the %d publishes count otherwise than main did (%s); the first:\n%s",
			len(differ), len(counted), recipientCountsAtMain, strings.Join(differ[:min(len(differ), 10)], "\n"))
	}
}

// sameCount reports whether two counts are the same answer: both left out, or the same number.
func sameCount(a, b *int) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}
