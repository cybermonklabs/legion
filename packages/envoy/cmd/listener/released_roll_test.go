//go:build multiprocess

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

const (
	tbMailLives   = 9 * time.Minute
	tbTripEvery   = 500 * time.Millisecond
	tbTripPoll    = time.Second
	tbHeartbeats  = 2 * time.Minute
	tbAsksAgain   = 5 * time.Second
	tbNoticeBound = 4 * time.Minute
)

func tbSay(t *testing.T, point, format string, args ...any) {
	t.Helper()
	t.Logf("ROLL point "+point+": "+format, args...)
}

func tbStored[T any](t *testing.T, publisher *mpPublisher, bucket, key string) (value T, found bool) {
	t.Helper()
	kv, err := publisher.client.JS().KeyValue(bucket)
	if errors.Is(err, natsgo.ErrBucketNotFound) {
		return value, false
	}
	if err != nil {
		t.Fatalf("open %s: %v", bucket, err)
	}
	entry, err := kv.Get(key)
	if errors.Is(err, natsgo.ErrKeyNotFound) {
		return value, false
	}
	if err != nil {
		t.Fatalf("read %s from %s: %v", key, bucket, err)
	}
	if err := json.Unmarshal(entry.Value(), &value); err != nil {
		t.Fatalf("decode %s's %s: %v (%s)", bucket, key, err, entry.Value())
	}
	return value, true
}

func tbHoldsLease(t *testing.T, publisher *mpPublisher, pod *mpPod) bool {
	t.Helper()
	lease, _ := tbStored[struct {
		Holder string `json:"holder"`
	}](t, publisher, bus.ListenerStateBucket, bus.ListenerLeaseKey(mpMachine))
	return lease.Holder == pod.instance
}

type tbHost struct {
	serving    *mpNATSSession
	target     mpTarget
	epoch      int
	confirmed  int
	running    bool
	registered time.Time
	sent       []mpMessage
}

func tbHostOf(serving *mpNATSSession, name string) *tbHost {
	return &tbHost{serving: serving, target: mpTarget{topic: bus.NotificationTopicPrefix + "team.roll-" + name, session: "ses_tb_roll_" + name}}
}

func (h *tbHost) register(t *testing.T, pod *mpPod) {
	t.Helper()
	delivery := &listenerwire.SubscribeDelivery{Consumer: true, Epoch: fmt.Sprintf("roll-%d", h.epoch), ConfirmsGap: true}
	if point, known := h.serving.resumePoint(h.target.session); known {
		delivery.Resume = &point
	}
	confirms := h.serving.gapsHeard(h.target.session)[h.confirmed:]
	if len(confirms) > 0 {
		delivery.ConfirmedGap = &confirms[0]
	}
	topics := []string{}
	if h.target != mpInbox(h.target.session) {
		topics = append(topics, h.target.topic)
	}
	body, err := json.Marshal(listenerwire.SubscribeRequest{
		SessionID: h.target.session, Topics: topics, Capabilities: []string{}, SelfSubscribed: true, Host: "127.0.0.1", Delivery: delivery,
	})
	if err != nil {
		t.Fatalf("encode %s's registration: %v", h.target.session, err)
	}
	var answer listenerwire.SubscribeResponse
	if raw := pod.subscribe(t, string(body)).body; json.Unmarshal([]byte(raw), &answer) != nil {
		t.Fatalf("%s answered %s's registration with %s", pod.instance, h.target.session, raw)
	}
	if len(confirms) > 0 {
		h.confirmed++
	}
	if told := answer.Delivery; told != nil && told.Gap != nil && *told.Gap {
		h.serving.hearGap(h.target.session, told.GapKey)
	}
	h.running, h.registered = true, time.Now()
}

func (h *tbHost) mail(t *testing.T, publisher *mpPublisher, messages int) {
	t.Helper()
	for range messages {
		m, err := publisher.publishOn(h.target)
		if err != nil {
			t.Fatal(err)
		}
		h.sent = append(h.sent, m)
	}
}

func (h *tbHost) take(t *testing.T, publisher *mpPublisher) {
	t.Helper()
	h.mail(t, publisher, 1)
	h.serving.awaitAll(t, h.sent[len(h.sent)-1:], tbNoticeBound)
}

func (h *tbHost) stop(t *testing.T, publisher *mpPublisher, pod *mpPod) {
	t.Helper()
	mpEventually(t, 30*time.Second, h.target.session+"'s answers to reach the server", func() bool {
		return publisher.sessionAckPending(h.target.session) == 0
	})
	if answer := pod.call(http.MethodDelete, "/v1/sessions/"+h.target.session, ""); answer.status != http.StatusOK {
		t.Fatalf("stop %s through %s: status %d %s %v", h.target.session, pod.instance, answer.status, answer.body, answer.err)
	}
	name, _ := bus.SessionConsumerName(h.target.session)
	mpEventually(t, 30*time.Second, h.target.session+"'s consumer to be gone after its stop", func() bool {
		_, err := publisher.client.JS().ConsumerInfo(bus.Stream, name)
		return errors.Is(err, natsgo.ErrConsumerNotFound)
	})
	h.running = false
	h.epoch++
}

type tbTrip struct {
	t          *testing.T
	uri        string
	serving    *mpNATSSession
	traffic    *mpPublisher
	mail       *mpPublisher
	pod        *mpPod
	pods       []*mpPod
	hosts      []*tbHost
	unread     map[*tbHost]tbUnread
	handedBack map[string]int
}

type tbUnread struct {
	message  mpMessage
	sequence uint64
}

func tbExpiredMail(t *testing.T, old, plain string) {
	uri := mpNATS(t)
	maker := mpStartPod(t, old, uri, "pod-makes-the-stores")
	mpWaitActive(t, maker, 60*time.Second)
	maker.Terminate(t)
	maker.WaitExit(t, "SIGTERM")

	trip := &tbTrip{
		t: t, uri: uri, serving: mpStartNATSSessions(t, uri), traffic: mpConnectPublisher(t, uri), mail: mpConnectPublisher(t, uri),
		unread: map[*tbHost]tbUnread{}, handedBack: map[string]int{},
	}
	trip.mail.mark = "own-"
	stream := trip.stream().Config
	stream.MaxAge, stream.Duplicates = tbMailLives, tbMailLives
	testnats.UpdateStream(t, trip.mail.client.JS(), stream)

	trip.pod = trip.start(old, "pod-old")
	mpWaitActive(t, trip.pod, 60*time.Second)
	targets := tbTargets()
	for _, target := range targets {
		trip.join(&tbHost{serving: trip.serving, target: target})
	}
	busy := slices.Clone(trip.hosts)
	stop := trip.traffic.everyOn(tbTripEvery, targets...)
	host := func(name string) *tbHost {
		h := tbHostOf(trip.serving, name)
		trip.join(h)
		h.take(t, trip.mail)
		return h
	}
	told, across, kept, back := host("told-before"), host("across"), host("told-on-new"), host("across-back")
	refuses, refusesNew, refusesBack := host("refuses-across"), host("refuses-on-new"), host("refuses-across-back")
	idleNew, idleBack, quiet := host("idle-until-new"), host("idle-until-back"), host("quiet")
	for _, h := range []*tbHost{told, across, kept, back, idleNew, idleBack} {
		h.stop(t, trip.mail, trip.pod)
	}

	trip.leaveUnread(told)
	trip.await(tbMailLives, "the first unread message to be two and a half minutes old", trip.aged(told, 150*time.Second))
	trip.serving.fail(refuses.target.session)
	trip.leaveUnread(across)
	trip.leaveUnread(refuses)
	trip.recorded(told)
	newB := trip.standBy(plain, "pod-new")
	trip.expired(told)
	trip.returns(told)
	trip.recorded(across, refuses)
	oldFields, oldBuckets := trip.fields()
	trip.handOver(newB, refuses)

	trip.serving.fail(refusesNew.target.session)
	trip.leaveUnread(kept)
	trip.leaveUnread(refusesNew)
	trip.expired(across, refuses)
	trip.returns(across)
	trip.accepts(refuses)
	idleNew.register(t, trip.pod)
	idleNew.take(t, trip.mail)
	trip.await(tbMailLives, "the first unread message under pod-new to be three and a half minutes old", trip.aged(kept, 210*time.Second))
	trip.serving.fail(refusesBack.target.session)
	trip.leaveUnread(back)
	trip.leaveUnread(refusesBack)
	trip.recorded(kept, refusesNew)
	oldC := trip.standBy(old, "pod-old-again")
	trip.expired(kept, refusesNew)
	trip.returns(kept)
	trip.accepts(refusesNew)
	refusesNew.register(t, trip.pod)
	trip.recorded(back, refusesBack)
	newFields, newBuckets := trip.fields()
	trip.handOver(oldC, refusesBack)

	passes := trip.stream().State.LastSeq
	trip.expired(back, refusesBack)
	trip.returns(back)
	trip.accepts(refusesBack)
	idleBack.register(t, trip.pod)
	idleBack.take(t, trip.mail)
	trip.await(2*tbMailLives, fmt.Sprintf("%s's expiry walk to pass %d, the last message before it took over", trip.pod.instance, passes), func() bool {
		return trip.walk().Through >= passes
	})
	stop()
	for _, h := range trip.hosts {
		h.register(t, trip.pod)
	}
	for _, h := range trip.hosts[len(busy):] {
		h.take(t, trip.mail)
		h.register(t, trip.pod)
	}
	if !trip.pod.active() {
		t.Errorf("%s is not active at the end", trip.pod.instance)
	}

	trip.requireDelivery()
	trip.requireNotices([]tbNotices{
		{told, 1, 2, "recorded and told by the old build"},
		{across, 1, 2, "recorded by the old build, told by this one"},
		{refuses, 1, 2, "recorded by the old build, told by this one while it ran"},
		{kept, 1, 1, "recorded and told by this build, confirmed to the old one"},
		{refusesNew, 1, 1, "recorded and told by this build while it ran"},
		{back, 1, 2, "recorded by this build, told by the old one"},
		{refusesBack, 1, 2, "recorded by this build, told by the old one while it ran"},
		{idleNew, 0, 0, "nothing lost, stopped until this build ran"},
		{idleBack, 0, 0, "nothing lost, stopped until the way back"},
		{quiet, 0, 0, "nothing lost, no message for the whole trip"},
	}, busy)
	endFields, _ := trip.fields()
	added := tbOnlyIn(newFields, oldFields)
	tbSay(t, "4", "buckets that only this build made: %v", tbOnlyIn(newBuckets, oldBuckets))
	tbSay(t, "4", "fields that were stored only under this build: %v", added)
	tbSay(t, "4", "of these, gone from the stores at the end: %v", slices.DeleteFunc(added, func(field string) bool { return endFields[field] }))
	for _, pod := range trip.pods {
		tbSay(t, "4", "%s logged these lines of WARN and ERROR: %v", pod.instance, tbTroubles(pod.Output.String()))
	}
}

func (r *tbTrip) start(binary, instance string) *mpPod {
	r.t.Helper()
	pod := mpStartPod(r.t, binary, r.uri, instance, bus.StreamsOperatorMadeEnvVar+"=1")
	r.pods = append(r.pods, pod)
	return pod
}

func (r *tbTrip) standBy(binary, instance string) *mpPod {
	r.t.Helper()
	pod := r.start(binary, instance)
	mpWaitStandby(r.t, pod, 60*time.Second)
	return pod
}

func (r *tbTrip) join(h *tbHost) {
	r.t.Helper()
	h.register(r.t, r.pod)
	r.hosts = append(r.hosts, h)
}

func (r *tbTrip) holds(within time.Duration, condition func() bool) bool {
	return testwait.Holds(within, tbTripPoll, func() bool {
		for _, h := range r.hosts {
			if h.running && time.Since(h.registered) >= tbHeartbeats {
				h.register(r.t, r.pod)
			}
		}
		return condition()
	})
}

func (r *tbTrip) await(within time.Duration, what string, condition func() bool) {
	r.t.Helper()
	if !r.holds(within, condition) {
		r.t.Fatalf("UNKNOWN: timed out after %s waiting for %s; the walk's place is %+v", within, what, r.walk())
	}
}

func (r *tbTrip) stream() *natsgo.StreamInfo {
	r.t.Helper()
	info, err := r.mail.client.JS().StreamInfo(bus.Stream)
	if err != nil {
		r.t.Fatalf("read the stream: %v", err)
	}
	return info
}

func (r *tbTrip) walk() session.ExpiryWalk {
	r.t.Helper()
	walk, _ := tbStored[session.ExpiryWalk](r.t, r.mail, bus.KnownSessionBucket, session.ExpiryWalkKey)
	return walk
}

func (r *tbTrip) expiry(h *tbHost) session.KnownExpiry {
	r.t.Helper()
	record, _ := tbStored[session.KnownSession](r.t, r.mail, bus.KnownSessionBucket, h.target.session)
	if record.Expiry == nil {
		return session.KnownExpiry{}
	}
	return *record.Expiry
}

func (r *tbTrip) leaveUnread(h *tbHost) {
	r.t.Helper()
	m, err := r.mail.publishOn(h.target)
	if err != nil {
		r.t.Fatal(err)
	}
	stored, err := r.mail.client.JS().GetLastMsg(bus.Stream, h.target.topic)
	if err != nil {
		r.t.Fatalf("read the message stored for %s: %v", h.target.session, err)
	}
	r.unread[h] = tbUnread{message: m, sequence: stored.Sequence}
}

func (r *tbTrip) aged(h *tbHost, age time.Duration) func() bool {
	return func() bool { return time.Since(r.unread[h].message.published) >= age }
}

func (r *tbTrip) recorded(hosts ...*tbHost) {
	r.t.Helper()
	for _, h := range hosts {
		sequence := r.unread[h].sequence
		r.await(tbMailLives, fmt.Sprintf("the expiry walk of %s to pass %d, which %s has not read", r.pod.instance, sequence, h.target.session), func() bool {
			return r.walk().Through >= sequence
		})
		expiry := r.expiry(h)
		if !expiry.Owes(session.ExpiryKey{StreamID: r.walk().StreamID, Sequence: sequence}) {
			r.t.Errorf("%s's expiry walk passed %d, and the record of %s does not say that it is owed: %+v", r.pod.instance, sequence, h.target.session, expiry)
			continue
		}
		r.t.Logf("%s recorded that %s is owed %d", r.pod.instance, h.target.session, sequence)
	}
}

func (r *tbTrip) gone(h *tbHost) bool {
	r.t.Helper()
	return r.stream().State.FirstSeq > r.unread[h].sequence
}

func (r *tbTrip) expired(hosts ...*tbHost) {
	r.t.Helper()
	for _, h := range hosts {
		r.await(tbMailLives+2*time.Minute, fmt.Sprintf("message %d of %s to leave the stream by its age", r.unread[h].sequence, h.target.session), func() bool { return r.gone(h) })
	}
}

func (r *tbTrip) returns(h *tbHost) {
	r.t.Helper()
	h.register(r.t, r.pod)
	r.hears(h)
}

func (r *tbTrip) accepts(h *tbHost) {
	r.t.Helper()
	r.serving.accept(h.target.session)
	h.take(r.t, r.mail)
	r.hears(h)
}

func (r *tbTrip) hears(h *tbHost) {
	r.t.Helper()
	heard := r.holds(tbNoticeBound, func() bool {
		if len(r.serving.gapsHeard(h.target.session)) == 0 && time.Since(h.registered) >= tbAsksAgain {
			h.register(r.t, r.pod)
		}
		return len(r.serving.gapsHeard(h.target.session)) > 0
	})
	if !heard {
		r.t.Errorf("%s did not hear within %s from %s that message %d left the stream unread; its record: %+v",
			h.target.session, tbNoticeBound, r.pod.instance, r.unread[h].sequence, r.expiry(h))
		return
	}
	r.t.Logf("%s heard from %s of its lost message %d: %v", h.target.session, r.pod.instance, r.unread[h].sequence, r.serving.gapsHeard(h.target.session))
}

func (r *tbTrip) handOver(next *mpPod, owed ...*tbHost) {
	r.t.Helper()
	from := r.pod
	if !from.active() || !next.standby() {
		r.t.Fatalf("before the SIGTERM %s is active: %v, and %s stands by: %v; want both", from.instance, from.active(), next.instance, next.standby())
	}
	logged := from.Output.Len()
	signalled := from.Terminate(r.t)
	mpWaitActive(r.t, next, 60*time.Second)
	took := time.Since(signalled)
	from.WaitExit(r.t, "SIGTERM")
	returned := tbHandBacks(from.Output.String()[logged:])
	maps.DeleteFunc(returned, func(_ string, messages int) bool { return messages == 0 })
	for sessionID, messages := range returned {
		r.handedBack[sessionID] += messages
	}
	r.pod = next
	for _, h := range r.hosts {
		if h.running {
			h.register(r.t, next)
		}
	}
	tbSay(r.t, "5", "%s took over %s after %s's SIGTERM, with traffic on the wire; %s gave the server back %v and exited",
		next.instance, took.Round(time.Millisecond), from.instance, from.instance, returned)
	for _, h := range owed {
		if r.gone(h) {
			r.t.Errorf("UNKNOWN: message %d of %s left the stream before %s was active, so it does not show what that build makes of it", r.unread[h].sequence, h.target.session, next.instance)
		}
	}
}

func (r *tbTrip) requireDelivery() {
	r.t.Helper()
	unread := map[string]bool{}
	for _, left := range r.unread {
		unread[left.message.event] = true
	}
	all := slices.Concat(r.traffic.all(), r.mail.all())
	read := slices.DeleteFunc(slices.Clone(all), func(m mpMessage) bool { return unread[m.event] })
	r.serving.awaitAll(r.t, read, 60*time.Second)
	testwait.Holds(mpQuiet, tbTripPoll, func() bool { return len(r.serving.unknown(all)) != 0 })
	r.serving.requireKnown(r.t, all)
	counts := r.serving.counts()
	again := map[string]int{}
	for _, m := range all {
		took := counts[m.event]
		if unread[m.event] && took != 0 {
			r.t.Errorf("%s to %s, which it was to leave unread, was taken %d times", m.event, m.session, took)
		}
		if took > 1 {
			again[m.session] += took - 1
		}
	}
	for sessionID, copies := range again {
		if copies > r.handedBack[sessionID] {
			r.t.Errorf("%s took %d messages again, and the pods that stopped gave the server back %d of its messages", sessionID, copies, r.handedBack[sessionID])
		}
	}
	tbSay(r.t, "1", "traffic across both SIGTERMs: %d messages to %d sessions, all taken; taken again after a stopping pod gave them back: %v", len(read), len(mpSessionsOf(read)), again)
}

type tbNotices struct {
	host        *tbHost
	least, most int
	what        string
}

func (r *tbTrip) notices(h *tbHost) (heard, due int) {
	r.t.Helper()
	keys := r.serving.gapsHeard(h.target.session)
	expiry := r.expiry(h)
	reported := map[session.ExpiryKey]bool{}
	for _, report := range expiry.Reports {
		if !slices.Contains(keys, listenerwire.GapKey(report.Key)) {
			due++
		}
		for _, key := range slices.Concat(report.Losses, report.Notices) {
			reported[key] = true
		}
	}
	if slices.ContainsFunc(expiry.Lost, func(lost session.ExpiryCandidate) bool { return !reported[lost.Key()] }) ||
		slices.ContainsFunc(expiry.Notices, func(key session.ExpiryKey) bool {
			return !reported[key] && !slices.Contains(keys, listenerwire.GapKey(key))
		}) {
		due++
	}
	return len(keys), due
}

func (r *tbTrip) requireNotices(rows []tbNotices, busy []*tbHost) {
	r.t.Helper()
	for _, h := range busy {
		rows = append(rows, tbNotices{h, 0, 0, "nothing lost, traffic for the whole trip"})
	}
	for _, row := range rows {
		heard, due := r.notices(row.host)
		tbSay(r.t, "2", "%s (%s): told %d times, %d more to come; allowed %d to %d", row.host.target.session, row.what, heard, due, row.least, row.most)
		if heard < row.least || heard+due > row.most {
			r.t.Errorf("%s (%s) was told %d times with %d more to come, want %d to %d: %v; its record: %+v",
				row.host.target.session, row.what, heard, due, row.least, row.most, r.serving.gapsHeard(row.host.target.session), r.expiry(row.host))
		}
	}
}

func (r *tbTrip) fields() (fields, buckets map[string]bool) {
	r.t.Helper()
	fields, buckets = map[string]bool{}, map[string]bool{}
	js := r.mail.client.JS()
	for stream := range js.StreamNames() {
		bucket, isBucket := strings.CutPrefix(stream, "KV_")
		if !isBucket {
			continue
		}
		buckets[bucket] = true
		kv, err := js.KeyValue(bucket)
		if err != nil {
			r.t.Fatalf("open %s: %v", bucket, err)
		}
		keys, err := kv.Keys()
		if err != nil && !errors.Is(err, natsgo.ErrNoKeysFound) {
			r.t.Fatalf("list the keys of %s: %v", bucket, err)
		}
		for _, key := range keys {
			entry, err := kv.Get(key)
			if errors.Is(err, natsgo.ErrKeyNotFound) {
				continue
			}
			if err != nil {
				r.t.Fatalf("read %s from %s: %v", key, bucket, err)
			}
			var value any
			if json.Unmarshal(entry.Value(), &value) == nil {
				tbFieldsOf(bucket, value, fields)
			}
		}
	}
	return fields, buckets
}

func tbFieldsOf(path string, value any, fields map[string]bool) {
	switch value := value.(type) {
	case map[string]any:
		for name, field := range value {
			fields[path+"."+name] = true
			tbFieldsOf(path+"."+name, field, fields)
		}
	case []any:
		for _, item := range value {
			tbFieldsOf(path+"[]", item, fields)
		}
	}
}

func tbOnlyIn(these, others map[string]bool) []string {
	only := maps.Clone(these)
	maps.DeleteFunc(only, func(name string, _ bool) bool { return others[name] })
	return slices.Sorted(maps.Keys(only))
}

func tbTroubles(output string) map[string]int {
	troubles := map[string]int{}
	for line := range strings.SplitSeq(output, "\n") {
		var record struct {
			Level string `json:"level"`
			Msg   string `json:"msg"`
		}
		if json.Unmarshal([]byte(line), &record) == nil && (record.Level == "WARN" || record.Level == "ERROR") {
			troubles[record.Level+" "+record.Msg]++
		}
	}
	return troubles
}
