package main

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/copyrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	natsgo "github.com/nats-io/nats.go"
)

func TestARelaySocketJudgesAClaimedNoticeByTheMessageTheStreamHolds(t *testing.T) {
	t.Parallel()
	const limit = 4 << 10
	reads := bustest.StartUnreadableReads(t, testnats.URL(t))
	client, err := bus.ConnectOwningStream([]string{reads.URL()}, bus.WithReplicas(1), bus.WithMaxPayloadCap(limit))
	if err != nil {
		t.Fatalf("connect bus: %v", err)
	}
	t.Cleanup(client.Close)
	addStreamSubject(t, client.JS(), native.NoticePrefix+">")
	if held := client.PayloadLimit(); held != limit {
		t.Fatalf("UNKNOWN: the socket's connection holds sends to %d bytes, want the cap's %d", held, limit)
	}
	const session, other = "ses_socket_claimed_notice", "ses_socket_claimed_other"
	agent := contracts.LegacyAgentSubject(session)
	streamID, err := client.StreamID(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the stream's identity: %v", err)
	}
	store := func(subject string, item contracts.Envelope) (uint64, []byte) {
		t.Helper()
		data := marshalListenerEnvelope(t, item)
		ack, err := client.JS().Publish(subject, data)
		if err != nil {
			t.Fatalf("store a message on %s: %v", subject, err)
		}
		return ack.Sequence, data
	}
	headerOf := func(seq uint64) natsgo.Header {
		return bus.RelayFrameHeader(agent, seq, streamID, 1, time.Unix(1, 0), false, bus.RelayGapRetention)
	}
	formHeader := func(seq uint64, form string) natsgo.Header {
		header := headerOf(seq)
		bus.MarkRelayScope(header, form)
		return header
	}
	noticeOf := func(seq uint64, data []byte, header natsgo.Header) []byte {
		t.Helper()
		headerBytes := int64(bus.MessageBytes(&natsgo.Msg{Header: header}))
		notice, _, err := newTooLargeMessage(bus.SessionMessage{StreamSeq: seq, Subject: header.Get(bus.RelayHeaderSubject), Data: data}, streamID,
			int64(len(data))+headerBytes, limit, relayNoticeTestIssuedAt).fitting(limit - headerBytes)
		if err != nil {
			t.Fatalf("build the notice of sequence %d: %v", seq, err)
		}
		return notice
	}
	original := listenerTestEnvelope(agent, "socket-claimed-"+id.New())
	original.PayloadSummary = strings.Repeat("s", limit)
	seq, data := store(agent, original)
	header := func(change func(natsgo.Header)) natsgo.Header {
		header := headerOf(seq)
		if change != nil {
			change(header)
		}
		return header
	}
	honest := header(nil)
	if frame := len(data) + bus.MessageBytes(&natsgo.Msg{Header: honest}); frame <= limit {
		t.Fatalf("UNKNOWN: the message reaches the session in a frame of %d bytes, which the max payload of %d takes: it is no message too large to relay", frame, limit)
	}
	notice := func(header natsgo.Header) []byte {
		t.Helper()
		return noticeOf(seq, data, header)
	}
	altered := notice(honest)
	altered = []byte(strings.Replace(string(altered), "a message too large to deliver:", "a message too large to deliver;", 1))
	respelt := func(spelling string) []byte {
		t.Helper()
		own := string(notice(honest))
		respelt := strings.Replace(own, `"dedupe_key":"`, spelling+`"dedupe_key":"`, 1)
		if respelt == own {
			t.Fatalf("UNKNOWN: the notice %.300s names no dedupe key", own)
		}
		return []byte(respelt)
	}
	replaced := func(notice []byte, text, with string) []byte {
		t.Helper()
		if strings.Count(string(notice), text) != 1 {
			t.Fatalf("UNKNOWN: the notice %.400s names %s %d times, want once", notice, text, strings.Count(string(notice), text))
		}
		return []byte(strings.Replace(string(notice), text, with, 1))
	}
	const epochText, epochCutText = `"holder_epoch":7,`, `,\"cut\":[\"holder_epoch\"]`
	epoch, noEpoch := int64(7), int64(0)
	stamped := listenerTestEnvelope(agent, "socket-stamped-"+id.New())
	stamped.HolderEpoch, stamped.Payload = &epoch, strings.Repeat("p", limit)
	stampedSeq, stampedData := store(agent, stamped)
	stampedNotice := noticeOf(stampedSeq, stampedData, headerOf(stampedSeq))
	olderStampedNotice := replaced(stampedNotice, epochText, "")
	misstamped := stamped
	misstamped.EventID, misstamped.DedupeKey, misstamped.HolderEpoch = "socket-misstamped-"+id.New(), "socket-misstamped-"+id.New(), &noEpoch
	misstampedSeq, misstampedData := store(agent, misstamped)
	misstampedNotice := noticeOf(misstampedSeq, misstampedData, headerOf(misstampedSeq))
	bareOf := func(frame func() natsgo.Header, seq uint64, data []byte, room func(bare, older []byte) int) (header natsgo.Header, bare, older []byte) {
		t.Helper()
		padded := func(padding int) (natsgo.Header, int) {
			header := frame()
			header.Set("Envoy-Test-Padding", strings.Repeat("h", padding))
			return header, bus.MessageBytes(&natsgo.Msg{Header: header})
		}
		forms := func(headerBytes int) (bare, older []byte) {
			message := newTooLargeMessage(bus.SessionMessage{StreamSeq: seq, Subject: agent, Data: data}, streamID,
				int64(len(data)+headerBytes), limit, relayNoticeTestIssuedAt)
			form, err := message.bareNotice()
			if err != nil {
				t.Fatalf("build the bare notice: %v", err)
			}
			return form.data, replaced(form.data, `,\"holder_epoch\"`, "")
		}
		_, unpadded := padded(1)
		header, headerBytes := padded(1 + limit - unpadded - room(forms(unpadded)))
		bare, older = forms(headerBytes)
		if left := limit - headerBytes; left != room(bare, older) {
			t.Fatalf("UNKNOWN: the padded headers leave the notice %d bytes, want %d", left, room(bare, older))
		}
		return header, bare, older
	}
	whole := func(bare, _ []byte) int { return len(bare) }
	stampedHeader := func() natsgo.Header { return headerOf(stampedSeq) }
	bareHeader, bareNotice, olderBareNotice := bareOf(stampedHeader, stampedSeq, stampedData, whole)
	tightHeader, _, olderTightNotice := bareOf(stampedHeader, stampedSeq, stampedData, func(_, older []byte) int { return len(older) })
	fitting := listenerTestEnvelope(agent, "socket-fitting-"+id.New())
	fittingSeq, fittingData := store(agent, fitting)
	if frame := len(fittingData) + bus.MessageBytes(&natsgo.Msg{Header: headerOf(fittingSeq)}); frame > limit {
		t.Fatalf("UNKNOWN: the fitting message reaches the session in a frame of %d bytes, past the max payload of %d", frame, limit)
	}
	resembling := listenerTestEnvelope(agent, relayNoticeDedupePrefix+"stored-to-look-like-one")
	resembling.Source = "envoy"
	resemblingSeq, resemblingData := store(agent, resembling)
	tooLarge := func(topic string) contracts.Envelope {
		item := listenerTestEnvelope(topic, "socket-claimed-"+id.New())
		item.PayloadSummary = strings.Repeat("s", limit)
		return item
	}
	returned := func(form string, item contracts.Envelope) (uint64, []byte) {
		t.Helper()
		if shown, scope := bus.RelayFrameSubjects(agent, form); shown != agent || scope != form {
			t.Fatalf("UNKNOWN: the relay shows a copy on %s first published on %s under %q and %q, not as one stored on the form", agent, form, shown, scope)
		}
		data := marshalListenerEnvelope(t, item)
		ack, err := client.JS().PublishMsg(&natsgo.Msg{Subject: agent, Header: natsgo.Header{native.HeaderOriginSubject: {form}}, Data: data})
		if err != nil {
			t.Fatalf("store a copy first published on %s on %s: %v", form, agent, err)
		}
		return ack.Sequence, data
	}
	ownForm, ownMergeState := "notifications.dispatch.agent.PRIV."+session, "notifications.github._._.merge_state."+session+".acme.widgets.7"
	returnedSeq, returnedData := returned(ownForm, tooLarge(agent))
	mergeState := func(repository string) contracts.Envelope {
		item := tooLarge(agent)
		item.Source, item.Payload = "github", `{"kind":"merge_state","repo":"`+repository+`"}`
		return item
	}
	returnedMergeSeq, returnedMergeData := returned(ownMergeState, mergeState("acme/widgets"))
	hiddenMergeState := "notifications.github._._.merge_state." + session + ".acme.secret.7"
	hiddenMergeSeq, hiddenMergeData := returned(hiddenMergeState, mergeState("acme/secret"))
	formSeq, formData := store(ownForm, tooLarge(contracts.AgentSubject("PRIV", session)))
	formStamped := tooLarge(contracts.AgentSubject("PRIV", session))
	formStamped.HolderEpoch = &epoch
	formStampedSeq, formStampedData := store(ownForm, formStamped)
	bareFormHeader, bareFormNotice, olderBareFormNotice := bareOf(func() natsgo.Header { return formHeader(formStampedSeq, ownForm) }, formStampedSeq, formStampedData, whole)
	otherFormSeq, otherFormData := store("notifications.dispatch.agent.PRIV."+other, tooLarge(contracts.AgentSubject("PRIV", other)))
	projectSeq, projectData := store(contracts.AgentSubject("PRIV", session), tooLarge(contracts.AgentSubject("PRIV", session)))
	shownForm := bus.RelayFrameHeader(ownForm, formSeq, streamID, 1, time.Unix(1, 0), false, bus.RelayGapRetention)
	lane := noticeLaneOf(t, "PRIV", session)
	bucket, err := client.JS().CreateKeyValue(&natsgo.KeyValueConfig{Bucket: "notice_lane_answers"})
	if err != nil {
		t.Fatalf("create the answered bucket: %v", err)
	}
	if _, err := bucket.Put("aimed", marshalListenerEnvelope(t, tooLarge(agent))); err != nil {
		t.Fatalf("write the answered key: %v", err)
	}
	if err := client.Conn.PublishRequest("$JS.API.DIRECT.GET.KV_notice_lane_answers.$KV.notice_lane_answers.aimed", lane, nil); err != nil {
		t.Fatalf("send the direct get aimed at %s: %v", lane, err)
	}
	answer := testwait.Until(t, "the stream to store the direct get's answer on "+lane, func() (bus.StoredMessage, bool) {
		stored, err := client.NextStoredMessage(testwait.Context(t), lane, 1)
		return stored, err == nil
	})
	keptMsg := natsgo.NewMsg(lane)
	keptMsg.Header.Set(natsgo.MsgIdHdr, writersID(t, native.NoticeKeptMessageID))
	keptMsg.Data = marshalListenerEnvelope(t, tooLarge(agent))
	kept, err := client.JS().PublishMsg(keptMsg)
	if err != nil {
		t.Fatalf("store the listener's notice on %s: %v", lane, err)
	}
	doubled := []byte(`{"source":"envoy","source":"agent","dedupe_key":"` + relayNoticeDedupePrefix + `x","topic":"` + agent + `"}`)
	logs, at := &cmdtest.LockedBuffer{}, time.Now()
	socket := &relaySocket{sockets: &relaySockets{client: client, logger: logging.NewWithWriter("test", logs)}, session: session,
		admitted: ciphertoken.Caller{Projects: []string{"PRIV"}},
		repositories: &edgeRepositories{now: func() time.Time { return at }, answers: map[string]repositoryAnswer{
			"PRIV": {repositories: []string{"acme/widgets"}, readAt: at},
		}}}
	unread, uncanonical := noticeHold(withheldNoticeUnread), noticeHold(withheldNoticeNotCanonical)
	for _, row := range []struct {
		name   string
		header natsgo.Header
		data   []byte
		want   frameVerdict
	}{
		{"the relay's notice of the message at the frame's headers", honest, notice(honest), framePasses()},
		{"the notice of a message with a holder epoch", headerOf(stampedSeq), stampedNotice, framePasses()},
		{"that notice as a build before the epoch makes it", headerOf(stampedSeq), olderStampedNotice, framePasses()},
		{"that notice naming another epoch", headerOf(stampedSeq), replaced(stampedNotice, epochText, `"holder_epoch":8,`), uncanonical},
		{"that notice naming no epoch and the epoch cut", headerOf(stampedSeq), replaced(olderStampedNotice, `}","trace_id"`, epochCutText+`}","trace_id"`), uncanonical},
		{"the bare notice of a message with a holder epoch", bareHeader, bareNotice, framePasses()},
		{"that bare notice as a build before the epoch makes it", bareHeader, olderBareNotice, framePasses()},
		{"a bare notice of a build before the epoch where this build's does not fit", tightHeader, olderTightNotice, framePasses()},
		{"the notice of a message whose holder epoch is 0", headerOf(misstampedSeq), misstampedNotice, framePasses()},
		{"that notice of epoch 0 as a build before the epoch makes it", headerOf(misstampedSeq), replaced(misstampedNotice, epochCutText, ""), framePasses()},
		{"the notice of a message without an epoch, naming one", honest, replaced(notice(honest), `"payload":`, epochText+`"payload":`), uncanonical},
		{"a frame naming no stream identity", header(func(h natsgo.Header) { h.Del(bus.RelayHeaderStreamID) }), notice(honest), unread},
		{"a frame naming its stream sequence twice", header(func(h natsgo.Header) { h.Add(bus.RelayHeaderStreamSeq, strconv.FormatUint(seq, 10)) }), notice(honest), unread},
		{"a frame naming its subject in another case beside its own", header(func(h natsgo.Header) { h["envoy-subject"] = []string{agent} }), notice(honest), unread},
		{"a frame naming stream sequence 0", header(func(h natsgo.Header) { h.Set(bus.RelayHeaderStreamSeq, "0") }), notice(honest), unread},
		{"a frame naming another session's subject", header(func(h natsgo.Header) { h.Set(bus.RelayHeaderSubject, contracts.LegacyAgentSubject("ses_socket_other")) }), notice(honest), unread},
		{"a frame naming a wildcard over the message's subject", header(func(h natsgo.Header) { h.Set(bus.RelayHeaderSubject, contracts.AgentTopicPrefix+"*") }), notice(honest), unread},
		{"a frame naming another stream", header(func(h natsgo.Header) { h.Set(bus.RelayHeaderStreamID, strings.Repeat("f", bus.StreamIDBytes)) }), notice(honest), unread},
		{"a frame naming a sequence the stream holds nothing at", header(func(h natsgo.Header) { h.Set(bus.RelayHeaderStreamSeq, strconv.FormatUint(resemblingSeq+100, 10)) }), notice(honest), unread},
		{"a notice of the message whose bytes are not the relay's", honest, altered, uncanonical},
		{"the relay's notice with its dedupe key spelt twice", honest, respelt(`"dedupe_key":"agent.ordinary-copy",`), uncanonical},
		{"the relay's notice with its dedupe key beside a spelling of it in another case", honest, respelt(`"Dedupe_Key":"agent.ordinary-copy",`), uncanonical},
		{"the relay's notice of a message whose frame the max payload takes", headerOf(fittingSeq), noticeOf(fittingSeq, fittingData, headerOf(fittingSeq)), uncanonical},
		{"a message stored to look like a notice, relayed as itself", headerOf(resemblingSeq), resemblingData, framePasses()},
		{"a frame whose source readers disagree on", honest, doubled, frameDrops(withheldAmbiguousKey)},
		{"the relay's notice of the session's own form copy, under the session's agent subject", formHeader(formSeq, ownForm), noticeOf(formSeq, formData, formHeader(formSeq, ownForm)), framePasses()},
		{"the bare notice of the session's own form copy with a holder epoch, naming the session's agent subject", bareFormHeader, bareFormNotice, framePasses()},
		{"that bare notice of a form copy as a build before the epoch makes it", bareFormHeader, olderBareFormNotice, framePasses()},
		{"the relay's notice of a copy on the session's agent subject that was first published on its own Dispatch form", formHeader(returnedSeq, ownForm), noticeOf(returnedSeq, returnedData, formHeader(returnedSeq, ownForm)), framePasses()},
		{"the relay's notice of a copy on the session's agent subject that was first published on its own merge-state form", formHeader(returnedMergeSeq, ownMergeState), noticeOf(returnedMergeSeq, returnedMergeData, formHeader(returnedMergeSeq, ownMergeState)), frameVerdict{action: framePass, answered: true}},
		{"the relay's notice of a copy handed back whose merge-state form is of a repository the session's project does not hold", formHeader(hiddenMergeSeq, hiddenMergeState), noticeOf(hiddenMergeSeq, hiddenMergeData, formHeader(hiddenMergeSeq, hiddenMergeState)), frameVerdict{action: frameDrop, reason: withheldNotInProject, answered: true}},
		{"a notice naming another form of the session than the one its copy was first published on", formHeader(returnedSeq, ownMergeState), noticeOf(returnedSeq, returnedData, formHeader(returnedSeq, ownMergeState)), unread},
		{"a notice of the session's own form copy that names no form", headerOf(formSeq), noticeOf(formSeq, formData, headerOf(formSeq)), unread},
		{"a notice naming the session's own form at the sequence of a message on its agent subject", formHeader(seq, ownForm), noticeOf(seq, data, formHeader(seq, ownForm)), unread},
		{"a notice under the session's agent subject at the sequence of another session's form copy", headerOf(otherFormSeq), noticeOf(otherFormSeq, otherFormData, headerOf(otherFormSeq)), unread},
		{"a notice under the session's agent subject at the sequence of a copy on its agent subject of a project", headerOf(projectSeq), noticeOf(projectSeq, projectData, headerOf(projectSeq)), unread},
		{"a notice of the session's own form copy framed under that form", shownForm, noticeOf(formSeq, formData, shownForm), frameEnds(withheldShownFormSubject)},
		{"a notice under the session's agent subject at the sequence of a direct get's answer aimed at its notice lane", formHeader(answer.Sequence, lane), noticeOf(answer.Sequence, answer.Data, formHeader(answer.Sequence, lane)),
			frameVerdict{action: frameEnd, reason: copyrules.LaneRefusedDirectGet, storedSubject: lane}},
		{"a notice under the session's agent subject at the sequence of the listener's notice on its notice lane", formHeader(kept.Sequence, lane), noticeOf(kept.Sequence, keptMsg.Data, formHeader(kept.Sequence, lane)), framePasses()},
	} {
		t.Run(row.name, func(t *testing.T) {
			msg := &natsgo.Msg{Subject: bus.DeliverSubject(session), Reply: relayFrameReceipt(session), Header: row.header, Data: row.data}
			if verdict, cause := socket.frameVerdict(row.header.Get(bus.RelayHeaderSubject), msg); verdict != row.want {
				t.Fatalf("the socket's verdict = {action %d, reason %q, stored subject %q} (%v), want {action %d, reason %q, stored subject %q}", verdict.action, verdict.reason, verdict.storedSubject, cause, row.want.action, row.want.reason, row.want.storedSubject)
			}
		})
	}

	t.Run("a message on the form that the leader cannot read holds its own notice and not that of an earlier copy handed back", func(t *testing.T) {
		if formSeq <= returnedSeq {
			t.Fatalf("UNKNOWN: the form's message is at %d, before the copy handed back at %d", formSeq, returnedSeq)
		}
		reads.FailAt(formSeq, -1)
		t.Cleanup(reads.Heal)
		for _, row := range []struct {
			seq  uint64
			data []byte
			want frameVerdict
		}{{returnedSeq, returnedData, framePasses()}, {formSeq, formData, unread}} {
			header := formHeader(row.seq, ownForm)
			msg := &natsgo.Msg{Subject: bus.DeliverSubject(session), Reply: relayFrameReceipt(session), Header: header, Data: noticeOf(row.seq, row.data, header)}
			verdict, cause := socket.frameVerdict(agent, msg)
			if verdict != row.want {
				t.Errorf("the socket's verdict on the notice of the message at %d = {action %d, reason %q} (%v), want {action %d, reason %q}", row.seq, verdict.action, verdict.reason, cause, row.want.action, row.want.reason)
			}
			if row.want == unread && !errors.Is(cause, bus.ErrUnreadableSubject) {
				t.Errorf("the notice of the unreadable message is held for %v, want bus.ErrUnreadableSubject", cause)
			}
		}
	})

	t.Run("a run of holds is logged once and ended by a verified notice", func(t *testing.T) {
		msg := &natsgo.Msg{Subject: bus.DeliverSubject(session), Reply: relayFrameReceipt(session), Header: honest, Data: altered}
		if verdict, cause := socket.frameVerdict(agent, msg); verdict != uncanonical {
			t.Fatalf("the socket's verdict on the altered notice = {action %d, reason %q} (%v), want {action %d, reason %q}", verdict.action, verdict.reason, cause, uncanonical.action, uncanonical.reason)
		}
		answers, err := client.Conn.SubscribeSync(bus.RelayReplyPrefix + ">")
		if err != nil {
			t.Fatalf("watch the receipts: %v", err)
		}
		t.Cleanup(func() { _ = answers.Unsubscribe() })
		if err := client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("flush the watch: %v", err)
		}
		for range 2 {
			socket.forward(1, &natsgo.Msg{Subject: bus.DeliverSubject(session), Reply: relayFrameReceipt(session), Header: honest, Data: altered})
			answer, err := answers.NextMsgWithContext(testwait.Context(t))
			if err != nil || string(answer.Data) != bus.RelayReplyNak {
				t.Fatalf("the socket answered a held notice %v (%v), want nak", answer, err)
			}
		}
		const held, verified = "listener: the relay socket held a frame it could not verify against the message the stream holds", "listener: the relay socket verifies its session's stored frames again"
		if lines := edgeSessionLogLines(logs.String(), "WARN", held, session); len(lines) != 1 || lines[0]["reason"] != withheldNoticeNotCanonical {
			t.Fatalf("two held notices logged %v, want one WARN naming %s:\n%s", lines, withheldNoticeNotCanonical, logs.String())
		}
		if verdict, cause := socket.frameVerdict(agent, &natsgo.Msg{Subject: bus.DeliverSubject(session), Reply: relayFrameReceipt(session), Header: honest, Data: notice(honest)}); verdict != framePasses() {
			t.Fatalf("the relay's own notice after the holds: {action %d, reason %q} (%v), want it passed", verdict.action, verdict.reason, cause)
		}
		if lines := edgeSessionLogLines(logs.String(), "INFO", verified, session); len(lines) != 1 || lines[0]["held"] != float64(2) {
			t.Fatalf("the verified notice logged %v, want one line naming the 2 notices held:\n%s", lines, logs.String())
		}
	})
}

func TestTheFrameAfterALaneRefusedNoticeCarriesTheJoinedGapReason(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	owner, err := bus.ConnectOwningStream([]string{url}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect bus: %v", err)
	}
	t.Cleanup(owner.Close)
	addStreamSubject(t, owner.JS(), native.NoticePrefix+">")
	streamID, err := owner.StreamID(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the stream's identity: %v", err)
	}
	rig := newRelaySocketReplica(t, url, relaySocketRigConfig{checkEvery: relaySocketTestCheck})
	rig.sockets.laneRefused = newLaneRefusedCounter(metrics.New())
	publisher := testnats.Connect(t, url)
	type gapMark struct {
		gap    bool
		reason bus.RelayGapReason
	}
	none, retention, withheld := gapMark{}, gapMark{true, bus.RelayGapRetention}, gapMark{true, bus.RelayGapRepositoryWithheld}
	for i, row := range []struct {
		name    string
		refused []gapMark
		own     gapMark
		gap     []string
		reason  []string
	}{
		{"a refused notice that marks no gap leaves none", []gapMark{none}, none, nil, nil},
		{"a withheld-repository gap alone names its reason", []gapMark{withheld}, none, []string{"true"}, []string{"repository_withheld"}},
		{"a retention gap left to the frame wins over the frame's own withheld-repository mark", []gapMark{retention}, withheld, []string{"true"}, nil},
		{"the frame's own retention gap wins over a withheld-repository gap left to it", []gapMark{withheld}, retention, []string{"true"}, nil},
		{"the frame's own withheld-repository mark joined with one left to it names the reason once", []gapMark{withheld}, withheld, []string{"true"}, []string{"repository_withheld"}},
		{"an earlier refused notice's retention gap wins over a later one's withheld-repository gap", []gapMark{retention, withheld}, none, []string{"true"}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			session := "ses_socket_gap_reason_" + strconv.Itoa(i)
			agent := contracts.LegacyAgentSubject(session)
			lane, err := native.NoticeSubject(relaySocketProject, session)
			if err != nil {
				t.Fatalf("name the notice lane of %s: %v", session, err)
			}
			client, _ := rig.open(t, session)
			client.subscribeOwn(session)
			reply := relayFrameReceipt(session)
			answers := make(chan *natsgo.Msg, len(row.refused))
			if _, err := publisher.ChanSubscribe(reply, answers); err != nil {
				t.Fatalf("watch the frames' receipts: %v", err)
			}
			if err := publisher.FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatalf("flush the receipts' watch: %v", err)
			}
			for _, mark := range row.refused {
				data := marshalListenerEnvelope(t, listenerTestEnvelope(agent, "socket-gap-lane-"+id.New()))
				ack, err := owner.JS().Publish(lane, data)
				if err != nil {
					t.Fatalf("store a message with no writer's id on %s: %v", lane, err)
				}
				notice, _, err := newTooLargeMessage(bus.SessionMessage{StreamSeq: ack.Sequence, Subject: agent, Data: data}, streamID, 1<<20+1, 1<<20, relayNoticeTestIssuedAt).fitting(1 << 20)
				if err != nil {
					t.Fatalf("build the notice of the message at %d: %v", ack.Sequence, err)
				}
				header := bus.RelayFrameHeader(agent, ack.Sequence, streamID, 1, time.Now(), mark.gap, mark.reason)
				bus.MarkRelayScope(header, lane)
				if err := publisher.PublishMsg(&natsgo.Msg{Subject: bus.DeliverSubject(session), Reply: reply, Header: header, Data: notice}); err != nil {
					t.Fatalf("publish the notice of the message at %d: %v", ack.Sequence, err)
				}
				select {
				case answer := <-answers:
					if string(answer.Data) != bus.RelayReplyDone || answer.Header.Get(relayHeaderAnswerReason) != copyrules.LaneRefusedMessageID {
						t.Fatalf("the socket answered the notice of the message at %d %q with reason %q, want done with %s", ack.Sequence, answer.Data, answer.Header.Get(relayHeaderAnswerReason), copyrules.LaneRefusedMessageID)
					}
				case frame := <-client.frames:
					t.Fatalf("the socket delivered the notice of a lane message the lanes' rule refuses: %s", frame.raw)
				case <-time.After(listenerWaitBound(t)):
					t.Fatalf("the socket neither refused the notice of the message at %d nor delivered a frame", ack.Sequence)
				}
			}
			item := listenerTestEnvelope(agent, "socket-gap-next-"+id.New())
			data := marshalListenerEnvelope(t, item)
			ack, err := owner.JS().Publish(agent, data)
			if err != nil {
				t.Fatalf("store a message on %s: %v", agent, err)
			}
			header := bus.RelayFrameHeader(agent, ack.Sequence, streamID, 1, time.Now(), row.own.gap, row.own.reason)
			if err := publisher.PublishMsg(&natsgo.Msg{Subject: bus.DeliverSubject(session), Reply: reply, Header: header, Data: data}); err != nil {
				t.Fatalf("publish the frame of the message at %d: %v", ack.Sequence, err)
			}
			frame := nextMsgFrame(t, client)
			if got := envelopeOf(t, frame); got.EventID != item.EventID {
				t.Fatalf("the host's frame carries %s, want %s", got.EventID, item.EventID)
			}
			headers := natsgo.Header(frame.Headers)
			if gap, reason := headers.Values(bus.RelayHeaderGap), headers.Values(bus.RelayHeaderGapReason); !slices.Equal(gap, row.gap) || !slices.Equal(reason, row.reason) {
				t.Errorf("the host's frame carries %s %q and %s %q, want %q and %q", bus.RelayHeaderGap, gap, bus.RelayHeaderGapReason, reason, row.gap, row.reason)
			}
		})
	}
}
