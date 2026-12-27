package bus

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func addSubjectStream(t *testing.T, client *Client, config nats.StreamConfig) {
	t.Helper()
	if _, err := client.JS().AddStream(&config, nats.Context(testwait.Context(t))); err != nil {
		t.Fatalf("create stream %s: %v", config.Name, err)
	}
}

func subjectStreamClient(t *testing.T, stream string, subjects ...string) *Client {
	t.Helper()
	client := sharedServerClient(t)
	addSubjectStream(t, client, nats.StreamConfig{Name: stream, Subjects: subjects, Storage: nats.MemoryStorage, AllowDirect: true})
	return client
}

func storeOn(t *testing.T, client *Client, subject string, header nats.Header, data string) uint64 {
	t.Helper()
	ack, err := client.JS().PublishMsg(&nats.Msg{Subject: subject, Header: header, Data: []byte(data)}, nats.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("store %q on %s: %v", data, subject, err)
	}
	return ack.Sequence
}

func watchAccount(t *testing.T, uri string) *nats.Subscription {
	t.Helper()
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	watch, err := conn.SubscribeSync(">")
	if err != nil {
		t.Fatalf("subscribe to the account's messages: %v", err)
	}
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}
	return watch
}

func publishedUnder(t *testing.T, client *Client, watch *nats.Subscription, prefix string) []*nats.Msg {
	t.Helper()
	sentinel := nats.NewInbox()
	if err := client.Connection().Publish(sentinel, nil); err != nil {
		t.Fatalf("publish the sentinel: %v", err)
	}
	var published []*nats.Msg
	for {
		msg, err := watch.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatalf("read what the client published before the sentinel: %v", err)
		}
		if msg.Subject == sentinel {
			return published
		}
		if strings.HasPrefix(msg.Subject, prefix) {
			published = append(published, msg)
		}
	}
}

func TestLastBySubjectAsksTheStreamsLeaderForTheSubjectsNewestMessage(t *testing.T) {
	t.Parallel()
	const stream, subject, empty = "SUBJECT_LAST", "last.ses_a", "last.ses_c"
	client := subjectStreamClient(t, stream, "last.>")
	ctx := testwait.Context(t)
	storeOn(t, client, subject, nil, "first")
	newest := storeOn(t, client, subject, nats.Header{"Envoy-Record": {"second"}}, "second")
	storeOn(t, client, "last.ses_b", nil, "another subject's, stored later")
	stored, err := client.JS().GetMsg(stream, newest, nats.Context(ctx))
	if err != nil {
		t.Fatalf("read the message at %d: %v", newest, err)
	}
	watch := watchAccount(t, testnats.URL(t))

	message, err := client.LastBySubject(ctx, stream, subject)
	if err != nil {
		t.Fatalf("LastBySubject(%s): %v", subject, err)
	}
	if message.Subject != subject || message.Sequence != newest || string(message.Data) != "second" ||
		!slices.Equal(message.Header["Envoy-Record"], []string{"second"}) || !message.Time.Equal(stored.Time) {
		t.Errorf("LastBySubject(%s) = %+v, want \"second\" at %d with its header, stored at %s", subject, message, newest, stored.Time)
	}
	if message, err := client.LastBySubject(ctx, stream, empty); !errors.Is(err, ErrNoMessage) {
		t.Errorf("LastBySubject(%s), which holds nothing, = %+v, %v; want ErrNoMessage", empty, message, err)
	}
	if message, err := client.LastBySubject(ctx, stream, ""); !errors.Is(err, ErrInvalidSubject) {
		t.Errorf("LastBySubject of no subject = %+v, %v; want ErrInvalidSubject", message, err)
	}
	if message, err := client.LastBySubject(ctx, "SUBJECT.LAST", subject); !errors.Is(err, ErrInvalidSubject) {
		t.Errorf("LastBySubject of a stream name with a dot = %+v, %v; want ErrInvalidSubject", message, err)
	}
	var asked []string
	for _, request := range publishedUnder(t, client, watch, "$JS.API.") {
		asked = append(asked, request.Subject+" "+string(request.Data))
	}
	leader := "$JS.API.STREAM.MSG.GET." + stream
	if want := []string{leader + ` {"last_by_subj":"` + subject + `"}`, leader + ` {"last_by_subj":"` + empty + `"}`}; !slices.Equal(asked, want) {
		t.Errorf("the reads asked %q, want %q: one request of the stream's leader for each subject, and none of a copy", asked, want)
	}
}

func TestAReadWithoutTheLeadersAnswerIsNotErrNoMessage(t *testing.T) {
	t.Parallel()
	const stream, subject = "SUBJECT_UNANSWERED", "unanswered.ses_a"
	proxy := testnats.StartProxy(t, testnats.URL(t))
	client := serverClient(t, proxy.URL())
	addSubjectStream(t, client, nats.StreamConfig{Name: stream, Subjects: []string{"unanswered.>"}, Storage: nats.MemoryStorage})
	if message, err := client.LastBySubject(testwait.Context(t), "SUBJECT_ABSENT", subject); err == nil || errors.Is(err, ErrNoMessage) {
		t.Errorf("LastBySubject of a stream that does not exist = %+v, %v; want an error that is not ErrNoMessage", message, err)
	}
	proxy.FreezeServerReplies()
	defer proxy.Restore()
	ctx, cancel := context.WithTimeout(testwait.Context(t), 500*time.Millisecond)
	defer cancel()
	if message, err := client.LastBySubject(ctx, stream, subject); !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrNoMessage) {
		t.Errorf("LastBySubject whose answer does not come = %+v, %v; want its context's end and no ErrNoMessage", message, err)
	}
}

func TestPublishIfLastSubjectSequenceStoresOnlyAtTheLastSequenceOfItsSubject(t *testing.T) {
	t.Parallel()
	const stream, subject = "SUBJECT_WRITE", "write.ses_a"
	client := subjectStreamClient(t, stream, "write.>")
	ctx := testwait.Context(t)
	write := func(subject string, last uint64) uint64 {
		t.Helper()
		stored, err := client.PublishIfLastSubjectSequence(ctx, stream, SubjectWrite{Subject: subject, Data: []byte("record")}, last)
		if err != nil {
			t.Fatalf("the write on %s at %d: %v", subject, last, err)
		}
		return stored
	}
	refused := func(what, subject string, last uint64) {
		t.Helper()
		stored, err := client.PublishIfLastSubjectSequence(ctx, stream, SubjectWrite{Subject: subject, Data: []byte("stale")}, last)
		if !errors.Is(err, ErrWrongLastSequence) || errors.Is(err, ErrStreamRefused) || errors.Is(err, ErrUnacknowledged) {
			t.Errorf("%s, on %s at %d, = %d, %v; want ErrWrongLastSequence alone", what, subject, last, stored, err)
		}
	}
	first := write(subject, 0)
	refused("a second first write", subject, 0)
	write("write.ses_b", 0)
	second := write(subject, first)
	refused("a write behind a later one", subject, first)
	refused("a write at a sequence on a subject that holds nothing", "write.ses_c", second)
	for _, name := range []string{"", "SUBJECT.WRITE"} {
		if stored, err := client.PublishIfLastSubjectSequence(ctx, name, SubjectWrite{Subject: "write.ses_d", Data: []byte("misnamed")}, 0); !errors.Is(err, ErrInvalidSubject) {
			t.Errorf("the write to the stream name %q = %d, %v; want ErrInvalidSubject", name, stored, err)
		}
	}
	if newest, err := client.LastBySubject(ctx, stream, ">"); err != nil || newest.Sequence != second || string(newest.Data) != "record" {
		t.Errorf("the stream's newest message is %+v (%v), want the record at %d: a refused write stores nothing", newest, err, second)
	}
}

func TestPublishIfLastSubjectSequenceSendsTheCallersHeadersUnderItsOwnCondition(t *testing.T) {
	t.Parallel()
	const stream, subject = "SUBJECT_HEADERS", "headers.ses_a"
	client := sharedServerClient(t)
	addSubjectStream(t, client, nats.StreamConfig{Name: stream, Subjects: []string{"headers.>"}, Storage: nats.MemoryStorage, AllowMsgTTL: true})
	ctx := testwait.Context(t)
	storeOn(t, client, "headers.ses_b", nil, "another subject's")
	header := map[string][]string{
		nats.MsgTTLHdr:                          {"1h"},
		"Envoy-Record":                          {"budget"},
		nats.ExpectedLastSubjSeqHdr:             {"99"},
		jetstream.ExpectedLastSubjSeqSubjHeader: {"headers.*"},
		nats.ExpectedLastSeqHdr:                 {"99"},
		nats.ExpectedLastMsgIdHdr:               {"another-id"},
	}
	msg := SubjectWrite{Subject: subject, Header: maps.Clone(header), Data: []byte("record")}
	stored, err := client.PublishIfLastSubjectSequence(ctx, stream, msg, 0)
	if err != nil {
		t.Fatalf("the write at 0 of a message whose headers name other conditions: %v", err)
	}
	if !maps.EqualFunc(msg.Header, header, slices.Equal) {
		t.Errorf("the write left the caller's headers %v, want %v as they came", msg.Header, header)
	}
	message, err := client.LastBySubject(ctx, stream, subject)
	want := map[string][]string{
		nats.MsgTTLHdr:              {"1h"},
		"Envoy-Record":              {"budget"},
		nats.ExpectedStreamHdr:      {stream},
		nats.ExpectedLastSubjSeqHdr: {"0"},
	}
	if err != nil || message.Sequence != stored || !maps.EqualFunc(message.Header, want, slices.Equal) {
		t.Errorf("%s holds %+v (%v), want the headers %v at %d", subject, message, err, want, stored)
	}

	watch := watchAccount(t, testnats.URL(t))
	for _, id := range []string{"ses_a.record", ""} {
		withID := SubjectWrite{Subject: subject, Header: map[string][]string{nats.MsgIdHdr: {id}}, Data: []byte("under an id")}
		if _, err := client.PublishIfLastSubjectSequence(ctx, stream, withID, stored); !errors.Is(err, ErrPublishCarriesMsgID) {
			t.Errorf("the write whose headers carry the message id %q = %v, want ErrPublishCarriesMsgID", id, err)
		}
	}
	if sent := publishedUnder(t, client, watch, subject); len(sent) != 0 {
		t.Errorf("the refused writes sent %d messages, want none", len(sent))
	}
}

func TestAConditionalWriteWithoutItsAcknowledgementIsUnacknowledgedAndSentOnce(t *testing.T) {
	t.Parallel()
	const stream, subject = "SUBJECT_LOST", "lost.ses_a"
	for name, lose := range map[string]func(*testnats.Proxy, context.CancelFunc){
		"its context ends":     func(_ *testnats.Proxy, end context.CancelFunc) { end() },
		"its connection drops": func(proxy *testnats.Proxy, _ context.CancelFunc) { proxy.Cut(); proxy.Restore() },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			proxy := testnats.StartProxy(t, uri)
			client := serverClient(t, proxy.URL())
			addSubjectStream(t, client, nats.StreamConfig{Name: stream, Subjects: []string{"lost.>"}, Storage: nats.MemoryStorage})
			watch := watchAccount(t, uri)
			withheld := proxy.WithholdPublishAck(stream, 1)
			t.Cleanup(withheld.Release)
			ctx, end := context.WithCancel(testwait.Context(t))
			defer end()
			answers := make(chan error, 1)
			go func() {
				_, err := client.PublishIfLastSubjectSequence(ctx, stream, SubjectWrite{Subject: subject, Data: []byte("record")}, 0)
				answers <- err
			}()
			testwait.Receive(t, "the stream's acknowledgement of the write to be withheld", withheld.Held())
			lose(proxy, end)
			if err := testwait.Receive(t, "the write to answer", answers); !errors.Is(err, ErrUnacknowledged) {
				t.Errorf("the write whose acknowledgement did not come = %v, want ErrUnacknowledged", err)
			}
			if message, err := client.LastBySubject(testwait.Context(t), stream, subject); err != nil || message.Sequence != 1 {
				t.Errorf("%s holds %+v (%v), want the write at 1", subject, message, err)
			}
			if sent := publishedUnder(t, client, watch, subject); len(sent) != 1 {
				t.Errorf("the write was sent %d times, want once", len(sent))
			}
		})
	}
}

func TestAConditionalWriteThatLosesToAReplicatingWriteIsErrWrongLastSequence(t *testing.T) {
	t.Parallel()
	const stream, subject = "SUBJECT_REPLICATED", "replicated.ses_a"
	cluster := testnats.StartCluster(t, 3)
	cluster.CreateStream(t, nats.StreamConfig{Name: stream, Subjects: []string{"replicated.>"}, Storage: nats.FileStorage, Replicas: 3})
	cluster.MoveStreamLeader(t, stream, 0)
	client := serverClient(t, cluster.Servers[0].URL())
	ctx := testwait.Context(t)
	last, err := client.PublishIfLastSubjectSequence(ctx, stream, SubjectWrite{Subject: subject, Data: []byte("record")}, 0)
	if err != nil {
		t.Fatalf("the first write at 0: %v", err)
	}
	release := cluster.HoldReplicatingWrite(t, stream, subject)
	_, err = client.PublishIfLastSubjectSequence(ctx, stream, SubjectWrite{Subject: subject, Data: []byte("record")}, last)
	release()
	if !errors.Is(err, replicatedConflict) || !errors.Is(err, ErrWrongLastSequence) {
		t.Errorf("the write at %d beside a replicating write of %s = %v, want ErrWrongLastSequence beside the replicated stream's own refusal", last, subject, err)
	}
}

func TestARefusalOfTheStreamIsErrStreamRefused(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		config nats.StreamConfig
		to     string
		write  SubjectWrite
		last   uint64
	}{
		{
			name:   "a bucket at its byte limit",
			config: nats.StreamConfig{Name: "KV_full", Subjects: []string{"$KV.full.>"}, MaxBytes: 16 << 10, Discard: nats.DiscardNew},
			to:     "KV_full",
			write:  SubjectWrite{Subject: "$KV.full.ses_a"},
		},
		{
			name:   "a subject that holds its one message",
			config: nats.StreamConfig{Name: "SUBJECT_HELD", Subjects: []string{"held.>"}, MaxMsgsPerSubject: 1, Discard: nats.DiscardNew, DiscardNewPerSubject: true},
			to:     "SUBJECT_HELD",
			write:  SubjectWrite{Subject: "held.ses_a"},
			last:   1,
		},
		{
			name:   "a message TTL on a stream that allows none",
			config: nats.StreamConfig{Name: "SUBJECT_NO_TTL", Subjects: []string{"nottl.>"}},
			to:     "SUBJECT_NO_TTL",
			write:  SubjectWrite{Subject: "nottl.ses_a", Header: map[string][]string{nats.MsgTTLHdr: {"1s"}}},
		},
		{
			name:   "a subject that another stream captures",
			config: nats.StreamConfig{Name: "SUBJECT_OTHER", Subjects: []string{"other.>"}},
			to:     "SUBJECT_NAMED",
			write:  SubjectWrite{Subject: "other.ses_a"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client := sharedServerClient(t)
			row.config.Storage = nats.MemoryStorage
			addSubjectStream(t, client, row.config)
			if row.config.MaxBytes > 0 {
				testnats.FillStream(t, client.JS(), row.config.Name, strings.TrimSuffix(row.config.Subjects[0], ">")+"fill")
			}
			if row.last > 0 {
				storeOn(t, client, row.write.Subject, nil, "held")
			}
			row.write.Data = []byte("refused")
			_, err := client.PublishIfLastSubjectSequence(testwait.Context(t), row.to, row.write, row.last)
			var refusal *nats.APIError
			if !errors.Is(err, ErrStreamRefused) || !errors.As(err, &refusal) || errors.Is(err, ErrWrongLastSequence) || errors.Is(err, ErrUnacknowledged) {
				t.Errorf("the write = %v, want ErrStreamRefused beside the stream's own refusal, and neither ErrWrongLastSequence nor ErrUnacknowledged", err)
			}
			if errors.Is(err, ErrStreamFull) {
				t.Errorf("the write = %v, which names %s full, want the refusal of %s", err, Stream, row.to)
			}
			message, err := client.LastBySubject(testwait.Context(t), row.config.Name, row.write.Subject)
			if (row.last > 0 && message.Sequence != row.last) || (row.last == 0 && !errors.Is(err, ErrNoMessage)) {
				t.Errorf("%s holds %+v (%v) after the refusal, want what it held before", row.write.Subject, message, err)
			}
		})
	}
}
