package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/linequery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/listenertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func listenerEventLines(t *testing.T, output string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for line := range strings.Lines(output) {
		if !strings.Contains(line, `"event":"envoy.`) {
			continue
		}
		var decoded map[string]any
		if err := json.Unmarshal([]byte(line), &decoded); err != nil {
			t.Fatalf("the listener wrote %q, which is no JSON object: %v", line, err)
		}
		lines = append(lines, decoded)
	}
	return lines
}

func linesOf(lines []map[string]any, event string, where map[string]any) []map[string]any {
	var matched []map[string]any
	for _, line := range lines {
		if line["event"] != event {
			continue
		}
		ok := true
		for key, value := range where {
			if line[key] != value {
				ok = false
				break
			}
		}
		if ok {
			matched = append(matched, line)
		}
	}
	return matched
}

var stampKeys = []string{"time", "severity", "message", "event", "program", "replica", "lifetime_id", "lifetime_start", "line"}

func requireKeys(t *testing.T, line map[string]any, keys ...string) {
	t.Helper()
	want := append(slices.Clone(stampKeys), keys...)
	slices.Sort(want)
	got := slices.Sorted(maps.Keys(line))
	if !slices.Equal(got, want) {
		t.Errorf("the %v line %v holds keys %v, want %v", line["event"], line, got, want)
	}
}

func number(line map[string]any, key string) uint64 {
	value, _ := line[key].(float64)
	return uint64(value)
}

func TestARoleSendUnderNoCredentialIsOfTheClassOther(t *testing.T) {
	t.Parallel()
	const sender = "ses_lines_open_sender"
	r := &linesRun{ledger: &linesLedger{}}
	_, r.uri = testnats.StartConfig(t, "max_payload: 65536\n", []string{"-js"}, true)
	r.listener = listenertest.Start(t, listenertest.Options{Binary: eventLinesBinary(t), NATSURL: r.uri, MachineID: linesMachine,
		Env: []string{"ENVOY_INSTANCE_ID=" + linesReplica}})
	(&listenerProcess{Process: r.listener.Process, port: r.listener.Port}).waitHealthy(t)
	r.publish(t, func(*testing.T, *http.Request) {}, contracts.RoleTopicPrefix+linesUnheldRole, "agent", sender, "role under no credential", http.StatusAccepted,
		&linesRoleSend{"publish", linesUnheldRole, "other", sender})
	written := regexp.MustCompile(`"event":"envoy\.role_send"[^\n]*\n(?s:.*)"event":"envoy\.mark"[^\n]*\n`)
	testwait.Eventually(t, "a mark after the role send's line", func() bool { return written.MatchString(r.listener.Output.String()) })
	output := r.listener.Output.String()
	var got []linesRoleSend
	for _, line := range linesOf(listenerEventLines(t, output[:strings.LastIndex(output, "\n")+1]), "envoy.role_send", nil) {
		got = append(got, linesRoleSend{line["path"].(string), line["role"].(string), line["caller_class"].(string), line["caller"].(string)})
	}
	if !slices.Equal(got, r.ledger.roleSends) {
		t.Errorf("the role sends are %+v, want %+v", got, r.ledger.roleSends)
	}
}

func TestTheListenerWritesOneLineForEachEvent(t *testing.T) {
	t.Parallel()
	r := newLinesRun(t)
	r.drive(t)
	windowEnd := time.Now().UTC().Add(time.Second)
	r.endReads()
	if _, err := r.readConsumerList(t); err != nil {
		t.Fatalf("read the consumer list after the run: %v", err)
	}
	output := r.listener.Output.String()
	lines := listenerEventLines(t, output)
	ledger := r.ledger

	t.Run("stamp", func(t *testing.T) {
		if len(lines) == 0 {
			t.Fatal("the listener wrote no event line")
		}
		lifetime, _ := lines[0]["lifetime_id"].(string)
		start, _ := lines[0]["lifetime_start"].(string)
		if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(lifetime) {
			t.Errorf("the lifetime id %q is not 32 lower-case hexadecimal digits", lifetime)
		}
		if _, err := time.Parse(time.RFC3339, start); err != nil {
			t.Errorf("the lifetime start %q is no RFC 3339 time: %v", start, err)
		}
		numbers := make([]uint64, 0, len(lines))
		for _, line := range lines {
			if line["program"] != "listener" || line["replica"] != linesReplica || line["lifetime_id"] != lifetime ||
				line["lifetime_start"] != start || line["severity"] != "INFO" || line["message"] != line["event"] {
				t.Errorf("line %v does not carry the process's stamp", line)
			}
			numbers = append(numbers, number(line, "line"))
		}
		slices.Sort(numbers)
		for i, got := range numbers {
			if got != uint64(i+1) {
				t.Fatalf("the %d-th line by number is numbered %d: the sequence has a gap or a repeat", i+1, got)
			}
		}
		for _, event := range []string{"envoy.delivery", "envoy.durable_ack", "envoy.mark", "envoy.webhook", "envoy.deregistration",
			"envoy.session_start", "envoy.session_end", "envoy.role_send", "envoy.jetstream_api_error"} {
			if len(linesOf(lines, event, nil)) == 0 {
				t.Errorf("the run's lines number no %s line", event)
			}
		}
	})

	t.Run("no secret", func(t *testing.T) {
		for _, line := range lines {
			raw, err := json.Marshal(line)
			if err != nil {
				t.Fatal(err)
			}
			text := string(raw)
			for _, forbidden := range append([]string{linesBody, "notifications.", "Bearer", "DPoP", "/webhook/", linesHookURL}, ledger.secrets...) {
				if strings.Contains(text, forbidden) {
					t.Errorf("the line %s holds %q", text, forbidden)
				}
			}
		}
	})

	t.Run("envoy.delivery", func(t *testing.T) {
		deliveries := linesOf(lines, "envoy.delivery", nil)
		got := map[linesKey][]map[string]any{}
		var many []linesMany
		for _, line := range deliveries {
			recipient := linesRecipient{line["recipient_kind"].(string), line["recipient"].(string)}
			if _, ok := line["messages"]; ok {
				if recipient.kind != "session" {
					t.Errorf("the bulk outcome line %v names recipient kind %q, want session", line, recipient.kind)
				}
				requireKeys(t, line, append([]string{"messages", "recipient_kind", "recipient", "outcome"}, reasonKey(line)...)...)
				reason, _ := line["reason"].(string)
				many = append(many, linesMany{session: recipient.name, outcome: line["outcome"].(string), reason: reason, messages: number(line, "messages")})
				continue
			}
			requireKeys(t, line, append([]string{"stream_seq", "subject_family", "recipient_kind", "recipient", "outcome", "delivery_count"}, reasonKey(line)...)...)
			k := linesKey{recipient, number(line, "stream_seq"), line["outcome"].(string)}
			got[k] = append(got[k], line)
		}
		want := expectedDeliveryLines(ledger)
		for k, lines := range want {
			gotLines := got[k]
			counts := func(lines []map[string]any) []string {
				var out []string
				for _, line := range lines {
					out = append(out, fmt.Sprintf("%v/%v/%d", line["subject_family"], line["reason"], number(line, "delivery_count")))
				}
				return out
			}
			if !slices.Equal(counts(gotLines), counts(lines)) {
				t.Errorf("%s of %v at %d: lines %v, want %v", k.outcome, k.recipient, k.seq, counts(gotLines), counts(lines))
			}
		}
		for k, lines := range got {
			if _, ok := want[k]; !ok {
				t.Errorf("%s of %v at %d: %d lines the run caused none of: %v", k.outcome, k.recipient, k.seq, len(lines), lines)
			}
		}
		slices.SortFunc(many, compareMany)
		wantMany := slices.Clone(ledger.many)
		slices.SortFunc(wantMany, compareMany)
		if !slices.Equal(many, wantMany) {
			t.Errorf("the lines of many messages are %+v, want %+v", many, wantMany)
		}
		for _, line := range deliveries {
			if line["recipient"] == "ses_lines_session" && slices.Contains(ledger.unconfirmed, number(line, "stream_seq")) &&
				(line["outcome"] == "received" || line["outcome"] == "done") {
				t.Errorf("the frame the session never confirmed has the line %v", line)
			}
		}
	})

	t.Run("envoy.durable_ack", func(t *testing.T) {
		durable := bus.ListenerDurable(linesMachine)
		for _, line := range linesOf(lines, "envoy.durable_ack", nil) {
			requireKeys(t, line, "durable", "stream_seq", "subject_family", "outcome", "delivery_count")
			if line["durable"] != durable {
				t.Errorf("the line %v names durable %v, want %s", line, line["durable"], durable)
			}
		}
		summary := func(seq uint64) []string {
			var out []string
			for _, line := range linesOf(lines, "envoy.durable_ack", map[string]any{"stream_seq": float64(seq)}) {
				out = append(out, fmt.Sprintf("%v/%v/%d", line["outcome"], line["subject_family"], number(line, "delivery_count")))
			}
			return out
		}
		if got, want := summary(ledger.durableAcked), []string{"nak/agent/1", "ack/agent/2"}; !slices.Equal(got, want) {
			t.Errorf("the message held for its session's consumer has durable lines %v, want %v", got, want)
		}
		if got, want := summary(ledger.handoff), []string{"ack/legion/1"}; !slices.Equal(got, want) {
			t.Errorf("the hand-off has durable lines %v, want %v", got, want)
		}
	})

	t.Run("envoy.webhook", func(t *testing.T) {
		var got []linesWebhook
		for _, line := range linesOf(lines, "envoy.webhook", nil) {
			keys := []string{"route", "webhook_event", "action", "hook", "result", "body_bytes"}
			observation, observed := line["observation"].(string)
			if observed {
				keys = append(keys, "observation")
			}
			requireKeys(t, line, keys...)
			got = append(got, linesWebhook{route: line["route"].(string), event: line["webhook_event"].(string), action: line["action"].(string),
				hook: line["hook"].(string), result: line["result"].(string), observation: observation, bodyBytes: int(number(line, "body_bytes"))})
		}
		if !slices.Equal(got, ledger.webhooks) {
			t.Errorf("the webhook lines are\n%+v\nwant\n%+v", got, ledger.webhooks)
		}
	})

	t.Run("envoy.deregistration", func(t *testing.T) {
		got := map[[2]string]int{}
		for _, line := range linesOf(lines, "envoy.deregistration", nil) {
			requireKeys(t, line, "result", "caller", "caller_gone")
			if line["caller_gone"] != false {
				t.Errorf("the deregistration line %v says caller_gone %v, want false: each caller of the run waits for its answer", line, line["caller_gone"])
			}
			got[[2]string{line["result"].(string), line["caller"].(string)}]++
		}
		if !maps.Equal(got, ledger.deregistrations) {
			t.Errorf("the deregistration lines are %v, want %v", got, ledger.deregistrations)
		}
	})

	t.Run("envoy.session_start", func(t *testing.T) {
		var got []string
		for _, line := range linesOf(lines, "envoy.session_start", nil) {
			requireKeys(t, line, "session", "how")
			if line["how"] != "registered" {
				t.Errorf("the start %v is not how registered", line)
			}
			got = append(got, line["session"].(string))
		}
		if want := slices.Sorted(slices.Values(ledger.starts)); !slices.Equal(slices.Sorted(slices.Values(got)), want) {
			t.Errorf("the session starts are %v, want %v", slices.Sorted(slices.Values(got)), want)
		}
	})

	t.Run("envoy.session_end", func(t *testing.T) {
		var got [][2]string
		for _, line := range linesOf(lines, "envoy.session_end", nil) {
			requireKeys(t, line, "session", "how")
			got = append(got, [2]string{line["session"].(string), line["how"].(string)})
		}
		if !slices.Equal(got, ledger.ends) {
			t.Errorf("the session ends are %v, want %v: one for each delete that took a stored entry, none for the repeated stop", got, ledger.ends)
		}
	})

	t.Run("envoy.role_send", func(t *testing.T) {
		var got []linesRoleSend
		for _, line := range linesOf(lines, "envoy.role_send", nil) {
			requireKeys(t, line, "path", "role", "caller_class", "caller")
			got = append(got, linesRoleSend{line["path"].(string), line["role"].(string), line["caller_class"].(string), line["caller"].(string)})
		}
		if !slices.Equal(got, ledger.roleSends) {
			t.Errorf("the role sends are\n%+v\nwant one each, where it entered:\n%+v", got, ledger.roleSends)
		}
	})

	t.Run("envoy.mark", func(t *testing.T) {
		marks := linesOf(lines, "envoy.mark", nil)
		if len(marks) < 2 {
			t.Fatalf("the listener wrote %d marks, want one each %s", len(marks), linesMarkEvery)
		}
		for _, mark := range marks {
			requireKeys(t, mark, "last_line", "roles_held")
			if number(mark, "last_line") != number(mark, "line")-1 {
				t.Errorf("the mark %v names last_line %d, want the number before its own", mark, number(mark, "last_line"))
			}
		}
		last := marks[len(marks)-1]
		if got := number(last, "roles_held"); got != 4 {
			t.Errorf("the last mark holds %d roles, want the four the run left claimed, not the claim it deleted", got)
		}
		if lines[len(lines)-1]["event"] != "envoy.mark" {
			t.Errorf("the last line %v is no mark: a mark follows every event the run drove", lines[len(lines)-1])
		}
	})

	t.Run("envoy.jetstream_api_error", func(t *testing.T) {
		errorsGot := linesOf(lines, "envoy.jetstream_api_error", nil)
		for _, line := range errorsGot {
			requireKeys(t, line, "family", "code", "caller")
		}
		r.apiErrors.settle(t)
		answers, clients := r.apiErrors.durableInfo(bus.ListenerDurable(linesMachine))
		if answers == 0 {
			t.Fatalf("UNKNOWN: the server answered no read of the listener's durable by the listener with 10014; it answered %v", clients)
		}
		written := func(caller string) int {
			return len(linesOf(errorsGot, "envoy.jetstream_api_error", map[string]any{"family": "CONSUMER.INFO", "code": float64(10014), "caller": caller}))
		}
		want := map[string]int{"Client.ConsumerInfoWithTime": 1, "refusalReads.AddConsumer": 1, "durableInfo": answers - 2 - written("Client.ConsumerInfoCounted")}
		got := map[string]int{}
		for caller := range want {
			got[caller] = written(caller)
		}
		if !maps.Equal(got, want) {
			t.Errorf("the listener's reads of its missing durable wrote these lines by caller: %v, want %v, one for each of its %d answers of no such consumer (the answers went to %v): %v",
				got, want, answers, clients, errorsGot)
		}
		for _, line := range errorsGot {
			if line["family"] == "DIRECT.GET" {
				t.Errorf("UNKNOWN: the server's audit advisories leave out direct gets, so no recorded answer can stand behind the DIRECT.GET line %v", line)
			}
		}
		match := r.apiErrors.match(t, errorsGot)
		t.Logf("the largest lag from an error answer's audit to its line: %s; the largest lead of a line over its answer's audit: %s; answers no line claimed, by family and code: %v",
			match.lag, match.lead, match.unclaimed)
		for _, missing := range match.left {
			if missing.line["family"] == "DIRECT.GET" {
				continue
			}
			if len(missing.kvNearby) > 0 {
				t.Errorf("no error answer of its family and code is left for the line %v. The STREAM.INFO answers on %v in its window, %s, are nats.go's binds of KV buckets, which the comparison leaves out: if the line reports a KV stream's info, the comparison must take them; else it is a line with no answer of its own",
					missing.line, missing.kvNearby, apiAnswerWindowText())
				continue
			}
			t.Errorf("no error answer of its family and code that the server's audit shows it sent the listener's connections in the line's window, %s, is left for the line %v: a line with no answer of its own",
				apiAnswerWindowText(), missing.line)
		}
	})

	t.Run("queries", func(t *testing.T) {
		r.queries(t, output, lines, windowEnd)
	})
}

func reasonKey(line map[string]any) []string {
	if line["outcome"] == "expired" {
		return []string{"reason"}
	}
	return nil
}

func compareMany(a, b linesMany) int {
	return strings.Compare(fmt.Sprint(a), fmt.Sprint(b))
}

type linesKey = struct {
	recipient linesRecipient
	seq       uint64
	outcome   string
}

func expectedDeliveryLines(ledger *linesLedger) map[linesKey][]map[string]any {
	want := map[linesKey][]map[string]any{}
	add := func(recipient linesRecipient, seq uint64, outcome, family, reason string, count uint64) {
		k := linesKey{recipient, seq, outcome}
		line := map[string]any{"subject_family": family, "delivery_count": float64(count)}
		if reason != "" {
			line["reason"] = reason
		}
		want[k] = append(want[k], line)
	}
	byMessage := map[linesReceipt][]linesFrame{}
	var order []linesReceipt
	for _, f := range ledger.frames {
		m := linesReceipt{f.recipient, f.seq}
		if _, ok := byMessage[m]; !ok {
			order = append(order, m)
		}
		byMessage[m] = append(byMessage[m], f)
	}
	for _, m := range order {
		frames := byMessage[m]
		family := eventline.SubjectFamily(frames[0].subject)
		afterNak, received, done, refused := false, false, false, false
		handover := slices.Contains(ledger.handovers, m)
		var last uint64
		receipt := func() {
			if !received {
				received = true
				if !handover {
					add(m.recipient, m.seq, "received", family, "", last)
				}
			}
		}
		for i, f := range frames {
			add(m.recipient, m.seq, "sent", family, "", f.delivered)
			if !afterNak && (i > 0 || f.delivered > 1) {
				add(m.recipient, m.seq, "redelivered", family, "", f.delivered)
			}
			afterNak = false
			last = f.delivered
			if f.notice && !refused {
				refused = true
				add(m.recipient, m.seq, "refused", family, "", f.delivered)
			}
			for _, word := range f.words {
				if f.notice && word != bus.RelayReplyNak {
					continue
				}
				switch word {
				case bus.RelayReplyNak:
					add(m.recipient, m.seq, "nak", family, "", f.delivered)
					afterNak = true
				case bus.RelayReplyReceived:
					receipt()
				case bus.RelayReplyDone:
					receipt()
					if !done {
						done = true
						add(m.recipient, m.seq, "done", family, "", last)
					}
				}
			}
		}
	}
	for seq, recipients := range ledger.recipients {
		if slices.Contains(ledger.deleted, seq) || slices.Contains(ledger.unconfirmed, seq) || seq == ledger.keptExpired {
			continue
		}
		for _, recipient := range recipients {
			if _, framed := byMessage[linesReceipt{recipient, seq}]; framed {
				continue
			}
			if seq == ledger.keptExpired || seq == ledger.deadLetter {
				continue
			}
			add(recipient, seq, "refused", "agent", "", 1)
		}
	}
	if ledger.keptExpired != 0 {
		add(roleRecipient(linesUnheldRole), ledger.keptExpired, "expired", "envoy_kept", "kept_hour", 0)
		add(roleRecipient(linesUnheldRole), ledger.keptExpired, "dead_letter", "envoy_kept", "", 0)
	}
	return want
}

func (r *linesRun) queries(t *testing.T, output string, lines []map[string]any, windowEnd time.Time) {
	var entries []linequery.Entry
	duplicated := false
	for line := range strings.Lines(output) {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") || !json.Valid([]byte(line)) {
			continue
		}
		entries = append(entries, linequery.Entry{Line: line})
		if !duplicated && strings.Contains(line, `"event":"envoy.webhook"`) {
			entries = append(entries, linequery.Entry{Line: line})
			duplicated = true
		}
	}
	stream := readStream(t, r.publisher)
	var stored []linequery.StoredMessage
	noticed := map[string][]uint64{}
	for _, m := range stream {
		var envelope contracts.Envelope
		if err := json.Unmarshal(m.Data, &envelope); err != nil {
			t.Fatalf("decode stored envelope %d: %v", m.Sequence, err)
		}
		var notice string
		switch {
		case isDeadLetter(envelope):
			notice = "dead_letter"
		case envoyReceipt(envelope):
			notice = "receipt"
		}
		if notice != "" {
			noticed[notice] = append(noticed[notice], m.Sequence)
		}
		stored = append(stored, linequery.StoredMessage{Seq: m.Sequence, Time: m.Time.UTC(), Subject: m.Subject,
			Family: eventline.SubjectFamily(m.Subject), DataBytes: uint64(len(m.Data)), SenderNotice: notice})
	}
	if want := map[string][]uint64{"dead_letter": {r.ledger.deadLetter}}; !maps.EqualFunc(noticed, want, slices.Equal) {
		t.Fatalf("the stream's notices to a sender are %v, want %v", noticed, want)
	}
	r.requireMinuteReads(t, stored, windowEnd)
	consumers := r.minuteReads()
	in := linequery.Input{WindowStart: r.started, WindowEnd: windowEnd, Entries: entries, Stream: stored, Consumers: consumers}
	ledger := r.ledger
	durable := bus.ListenerDurable(linesMachine)

	run := func(t *testing.T, file string) []map[string]any {
		t.Helper()
		return decodeRows(t, linequery.Run(t, file, in))
	}
	control := func(t *testing.T, file, name, from, to string, differs func(rows []map[string]any) bool) {
		t.Helper()
		sql := linequery.Query(t, file)
		if strings.Count(sql, from) != 1 {
			t.Fatalf("the control %s's text %q is not in %s once", name, from, file)
		}
		got, err := linequery.Rows(t, strings.Replace(sql, from, to, 1), in)
		if err != nil {
			t.Fatalf("the control %s: %v", name, err)
		}
		if !differs(decodeRows(t, got)) {
			t.Errorf("the control %s of %s answers as the file does", name, file)
		}
	}

	type recipientsKey struct{ family, kind string }
	recipients := map[recipientsKey]int{}
	messages := map[string]int{}
	fanoutMessages := map[string]int{}
	type histogramKey struct {
		family     string
		recipients int
	}
	histogram := map[histogramKey]int{}
	sessionRecipients := map[string]int{}
	bytesTimes := map[string]int{}
	dataBytes := map[string]int{}
	roleHolders := map[string]int{}
	leftOut := map[[2]string]int{}
	furthest := map[string]uint64{}
	for _, c := range consumers {
		furthest[c.Name] = max(furthest[c.Name], c.DeliveredStreamSeq)
	}
	var unmodeled []string
	for _, m := range stored {
		messages[m.Family]++
		recipients[recipientsKey{m.Family, "durable"}]++
		caused := ledger.recipients[m.Seq]
		if len(caused) == 0 && (m.Family == "agent" || m.Family == "team") && !strings.HasPrefix(m.Subject, linesUnfollowed) {
			unmodeled = append(unmodeled, fmt.Sprintf("%d %s", m.Seq, m.Subject))
		}
		messageSessions := 0
		for _, recipient := range caused {
			recipients[recipientsKey{m.Family, recipient.kind}]++
			if recipient.kind == "session" {
				messageSessions++
			}
			if recipient.kind == "role" && m.Family == "agent" {
				holder := strings.TrimPrefix(m.Subject, contracts.AgentTopicPrefix)
				if consumer, _ := bus.SessionConsumerName(holder); matchedBy(m, consumers, consumer) {
					roleHolders[holder]++
				}
			}
		}
		if m.SenderNotice != "dead_letter" {
			fanoutMessages[m.Family]++
			dataBytes[m.Family] += int(m.DataBytes)
			sessionRecipients[m.Family] += messageSessions
			bytesTimes[m.Family] += messageSessions * int(m.DataBytes)
			histogram[histogramKey{m.Family, messageSessions}]++
		}
		for _, name := range otherDurablesOf(m, consumers, durable) {
			switch {
			case strings.HasPrefix(name, "keep-to-max-age-g"):
				leftOut[[2]string{name, "retention_durable"}]++
			case furthest[name] < m.Seq:
				leftOut[[2]string{name, "never_delivered"}]++
			default:
				recipients[recipientsKey{m.Family, "durable"}]++
			}
		}
	}
	for holder, n := range roleHolders {
		consumer, _ := bus.SessionConsumerName(holder)
		leftOut[[2]string{consumer, "role_holder"}] += n
	}
	if len(unmodeled) > 0 {
		t.Fatalf("UNKNOWN: the stream holds messages on agent and team subjects the run did not model: %v", unmodeled)
	}

	t.Run("recipients.sql", func(t *testing.T) {
		t.Parallel()
		got := run(t, "recipients.sql")
		var want []map[string]any
		for _, k := range slices.SortedFunc(maps.Keys(histogram), func(a, b histogramKey) int {
			return cmp.Or(strings.Compare(a.family, b.family), cmp.Compare(a.recipients, b.recipients))
		}) {
			want = append(want, map[string]any{"part": "histogram", "family": k.family, "recipient_kind": nil,
				"messages": float64(histogram[k]), "recipients": float64(k.recipients), "consumer": nil, "reason": nil})
		}
		for _, k := range slices.SortedFunc(maps.Keys(leftOut), func(a, b [2]string) int {
			return cmp.Or(strings.Compare(a[0], b[0]), strings.Compare(a[1], b[1]))
		}) {
			want = append(want, map[string]any{"part": "left_out", "family": nil, "recipient_kind": nil,
				"messages": float64(leftOut[k]), "recipients": nil, "consumer": k[0], "reason": k[1]})
		}
		for _, k := range slices.SortedFunc(maps.Keys(recipients), func(a, b recipientsKey) int {
			return strings.Compare(a.family+"/"+a.kind, b.family+"/"+b.kind)
		}) {
			want = append(want, map[string]any{"part": "recipients", "family": k.family, "recipient_kind": k.kind,
				"messages": float64(messages[k.family]), "recipients": float64(recipients[k]), "consumer": nil, "reason": nil})
		}
		requireRows(t, "recipients.sql", got, want)
		control(t, "recipients.sql", "leave the sender's own consumer out of its own publish", "GROUP BY s.family, r.recipient_kind, fm.messages",
			fmt.Sprintf("WHERE NOT (r.recipient = 'ses_lines_session' AND seq = %d)\nGROUP BY s.family, r.recipient_kind, fm.messages", ledger.ownPublish),
			func(rows []map[string]any) bool { return !rowsEqual(rows, want) })
		control(t, "recipients.sql", "read the keys at the top level of the entry", "e.jsonPayload AS payload", "to_json(e) AS payload",
			func(rows []map[string]any) bool { return !rowsEqual(rows, want) })
	})

	t.Run("fanout_bytes.sql", func(t *testing.T) {
		t.Parallel()
		got := run(t, "fanout_bytes.sql")
		var want []map[string]any
		for _, family := range slices.Sorted(maps.Keys(fanoutMessages)) {
			want = append(want, map[string]any{"family": family, "messages": float64(fanoutMessages[family]), "data_bytes": float64(dataBytes[family]),
				"session_recipients": float64(sessionRecipients[family]), "bytes_times_recipients": float64(bytesTimes[family])})
		}
		requireRows(t, "fanout_bytes.sql", got, want)
	})

	t.Run("deliveries.sql", func(t *testing.T) {
		t.Parallel()
		confirmed := map[linesReceipt]string{}
		for _, f := range ledger.frames {
			if !f.notice && (slices.Contains(f.words, bus.RelayReplyReceived) || slices.Contains(f.words, bus.RelayReplyDone)) {
				confirmed[linesReceipt{f.recipient, f.seq}] = eventline.SubjectFamily(f.subject)
			}
		}
		rowsOf := func(counts map[recipientsKey]int) []map[string]any {
			var rows []map[string]any
			for _, k := range slices.SortedFunc(maps.Keys(counts), func(a, b recipientsKey) int {
				return strings.Compare(a.family+"/"+a.kind, b.family+"/"+b.kind)
			}) {
				if counts[k] > 0 {
					rows = append(rows, map[string]any{"subject_family": k.family, "recipient_kind": k.kind, "deliveries": float64(counts[k])})
				}
			}
			return rows
		}
		counts, receivedOnly := map[recipientsKey]int{}, map[recipientsKey]int{}
		for k, family := range confirmed {
			counts[recipientsKey{family, k.recipient.kind}]++
			if !slices.Contains(ledger.handovers, k) {
				receivedOnly[recipientsKey{family, k.recipient.kind}]++
			}
		}
		if len(ledger.handovers) == 0 {
			t.Fatal("UNKNOWN: the run drove no handover receipt, so no done line came without a received line")
		}
		for _, k := range ledger.handovers {
			if _, ok := confirmed[k]; !ok {
				t.Fatalf("UNKNOWN: no frame the session answered holds the handover of %v at %d, so no done line of it is proven", k.recipient, k.seq)
			}
		}
		short := 0
		for k, n := range counts {
			short += n - receivedOnly[k]
		}
		if short != len(ledger.handovers) {
			t.Fatalf("UNKNOWN: counting received lines alone leaves out %d deliveries, want the %d handovers", short, len(ledger.handovers))
		}
		want := rowsOf(counts)
		requireRows(t, "deliveries.sql", run(t, "deliveries.sql"), want)
		control(t, "deliveries.sql", "count every received and done line", "GROUP BY recipient_kind, recipient, stream_seq",
			"GROUP BY recipient_kind, recipient, stream_seq, written_at", func(rows []map[string]any) bool { return !rowsEqual(rows, want) })
		undercount := rowsOf(receivedOnly)
		control(t, "deliveries.sql", "count received lines alone", "payload->>'outcome' IN ('received', 'done')",
			"payload->>'outcome' = 'received'", func(rows []map[string]any) bool { return rowsEqual(rows, undercount) })
	})

	t.Run("durable_acks.sql", func(t *testing.T) {
		t.Parallel()
		acked := map[string]int{}
		for _, m := range stored {
			acked[m.Family]++
		}
		for family, n := range ledger.deletedAcked {
			acked[family] += n
		}
		var want []map[string]any
		for _, family := range slices.Sorted(maps.Keys(acked)) {
			want = append(want, map[string]any{"durable": durable, "subject_family": family, "acks": float64(acked[family])})
		}
		requireRows(t, "durable_acks.sql", run(t, "durable_acks.sql"), want)
	})

	t.Run("webhooks.sql", func(t *testing.T) {
		t.Parallel()
		type webhookKey struct{ route, event, action, hook, result, observation string }
		counts := map[webhookKey][2]int{}
		for _, w := range ledger.webhooks {
			k := webhookKey{w.route, w.event, w.action, w.hook, w.result, w.observation}
			c := counts[k]
			counts[k] = [2]int{c[0] + 1, c[1] + w.bodyBytes}
		}
		var want []map[string]any
		for _, k := range slices.SortedFunc(maps.Keys(counts), func(a, b webhookKey) int {
			return strings.Compare(fmt.Sprint(a.route, "\x00", a.event, "\x00", a.action, "\x00", a.hook, "\x00", a.result, "\x00", a.observation),
				fmt.Sprint(b.route, "\x00", b.event, "\x00", b.action, "\x00", b.hook, "\x00", b.result, "\x00", b.observation))
		}) {
			var observation any
			if k.observation != "" {
				observation = k.observation
			}
			want = append(want, map[string]any{"program": "listener", "route": k.route, "webhook_event": k.event, "action": k.action, "hook": k.hook,
				"result": k.result, "observation": observation, "deliveries": float64(counts[k][0]), "body_bytes": float64(counts[k][1])})
		}
		requireRows(t, "webhooks.sql", run(t, "webhooks.sql"), want)
		control(t, "webhooks.sql", "count each line, not each pair of lifetime id and line number",
			"SELECT DISTINCT ON (payload->>'lifetime_id', (payload->>'line')::UBIGINT)", "SELECT",
			func(rows []map[string]any) bool { return !rowsEqual(rows, want) })
	})

	t.Run("deregistrations.sql", func(t *testing.T) {
		t.Parallel()
		var want []map[string]any
		for _, k := range slices.SortedFunc(maps.Keys(ledger.deregistrations), func(a, b [2]string) int {
			return strings.Compare(a[0]+"/"+a[1], b[0]+"/"+b[1])
		}) {
			want = append(want, map[string]any{"result": k[0], "caller": k[1], "deregistrations": float64(ledger.deregistrations[k])})
		}
		requireRows(t, "deregistrations.sql", run(t, "deregistrations.sql"), want)
	})

	t.Run("session_starts_ends.sql", func(t *testing.T) {
		t.Parallel()
		counts := map[[2]string]int{{"envoy.session_start", "registered"}: len(ledger.starts)}
		for _, end := range ledger.ends {
			counts[[2]string{"envoy.session_end", end[1]}]++
		}
		var want []map[string]any
		for _, k := range slices.SortedFunc(maps.Keys(counts), func(a, b [2]string) int { return strings.Compare(a[0]+"/"+a[1], b[0]+"/"+b[1]) }) {
			want = append(want, map[string]any{"event": k[0], "how": k[1], "lines": float64(counts[k])})
		}
		requireRows(t, "session_starts_ends.sql", run(t, "session_starts_ends.sql"), want)
	})

	t.Run("role_sends.sql", func(t *testing.T) {
		t.Parallel()
		counts := map[linesRoleSend]int{}
		for _, send := range ledger.roleSends {
			counts[send]++
		}
		var want []map[string]any
		for _, k := range slices.SortedFunc(maps.Keys(counts), func(a, b linesRoleSend) int {
			return strings.Compare(a.path+"\x00"+a.role+"\x00"+a.class+"\x00"+a.caller, b.path+"\x00"+b.role+"\x00"+b.class+"\x00"+b.caller)
		}) {
			want = append(want, map[string]any{"path": k.path, "role": k.role, "caller_class": k.class, "caller": k.caller, "sends": float64(counts[k])})
		}
		requireRows(t, "role_sends.sql", run(t, "role_sends.sql"), want)
	})

	t.Run("roles_held.sql", func(t *testing.T) {
		t.Parallel()
		got := run(t, "roles_held.sql")
		latest := map[string]map[string]any{}
		for _, mark := range linesOf(lines, "envoy.mark", nil) {
			at, err := time.Parse(time.RFC3339Nano, mark["time"].(string))
			if err != nil {
				t.Fatal(err)
			}
			if at.Before(r.started) || !at.Before(windowEnd) {
				continue
			}
			minute := at.UTC().Truncate(time.Minute).Format("2006-01-02 15:04:05") + "+00"
			latest[minute] = map[string]any{"at": at}
		}
		if len(got) != len(latest) {
			t.Fatalf("roles_held.sql answers %d minutes, want the %d minutes the marks fall in: %v", len(got), len(latest), got)
		}
		for _, row := range got {
			minute, _ := row["minute"].(string)
			if _, ok := latest[minute]; !ok {
				t.Errorf("roles_held.sql answers minute %s, which holds no mark", minute)
				continue
			}
			if row["replica"] != linesReplica {
				t.Errorf("roles_held.sql's minute %s names replica %v", minute, row["replica"])
			}
			held := number(row, "roles_held")
			at := lastMarkIn(t, lines, minute)
			if allowed := heldAt(ledger.held, at); !slices.Contains(allowed, held) {
				t.Errorf("roles_held.sql's minute %s holds %d, want %v, the claims standing at its last mark %s", minute, held, allowed, at)
			}
		}
	})

	t.Run("jetstream_api_errors.sql", func(t *testing.T) {
		t.Parallel()
		type apiError struct {
			family, caller string
			code           float64
		}
		counts := map[apiError]int{}
		for _, line := range linesOf(lines, "envoy.jetstream_api_error", nil) {
			family, _ := line["family"].(string)
			caller, _ := line["caller"].(string)
			code, _ := line["code"].(float64)
			counts[apiError{family: family, caller: caller, code: code}]++
		}
		var want []map[string]any
		for _, k := range slices.SortedFunc(maps.Keys(counts), func(a, b apiError) int {
			return cmp.Or(strings.Compare(a.family, b.family), cmp.Compare(a.code, b.code), strings.Compare(a.caller, b.caller))
		}) {
			want = append(want, map[string]any{"program": "listener", "family": k.family, "code": k.code, "caller": k.caller, "errors": float64(counts[k])})
		}
		requireRows(t, "jetstream_api_errors.sql", run(t, "jetstream_api_errors.sql"), want)
	})

	t.Run("line_gaps.sql", func(t *testing.T) {
		t.Parallel()
		requireRows(t, "line_gaps.sql", run(t, "line_gaps.sql"), nil)
	})
}

func otherDurablesOf(m linequery.StoredMessage, consumers []linequery.Consumer, durable string) []string {
	var names []string
	for _, c := range consumers {
		if c.Metadata["envoy.session_id"] != "" || strings.HasPrefix(c.Name, "s-") || cmp.Or(c.Metadata["envoy.logical"], c.Name) == durable ||
			slices.Contains(names, c.Name) || !matches(c, m) {
			continue
		}
		names = append(names, c.Name)
	}
	return names
}

func matchedBy(m linequery.StoredMessage, consumers []linequery.Consumer, name string) bool {
	return slices.ContainsFunc(consumers, func(c linequery.Consumer) bool { return c.Name == name && matches(c, m) })
}

func matches(c linequery.Consumer, m linequery.StoredMessage) bool {
	if !c.ReadTime.Truncate(time.Minute).Equal(m.Time.Truncate(time.Minute)) || c.Created.After(m.Time) {
		return false
	}
	filters := c.Filters
	if len(filters) == 0 {
		filters = []string{">"}
	}
	return slices.ContainsFunc(filters, func(filter string) bool { return subjectMatches(filter, m.Subject) })
}

func lastMarkIn(t *testing.T, lines []map[string]any, minute string) time.Time {
	t.Helper()
	var last time.Time
	for _, mark := range linesOf(lines, "envoy.mark", nil) {
		at, err := time.Parse(time.RFC3339Nano, mark["time"].(string))
		if err != nil {
			t.Fatal(err)
		}
		if at.UTC().Truncate(time.Minute).Format("2006-01-02 15:04:05")+"+00" == minute && at.After(last) {
			last = at
		}
	}
	return last
}

func heldAt(changes []linesHeld, at time.Time) []uint64 {
	held := []uint64{0}
	for _, change := range changes {
		switch {
		case change.answered.Before(at):
			held = []uint64{uint64(change.held)}
		case !change.sent.After(at):
			held = append(held, uint64(change.held))
		}
	}
	return held
}

func decodeRows(t *testing.T, rows []string) []map[string]any {
	t.Helper()
	decoded := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		var value map[string]any
		if err := json.Unmarshal([]byte(row), &value); err != nil {
			t.Fatalf("the row %s is no JSON object: %v", row, err)
		}
		decoded = append(decoded, value)
	}
	return decoded
}

func rowsEqual(got, want []map[string]any) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if fmt.Sprint(sortedRow(got[i])) != fmt.Sprint(sortedRow(want[i])) {
			return false
		}
	}
	return true
}

func sortedRow(row map[string]any) []string {
	var out []string
	for _, key := range slices.Sorted(maps.Keys(row)) {
		out = append(out, fmt.Sprintf("%s=%v", key, row[key]))
	}
	sort.Strings(out)
	return out
}

func requireRows(t *testing.T, file string, got, want []map[string]any) {
	t.Helper()
	if !rowsEqual(got, want) {
		var g, w []string
		for _, row := range got {
			g = append(g, fmt.Sprint(sortedRow(row)))
		}
		for _, row := range want {
			w = append(w, fmt.Sprint(sortedRow(row)))
		}
		t.Errorf("%s answers\n%s\nwant\n%s", file, strings.Join(g, "\n"), strings.Join(w, "\n"))
	}
}
