package main

import (
	"fmt"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// envoy_stream_message_session_data_bytes_total adds, by family, each stored message's data bytes,
// without its subject and headers, times its distinct eligible session recipients, read through
// the census durable's own fetch (bus.CensusPull.Fetch) and counted as the census counts it
// (censusCountOf): the size and recipients histograms cannot give that sum, since each holds one
// of the two factors alone. A role or a service durable that reads a message adds nothing, nor
// does a message no session reads, and no family's messages add to another family's. The census's
// other series keep their values.
func TestTheCensusSumsEachMessagesDataBytesTimesItsSessionRecipients(t *testing.T) {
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
	const (
		few       = "notifications.team.census-data-few"
		many      = "notifications.team.census-data-many"
		nobody    = "notifications.team.census-data-nobody"
		first     = "ses_census_data_first"
		second    = "ses_census_data_second"
		third     = "ses_census_data_third"
		elsewhere = "ses_census_data_elsewhere"
		forwarded = "census-data-forwarded"
		msgID     = "census-data-with-header"
	)
	recordKnownSession(t, rig, first, few, many)
	recordKnownSession(t, rig, second, many)
	recordKnownSession(t, rig, third, many)
	if _, err := js.CreateOrUpdateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{Durable: "census-data-team", FilterSubject: "notifications.team.>"}); err != nil {
		t.Fatalf("make a service durable on the team topics: %v", err)
	}
	envelope := func(subject, summary, role string) []byte {
		item := listenerTestEnvelope(subject, "census-data-"+subject)
		item.SourceSession = elsewhere
		item.PayloadSummary = summary
		item.Role = role
		return marshalListenerEnvelope(t, item)
	}
	rows := []struct {
		msg                              *natsgo.Msg
		headerBytes                      int
		sessions, roles, serviceDurables int
	}{
		// A large message with a header block that one session reads, beside a small one that
		// three read: each message's own product, summed, is not the family's sums multiplied.
		{&natsgo.Msg{Subject: few, Header: natsgo.Header{"Nats-Msg-Id": []string{msgID}}, Data: envelope(few, strings.Repeat("a large team message ", 40), "")},
			len("NATS/1.0\r\n") + len("Nats-Msg-Id: "+msgID+"\r\n") + len("\r\n"), 1, 0, 1},
		{&natsgo.Msg{Subject: many, Data: envelope(many, "small", "")}, 0, 3, 0, 1},
		{&natsgo.Msg{Subject: nobody, Data: envelope(nobody, "a team message no session reads", "")}, 0, 0, 0, 1},
		{&natsgo.Msg{Subject: contracts.LegacyAgentSubject(first), Data: envelope(contracts.LegacyAgentSubject(first), "direct", "")}, 0, 1, 0, 0},
		{&natsgo.Msg{Subject: contracts.LegacyAgentSubject(second), Data: envelope(contracts.LegacyAgentSubject(second), "a role forward", forwarded)}, 0, 0, 1, 0},
	}
	type family struct {
		stored, size, sessions, roles, serviceDurables int
		// want is the data bytes times the session recipients; the others are what a counter
		// adds that multiplies the stored size, also counts roles, also counts service durables,
		// or drops the recipient factor, each of which some family's rows must tell from want.
		want, storedSize, withRoles, withDurables, unweighted int
	}
	families := map[string]*family{}
	bySubject := map[string]int{}
	for i, row := range rows {
		if _, err := js.PublishMsg(ctx, row.msg); err != nil {
			t.Fatalf("store a message on %s: %v", row.msg.Subject, err)
		}
		bySubject[row.msg.Subject] = i
		name := bus.SubjectFamily(row.msg.Subject)
		if families[name] == nil {
			families[name] = &family{}
		}
		f := families[name]
		data := len(row.msg.Data)
		if data == 0 {
			t.Fatalf("UNKNOWN: the message on %s has no data, so no counter could tell its recipients", row.msg.Subject)
		}
		size := len(row.msg.Subject) + row.headerBytes + data
		f.stored++
		f.size += size
		f.sessions += row.sessions
		f.roles += row.roles
		f.serviceDurables += row.serviceDurables
		f.want += data * row.sessions
		f.storedSize += size * row.sessions
		f.withRoles += data * (row.sessions + row.roles)
		f.withDurables += data * (row.sessions + row.serviceDurables)
		f.unweighted += data
	}
	for _, wrong := range []struct {
		what string
		sum  func(f *family) int
	}{
		{"stored sizes times session recipients", func(f *family) int { return f.storedSize }},
		{"data bytes times session and role recipients", func(f *family) int { return f.withRoles }},
		{"data bytes times session and service durable recipients", func(f *family) int { return f.withDurables }},
		{"data bytes alone", func(f *family) int { return f.unweighted }},
	} {
		told := false
		for _, f := range families {
			told = told || wrong.sum(f) != f.want
		}
		if !told {
			t.Fatalf("UNKNOWN: in every family the data bytes times session recipients equal the %s", wrong.what)
		}
	}
	var fetched []bus.CensusMessage
	testwait.Until(t, "the census's fetches to hand over every stored message", func() (int, bool) {
		batch, err := pull.Fetch()
		if err != nil {
			t.Fatalf("fetch the census: %v", err)
		}
		fetched = append(fetched, batch...)
		return len(fetched), len(fetched) >= len(rows)
	})
	durables := &censusDurables{}
	readCensusDurables(t, rig, durables)
	met, series := censusSeriesOn(t, rig)
	counts, err := countCensusBatch(t, series, rig.deps, durables, fetched...)
	if err != nil {
		t.Fatalf("the census judged a batch on %v not ready: %v", censusSubjects(fetched), err)
	}
	for i, count := range counts {
		row := rows[bySubject[fetched[i].Subject]]
		if count.sessions != row.sessions || count.roles != row.roles || count.serviceDurables != row.serviceDurables {
			t.Fatalf("UNKNOWN: the census counts %d sessions, %d roles and %d service durables for a message on %s, want %d, %d and %d",
				count.sessions, count.roles, count.serviceDurables, fetched[i].Subject, row.sessions, row.roles, row.serviceDurables)
		}
	}

	for _, name := range bus.SubjectFamilies() {
		f := families[name]
		if f == nil {
			f = &family{}
		}
		label := fmt.Sprintf("{family=%q}", name)
		for _, sample := range []struct {
			metric, series string
			want           int
		}{
			{streamSessionDataMetric, streamSessionDataMetric + label, f.want},
			{streamMessagesStoredMetric, streamMessagesStoredMetric + label, f.stored},
			{streamMessageSizeMetric, streamMessageSizeMetric + "_count" + label, f.stored},
			{streamMessageSizeMetric, streamMessageSizeMetric + "_sum" + label, f.size},
			{streamMessageRecipientsMetric, fmt.Sprintf("%s_sum{family=%q,kind=%q}", streamMessageRecipientsMetric, name, censusKindSession), f.sessions},
			{streamMessageRecipientsMetric, fmt.Sprintf("%s_sum{family=%q,kind=%q}", streamMessageRecipientsMetric, name, censusKindRole), f.roles},
			{streamMessageRecipientsMetric, fmt.Sprintf("%s_sum{family=%q,kind=%q}", streamMessageRecipientsMetric, name, censusKindServiceDurable), f.serviceDurables},
		} {
			if got := censusSample(t, met, sample.metric, sample.series); got != float64(sample.want) {
				t.Errorf("%s = %v, want %d", sample.series, got, sample.want)
			}
		}
	}
}
