//go:build e2e

package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

const r4PreparedWait = 2 * time.Minute

func r4PreparedLoneCRAt(value string, index int) bool {
	return value[index] == '\r' && (index+1 == len(value) || value[index+1] != '\n')
}

func r4PreparedHoldsLoneCR(value string) bool {
	for index := range len(value) {
		if r4PreparedLoneCRAt(value, index) {
			return true
		}
	}
	return false
}

func r4PreparedLineFeeds(value string) string {
	if !r4PreparedHoldsLoneCR(value) {
		return value
	}
	out := []byte(value)
	for index := range len(out) {
		if r4PreparedLoneCRAt(value, index) {
			out[index] = '\n'
		}
	}
	return string(out)
}

func r4PreparedDigest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])[:16]
}

func r4PreparedShape(value string) string {
	var lone []string
	for index := range len(value) {
		if r4PreparedLoneCRAt(value, index) {
			lone = append(lone, fmt.Sprint(index))
		}
	}
	return fmt.Sprintf("len=%d sha=%s lone_cr_at=[%s] crlf=%d utf8=%t nul=%t",
		len(value), r4PreparedDigest(value), strings.Join(lone, ","), strings.Count(value, "\r\n"),
		utf8.ValidString(value), strings.IndexByte(value, 0) >= 0)
}

func r4PreparedEvidence(t *testing.T, dRows []string, what string, fields ...string) {
	t.Helper()
	t.Logf("r4 evidence %s [%s]: %s", t.Name(), strings.Join(dRows, ","), what+" "+strings.Join(fields, " "))
}

func r4PreparedRequirePrepared(t *testing.T, what, baseline, prepared string) {
	t.Helper()
	if !r4PreparedHoldsLoneCR(baseline) {
		t.Fatalf("%s: the baseline holds no lone carriage return, so the fixture did not reach the prepared-value owner (%s)", what, r4PreparedShape(baseline))
	}
	if r4PreparedHoldsLoneCR(prepared) {
		t.Errorf("%s: the prepared value still holds a raw lone carriage return (%s)", what, r4PreparedShape(prepared))
	}
	if want := r4PreparedLineFeeds(baseline); prepared != want {
		t.Errorf("%s: the prepared value is not the baseline with only its lone CRs written as LF (prepared %s; want %s)", what, r4PreparedShape(prepared), r4PreparedShape(want))
	}
}

// r4PreparedRequireExpected holds head to the prepared-value owner's contract: where raw is set,
// the rehearsal's, B's value itself (r4RequireRaw, a converted value being a kept protection of
// rule), and otherwise the enforcement build's, B's value with each lone CR written as LF
// (r4PreparedRequirePrepared).
func r4PreparedRequireExpected(t *testing.T, raw bool, rule, what, baseline, head string) {
	t.Helper()
	if !raw {
		r4PreparedRequirePrepared(t, what, baseline, head)
		return
	}
	if !r4PreparedHoldsLoneCR(baseline) {
		t.Fatalf("%s: the baseline holds no lone carriage return, so the fixture did not reach the prepared-value owner (%s)", what, r4PreparedShape(baseline))
	}
	r4RequireRaw(t, what, rule, baseline, head)
}

func r4PreparedRequireSame(t *testing.T, what, baseline, other string) {
	t.Helper()
	if baseline != other {
		t.Errorf("%s: the value differs from the baseline although no named source condition applies (baseline %s; other %s)", what, r4PreparedShape(baseline), r4PreparedShape(other))
	}
}

func r4PreparedNewObservation(role string) *r4Observation {
	return &r4Observation{
		Role:    role,
		Answers: map[string]identifierObservedAnswer{},
		Tables:  map[string][]r4TableRow{},
		Logs:    map[string][]r4LogEntry{},
		Probes:  map[string]int64{},
		Window:  identifierTimeWindow{Start: time.Now()},
	}
}

func r4PreparedObserveAnswer(obs *r4Observation, name, method string, answer httpAnswer, win identifierTimeWindow) {
	obs.Answers[name] = identifierObservedAnswer{Method: method, Status: answer.status, Header: answer.header, Body: answer.body, Window: win}
}

// r4PreparedObserveFramedAnswer is r4PreparedObserveAnswer for an answer whose framing a
// comparison judges from its own written bytes (verifyWrittenFramings), keeping the
// Transfer-Encoding it came with: past net/http's buffer an answer is chunked and has no
// Content-Length.
func r4PreparedObserveFramedAnswer(obs *r4Observation, name, method string, answer httpAnswer, transferEncoding []string, win identifierTimeWindow) {
	r4PreparedObserveAnswer(obs, name, method, answer, win)
	observed := obs.Answers[name]
	observed.TransferEncoding = transferEncoding
	obs.Answers[name] = observed
}

// r4PreparedObserveSent keeps on obs's answer name the request s sent for it, under route pattern
// (identifierRoleStack.sentRequest): a keyed write's stored request_digest is recomputed from it.
func r4PreparedObserveSent(obs *r4Observation, name string, s *r4PreparedStack, req identifierBuiltRequest, pattern string) {
	answer := obs.Answers[name]
	answer.Sent = s.sentRequest(req, pattern)
	obs.Answers[name] = answer
}

// r4PreparedWithoutSent is obs with every answer as it reaches the compatibility list where the
// case records no sent request for it.
func r4PreparedWithoutSent(obs *r4Observation) *r4Observation {
	out := *obs
	out.Answers = make(map[string]identifierObservedAnswer, len(obs.Answers))
	for name, answer := range obs.Answers {
		answer.Sent = nil
		out.Answers[name] = answer
	}
	return &out
}

func r4PreparedObserveRow(obs *r4Observation, table, key string, columns map[string]any) {
	obs.Tables[table] = append(obs.Tables[table], r4TableRow{Key: key, Columns: columns})
}

func r4PreparedObserveLog(obs *r4Observation, name string, lines []string) int {
	entries := parseR4LogEntries(lines, identifierTimeWindow{})
	obs.Logs[name] = append(obs.Logs[name], entries...)
	return len(entries)
}

// r4PreparedObserveProcessLog adds to obs, under name, each line of output, a process's whole
// output read just now, that keep takes, and the scheduled architecture pass's lines among them
// under name's scheduled-pass stream, each with its process's life, so they pair by what they name
// wherever the pass's tick put them (identifierSplitScheduledPasses).
func r4PreparedObserveProcessLog(obs *r4Observation, name, output string, keep func(level, msg string) bool) {
	read := time.Now()
	rest, passes := identifierSplitScheduledPasses(parseR4LogEntries(r4PreparedProducerLines(output, keep), identifierTimeWindow{}), output, read)
	obs.Logs[name] = append(obs.Logs[name], rest...)
	if len(passes) > 0 {
		obs.Logs[name+identifierScheduledPassStream] = append(obs.Logs[name+identifierScheduledPassStream], passes...)
	}
}

// r4PreparedOnly is obs with only the entries whose names begin with prefix, so the W run of a
// case, which takes only the forms a W observation is asked for, meets the same part of B's. A
// request's window answer (r4ObserveWindow) goes with its request's name.
func r4PreparedOnly(obs *r4Observation, prefix string) *r4Observation {
	out := &r4Observation{Role: obs.Role, Answers: map[string]identifierObservedAnswer{}, Tables: map[string][]r4TableRow{},
		Logs: map[string][]r4LogEntry{}, Probes: map[string]int64{}, Window: obs.Window}
	for name, answer := range obs.Answers {
		if strings.HasPrefix(strings.TrimPrefix(name, "window:"), prefix) {
			out.Answers[name] = answer
		}
	}
	for name, rows := range obs.Tables {
		if strings.HasPrefix(name, prefix) {
			out.Tables[name] = rows
		}
	}
	for name, entries := range obs.Logs {
		if strings.HasPrefix(name, prefix) {
			out.Logs[name] = entries
		}
	}
	for name, count := range obs.Probes {
		if strings.HasPrefix(name, prefix) {
			out.Probes[name] = count
		}
	}
	return out
}

// r4PreparedLineFeedsAt permits one location of H to hold B's value with each lone CR written as
// LF, and nothing else of it changed.
func r4PreparedLineFeedsAt(rule string, location r4Location) r4PermittedTransform {
	return r4PermittedTransform{RuleID: rule, Location: location, Kind: r4TransformLoneCRToLF}
}

// r4PreparedLastEventID is the newest event s's database holds, 0 for none.
func r4PreparedLastEventID(t *testing.T, s *r4PreparedStack) int64 {
	t.Helper()
	var last int64
	if err := s.Pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from events`).Scan(&last); err != nil {
		t.Fatalf("%s newest event: %v", s.Role, err)
	}
	return last
}

// r4PreparedEventIDsOfKind is the id of each event of kind s's database holds in (after, through],
// in order: the events of that kind one write appended where after and through bracket it.
func r4PreparedEventIDsOfKind(t *testing.T, s *r4PreparedStack, kind string, after, through int64) []int64 {
	t.Helper()
	rows, err := s.Pool.Query(context.Background(), `select id from events where type = $1 and id > $2 and id <= $3 order by id`, kind, after, through)
	if err != nil {
		t.Fatalf("%s %s events between %d and %d: %v", s.Role, kind, after, through, err)
	}
	defer rows.Close()
	ids := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}

// r4PreparedStreamHead is the newest sequence of the notification stream s's process publishes to.
func r4PreparedStreamHead(t *testing.T, s *r4PreparedStack) uint64 {
	t.Helper()
	js, err := s.Probes.NATSConn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("%s read the notification stream: %v", s.Role, err)
	}
	return info.State.LastSeq
}

// r4PreparedObservePublished adds to obs, as table, every envelope Dispatch's outbox published to
// the stream past head whose topic holds topicPart and whose payload holds payloadPart, keyed by
// the event id it carries, each the whole message as r4PreparedPublishedRow holds it.
func r4PreparedObservePublished(t *testing.T, obs *r4Observation, table string, s *r4PreparedStack, head uint64, topicPart, payloadPart string) int {
	t.Helper()
	js, err := s.Probes.NATSConn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("%s read the notification stream: %v", s.Role, err)
	}
	published := 0
	for seq := head + 1; seq <= info.State.LastSeq; seq++ {
		message, err := js.GetMsg(bus.Stream, seq)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			t.Fatalf("%s read message %d of the notification stream: %v", s.Role, seq, err)
		}
		// The stream also carries the listener's drain cursors, raw bytes that are no envelope.
		var item contracts.Envelope
		if json.Unmarshal(message.Data, &item) != nil || item.Source != "dispatch" ||
			!strings.Contains(item.Topic, topicPart) || !strings.Contains(item.Payload, payloadPart) {
			continue
		}
		columns, err := r4PreparedPublishedRow(message.Subject, message.Header, message.Data)
		if err != nil {
			t.Fatalf("%s decode the published event %s: %v", s.Role, item.SourceEventID, err)
		}
		wantKey := "dispatch-" + item.SourceEventID
		if item.EventID != wantKey || item.DedupeKey != wantKey || item.TraceID != wantKey {
			t.Errorf("%s published event %s carries other ids (event=%q dedupe=%q trace=%q)",
				s.Role, item.SourceEventID, item.EventID, item.DedupeKey, item.TraceID)
		}
		if issued, err := r4PreparedPublishedIssuedAt(columns); err != nil {
			t.Errorf("%s published event %s: %v", s.Role, item.SourceEventID, err)
		} else if created, _ := columns[r4PreparedPublishedEvent].(map[string]any)["created_at"].(string); !issued.Equal(r4PreparedMillisOf(created)) {
			t.Errorf("%s published event %s issued_at=%d is not its created_at %q", s.Role, item.SourceEventID, issued.UnixMilli(), created)
		}
		r4PreparedObserveRow(obs, table, "event_id="+item.SourceEventID, columns)
		published++
	}
	return published
}

// The columns of a published table's row (r4PreparedPublishedRow).
const (
	r4PreparedPublishedSubject  = "subject"
	r4PreparedPublishedHeaders  = "headers"
	r4PreparedPublishedEnvelope = "envelope"
	r4PreparedPublishedEvent    = "event"
)

// r4PreparedPublishedRow is one stream message as a published table's row: its subject, every
// header and every member of its envelope, with the event the envelope's payload text carries
// decoded member by member as its own column, so the comparator reads it under its bound ids and
// times where it would read the text as bytes.
func r4PreparedPublishedRow(subject string, header natsgo.Header, data []byte) (map[string]any, error) {
	decoded, err := decodeStrictJSON(data)
	if err != nil {
		return nil, fmt.Errorf("the message is no JSON: %w", err)
	}
	envelope, ok := decoded.(map[string]any)
	if !ok {
		return nil, errors.New("the message is no JSON object")
	}
	text, ok := envelope["payload"].(string)
	if !ok {
		return nil, errors.New("the envelope's payload is no JSON text")
	}
	event, err := decodeStrictJSON([]byte(text))
	if err != nil {
		return nil, fmt.Errorf("the envelope's payload: %w", err)
	}
	envelope = maps.Clone(envelope)
	delete(envelope, "payload")
	headers := map[string]any{}
	for name, values := range header {
		items := make([]any, len(values))
		for index, value := range values {
			items[index] = value
		}
		headers[name] = items
	}
	return map[string]any{
		r4PreparedPublishedSubject: subject, r4PreparedPublishedHeaders: headers,
		r4PreparedPublishedEnvelope: envelope, r4PreparedPublishedEvent: event,
	}, nil
}

// r4PreparedIsPublishedRow reports whether columns are a published table's row
// (r4PreparedPublishedRow).
func r4PreparedIsPublishedRow(columns map[string]any) bool {
	_, envelope := columns[r4PreparedPublishedEnvelope].(map[string]any)
	_, event := columns[r4PreparedPublishedEvent].(map[string]any)
	_, headers := columns[r4PreparedPublishedHeaders].(map[string]any)
	_, subject := columns[r4PreparedPublishedSubject].(string)
	return len(columns) == 4 && envelope && event && headers && subject
}

// r4PreparedPublishedIssuedAt is a published row's envelope issued_at, epoch milliseconds.
func r4PreparedPublishedIssuedAt(columns map[string]any) (time.Time, error) {
	envelope, _ := columns[r4PreparedPublishedEnvelope].(map[string]any)
	number, ok := envelope["issued_at"].(json.Number)
	if !ok {
		return time.Time{}, errors.New("its envelope carries no issued_at number")
	}
	ms, err := number.Int64()
	if err != nil {
		return time.Time{}, fmt.Errorf("its issued_at %s: %w", number, err)
	}
	return time.UnixMilli(ms), nil
}

// r4PreparedMillisOf is an RFC 3339 time cut to the millisecond, the zero time where it is none.
func r4PreparedMillisOf(value string) time.Time {
	at, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}
	}
	return time.UnixMilli(at.UnixMilli())
}

// r4PreparedBindPublished adds to cfg, which compares left with right, the bindings of each
// published row's envelope and headers (r4PreparedPublishedRow) the event it carries gives them:
// a text that embeds the event's id, which the binder pairs through the event's own row, binds as
// that pair, its every other token equal; and issued_at binds to its own side's event created_at,
// which the outbox copies cut to the millisecond (outbox/publisher.go envelope). The right row is
// the left's key's, and only where the right holds no row under that key the one whose event the
// binder pairs with the left's: the outbox publishes one event at its issue's subject and at the
// project-keyed subject (outbox eventDestinations), two rows of one event, so each row's texts bind
// to its own subject's. A row paired by its event alone binds no text that embeds another key, so
// the comparison still finds where its key differs.
func r4PreparedBindPublished(cfg *r4ComparisonConfig, left, right *r4Observation) error {
	if cfg.TableIDPaths == nil {
		cfg.TableIDPaths = map[string]string{}
	}
	if cfg.TableTimestamps == nil {
		cfg.TableTimestamps = map[string]identifierTimestampBinding{}
	}
	eventID := func(columns map[string]any) string {
		id, _ := jsonScalarString(columns[r4PreparedPublishedEvent].(map[string]any)["id"])
		return id
	}
	var failures []error
	for _, table := range slices.Sorted(maps.Keys(left.Tables)) {
		for _, row := range left.Tables[table] {
			if !r4PreparedIsPublishedRow(row.Columns) {
				continue
			}
			pick := func(take func(candidate r4TableRow) bool) map[string]any {
				for _, candidate := range right.Tables[table] {
					if r4PreparedIsPublishedRow(candidate.Columns) && take(candidate) {
						return candidate.Columns
					}
				}
				return nil
			}
			other := pick(func(candidate r4TableRow) bool { return candidate.Key == row.Key })
			if other == nil {
				other = pick(func(candidate r4TableRow) bool {
					_, paired := cfg.IDBinder.match(eventID(row.Columns), eventID(candidate.Columns))
					return paired
				})
			}
			if other == nil {
				continue
			}
			root := fmt.Sprintf("table:%s[%s]", table, row.Key)
			source, _ := cfg.IDBinder.match(eventID(row.Columns), eventID(other))
			if source == "" {
				failures = append(failures, fmt.Errorf("%s: the binder pairs no event with its event %s", root, eventID(row.Columns)))
				continue
			}
			var walk func(path string, l, r any)
			walk = func(path string, l, r any) {
				switch lv := l.(type) {
				case map[string]any:
					rv, _ := r.(map[string]any)
					for member, value := range lv {
						walk(path+"."+member, value, rv[member])
					}
				case []any:
					rv, _ := r.([]any)
					for index := range min(len(lv), len(rv)) {
						walk(fmt.Sprintf("%s[%d]", path, index), lv[index], rv[index])
					}
				case string:
					rv, ok := r.(string)
					if !ok || !r4PreparedEmbedsBoundID(cfg.IDBinder, lv, rv) {
						return
					}
					if err := cfg.IDBinder.BindPair(lv, rv, source); err != nil {
						failures = append(failures, fmt.Errorf("%s: %w", path, err))
						return
					}
					cfg.TableIDPaths[path] = source
				}
			}
			walk(root+"."+r4PreparedPublishedEnvelope, row.Columns[r4PreparedPublishedEnvelope], other[r4PreparedPublishedEnvelope])
			walk(root+"."+r4PreparedPublishedHeaders, row.Columns[r4PreparedPublishedHeaders], other[r4PreparedPublishedHeaders])
			created := func(columns map[string]any) time.Time {
				at, _ := columns[r4PreparedPublishedEvent].(map[string]any)["created_at"].(string)
				return r4PreparedMillisOf(at)
			}
			lCreated, rCreated := created(row.Columns), created(other)
			cfg.TableTimestamps[root+"."+r4PreparedPublishedEnvelope+".issued_at"] = identifierTimestampBinding{Derived: func(path string, l, r any, _ func(left, right any) error, res *identifierComparisonResult) {
				millis := func(v any) time.Time {
					number, _ := v.(json.Number)
					ms, err := number.Int64()
					if err != nil {
						return time.Time{}
					}
					return time.UnixMilli(ms)
				}
				if lt, rt := millis(l), millis(r); !lCreated.IsZero() && lt.Equal(lCreated) && !rCreated.IsZero() && rt.Equal(rCreated) {
					res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "timestamp", Source: "its own event's created_at in epoch milliseconds"})
					return
				}
				res.differ(path+" is not its own event's created_at in epoch milliseconds", identifierGeneratedFact("timestamp", path, "issued_at is not its own event's created_at", l, r))
			}}
		}
	}
	return errors.Join(failures...)
}

// r4PreparedEmbedsBoundID reports whether right is left with its tokens (identifierEmbeddedTokens)
// taken place by place: where the two differ, right's is the pair the binder holds from a source
// for left's, one such place at least; where they are equal, the token stands as it is, since a
// small number the binder pairs as one table's key can stand in the text as another value, as the
// 1 of an issue key. Two equal texts bind where one of their tokens is one the binder pairs with
// itself.
func r4PreparedEmbedsBoundID(binder *identifierIDBinder, left, right string) bool {
	if binder == nil {
		return false
	}
	lTokens, rTokens := identifierEmbeddedTokens(left), identifierEmbeddedTokens(right)
	if len(lTokens) != len(rTokens) {
		return false
	}
	bound := false
	for index, token := range lTokens {
		mapped, paired := binder.leftToRight[token]
		paired = paired && binder.leftSource[token] != "" && mapped == rTokens[index]
		switch {
		case paired:
			bound = true
		case token != rTokens[index]:
			return false
		}
	}
	return bound
}

// r4PreparedListenerCalls is how many requests s's listener proxy passed on whose path begins
// with prefix.
func r4PreparedListenerCalls(s *r4PreparedStack, prefix string) int64 {
	proxy := s.Probes.ListenerProxy
	proxy.mu.Lock()
	defer proxy.mu.Unlock()
	var count int64
	for _, call := range proxy.calls {
		if strings.HasPrefix(call.Path, prefix) {
			count++
		}
	}
	return count
}

func r4PreparedBindGenerated(binder *identifierIDBinder, path string, left, right any, ids map[string]string, times map[string]identifierTimestampBinding) error {
	if source, ok := ids[path]; ok {
		lv, lok := jsonScalarString(left)
		rv, rok := jsonScalarString(right)
		if !lok || !rok {
			return fmt.Errorf("%s declared identity is not scalar", path)
		}
		if actual, paired := binder.match(lv, rv); !paired || actual != source {
			return fmt.Errorf("%s has no verified source pair", path)
		}
	}
	return nil
}

func r4PreparedBindObservations(cfg *r4ComparisonConfig, left, right *r4Observation) error {
	sources := r4PreparedBindSources(cfg, left, right)
	// A published row's ids bind through the event pairs the sources bound.
	published := r4PreparedBindPublished(cfg, left, right)
	r4PreparedBindOwnReadings(cfg, left, right)
	return errors.Join(sources, published)
}

// r4PreparedOwnReading is what one observed answer binds through its own side alone: the start
// reading of the Dispatch process whose GET /healthz it is (health), for a native listener's
// answer each time and count it reports (listener) and what it names of its own side alone (own),
// and the live frame an answer holds whole, whose revisions bind through its own bytes (frame).
type r4PreparedOwnReading struct {
	health   *dispatchHealthzSnapshot
	listener bool
	own      r4PreparedListenerOwn
	frame    *identifierLiveFrame
}

// r4PreparedListenerOwn is what a native listener's answer names of its own side alone: the
// ENVOY_MACHINE_ID the harness started the listener with, the identity of the notification stream
// it delivers from (bus.StreamIDMetadataKey), which a registration answers as its delivery's
// stream_id, and for a registration the first and last consumer_start its stream allowed while it
// ran: a new consumer with no resume point starts after the stream's last sequence
// (bus.SessionConsumers.Ensure). Each is empty where the answer names none or the case binds it
// itself.
type r4PreparedListenerOwn struct {
	machine, stream string
	starts          [2]int64
}

// r4PreparedListenerOwnOf is s's listener's machine id and s's notification stream's identity.
func r4PreparedListenerOwnOf(t *testing.T, s *r4PreparedStack) r4PreparedListenerOwn {
	t.Helper()
	return r4PreparedListenerOwn{machine: r4PreparedListenerMachine(s.Listener), stream: r4PreparedStreamIdentity(t, s)}
}

// r4PreparedStreamIdentity is the identity s's notification stream carries in its metadata
// (bus.StreamIDMetadataKey), "" for a stack without NATS.
func r4PreparedStreamIdentity(t *testing.T, s *r4PreparedStack) string {
	t.Helper()
	if s.Probes.NATSJetStream == nil {
		return ""
	}
	info, err := s.Probes.NATSJetStream.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("%s read stream %s: %v", s.Role, bus.Stream, err)
	}
	return info.Config.Metadata[bus.StreamIDMetadataKey]
}

var r4PreparedOwnReadings sync.Map

func r4PreparedRememberReading(t *testing.T, obs *r4Observation, name string, reading r4PreparedOwnReading) {
	key := r4PreparedSourceKey{obs.Role, obs.Window.Start}
	readings, loaded := r4PreparedOwnReadings.LoadOrStore(key, &sync.Map{})
	if !loaded {
		t.Cleanup(func() { r4PreparedOwnReadings.Delete(key) })
	}
	readings.(*sync.Map).Store(name, reading)
}

func r4PreparedReadingOf(obs *r4Observation, name string) (r4PreparedOwnReading, bool) {
	readings, ok := r4PreparedOwnReadings.Load(r4PreparedSourceKey{obs.Role, obs.Window.Start})
	if !ok {
		return r4PreparedOwnReading{}, false
	}
	reading, ok := readings.(*sync.Map).Load(name)
	if !ok {
		return r4PreparedOwnReading{}, false
	}
	return reading.(r4PreparedOwnReading), true
}

// r4PreparedObserveHealthz reads s's GET /healthz and adds the answer to obs as name
// (r4PreparedObserveHealthzAnswer).
func r4PreparedObserveHealthz(t *testing.T, obs *r4Observation, name string, s *r4PreparedStack) httpAnswer {
	t.Helper()
	ans := doHTTPRequest(t, s.DirectHTTP, http.MethodGet, s.Process.url("/healthz"), "", http.Header{}, "")
	r4PreparedObserveHealthzAnswer(t, obs, name, s, ans, time.Now())
	return ans
}

// r4PreparedObserveHealthzAnswer adds ans, s's answer to a GET /healthz that ended at end, to obs
// as name whole, its window from the earlier of obs's start and s's start (r4PreparedStack.started)
// to end, since each time it reports was stored by the processes serving s's database, its first
// pass at start among them, and keeps the stack's own start reading, which its commit and schema
// bind to (r4PreparedBindOwnReadings). A status other than 200 fails t by name.
func r4PreparedObserveHealthzAnswer(t *testing.T, obs *r4Observation, name string, s *r4PreparedStack, ans httpAnswer, end time.Time) {
	t.Helper()
	if ans.status != http.StatusOK {
		t.Fatalf("%s GET /healthz for %s status=%d", s.Role, name, ans.status)
	}
	start := obs.Window.Start
	if !s.started.IsZero() && s.started.Before(start) {
		start = s.started
	}
	obs.Answers[name] = identifierObservedAnswer{
		Method: http.MethodGet, Status: ans.status, Header: ans.header, Body: ans.body,
		Window:      identifierTimeWindow{Start: start, End: end},
		BuildCommit: s.Health.Commit, BuiltCommit: s.Input.DispatchCommit, Sent: r4HealthzSent(),
	}
	health := s.Health
	r4PreparedRememberReading(t, obs, name, r4PreparedOwnReading{health: &health})
}

// r4PreparedObserveListenerAnswer adds ans, a native listener's answer to method that ended at
// end, to obs as name whole, its window from obs's start to end, with own, what it names of its
// own side alone: the sessions it holds were registered, and the reads it reports made, after the
// case began. Each session it holds names its last_seen's source as the binder's catalog names a
// native session's (r4PreparedSourceCatalog), so both sides hold one whatever the listener's later
// reads find.
func r4PreparedObserveListenerAnswer(t *testing.T, obs *r4Observation, name, method string, own r4PreparedListenerOwn, ans httpAnswer, end time.Time) {
	t.Helper()
	obs.Answers[name] = identifierObservedAnswer{
		Method: method, Status: ans.status, Header: ans.header, Body: ans.body,
		Window: identifierTimeWindow{Start: obs.Window.Start, End: end},
	}
	r4PreparedRememberReading(t, obs, name, r4PreparedOwnReading{listener: true, own: own})
	body, err := decodeStrictJSON(ans.body)
	if err != nil {
		return
	}
	var walk func(path string, node any)
	walk = func(path string, node any) {
		switch v := node.(type) {
		case map[string]any:
			if v["session_id"] != nil && v["last_seen"] != nil {
				catalog := r4PreparedSourceCatalog{"native_sessions": {v}}
				r4PreparedRememberSource(obs, path+".last_seen", r4PreparedSource{Value: v["last_seen"], Source: catalog.identity("native_sessions", v) + ".last_seen"})
			}
			for member, value := range v {
				walk(path+"."+member, value)
			}
		case []any:
			for index, element := range v {
				walk(fmt.Sprintf("%s[%d]", path, index), element)
			}
		}
	}
	walk("answer:"+name+":$", body)
}

// r4PreparedListenerMachine is the ENVOY_MACHINE_ID the harness started l with, the last entry of
// its environment since exec keeps the last of a repeated name, "" for no listener.
func r4PreparedListenerMachine(l *nativeListenerProcess) string {
	if l == nil || l.Process == nil || l.Cmd == nil {
		return ""
	}
	machine := ""
	for _, entry := range l.Cmd.Env {
		if value, ok := strings.CutPrefix(entry, "ENVOY_MACHINE_ID="); ok {
			machine = value
		}
	}
	return machine
}

// r4PreparedListenerTimes is each member a native listener's answer reports a time or a run's
// count in: a session's updated_at and last_seen in epoch milliseconds (listenerwire.SessionInfo),
// the role claim watcher's last read on /healthz, its completed_at in RFC 3339 and its age in
// seconds (listenerwire.RoleClaimRepair), and the durable consumer's lag as its last info read gave
// it, which moves with the deliveries in flight when the read ran (listenerwire.DurableLag).
var r4PreparedListenerTimes = map[string]string{
	"updated_at": "epoch-ms", "last_seen": "epoch-ms", "completed_at": "rfc3339", "age_seconds": "age",
	"num_pending": "count", "num_ack_pending": "count",
}

// r4PreparedBindOwnReadings adds to cfg, which compares left with right, the bindings of each
// answer both sides kept an own reading for (r4PreparedRememberReading): a GET /healthz's commit,
// fleet commit and schema to its own process's start reading and each GitHub read's time to its
// answer's window (r4NativeHealthzConfig); a native listener's every time and count it reports
// (r4PreparedListenerTimes) inside its own answer's window, and its machine_id to its own
// listener's; and each revision of a live frame through its own bytes
// (r4PreparedLiveRevisionsConfig).
func r4PreparedBindOwnReadings(cfg *r4ComparisonConfig, left, right *r4Observation) {
	if cfg.AnswerConfigs == nil {
		cfg.AnswerConfigs = map[string]identifierComparisonConfig{}
	}
	for _, name := range slices.Sorted(maps.Keys(left.Answers)) {
		l, lok := r4PreparedReadingOf(left, name)
		r, rok := r4PreparedReadingOf(right, name)
		la, ra := left.Answers[name], right.Answers[name]
		switch {
		case !lok || !rok:
		case l.health != nil && r.health != nil:
			lw, rw := *left, *right
			lw.Window, rw.Window = la.Window, ra.Window
			r4NativeHealthzConfig(cfg, name, lw, rw, [2]dispatchHealthzSnapshot{*l.health, *r.health})
		case l.listener && r.listener:
			r4PreparedListenerTimesConfig(cfg, name, la, ra, [2]r4PreparedListenerOwn{l.own, r.own})
		case l.frame != nil && r.frame != nil:
			r4PreparedLiveRevisionsConfig(cfg, name, l.frame, r.frame)
		}
	}
}

// r4PreparedLiveRevisionsConfig binds, in cfg's comparison of the snapshot frames held whole as
// answer name, each revision the left frame carries through each side's own frame bytes, never by
// comparing the two hashes, whose inputs compare at their own paths under their own bindings: a
// whole field's is the native revision of its bytes less the subfields its kind leaves out, a list
// item's and a map entry's the revision of its bytes, and a count's the revision of its encoding
// (api/delivery_live_diff.go, encodeDeliveryLive), as identifierLiveRevisionBinding binds a clock
// field's. A revision one side alone carries differs as its path's absence.
func r4PreparedLiveRevisionsConfig(cfg *r4ComparisonConfig, name string, left, right *identifierLiveFrame) {
	var revs struct {
		Revs struct {
			Items  map[string]map[string]any            `json:"items"`
			Maps   map[string]map[string]any            `json:"maps"`
			Counts map[string]map[string]map[string]any `json:"counts"`
			Fields map[string]any                       `json:"fields"`
		} `json:"revs"`
	}
	if json.Unmarshal(left.Raw, &revs) != nil {
		return
	}
	answerCfg := cfg.AnswerConfigs[name]
	answerCfg.TimestampPaths = maps.Clone(answerCfg.TimestampPaths)
	if answerCfg.TimestampPaths == nil {
		answerCfg.TimestampPaths = map[string]identifierTimestampBinding{}
	}
	bind := func(path string, revision r4PreparedLiveRevision) {
		answerCfg.TimestampPaths[path] = identifierTimestampBinding{Derived: func(path string, lv, rv any, _ func(left, right any) error, res *identifierComparisonResult) {
			bound := true
			for _, side := range []struct {
				name  string
				value any
				frame *identifierLiveFrame
			}{{"left", lv, left}, {"right", rv, right}} {
				want, err := revision.of(side.frame)
				printed, _ := side.value.(string)
				if err == nil && printed != want {
					err = fmt.Errorf("revision %s is not %s, the native revision of its own frame's bytes", printed, want)
				}
				if err != nil {
					res.differ(path+" "+side.name+" "+err.Error(), identifierGeneratedFact("live-revision", path, side.name+" "+err.Error(), lv, rv))
					bound = false
				}
			}
			if bound {
				res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "live-revision",
					Source: "api/live_frames.go deliveryLiveRevision of each side's own frame bytes"})
			}
		}}
	}
	for field := range revs.Revs.Fields {
		bind("$.revs.fields."+field, r4PreparedLiveRevision{class: "fields", name: field})
	}
	for list, items := range revs.Revs.Items {
		for id := range items {
			bind("$.revs.items."+list+"."+id, r4PreparedLiveRevision{class: "items", name: list, key: id})
		}
	}
	for mapName, entries := range revs.Revs.Maps {
		for key := range entries {
			bind("$.revs.maps."+mapName+"."+key, r4PreparedLiveRevision{class: "maps", name: mapName, key: key})
		}
	}
	for countName, facets := range revs.Revs.Counts {
		for facet, values := range facets {
			for value := range values {
				bind("$.revs.counts."+countName+"."+facet+"."+value, r4PreparedLiveRevision{class: "counts", name: countName, key: facet, value: value})
			}
		}
	}
	cfg.AnswerConfigs[name] = answerCfg
}

// r4PreparedLiveRevision names one revision of a snapshot frame: its class (fields, items, maps or
// counts), the field it revises, and the item's id, the entry's key or the count's facet and value.
type r4PreparedLiveRevision struct {
	class, name, key, value string
}

// of is the revision frame's own body bytes give it (api/delivery_live_diff.go, encodeDeliveryLive):
// a whole field's revision less the subfields its kind leaves out (identifierLiveRevisedFields), an
// item's or an entry's revision of its bytes, an item found by its id as deliveryLiveItemID reads
// it, and a count's revision of its decimal encoding.
func (r r4PreparedLiveRevision) of(frame *identifierLiveFrame) (string, error) {
	var snapshot struct {
		Body map[string]json.RawMessage `json:"body"`
	}
	if err := json.Unmarshal(frame.Raw, &snapshot); err != nil {
		return "", fmt.Errorf("the frame does not decode: %w", err)
	}
	value, ok := snapshot.Body[r.name]
	if !ok {
		return "", fmt.Errorf("the frame's body holds no %s", r.name)
	}
	switch r.class {
	case "fields":
		return identifierLiveRevisionWithout(value, identifierLiveRevisedFields[frame.View.Kind][r.name])
	case "items":
		var items []json.RawMessage
		if err := json.Unmarshal(value, &items); err != nil {
			return "", fmt.Errorf("the body's %s is no list: %w", r.name, err)
		}
		for _, item := range items {
			var keyed struct {
				ID json.RawMessage `json:"id"`
			}
			if json.Unmarshal(item, &keyed) != nil {
				continue
			}
			id := string(keyed.ID)
			var text string
			if json.Unmarshal(keyed.ID, &text) == nil {
				id = text
			}
			if id == r.key {
				return identifierLiveRevision(item), nil
			}
		}
		return "", fmt.Errorf("the body's %s holds no item %s", r.name, r.key)
	case "maps":
		var entries map[string]json.RawMessage
		if err := json.Unmarshal(value, &entries); err != nil {
			return "", fmt.Errorf("the body's %s is no map: %w", r.name, err)
		}
		entry, ok := entries[r.key]
		if !ok {
			return "", fmt.Errorf("the body's %s holds no entry %s", r.name, r.key)
		}
		return identifierLiveRevision(entry), nil
	}
	var facets map[string]map[string]int
	if err := json.Unmarshal(value, &facets); err != nil {
		return "", fmt.Errorf("the body's %s is no counts: %w", r.name, err)
	}
	count, ok := facets[r.key][r.value]
	if !ok {
		return "", fmt.Errorf("the body's %s holds no count %s.%s", r.name, r.key, r.value)
	}
	return identifierLiveRevision(strconv.AppendInt(nil, int64(count), 10)), nil
}

// r4PreparedListenerTimesConfig binds, in cfg's comparison of the native listener answers named
// name, each value the left answer reports at a member r4PreparedListenerTimes names: an RFC 3339
// time and an epoch-millisecond time each inside its own answer's window, an age each no longer
// than its own window, and a lag count each a whole number. Where own names both sides' machine
// ids, a machine_id binds to its own side's; where it names both sides' stream identities, a
// stream_id to its own side's; and where it names both sides' consumer starts, a consumer_start to
// one its own stream allowed. Any other member compares as it stands.
func r4PreparedListenerTimesConfig(cfg *r4ComparisonConfig, name string, la, ra identifierObservedAnswer, own [2]r4PreparedListenerOwn) {
	body, err := decodeStrictJSON(la.Body)
	if err != nil {
		return
	}
	answerCfg := cfg.AnswerConfigs[name]
	answerCfg.TimestampPaths = maps.Clone(answerCfg.TimestampPaths)
	if answerCfg.TimestampPaths == nil {
		answerCfg.TimestampPaths = map[string]identifierTimestampBinding{}
	}
	number := func(v any) (float64, bool) {
		n, ok := v.(json.Number)
		if !ok {
			return 0, false
		}
		f, err := n.Float64()
		return f, err == nil
	}
	inside := func(kind string, v any, win identifierTimeWindow) bool {
		f, ok := number(v)
		switch {
		case !ok:
			return false
		case kind == "epoch-ms":
			at := time.UnixMilli(int64(f))
			return !at.Before(win.Start.Truncate(time.Millisecond)) && !at.After(win.End)
		case kind == "count":
			return f >= 0 && f == float64(int64(f))
		}
		return f >= 0 && f <= win.End.Sub(win.Start).Seconds()
	}
	var walk func(path string, node any)
	walk = func(path string, node any) {
		switch v := node.(type) {
		case map[string]any:
			for member, value := range v {
				kind := r4PreparedListenerTimes[member]
				switch {
				case member == "machine_id" && own[0].machine != "" && own[1].machine != "":
					answerCfg.TimestampPaths[path+"."+member] = r4PreparedOwnValueBinding("ENVOY_MACHINE_ID", own[0].machine, own[1].machine)
				case member == "stream_id" && own[0].stream != "" && own[1].stream != "":
					answerCfg.TimestampPaths[path+"."+member] = r4PreparedOwnValueBinding("notification stream identity", own[0].stream, own[1].stream)
				case member == "consumer_start" && own[0].starts[1] > 0 && own[1].starts[1] > 0:
					answerCfg.TimestampPaths[path+"."+member] = identifierTimestampBinding{Derived: func(path string, l, r any, _ func(left, right any) error, res *identifierComparisonResult) {
						within := func(v any, starts [2]int64) bool {
							n, ok := v.(json.Number)
							start, err := n.Int64()
							return ok && err == nil && start >= starts[0] && start <= starts[1]
						}
						if within(l, own[0].starts) && within(r, own[1].starts) {
							res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "run-scoped", Source: "a start its own stream allowed while it registered"})
							return
						}
						res.differ(path+" is not a start its own stream allowed while it registered", identifierGeneratedFact("run-scoped", path, "consumer_start outside its own stream's sequences while it registered", l, r))
					}}
				case kind == "rfc3339" && value != nil:
					answerCfg.TimestampPaths[path+"."+member] = identifierTimestampBinding{SourceColumn: "the listener's own clock inside its answer's window"}
				case (kind == "epoch-ms" || kind == "age" || kind == "count") && value != nil:
					answerCfg.TimestampPaths[path+"."+member] = identifierTimestampBinding{Derived: func(path string, l, r any, _ func(left, right any) error, res *identifierComparisonResult) {
						if inside(kind, l, la.Window) && inside(kind, r, ra.Window) {
							res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "run-scoped", Source: "the listener's " + kind + " read inside its own answer's window"})
							return
						}
						res.differ(path+" is not a listener "+kind+" read inside its own answer's window", identifierGeneratedFact("run-scoped", path, "listener "+kind+" outside its own answer's window", l, r))
					}}
				default:
					walk(path+"."+member, value)
				}
			}
		case []any:
			for index, element := range v {
				walk(fmt.Sprintf("%s[%d]", path, index), element)
			}
		}
	}
	walk("$", body)
	cfg.AnswerConfigs[name] = answerCfg
}

// r4PreparedOwnValueBinding binds a listener answer's member that must be what its own side's
// listener names as what: left on the left, right on the right.
func r4PreparedOwnValueBinding(what, left, right string) identifierTimestampBinding {
	return identifierTimestampBinding{Derived: func(path string, l, r any, _ func(left, right any) error, res *identifierComparisonResult) {
		if l == left && r == right {
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "stack-own", Source: "each side's listener's " + what})
			return
		}
		res.differ(path+" is not its own listener's "+what, identifierGeneratedFact("stack-own", path, "value is not its own listener's "+what, l, r))
	}}
}

// r4PreparedObserveRows adds each row query answers, one row_to_json text each, to obs as table,
// keyed by keyColumns' values, and answers the decoded rows.
func r4PreparedObserveRows(t *testing.T, obs *r4Observation, table string, keyColumns []string, s *r4PreparedStack, query string, args ...any) []map[string]any {
	t.Helper()
	rows, err := s.Pool.Query(context.Background(), query, args...)
	if err != nil {
		t.Fatalf("%s read %s: %v", s.Role, table, err)
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			t.Fatalf("%s scan %s: %v", s.Role, table, err)
		}
		decoded, err := decodeStrictJSON([]byte(raw))
		if err != nil {
			t.Fatalf("%s decode %s row: %v", s.Role, table, err)
		}
		columns := decoded.(map[string]any)
		parts := make([]string, len(keyColumns))
		for index, column := range keyColumns {
			parts[index] = fmt.Sprintf("%s=%v", column, columns[column])
		}
		r4PreparedObserveRow(obs, table, strings.Join(parts, ","), columns)
		out = append(out, columns)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("%s rows %s: %v", s.Role, table, err)
	}
	r4PreparedObserveSources(t, obs, s)
	return out
}

// r4PreparedPermitCopies permits, at every answer and table location of obs that holds exactly
// value, H to hold value with its lone CRs written as LF: the copies of one newly prepared value.
// A copy in a row an answer's window changed (r4ObserveWindow) is permitted at that row of that
// answer's window alone (r4PreparedWindowLocation), so it covers no other window's row.
func r4PreparedPermitCopies(rule string, obs *r4Observation, value string) []r4PermittedTransform {
	if !r4PreparedHoldsLoneCR(value) {
		return nil
	}
	var out []r4PermittedTransform
	var walk func(path string, node any, found func(path string))
	walk = func(path string, node any, found func(path string)) {
		switch v := node.(type) {
		case string:
			if v == value {
				found(path)
			}
		case map[string]any:
			for key, member := range v {
				walk(path+"."+key, member, found)
			}
		case []any:
			for index, element := range v {
				walk(fmt.Sprintf("%s[%d]", path, index), element, found)
			}
		}
	}
	walkRows := func(tables map[string][]r4TableRow, location func(table, key, path string) r4Location) {
		for table, rows := range tables {
			for _, row := range rows {
				for column, member := range row.Columns {
					walk(column, member, func(path string) {
						out = append(out, r4PreparedLineFeedsAt(rule, location(table, row.Key, path)))
					})
				}
			}
		}
	}
	for name, answer := range obs.Answers {
		if decoded, err := decodeStrictJSON(answer.Body); err == nil {
			walk("$", decoded, func(path string) {
				out = append(out, r4PreparedLineFeedsAt(rule, r4JSONLocation(name, path)))
			})
		}
		if answer.RequestEffects != nil {
			walkRows(answer.RequestEffects.Tables, func(table, key, path string) r4Location {
				return r4PreparedWindowLocation(name, table, key, path)
			})
		}
	}
	walkRows(obs.Tables, r4TableLocation)
	return out
}

// r4PreparedWithoutStoredImages is permits less each permission at a window row's image from
// before the window (before.<column>) of a row of tables that a seeder or B stored and H reads as
// it was stored: H's image there is B's own value, which H did not write.
func r4PreparedWithoutStoredImages(permits []r4PermittedTransform, tables ...string) []r4PermittedTransform {
	return slices.DeleteFunc(permits, func(permit r4PermittedTransform) bool {
		location := permit.Location
		return location.Kind == r4LocTableColumn && location.Answer != "" && slices.Contains(tables, location.Table) &&
			strings.HasPrefix(location.Column, "before.")
	})
}

// r4PreparedWindowLocation is the column (a path below a row image, before.<column> or
// after.<column>) of the row keyed key of table that answer's window changed: a table location
// scoped to that one answer's window rows.
func r4PreparedWindowLocation(answer, table, key, path string) r4Location {
	location := r4TableLocation(table, key, path)
	location.Answer = answer
	return location
}

// r4WindowCopy is one column of a row that an answer's window changed on a comparison's left side
// (r4ObserveWindow): value is the row's after image at path, a column or a member of one.
type r4WindowCopy struct {
	answer, table, key, path string
	value                    any
}

// location is the copy's place in its answer's window rows alone (r4PreparedWindowLocation).
func (c r4WindowCopy) location() r4Location {
	return r4PreparedWindowLocation(c.answer, c.table, c.key, "after."+c.path)
}

// r4WindowCopies is each column at one of paths of each row of tables that a window of left
// changed, where right's window of the same answer was examined too
// (identifierRequestEffectsObserved): a permission at a row no comparison reads fails the case as
// absent on both sides. A case that permits H's change to a value permits each copy of it here.
func r4WindowCopies(left, right r4Observation, tables []string, paths ...string) []r4WindowCopy {
	var out []r4WindowCopy
	for _, name := range sortedMapKeys(left.Answers, nil) {
		effects := left.Answers[name].RequestEffects
		if !identifierRequestEffectsObserved(effects) || !identifierRequestEffectsObserved(right.Answers[name].RequestEffects) {
			continue
		}
		for _, table := range tables {
			for _, row := range effects.Tables[table] {
				for _, path := range paths {
					if value, ok := identifierJSONAt(row.Columns["after"], "$."+path); ok {
						out = append(out, r4WindowCopy{answer: name, table: table, key: row.Key, path: path, value: value})
					}
				}
			}
		}
	}
	return out
}

// r4PermitStoredErrors permits, in cfg, H's copy of answer's error that a keyed write stored in
// answer's window (a request_keys row) wherever transform reaches B's copy, as the case permits the
// answer's own error: the decoded error is transform of B's, and so is the error in the stored
// bytes, whose rest compares under the comparison's bound ids and times (r4TablePermission.Member).
func r4PermitStoredErrors(cfg *r4ComparisonConfig, left, right r4Observation, answer, ruleID string, transform func(bVal string) (string, error)) {
	for _, c := range r4WindowCopies(left, right, []string{"request_keys"}, "response.json.error") {
		value, _ := c.value.(string)
		if _, err := transform(value); c.answer != answer || err != nil {
			continue
		}
		raw := c
		raw.path = "response.raw"
		cfg.TablePermissions = append(cfg.TablePermissions,
			r4TablePermission{RuleID: ruleID, Location: c.location(), Check: r4NativeExactStringPerm(ruleID, "", transform).Check},
			r4TablePermission{RuleID: ruleID, Location: raw.location(), Member: "error", Check: r4NativeExactStringPerm(ruleID, "", transform).Check},
		)
	}
}

// r4PermitStoredAnswerBytes permits, in cfg, the bytes of each answer a keyed write stored in a
// window both sides observed (a request_keys row's response.raw) whose decoded answer holds value at
// path, a copy of a prepared value the case permits (r4PreparedPermitCopies): H's string at path must
// be B's with its lone CRs written as LF, and the rest of the bytes compare under the comparison's
// bound ids and times (r4TablePermission.Member).
func r4PermitStoredAnswerBytes(cfg *r4ComparisonConfig, left, right r4Observation, ruleID, path, value string) {
	if !r4PreparedHoldsLoneCR(value) {
		return
	}
	transform := r4FixedTransform(r4PermittedTransform{RuleID: ruleID, Kind: r4TransformLoneCRToLF})
	for _, c := range r4WindowCopies(left, right, []string{"request_keys"}, "response.json."+path) {
		if stored, _ := c.value.(string); stored != value {
			continue
		}
		c.path = "response.raw"
		cfg.TablePermissions = append(cfg.TablePermissions, r4TablePermission{
			RuleID: ruleID, Location: c.location(), Member: path, Check: r4NativeExactStringPerm(ruleID, "", transform).Check,
		})
	}
}

// r4EventPayloadError is where an event an outbox notification publishes (outbox/publisher.go
// envelope) carries a stored error: a delivery receipt's (api/message_delivery.go
// messageDeliveryReceipt) and architecture.sync_failed's (architecture/importer.go recordFailure).
const r4EventPayloadError = "$.payload.error"

// r4EventPayloadTitle is where a delivery receipt an outbox notification publishes carries the
// session's title, which H writes with its lone CRs as LF (api/message_delivery.go
// messageDeliveryReceipt).
const r4EventPayloadTitle = "$.payload.title"

// r4AddEffectCopies adds to cfg, for each answer whose window copies one of sources names, the
// effect-call permissions of the calls that answer's window made whose JSON text carries that
// stored text at one of members, each a JSON path in the text (r4EffectCopiesOf). A count of such
// calls that differs between the sides fails t, naming the answer, and adds none of that answer's.
func r4AddEffectCopies(t *testing.T, cfg *r4ComparisonConfig, left, right r4Observation, sources []r4EffectCopySource, members ...string) {
	t.Helper()
	byAnswer := map[string][]r4EffectCopySource{}
	for _, source := range sources {
		byAnswer[source.Stored.Answer] = append(byAnswer[source.Stored.Answer], source)
	}
	for _, answer := range slices.Sorted(maps.Keys(byAnswer)) {
		if answer == "" {
			continue
		}
		copies, err := r4EffectCopiesOf(left, right, answer, byAnswer[answer], members...)
		if err != nil {
			t.Errorf("effect-call copies of answer %s: %v", answer, err)
			continue
		}
		cfg.EffectCopies = append(cfg.EffectCopies, copies...)
	}
}

// r4PermitSources is each window-scoped permit of permits as the source of its stored text's copies
// (r4AddEffectCopies), under the permit's own kind and slot.
func r4PermitSources(permits []r4PermittedTransform) []r4EffectCopySource {
	var sources []r4EffectCopySource
	for _, permit := range permits {
		if permit.Location.Kind == r4LocTableColumn && permit.Location.Answer != "" {
			sources = append(sources, r4EffectCopySource{RuleID: permit.RuleID, Stored: permit.Location, Transform: r4FixedTransform(permit)})
		}
	}
	return sources
}

// r4FixedTransform is the value an approved fixed transform makes of a B value (computeR4Expected).
func r4FixedTransform(transform r4PermittedTransform) func(bVal string) (string, error) {
	return func(bVal string) (string, error) { return computeR4Expected(transform, bVal) }
}

// r4BindWindows adds to cfg, which compares left with right, what each window both sides' answers
// of one name hold (r4ObserveWindow) needs bound from each side's own capture: the clock rule's
// binding of each time the window copied from an older row of its side's database
// (identifierRequestEffectDelta.SourceTimes), found before the window as the row that holds it
// was, its row named on the right as the binder pairs the left's name (r4BoundSource), and the ids
// each side drew on its own (r4BindDraws), each wake draw that would not bind a difference of cfg's
// (r4ComparisonConfig.DrawFaults).
func r4BindWindows(cfg *r4ComparisonConfig, left, right r4Observation) {
	if cfg.IDBinder == nil {
		cfg.IDBinder = newIdentifierIDBinder()
	}
	cfg.AnswerConfigs = maps.Clone(cfg.AnswerConfigs)
	if cfg.AnswerConfigs == nil {
		cfg.AnswerConfigs = map[string]identifierComparisonConfig{}
	}
	for _, name := range sortedMapKeys(left.Answers, nil) {
		l, r := left.Answers[name].RequestEffects, right.Answers[name].RequestEffects
		if !identifierRequestEffectsObserved(l) || !identifierRequestEffectsObserved(r) {
			continue
		}
		answer := cfg.AnswerConfigs[name]
		binder := answer.IDBinder
		if binder == nil {
			binder = cfg.IDBinder
		}
		answer.TimestampPaths = maps.Clone(answer.TimestampPaths)
		if answer.TimestampPaths == nil {
			answer.TimestampPaths = map[string]identifierTimestampBinding{}
		}
		for source, lt := range l.SourceTimes {
			if rt, ok := r.SourceTimes[r4BoundSource(binder, source)]; ok {
				column, _, _ := strings.Cut(source, "[")
				answer.TimestampPaths["source:"+source] = identifierTimestampBinding{SourceColumn: column, LeftExpected: lt, RightExpected: rt, Preexisting: true}
			}
		}
		cfg.AnswerConfigs[name] = answer
		for _, fault := range r4BindDraws(binder, l, r) {
			fault.Answer = name
			cfg.DrawFaults = append(cfg.DrawFaults, fault)
		}
	}
}

// r4BindDraws binds, in binder, the ids each side drew on its own in one window, as each side's
// own capture holds them: each wake report the listener published, whose dedupe_key (its
// Nats-Msg-Id) and envelope event_id, source_event_id and trace_id the listener draws for each
// report (cmd/listener/wake.go), and the event_id, source_event_id and trace_id of each direct
// send's envelope (contracts.AgentSendEnvelope) whose event_id no delivery row of the window holds,
// each paired with the other side's of its kind in their order on one subject, a wake on
// identifierSharedWakeSubject in its order among the reports of its own identity there
// (identifierNotificationPairKey, as its notification pairs); and the envelope_id of a delivery
// attempt both windows wrote once, which no row pairing binds, after which the comparison binds
// the draws of the envelope it names (bindEnvelopeDraws). A pair that does not bind leaves its
// values to the comparison, which records them, but a wake draw the binder refuses, one already
// bound to another report's draw, which it answers as a fault.
func r4BindDraws(binder *identifierIDBinder, l, r *identifierRequestEffectDelta) []r4DrawFault {
	type drawn struct{ kind, at string }
	// A send's dedupe key is agent.<session>.<idempotency key> (contracts.AgentSendDedupeKey), which
	// names the message it delivers rather than a draw, so it binds through that message's id.
	members := map[string][]string{
		"wake": {"dedupe_key", "event_id", "source_event_id", "trace_id"},
		"send": {"event_id", "source_event_id", "trace_id"},
	}
	draws := func(d *identifierRequestEffectDelta, left bool) map[drawn][]map[string]any {
		// An attempt the session answered before its send settled keeps no envelope_id
		// (settleDeliveryAttempt), so its send's envelope binds here or not at all.
		held := map[string]bool{}
		for _, table := range []string{"comment_deliveries", "message_deliveries"} {
			for _, row := range d.Tables[table] {
				after, _ := row.Columns["after"].(map[string]any)
				if envelope, _ := after["envelope_id"].(string); envelope != "" {
					held[envelope] = true
				}
			}
		}
		out := map[drawn][]map[string]any{}
		for _, call := range d.Calls["nats"] {
			data, _ := call["data"].(map[string]any)
			envelope, _ := data["json"].(map[string]any)
			subject, _ := call["subject"].(string)
			key, _ := envelope["dedupe_key"].(string)
			event, _ := envelope["event_id"].(string)
			switch {
			case identifierSweptRoleWakeKey(key):
				// The kept-role sweep's own report, which no request makes, pairs with nothing
				// (setAsideSweptRoleWakes), so a request's report of the same role pairs alone.
			case strings.HasPrefix(key, "legion.wake."):
				at := subject
				if subject == identifierSharedWakeSubject {
					at = identifierNotificationPairKey(call, left, binder)
				}
				out[drawn{"wake", at}] = append(out[drawn{"wake", at}], envelope)
			case strings.HasPrefix(key, "agent.") && !held[event]:
				out[drawn{"send", subject}] = append(out[drawn{"send", subject}], envelope)
			}
		}
		return out
	}
	lDraws, rDraws := draws(l, true), draws(r, false)
	var faults []r4DrawFault
	for _, at := range slices.SortedFunc(maps.Keys(lDraws), func(a, b drawn) int {
		return cmp.Or(strings.Compare(a.kind, b.kind), strings.Compare(a.at, b.at))
	}) {
		ls, rs := lDraws[at], rDraws[at]
		if len(rs) != len(ls) {
			continue
		}
		for i := range ls {
			for _, member := range members[at.kind] {
				lv, _ := ls[i][member].(string)
				rv, _ := rs[i][member].(string)
				if lv == "" || rv == "" || lv == rv {
					continue
				}
				if err := binder.BindPair(lv, rv, "listener "+at.kind+" "+member); err != nil && at.kind == "wake" {
					faults = append(faults, r4DrawFault{Member: member, Left: lv, Right: rv, Reason: err.Error()})
				}
			}
		}
	}
	// envelopes is, by attempt, the envelope_id of each delivery row of table the window left
	// holding one, "" where two rows share the attempt and so name no one envelope.
	envelopes := func(d *identifierRequestEffectDelta, table string) map[string]string {
		out := map[string]string{}
		for _, row := range d.Tables[table] {
			after, _ := row.Columns["after"].(map[string]any)
			envelope, _ := after["envelope_id"].(string)
			if envelope == "" {
				continue
			}
			attempt := fmt.Sprint(after["attempt"])
			if _, seen := out[attempt]; seen {
				envelope = ""
			}
			out[attempt] = envelope
		}
		return out
	}
	for _, table := range []string{"comment_deliveries", "message_deliveries"} {
		rEnvelopes := envelopes(r, table)
		for attempt, lv := range envelopes(l, table) {
			if rv := rEnvelopes[attempt]; lv != "" && rv != "" && lv != rv {
				_ = binder.BindPair(lv, rv, table+".envelope_id")
			}
		}
	}
	return faults
}

// r4PreparedObserveRequestKey adds idempotency key key's request_keys row to obs as table under
// rowKey, with its stored answer decoded from its bytes so the comparator reads it member by
// member, and answers whether the row exists.
func r4PreparedObserveRequestKey(t *testing.T, obs *r4Observation, table, rowKey string, s *r4PreparedStack, key string) bool {
	t.Helper()
	var raw string
	err := s.Pool.QueryRow(context.Background(), `
		select row_to_json(r)::text from (
			select login, request_digest, method, path, attempt, status, headers, recovery,
				convert_from(response, 'UTF8')::jsonb as response, committed_at, leased_at
			from request_keys where idempotency_key = $1
		) r`, key).Scan(&raw)
	if err != nil {
		return false
	}
	decoded, err := decodeStrictJSON([]byte(raw))
	if err != nil {
		t.Fatalf("%s decode request key row: %v", s.Role, err)
	}
	r4PreparedObserveRow(obs, table, rowKey, decoded.(map[string]any))
	return true
}

// r4PreparedDecodeMember is the top-level member name of a JSON object body, nil when the body is
// no object or lacks it.
func r4PreparedDecodeMember(body []byte, name string) any {
	decoded, err := decodeStrictJSON(body)
	if err != nil {
		return nil
	}
	object, _ := decoded.(map[string]any)
	return object[name]
}

// r4PreparedJSONHoldsLoneCR reports whether any string a JSON body decodes to holds a lone CR.
func r4PreparedJSONHoldsLoneCR(body []byte) bool {
	decoded, err := decodeStrictJSON(body)
	if err != nil {
		return r4PreparedHoldsLoneCR(string(body))
	}
	var holds func(value any) bool
	holds = func(value any) bool {
		switch v := value.(type) {
		case string:
			return r4PreparedHoldsLoneCR(v)
		case map[string]any:
			for key, member := range v {
				if r4PreparedHoldsLoneCR(key) || holds(member) {
					return true
				}
			}
		case []any:
			for _, element := range v {
				if holds(element) {
					return true
				}
			}
		}
		return false
	}
	return holds(decoded)
}

// r4PreparedCompare runs the core's complete comparison of one case: W to wBase under the
// compatibility list alone, where W ran, and b to h under the case's permitted R4 transformations
// alone. wBase is b when W ran the same operations as B, or the part of b that matches W's. Each
// log stream's line time is bound to its observation's window. Production mode runs no B (b nil):
// there W is compared with h under the list and the case's R4 permissions at once
// (r4WToHeadConfig), and wBase is unused. Either comparison of W asks the compatibility list for
// the case (r4WToBForCase).
func r4PreparedCompare(t *testing.T, caseID string, w, wBase, b, h *r4Observation, wToB, bToH r4ComparisonConfig) {
	t.Helper()
	identifierInventoryLabel(t, caseID)
	end := time.Now()
	for _, obs := range []*r4Observation{w, wBase, b, h} {
		if obs != nil && obs.Window.End.IsZero() {
			obs.Window.End = end
		}
	}
	wToB = r4WToBForCase(caseID, wToB)
	if b == nil {
		cfg := r4WToHeadConfig(wToB, bToH)
		if w != nil {
			if err := r4PreparedBindObservations(&cfg, w, h); err != nil {
				t.Errorf("%s: W-to-%s generated identities do not pair one to one: %v", caseID, h.Role, err)
			}
		}
		c := r4CompareWithHead(w, nil, *h, r4ComparisonConfig{}, cfg)
		if c.WToHead != nil {
			for _, binding := range c.WToHead.Bindings {
				t.Logf("r4-binding case=%s comparison=W-to-%s path=%s kind=%s source=%s", caseID, h.Role, binding.Path, binding.Kind, binding.Source)
			}
		}
		c.log(t, caseID)
		for _, failure := range c.failures(caseID) {
			t.Error(failure)
		}
		return
	}
	if err := r4PreparedBindObservations(&bToH, b, h); err != nil {
		t.Errorf("%s: B-to-H generated identities do not pair one to one: %v", caseID, err)
	}
	result := r4TripleComparisonResult{BToH: compareR4BToH(*b, *h, bToH)}
	for _, binding := range result.BToH.Bindings {
		t.Logf("r4-binding case=%s path=%s kind=%s source=%s", caseID, binding.Path, binding.Kind, binding.Source)
	}
	if w != nil {
		if wBase == nil {
			wBase = b
		}
		if err := r4PreparedBindObservations(&wToB, w, wBase); err != nil {
			t.Errorf("%s: W-to-B generated identities do not pair one to one: %v", caseID, err)
		}
		wb := compareR4WToB(*w, *wBase, wToB)
		result.WToB = &wb
		result.WObserved = true
		result.CompatList = wb.CompatList
		for _, binding := range wb.Bindings {
			t.Logf("r4-binding case=%s comparison=W-to-B path=%s kind=%s source=%s", caseID, binding.Path, binding.Kind, binding.Source)
		}
	}
	logR4ComparisonSummary(t, caseID, result)
	if !result.BToH.Equal {
		t.Errorf("%s: B-to-H comparison failed:\n  %s", caseID, strings.Join(result.BToH.Differences, "\n  "))
	}
	if result.WToB != nil && !result.WToB.Equal {
		t.Errorf("%s: W-to-B comparison failed, and compatibility list %s names no such difference:\n  %s",
			caseID, result.CompatList, strings.Join(result.WToB.Differences, "\n  "))
	}
}

// r4PreparedCompareFor compares a case's observations as h's mode asks: in the rehearsal, which
// runs no W, B with the head holding B's bytes (r4PreparedCompareRaw), and otherwise as
// r4PreparedCompare does.
func r4PreparedCompareFor(t *testing.T, h *identifierRefusalsHarness, caseID string, w, wBase, b, head *r4Observation, wToB, bToH r4ComparisonConfig) {
	t.Helper()
	if r4ExpectsRaw(h) {
		r4PreparedCompareRaw(t, caseID, b, head, bToH)
		return
	}
	r4PreparedCompare(t, caseID, w, wBase, b, head, wToB, bToH)
}

// r4PreparedCompareWitnessedFor is r4PreparedCompareWitnessed as h's mode asks: in the rehearsal,
// B with the head holding B's bytes under the values both derive from a witnessed operation bound
// (identifierDerivedConfig, r4PreparedCompareRaw).
func r4PreparedCompareWitnessedFor(t *testing.T, h *identifierRefusalsHarness, caseID string, w, wBase, b, head *r4Observation, wToB, bToH r4ComparisonConfig) {
	t.Helper()
	if r4ExpectsRaw(h) {
		if b != nil {
			identifierDerivedConfig(t, &bToH, b, head)
		}
		r4PreparedCompareRaw(t, caseID, b, head, bToH)
		return
	}
	r4PreparedCompareWitnessed(t, caseID, w, wBase, b, head, wToB, bToH)
}

// r4PreparedCompareRaw compares the rehearsal head's observation with B's under bToH's bindings
// and none of its R4 permissions (compareR4Raw): each difference is a kept protection.
func r4PreparedCompareRaw(t *testing.T, caseID string, b, head *r4Observation, bToH r4ComparisonConfig) {
	t.Helper()
	identifierInventoryLabel(t, caseID)
	if b == nil {
		t.Fatalf("%s: the rehearsal compares the head with B, and B was not observed", caseID)
	}
	end := time.Now()
	for _, obs := range []*r4Observation{b, head} {
		if obs.Window.End.IsZero() {
			obs.Window.End = end
		}
	}
	if err := r4PreparedBindObservations(&bToH, b, head); err != nil {
		t.Errorf("%s: B-to-%s generated identities do not pair one to one: %v", caseID, head.Role, err)
	}
	result := compareR4Raw(*b, *head, bToH)
	for _, binding := range result.Bindings {
		t.Logf("r4-binding case=%s comparison=B-to-%s path=%s kind=%s source=%s", caseID, head.Role, binding.Path, binding.Kind, binding.Source)
	}
	logR4ComparisonSummary(t, caseID, r4TripleComparisonResult{BToH: result})
	if !result.Equal {
		t.Errorf("%s: B-to-%s raw comparison failed:\n  %s", caseID, head.Role, strings.Join(result.Differences, "\n  "))
	}
}

// r4PreparedRole names one program of the comparison: W, B, H or production's P.
type r4PreparedRole struct {
	Name  string
	Input identifierRoleInput
}

// r4PreparedRoles are the programs a producer case runs on: W, B and H in complete mode, and in
// production mode W and P, with no B.
type r4PreparedRoles struct {
	Warning *r4PreparedRole
	Base    *r4PreparedRole
	Head    r4PreparedRole
}

// r4PreparedRolesOf is the programs a case of h runs: W, B and H in complete mode, W and P in
// production mode, and B and the rehearsal head, with no W, in the rehearsal.
func r4PreparedRolesOf(h *identifierRefusalsHarness) r4PreparedRoles {
	roles := r4PreparedRoles{Head: r4PreparedRole{Name: h.Inputs.Head.Role, Input: h.Inputs.Head}}
	if identifierRunsWarning(h) {
		roles.Warning = &r4PreparedRole{Name: "W", Input: h.Inputs.Warning}
	}
	if identifierRunsBase(h) {
		roles.Base = &r4PreparedRole{Name: "B", Input: h.Inputs.Base}
	}
	return roles
}

// r4PreparedStackOptions is what one case's processes need beyond Dispatch itself.
type r4PreparedStackOptions struct {
	DatabaseURL string
	// GitHubURL is the loopback GitHub stand-in the process's App calls reach through the case's
	// one front before it (r4CaseGitHubFront); empty configures no App.
	GitHubURL string
	// Listener starts a native listener of the role's own build in front of the process.
	Listener bool
	// Env adds or overrides the process's settings.
	Env map[string]string
	// Peer, when set, makes the process a second one beside Peer's: the same database, NATS and
	// listener, with Peer's settings unless Env overrides them.
	Peer *r4PreparedStack
	// Label tells the processes of one role apart in names and logs.
	Label string
	// NoNATS boots this Dispatch process with NATS disabled, so its outbox leaves every event it
	// appends unpublished; the listener and any peer keep the stack's NATS.
	NoNATS bool
	// Background names the idle duties (identifierIdleDuties) whose passes the case drives itself,
	// whose leases the stack leaves free; Env sets their schedule. A peer shares its peer's leases,
	// so it drives its peer's unless it names its own.
	Background []string
}

// r4PreparedStack is one Dispatch process of a case with its database, NATS and, where asked, its
// native listener. It embeds the core harness's role stack, so a case drives it with the same
// credentials, request sender and seeds.
type r4PreparedStack struct {
	*identifierRoleStack
	Store       *store.Store
	ListenerURL string
	// Hook sits between Dispatch and the listener so a case can hold or answer one of
	// Dispatch's listener reads itself; it forwards everything else.
	Hook    *r4PreparedHookProxy
	env     map[string]string
	noNATS  bool
	harness *identifierRefusalsHarness
	// releaseNoNATS ends the publication hold (r4HoldEffects) of a stack started without NATS.
	releaseNoNATS func()
	// gitHubStandIn is the case's GitHub stand-in, which the case's one GitHub front forwards to
	// (r4CaseGitHubFront); a peer calls its peer's. leaveGitHub ends the stack's turn on that front.
	gitHubStandIn string
	leaveGitHub   func()
	// background is the idle duties whose leases the stack leaves free (r4PreparedStackOptions).
	background []string
	// started is when r4PreparedStart began the stack whose database this stack serves: its own, or
	// its peer's.
	started time.Time
}

// r4PreparedHookProxy forwards each request to the listener unless its hook answers it. A hook
// that blocks holds that one read, which is how a case pins an ordering without sleeping.
type r4PreparedHookProxy struct {
	server *httptest.Server
	mu     sync.Mutex
	hook   func(w http.ResponseWriter, r *http.Request) bool
}

func r4PreparedStartHookProxy(t *testing.T, target string) *r4PreparedHookProxy {
	t.Helper()
	parsed, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	forward := httputil.NewSingleHostReverseProxy(parsed)
	proxy := &r4PreparedHookProxy{}
	proxy.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxy.mu.Lock()
		hook := proxy.hook
		proxy.mu.Unlock()
		if hook != nil && hook(w, r) {
			return
		}
		forward.ServeHTTP(w, r)
	}))
	t.Cleanup(proxy.server.Close)
	return proxy
}

func (p *r4PreparedHookProxy) Set(hook func(w http.ResponseWriter, r *http.Request) bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.hook = hook
}

func r4PreparedStart(t *testing.T, h *identifierRefusalsHarness, role r4PreparedRole, opts r4PreparedStackOptions) *r4PreparedStack {
	t.Helper()
	t0 := time.Now()
	label := role.Name
	if opts.Label != "" {
		label = role.Name + "-" + opts.Label
	}
	stack := &r4PreparedStack{harness: h, noNATS: opts.NoNATS, gitHubStandIn: opts.GitHubURL, started: t0}
	var (
		databaseURL string
		natsServer  *testnats.Server
		natsURL     string
		listener    *nativeListenerProcess
		proxy       *identifierListenerProxy
		brokerFront *identifierBrokerFront
	)
	if peer := opts.Peer; peer != nil {
		stack.Store = peer.Store
		databaseURL = peer.DatabaseURL
		natsServer, natsURL = peer.NATSServer, peer.NATSURL
		listener, proxy = peer.Listener, peer.Probes.ListenerProxy
		stack.ListenerURL = peer.ListenerURL
		stack.Hook = peer.Hook
		brokerFront = peer.Probes.BrokerFront
		if stack.gitHubStandIn == "" {
			stack.gitHubStandIn = peer.gitHubStandIn
		}
		stack.started = peer.started
	} else {
		if opts.DatabaseURL != "" {
			databaseURL = opts.DatabaseURL
		} else if role.Name == "W" {
			databaseURL = storetest.Empty(t)
		} else {
			stack.Store = storetest.Open(t)
			databaseURL = stack.Store.Pool.Config().ConnString()
		}
		natsServer, natsURL = testnats.Start(t)
		bustest.ProvisionStream(t, []string{natsURL}, testnatsstream.Settings{})
		if opts.Listener {
			listener = startNativeListenerProcess(t, label, role.Input, natsURL, h.Rig)
			proxy = startIdentifierListenerProxy(t, listener.url(""))
			stack.Hook = r4PreparedStartHookProxy(t, proxy.URL())
			stack.ListenerURL = stack.Hook.server.URL
		}
		brokerFront = startIdentifierBrokerFront(t, h.Rig.broker)
	}
	probes := &identifierExternalProbes{ListenerProxy: proxy, ListenerURL: stack.ListenerURL, Broker: h.Rig.broker, BrokerFront: brokerFront}

	var peerEnv map[string]string
	stack.background = opts.Background
	if opts.Peer != nil {
		peerEnv = opts.Peer.env
		if stack.background == nil {
			stack.background = opts.Peer.background
		}
	}
	env := r4StackEnv(map[string]string{
		"DISPATCH_IDENTITY":                         "cookie",
		"DISPATCH_SERVER_URL":                       idRefCanonicalOrigin,
		"DISPATCH_SIGNIN_ISSUER":                    h.Rig.issuerURL,
		"DISPATCH_SIGNIN_CLIENT_ID":                 h.Rig.clientID,
		"DISPATCH_SIGNIN_CLIENT_SECRET":             h.Rig.clientSecret,
		"DISPATCH_SIGNIN_GROUP":                     idRefPersonGroup,
		"DISPATCH_AGENT_SECRETS_URL":                brokerFront.URL(),
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": h.Rig.brokerAccountFile,
		"DISPATCH_TEST_EMBEDDER_OFF":                "1",
	}, peerEnv)
	if stack.ListenerURL != "" {
		env["ENVOY_URL"] = stack.ListenerURL
		env["ENVOY_ACCOUNT_TOKEN_FILE"] = h.Rig.listenerTokenFile
	}
	if stack.gitHubStandIn != "" {
		// Each stack's App signs with the rig's App key under one client ID, so a comparison
		// verifies each side's App JWTs by one key (r4WindowTokenKeys).
		front := r4CaseGitHubFrontOf(t, stack.gitHubStandIn)
		stack.leaveGitHub = front.enter(probes)
		app := githubAppEnv(t, front.url)
		app["DISPATCH_APP_CLIENT_ID"], app["DISPATCH_APP_PEM_B64"] = idRefGitHubAppClientID, h.Rig.githubPEM
		maps.Copy(env, app)
	}
	maps.Copy(env, opts.Env)
	stack.env = env

	stack.identifierRoleStack = &identifierRoleStack{
		Role:        label,
		Input:       role.Input,
		Rig:         h.Rig,
		DatabaseURL: databaseURL,
		NATSServer:  natsServer,
		NATSURL:     natsURL,
		Listener:    listener,
		Probes:      probes,
	}
	stack.launch(t)
	pool, err := pgxpool.New(context.Background(), databaseURL)
	if err != nil {
		t.Fatalf("%s open pgxpool: %v", label, err)
	}
	t.Cleanup(pool.Close)
	stack.Pool = pool
	registerR4WindowStack(t, stack.identifierRoleStack)
	stack.holdIdleDuties(t, stack.background...)
	// A stack without a listener of its own leaves its delivery attempts as they start, and one
	// without NATS publishes nothing, until the case restarts it with NATS.
	if listener == nil {
		t.Cleanup(r4HoldEffects(pool, r4HeldDeliveries))
	}
	if stack.noNATS {
		stack.releaseNoNATS = r4HoldEffects(pool, r4HeldPublication)
		t.Cleanup(stack.releaseNoNATS)
	}
	nc, err := natsgo.Connect(natsURL)
	if err != nil {
		t.Fatalf("%s connect NATS: %v", label, err)
	}
	t.Cleanup(nc.Close)
	stack.Probes.NATSConn = nc
	js, err := nc.JetStream()
	if err != nil {
		t.Fatalf("%s jetstream: %v", label, err)
	}
	stack.Probes.NATSJetStream = js
	stack.Creds = stack.signInAndMintTokens(t)
	stack.startupDur = time.Since(t0)
	t.Logf("r4 stack %s ready in %s: commit=%s dispatch_exe_sha256=%s listener=%t",
		label, stack.startupDur.Round(time.Millisecond), stack.Health.Commit, stack.BinarySHA[:12], listener != nil)
	t.Cleanup(func() {
		if t.Failed() && stack.Process != nil {
			t.Logf("[%s] dispatch log tail:\n%s", label, tailLines(stack.Process.Output.String(), 30))
		}
	})
	// A stack the case leaves running still has its whole stderr scanned (identifierRoleStack.stop).
	t.Cleanup(func() { stack.stop(t) })
	return stack
}

// launch starts the stack's Dispatch process with its settings and binds it to its build, once a
// process with a GitHub App has read its rate counters as it starts (r4AwaitRateReading).
func (s *r4PreparedStack) launch(t *testing.T) {
	t.Helper()
	identifierRehearsalCheckLaunch(t, s.Input)
	natsURL := s.NATSURL
	if s.noNATS {
		natsURL = ""
	}
	app := s.env["DISPATCH_APP_PEM_B64"] != ""
	if app {
		s.githubWindowStart = time.Now()
	}
	proc := startDispatchProcessWith(t, s.DatabaseURL, dispatchOptions{
		Binary:        s.Input.DispatchBin,
		NATSURL:       natsURL,
		SkipProvision: true,
		SigningKey:    s.Rig.signingKey,
		Env:           s.env,
		Without:       []string{"DISPATCH_IDENTITY_HEADER_TRUSTED"},
	})
	proc.waitHealthy(t)
	identifierServesDatabase(proc.url(""), s.DatabaseURL)
	identifierRecordLaunch(s.DatabaseURL, proc.Output)
	s.BinarySHA = verifyRunningProcessExecutable(t, "envoy-dispatch-"+s.Role, proc.Cmd.Process.Pid, s.Input.DispatchBin)
	s.Health = verifyDispatchProcessHealth(t, s.Role, proc, s.Input.DispatchCommit)
	s.ClockAlignment = identifierRecordProcessAlignment(t, s.Role, s.Input.DispatchCommit, proc)
	identifierRehearsalVerifyProcess(t, s.Input, proc, s.BinarySHA)
	if app {
		r4AwaitRateReading(t, s.Role, proc)
	}
	backendURL, err := url.Parse(proc.url(""))
	if err != nil {
		t.Fatal(err)
	}
	if s.Process != nil {
		s.relaunched = append(s.relaunched, s.Process)
	}
	s.Process = proc
	s.FrontDoor = startTLSFrontDoor(t, s.Rig.serving, backendURL)
	s.HTTPClient = newFrontDoorClient(t, s.Rig.pool, s.FrontDoor, nil)
	if s.DirectHTTP == nil {
		s.DirectHTTP = identifierDirectClient()
	}
}

// restart stops the stack's process and starts the same build on the same database, NATS and
// listener with env merged over its settings: a loop that runs one pass at start runs it again,
// and a setting changes for the rest of the case.
func (s *r4PreparedStack) restart(t *testing.T, env map[string]string) {
	t.Helper()
	s.Process.Terminate(t)
	s.Process.WaitExit(t, "restart "+s.Role)
	s.relaunch(t, env)
}

// restartForPass is restart for the pass at start of a loop whose lease the stack holds
// (holdIdleDuties). The lease is given back only once the stopped process has exited, so no tick
// of that process can serve the pass's period, and the launched process's pass at start takes it;
// the case takes it back once that pass has ended (takeLeaseBack).
func (s *r4PreparedStack) restartForPass(t *testing.T, lease string, env map[string]string) {
	t.Helper()
	s.Process.Terminate(t)
	s.Process.WaitExit(t, "restart "+s.Role)
	s.giveLeaseBack(t, lease)
	s.relaunch(t, env)
}

// relaunch starts the stack's build again with env merged over its settings.
func (s *r4PreparedStack) relaunch(t *testing.T, env map[string]string) {
	t.Helper()
	merged := maps.Clone(s.env)
	maps.Copy(merged, env)
	s.env = merged
	s.launch(t)
}

// giveLeaseBack gives the stack's hold of lease back (r4GiveLeaseBack), for a process the case
// launches next to run its pass of the loop.
func (s *r4PreparedStack) giveLeaseBack(t *testing.T, lease string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), r4WindowSettleBound)
	defer cancel()
	if err := r4GiveLeaseBack(ctx, s.dutyLeaseConn, lease); err != nil {
		t.Fatalf("%s: %v", s.Role, err)
	}
}

// takeLeaseBack has the stack hold lease again once the pass the stack's process was given it for
// has ended (r4HoldLeaseAfterPass), so the rest of the case meets no later pass of the loop.
func (s *r4PreparedStack) takeLeaseBack(t *testing.T, lease string) {
	t.Helper()
	if err := r4HoldLeaseAfterPass(s.dutyLeaseConn, s.Process.Output.String, lease, r4WindowSettleBound, 200*time.Millisecond); err != nil {
		t.Fatalf("%s (pid %d): %v", s.Role, s.Process.Cmd.Process.Pid, err)
	}
}

// forgetServedPeriod deletes the periods duty_passes records lease's passes served, since a pass
// at start skips a served period without running.
func (s *r4PreparedStack) forgetServedPeriod(t *testing.T, lease string) {
	t.Helper()
	if _, err := s.Pool.Exec(context.Background(), `delete from duty_passes where lease like $1`, lease+"%"); err != nil {
		t.Fatalf("%s forget the served %s period: %v", s.Role, lease, err)
	}
}

// r4PreparedWindowSettings records on delta, a window read on s, each setting of
// identifierWindowSettings that s's process runs with, and answers delta.
func r4PreparedWindowSettings(delta *identifierRequestEffectDelta, s *r4PreparedStack) *identifierRequestEffectDelta {
	delta.Settings = map[string]string{}
	for _, name := range identifierWindowSettings {
		if value, ok := s.env[name]; ok {
			delta.Settings[name] = value
		}
	}
	return delta
}

// stop stops the stack as a role stack stops (identifierRoleStack.stop), after which its case's
// GitHub front logs no call on the stack's probes.
func (s *r4PreparedStack) stop(t testing.TB) {
	t.Helper()
	s.identifierRoleStack.stop(t)
	if s.leaveGitHub != nil {
		s.leaveGitHub()
		s.leaveGitHub = nil
	}
}

// call sends one request to the stack's process under a credential of the core harness, with the
// canonical host, and answers what came back.
func (s *r4PreparedStack) call(t *testing.T, kind identifierCredentialKind, method, path, body string, extra http.Header) httpAnswer {
	t.Helper()
	return doHTTPRequest(t, s.DirectHTTP, method, s.Process.url(path), idRefCanonicalHost, s.callHeader(t, kind, method, path, extra), body)
}

// windowedCall is call inside an R4 request window on the stack's database (identifierR4Window): the
// answer, and every row the request changed and call it made the stack send, for the case to
// observe beside it (r4ObserveWindow).
func (s *r4PreparedStack) windowedCall(t *testing.T, kind identifierCredentialKind, method, path, body string, extra http.Header) (httpAnswer, *identifierRequestEffectDelta) {
	t.Helper()
	window := beginR4Window(t, s.Pool, s.Role+" "+method)
	answer := s.call(t, kind, method, path, body, extra)
	return answer, r4WindowRoute(window.end(t), method, path)
}

// windowedCallFramed is windowedCall that also gives the Transfer-Encoding the answer came with
// (r4PreparedObserveFramedAnswer).
func (s *r4PreparedStack) windowedCallFramed(t *testing.T, kind identifierCredentialKind, method, path, body string, extra http.Header) (httpAnswer, []string, *identifierRequestEffectDelta) {
	t.Helper()
	window := beginR4Window(t, s.Pool, s.Role+" "+method)
	answer, transferEncoding := doHTTPRequestWithTE(t, s.DirectHTTP, method, s.Process.url(path), idRefCanonicalHost, s.callHeader(t, kind, method, path, extra), body)
	return answer, transferEncoding, r4WindowRoute(window.end(t), method, path)
}

// windowedCallExchanged is callExchanged inside an R4 request window, as windowedCall is call.
func (s *r4PreparedStack) windowedCallExchanged(t *testing.T, kind identifierCredentialKind, method, path, body string, extra http.Header) (httpAnswer, *identifierWitnessedExchange, map[string]identifierClockValue, *identifierRequestEffectDelta) {
	t.Helper()
	window := beginR4Window(t, s.Pool, s.Role+" "+method)
	answer, exchange, clocks := s.callExchanged(t, kind, method, path, body, extra)
	return answer, exchange, clocks, r4WindowRoute(window.end(t), method, path)
}

// callExchanged is call with the witness of each mapped clock value its answer can carry and the
// exchange its framing is read from (identifierWitnessedExchange), for an observed answer to carry
// whether or not it holds a mapped clock value (identifierObservedAnswer.Exchange).
func (s *r4PreparedStack) callExchanged(t *testing.T, kind identifierCredentialKind, method, path, body string, extra http.Header) (httpAnswer, *identifierWitnessedExchange, map[string]identifierClockValue) {
	t.Helper()
	header := s.callHeader(t, kind, method, path, extra)
	bracket := s.beginClockBracket(t, method, path)
	answer, transferEncoding := doHTTPRequestWithTE(t, s.DirectHTTP, method, s.Process.url(path), idRefCanonicalHost, header, body)
	exchange := bracket.exchanged(header, transferEncoding)
	return answer, exchange, bracket.end(t)
}

func (s *r4PreparedStack) callHeader(t *testing.T, kind identifierCredentialKind, method, path string, extra http.Header) http.Header {
	t.Helper()
	header := s.credentialHeaders(t, kind, method, path)
	for key, values := range extra {
		header[key] = values
	}
	if header.Get("User-Agent") == "" {
		header.Set("User-Agent", s.harness.nextUserAgent("r4p-"+s.Role))
	}
	return header
}

// r4PreparedPoll reads every 200 ms until ready answers true or the bound ends, and fails the test
// naming what it waited for and the last reading. Its readers ask the measured server, its streams
// or its database (testwait.UntilPolling). The reading must never hold a seeded identifier.
func r4PreparedPoll(t *testing.T, what string, bound time.Duration, read func() (string, bool)) {
	t.Helper()
	deadline := time.Now().Add(bound)
	var last string
	var ready bool
	testwait.UntilPolling(t, 200*time.Millisecond, what+", or "+bound.String()+" to pass", func() (string, bool) {
		last, ready = read()
		return last, ready || time.Now().After(deadline)
	})
	if !ready {
		t.Fatalf("waited %s for %s; last reading: %s", bound, what, last)
	}
}

// r4PreparedAwaitRankCutover waits, on a build that makes the delivery rank cutover (its migration,
// r4RankCutoverMigration, applied), until the cutover's check holds and the outbox has published
// every event (r4RankCutoverPending). The startup announcer makes the cutover again on its next
// pass, every 5 s, once a project seeded by SQL lacks its project_rank_orders row, and appends that
// project's project.updated then, inside whichever window the pass falls in. Every later window on s
// is held to the cutover staying made with its events published (r4RankCutoverEventPending,
// r4RequireAtWindows). A build without the migration makes no cutover, and is not waited for.
func r4PreparedAwaitRankCutover(t *testing.T, s *r4PreparedStack) {
	t.Helper()
	var cuts bool
	if err := s.Pool.QueryRow(context.Background(), `select exists (select 1 from schema_migrations where version = $1)`, r4RankCutoverMigration).Scan(&cuts); err != nil {
		t.Fatalf("%s read whether the delivery rank cutover's migration is applied: %v", s.Role, err)
	}
	if !cuts {
		return
	}
	r4PreparedPoll(t, s.Role+" delivery rank cutover made and every event published", r4PreparedWait, func() (string, bool) {
		pending, err := r4RankCutoverPending(context.Background(), s.Pool)
		if err != nil {
			t.Fatalf("%s: %v", s.Role, err)
		}
		return pending, pending == ""
	})
	r4RequireAtWindows(t, s.Pool, "the delivery rank cutover is made and its events published", func(ctx context.Context) (string, error) {
		return r4RankCutoverEventPending(ctx, s.Pool)
	})
}

// r4PreparedLogCount counts the process's log lines that hold every part.
func r4PreparedLogCount(s *r4PreparedStack, parts ...string) int {
	return len(s.Process.logLines(parts...))
}

// r4GiveLeaseBack gives back conn's session hold of the duty lease named lease, taken as
// holdIdleDuties takes it, and fails where conn does not hold it.
func r4GiveLeaseBack(ctx context.Context, conn *pgx.Conn, lease string) error {
	var released bool
	if err := conn.QueryRow(ctx, `select pg_advisory_unlock($1, hashtext($2))`, int32(r4LeaseNamespace), lease).Scan(&released); err != nil {
		return fmt.Errorf("give the %s lease back: %w", lease, err)
	}
	if !released {
		return fmt.Errorf("give the %s lease back: the stack's lease holder does not hold it", lease)
	}
	return nil
}

// r4LeaseLines counts the lines duty.Exclusive wrote for lease in output, a process's log: passes
// that ran, passes the process's shutdown cut short, and skipped ticks, whether another session
// held the lease or the period was served.
func r4LeaseLines(output, lease string) string {
	counts := map[string]int{}
	for line := range strings.SplitSeq(output, "\n") {
		if fields := parseSlogTextLine(strings.TrimSpace(line)); fields["lease"] == lease {
			counts[fields["msg"]]++
		}
	}
	return fmt.Sprintf("%s passes ran=%d cut_short=%d skipped=%d", lease,
		counts["dispatch duty: leased pass ran"],
		counts["dispatch duty: leased pass cut short by shutdown; its period is left unserved"],
		counts["dispatch duty: leased pass skipped"])
}

// r4HoldLeaseAfterPass waits until output, the log of the process restartForPass launched for a
// pass of lease, records that pass's end, requires it to record that one pass alone (r4OnePassIn),
// and takes the lease back on conn, the stack's lease holder. The take waits on the pass's own
// hold until the pass gives it up, and Postgres grants a waiting take ahead of any later tick's
// try. Every step ends by bound, counted from the call; the log is read every poll; a step that
// does not end fails naming what it waited for.
func r4HoldLeaseAfterPass(conn *pgx.Conn, output func() string, lease string, bound, poll time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), bound)
	defer cancel()
	for r4LeasedPassesIn(output(), lease) == 0 {
		select {
		case <-ctx.Done():
			return fmt.Errorf("no pass of the %s lease ended in the launched process within %s: %s", lease, bound, r4LeaseLines(output(), lease))
		case <-time.After(poll):
		}
	}
	if err := r4OnePassIn(output(), lease); err != nil {
		return fmt.Errorf("%w: %s", err, r4LeaseLines(output(), lease))
	}
	if _, err := conn.Exec(ctx, `select pg_advisory_lock($1, hashtext($2))`, int32(r4LeaseNamespace), lease); err != nil {
		return fmt.Errorf("take the %s lease back after its pass within %s: %w", lease, bound, err)
	}
	return nil
}

// storeOf is the stack's database as the store package opens it. W's database is made empty and
// migrated by W itself, so a store is opened on it here rather than cloned from the head template.
func (s *r4PreparedStack) storeOf(t *testing.T) *store.Store {
	t.Helper()
	if s.Store != nil {
		return s.Store
	}
	opened, err := store.Open(context.Background(), s.DatabaseURL)
	if err != nil {
		t.Fatalf("%s open store: %v", s.Role, err)
	}
	t.Cleanup(opened.Pool.Close)
	s.Store = opened
	return opened
}

var r4PreparedDeliveryTo = time.Now().UTC().Truncate(time.Second).Add(time.Hour)

func r4PreparedDeliveryReadPath(t *testing.T, path string) string {
	t.Helper()
	target, err := url.ParseRequestURI(path)
	if err != nil {
		t.Fatalf("parse prepared delivery read path: %v", err)
	}
	query := target.Query()
	switch target.Path {
	case "/api/v1/delivery/timeline", "/api/v2/delivery/timeline", "/api/v1/delivery/measures", "/api/v2/delivery/measures":
		if !query.Has("from") && !query.Has("to") {
			query.Set("from", r4PreparedDeliveryTo.Add(-7*24*time.Hour).Format(time.RFC3339Nano))
			query.Set("to", r4PreparedDeliveryTo.Format(time.RFC3339Nano))
		}
	case "/api/v1/delivery/pipeline", "/api/v2/delivery/pipeline":
		if !query.Has("at") {
			query.Set("at", r4PreparedDeliveryTo.Format(time.RFC3339Nano))
		}
	default:
		return path
	}
	target.RawQuery = query.Encode()
	return target.String()
}

// TestR4HoldLeaseAfterPassTakesTheLeaseBackAfterItsOnePass holds the hand-back of a loop's lease
// around a restart's pass at start (r4GiveLeaseBack before it, r4HoldLeaseAfterPass after it) to
// failing by name: a give-back of a lease the holder does not hold fails, and so does a take-back
// past its bound where the log records only a skipped tick, where it records two passes, and where
// another session never gives the lease up. A log with one pass and a free lease ends with the
// holder holding the lease, so another session's try is refused, until the holder gives it back.
func TestR4HoldLeaseAfterPassTakesTheLeaseBackAfterItsOnePass(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	connect := func() *pgx.Conn {
		t.Helper()
		conn, err := pgx.Connect(ctx, database.Pool.Config().ConnString())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close(context.Background()) })
		return conn
	}
	const lease = "architecture-import"
	const bound, poll = 300 * time.Millisecond, 50 * time.Millisecond
	logOf := func(messages ...string) func() string {
		var log strings.Builder
		for _, msg := range messages {
			fmt.Fprintf(&log, "time=2026-12-20T08:09:33.317Z level=INFO msg=%q lease=%s\n", msg, lease)
		}
		return log.String
	}
	const ran, skipped = "dispatch duty: leased pass ran", "dispatch duty: leased pass skipped"

	err := r4GiveLeaseBack(ctx, connect(), lease)
	if err == nil || !strings.Contains(err.Error(), "give the architecture-import lease back: the stack's lease holder does not hold it") {
		t.Errorf("giving back a lease the holder does not hold must fail naming it, got %v", err)
	}
	t.Logf("a lease the holder does not hold: %v", err)
	for name, c := range map[string]struct {
		log  func() string
		want string
	}{
		"a skipped tick alone": {logOf(skipped), "no pass of the architecture-import lease ended in the launched process within 300ms: architecture-import passes ran=0 cut_short=0 skipped=1"},
		"two passes":           {logOf(ran, ran), "the process logged 2 architecture-import passes in the window, want exactly one: architecture-import passes ran=2"},
	} {
		err := r4HoldLeaseAfterPass(connect(), c.log, lease, bound, poll)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: the take-back must fail naming %q, got %v", name, c.want, err)
		}
		t.Logf("%s: %v", name, err)
	}
	other := connect()
	if _, err := other.Exec(ctx, `select pg_advisory_lock($1, hashtext($2))`, int32(r4LeaseNamespace), lease); err != nil {
		t.Fatalf("hold the lease in another session: %v", err)
	}
	err = r4HoldLeaseAfterPass(connect(), logOf(skipped, ran), lease, bound, poll)
	if err == nil || !strings.Contains(err.Error(), "take the architecture-import lease back after its pass within 300ms") {
		t.Errorf("a lease another session never gives up must fail the take-back naming it, got %v", err)
	}
	t.Logf("a lease another session never gives up: %v", err)
	if err := r4GiveLeaseBack(ctx, other, lease); err != nil {
		t.Fatal(err)
	}
	holder := connect()
	if err := r4HoldLeaseAfterPass(holder, logOf(skipped, ran), lease, bound, poll); err != nil {
		t.Fatalf("one pass and a free lease must end the take-back with the lease held, got %v", err)
	}
	var took bool
	if err := other.QueryRow(ctx, `select pg_try_advisory_lock($1, hashtext($2))`, int32(r4LeaseNamespace), lease).Scan(&took); err != nil || took {
		t.Errorf("another session took the lease the holder took back: took=%t %v", took, err)
	}
	if err := r4GiveLeaseBack(ctx, holder, lease); err != nil {
		t.Errorf("the holder must give back the lease it took back: %v", err)
	}
}

// TestPreparedPublishedRowsBindThroughTheirEvents holds a published table's row to the whole
// message (r4PreparedPublishedRow): two envelopes of one event, its id and created_at each side's
// own, compare equal once the ids embedding the event's bound id and issued_at bind
// (r4PreparedBindPublished), and a header or envelope member one side alone carries, an issued_at
// that is not its own event's created_at and a trace id embedding another event each differ.
func TestPreparedPublishedRowsBindThroughTheirEvents(t *testing.T) {
	start := time.Date(2026, 12, 21, 4, 0, 0, 0, time.UTC)
	const subject = "notifications.dispatch.issue.K-1.comment.delivery"
	row := func(id int, created time.Time, mutate func(envelope map[string]any, header natsgo.Header)) map[string]any {
		t.Helper()
		key := fmt.Sprintf("dispatch-%d", id)
		event := fmt.Sprintf(`{"id":%d,"type":"comment.delivery","seq":3,"created_at":%q,"payload":{"error":"e"}}`, id, created.Format(time.RFC3339Nano))
		envelope := map[string]any{"event_id": key, "source": "dispatch", "source_event_id": fmt.Sprint(id), "dedupe_key": key,
			"trace_id": key, "topic": "dispatch.issue.K-1.comment.delivery", "issued_at": created.UnixMilli(), "payload": event}
		header := natsgo.Header{"Nats-Msg-Id": {key + ":" + subject}}
		if mutate != nil {
			mutate(envelope, header)
		}
		data, err := json.Marshal(envelope)
		if err != nil {
			t.Fatal(err)
		}
		columns, err := r4PreparedPublishedRow(subject, header, data)
		if err != nil {
			t.Fatal(err)
		}
		return columns
	}
	bCreated, hCreated := start.Add(10*time.Second), start.Add(70*time.Second)
	compare := func(h map[string]any) identifierComparisonResult {
		t.Helper()
		observe := func(role, key string, columns map[string]any, from time.Time) *r4Observation {
			return &r4Observation{Role: role, Answers: map[string]identifierObservedAnswer{}, Logs: map[string][]r4LogEntry{}, Probes: map[string]int64{},
				Tables: map[string][]r4TableRow{"published": {{Key: key, Columns: columns}}}, Window: identifierTimeWindow{Start: from, End: from.Add(30 * time.Second)}}
		}
		b, hObs := observe("B", "event_id=5", row(5, bCreated, nil), start), observe("H", "event_id=7", h, start.Add(time.Minute))
		cfg := r4Control(r4ComparisonConfig{IDBinder: newIdentifierIDBinder(),
			TableIDPaths:    map[string]string{"table:published[event_id=5].event.id": "events[comment].id"},
			TableTimestamps: map[string]identifierTimestampBinding{"table:published[event_id=5].event.created_at": {}},
		})
		if err := cfg.IDBinder.BindPair("5", "7", "events[comment].id"); err != nil {
			t.Fatal(err)
		}
		cfg.IDBinder.pairRow("published", "event_id=5", "event_id=7")
		if err := r4PreparedBindPublished(&cfg, b, hObs); err != nil {
			t.Fatal(err)
		}
		return compareR4BToH(*b, *hObs, cfg)
	}
	if res := compare(row(7, hCreated, nil)); !res.Equal {
		t.Fatalf("two envelopes of one event compared unequal: %v", res.Differences)
	}
	for name, c := range map[string]struct {
		mutate func(envelope map[string]any, header natsgo.Header)
		at     string
	}{
		"a-header-one-side-alone-carries":           {func(_ map[string]any, header natsgo.Header) { header.Set("Nats-Expected-Stream", "notifications") }, "headers"},
		"an-envelope-member-one-side-alone-carries": {func(envelope map[string]any, _ natsgo.Header) { envelope["source_session"] = "s" }, "envelope"},
		"an-issued-at-not-its-own-created-at":       {func(envelope map[string]any, _ natsgo.Header) { envelope["issued_at"] = hCreated.UnixMilli() + 1 }, "envelope.issued_at"},
		"a-trace-id-of-another-event":               {func(envelope map[string]any, _ natsgo.Header) { envelope["trace_id"] = "dispatch-8" }, "envelope.trace_id"},
	} {
		res := compare(row(7, hCreated, c.mutate))
		if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.Contains(d, "table:published[event_id=5]."+c.at) }) {
			t.Errorf("%s: no difference at %s: %v", name, c.at, res.Differences)
		}
	}
}

// TestPreparedPublishedRowsBindEachSubjectToItsOwn holds r4PreparedBindPublished to the subject of
// each published row. B's event 19 and H's event 20, which the binder pairs, each published at its
// issue's subject and at the project-keyed subject, compare equal: each row's Nats-Msg-Id binds to
// the other side's row of the same subject. Where H publishes the project-keyed copy at another
// subject, the left row of that subject has no right row under its key and pairs by its event
// alone, so the comparison fails naming the left row's subject. Where a table keys its rows by
// their event, the rows pair by it, and a subject that differs fails at the row's subject.
func TestPreparedPublishedRowsBindEachSubjectToItsOwn(t *testing.T) {
	const (
		issueSubject   = "notifications.dispatch.issue.IDRF-1.comment.delivery"
		projectSubject = "notifications.dispatch.issue.IDRF.IDRF-1.comment.delivery"
		otherSubject   = "notifications.dispatch.issue.IDRF.IDRF-2.comment.delivery"
	)
	start := time.Date(2026, 12, 21, 4, 0, 0, 0, time.UTC)
	created := map[int]time.Time{19: start.Add(10 * time.Second), 20: start.Add(70 * time.Second)}
	row := func(key string, id int, subject string) r4TableRow {
		t.Helper()
		dedupe := fmt.Sprintf("dispatch-%d", id)
		event := fmt.Sprintf(`{"id":%d,"type":"comment.delivery","seq":3,"created_at":%q,"payload":{"error":"e"}}`, id, created[id].Format(time.RFC3339Nano))
		data, err := json.Marshal(map[string]any{"event_id": dedupe, "source": "dispatch", "source_event_id": fmt.Sprint(id), "dedupe_key": dedupe,
			"trace_id": dedupe, "topic": "dispatch.issue.IDRF-1.comment.delivery", "issued_at": created[id].UnixMilli(), "payload": event})
		if err != nil {
			t.Fatal(err)
		}
		columns, err := r4PreparedPublishedRow(subject, natsgo.Header{"Nats-Msg-Id": {dedupe + ":" + subject}}, data)
		if err != nil {
			t.Fatal(err)
		}
		return r4TableRow{Key: key, Columns: columns}
	}
	bySubject := func(id int, subject string) r4TableRow { return row("subject="+subject, id, subject) }
	compare := func(table string, b, h []r4TableRow) identifierComparisonResult {
		t.Helper()
		observe := func(role string, rows []r4TableRow, from time.Time) *r4Observation {
			return &r4Observation{Role: role, Answers: map[string]identifierObservedAnswer{}, Logs: map[string][]r4LogEntry{}, Probes: map[string]int64{},
				Tables: map[string][]r4TableRow{table: rows}, Window: identifierTimeWindow{Start: from, End: from.Add(30 * time.Second)}}
		}
		bObs, hObs := observe("B", b, start), observe("H", h, start.Add(time.Minute))
		cfg := r4Control(r4ComparisonConfig{IDBinder: newIdentifierIDBinder(), TableIDPaths: map[string]string{}, TableTimestamps: map[string]identifierTimestampBinding{}})
		if err := cfg.IDBinder.BindPair("19", "20", "events[comment].id"); err != nil {
			t.Fatal(err)
		}
		for index, left := range b {
			root := fmt.Sprintf("table:%s[%s]", table, left.Key)
			cfg.TableIDPaths[root+".event.id"] = "events[comment].id"
			cfg.TableTimestamps[root+".event.created_at"] = identifierTimestampBinding{}
			if left.Key != h[index].Key && !strings.HasPrefix(left.Key, "subject=") {
				cfg.IDBinder.pairRow(table, left.Key, h[index].Key)
			}
		}
		if err := r4PreparedBindPublished(&cfg, bObs, hObs); err != nil {
			t.Fatal(err)
		}
		return compareR4BToH(*bObs, *hObs, cfg)
	}
	const table = "published|lone-cr"
	b := []r4TableRow{bySubject(19, issueSubject), bySubject(19, projectSubject)}
	if res := compare(table, b, []r4TableRow{bySubject(20, issueSubject), bySubject(20, projectSubject)}); !res.Equal {
		t.Fatalf("one event published at two subjects, each side's own event id, compared unequal: %v", res.Differences)
	}
	res := compare(table, b, []r4TableRow{bySubject(20, issueSubject), bySubject(20, otherSubject)})
	if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.Contains(d, "table:"+table+"[subject="+projectSubject+"]") }) {
		t.Errorf("a project-keyed copy H publishes at another subject did not fail naming the left row's subject: %v", res.Differences)
	}
	res = compare("published", []r4TableRow{row("event_id=19", 19, projectSubject)}, []r4TableRow{row("event_id=20", 20, otherSubject)})
	if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.Contains(d, "table:published[event_id=19].subject") }) {
		t.Errorf("rows paired by their event whose subjects differ did not fail at the subject: %v", res.Differences)
	}
}

// TestPreparedEmbeddedIDsBindPlaceByPlace holds a published text's embedded ids to the binder place
// by place (r4PreparedEmbedsBoundID): a Nats-Msg-Id whose event id is the pair the binder holds
// binds though its subject's issue key holds a 1 the binder pairs with 2 as another table's key;
// an event id the binder does not pair, the left's own event id kept, and a different token
// count do not.
func TestPreparedEmbeddedIDsBindPlaceByPlace(t *testing.T) {
	binder := newIdentifierIDBinder()
	for _, pair := range [][3]string{{"25", "26", "events.id"}, {"1", "2", "comments.id"}} {
		if err := binder.BindPair(pair[0], pair[1], pair[2]); err != nil {
			t.Fatal(err)
		}
	}
	const left = "dispatch-25:notifications.dispatch.issue.IDRF.IDRF-1.comment.delivery"
	for right, want := range map[string]bool{
		"dispatch-26:notifications.dispatch.issue.IDRF.IDRF-1.comment.delivery":   true,
		"dispatch-27:notifications.dispatch.issue.IDRF.IDRF-1.comment.delivery":   false,
		"dispatch-25:notifications.dispatch.issue.IDRF.IDRF-1.comment.delivery":   false,
		"dispatch-26:notifications.dispatch.issue.IDRF.IDRF-1.comment.delivery.x": false,
	} {
		if got := r4PreparedEmbedsBoundID(binder, left, right); got != want {
			t.Errorf("%q against %q: bound=%t, want %t", left, right, got, want)
		}
	}
}

// TestPreparedHealthzAnswersBindTheirOwnStart holds a GET /healthz observed whole
// (r4PreparedObserveHealthzAnswer) to its bindings (r4PreparedBindOwnReadings): two answers that
// differ only in their own process's commit and schema and in each GitHub read's time inside its
// window, which begins where the stack began and so holds a read its start made before the case's
// observation did, compare equal, and a commit that is the other side's, a read time before its
// stack began and a member one side alone reports each differ.
func TestPreparedHealthzAnswersBindTheirOwnStart(t *testing.T) {
	start := time.Date(2026, 12, 21, 5, 0, 0, 0, time.UTC)
	body := func(commit string, at time.Time, extra string) string {
		return fmt.Sprintf(`{"ok":true,"commit":%q,"schema_version":761,"github":{"ci_reconcile":{"state":"failed","at":%q,"cause":"c"}}%s}`,
			commit, at.Format(time.RFC3339Nano), extra)
	}
	observe := func(role, commit string, from time.Time, answer string) *r4Observation {
		obs := r4PreparedNewObservation(role)
		obs.Window = identifierTimeWindow{Start: from, End: from.Add(time.Minute)}
		s := &r4PreparedStack{identifierRoleStack: &identifierRoleStack{Role: role, Input: identifierRoleInput{DispatchCommit: commit},
			Health: dispatchHealthzSnapshot{Commit: commit, SchemaVersion: 761}}, started: from.Add(-10 * time.Second)}
		r4PreparedObserveHealthzAnswer(t, obs, "healthz", s, httpAnswer{status: http.StatusOK, header: http.Header{}, body: []byte(answer)}, from.Add(30*time.Second))
		return obs
	}
	b := observe("B", "bbbbbbb", start, body("bbbbbbb", start.Add(5*time.Second), ""))
	compare := func(h *r4Observation) identifierComparisonResult {
		cfg := r4Control(r4ComparisonConfig{})
		r4PreparedBindOwnReadings(&cfg, b, h)
		return compareR4BToH(*b, *h, cfg)
	}
	hStart := start.Add(time.Hour)
	if res := compare(observe("H", "hhhhhhh", hStart, body("hhhhhhh", hStart.Add(-5*time.Second), ""))); !res.Equal {
		t.Fatalf("two /healthz answers of their own processes compared unequal: %v", res.Differences)
	}
	for name, c := range map[string]struct{ answer, at string }{
		"the-other-side's-commit":   {body("bbbbbbb", hStart.Add(5*time.Second), ""), "$.commit"},
		"a-read-before-its-stack":   {body("hhhhhhh", hStart.Add(-time.Minute), ""), "$.github.ci_reconcile.at"},
		"a-member-one-side-reports": {body("hhhhhhh", hStart.Add(5*time.Second), `,"decisions_step_owed":3`), "$.decisions_step_owed"},
	} {
		if res := compare(observe("H", "hhhhhhh", hStart, c.answer)); res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.Contains(d, c.at) }) {
			t.Errorf("%s: no difference at %s: %v", name, c.at, res.Differences)
		}
	}
}

// TestPreparedListenerAnswersBindTheirTimesInsideTheirWindows holds a native listener's answer
// observed whole (r4PreparedObserveListenerAnswer) to its bindings (r4PreparedBindOwnReadings):
// two session records whose epoch-millisecond times each fall inside their own answer's window,
// and whose machine_id, delivery stream_id and consumer_start are each its own side's, compare
// equal, and a time before its window, a machine_id, stream_id or consumer_start that is the other
// side's and a member one side alone carries each differ.
func TestPreparedListenerAnswersBindTheirTimesInsideTheirWindows(t *testing.T) {
	start := time.Date(2026, 12, 21, 6, 0, 0, 0, time.UTC)
	consumerStart := map[string]int64{"b": 5, "h": 6}
	body := func(side string, updated, seen time.Time, extra string) string {
		return fmt.Sprintf(`{"session_id":"r4p-bc-no","machine_id":"idref-%s","delivery":{"stream_id":"stream-%s","consumer_start":%d},"title":"t","updated_at":%d,"last_seen":%d,"roles":[]%s}`,
			side, side, consumerStart[side], updated.UnixMilli(), seen.UnixMilli(), extra)
	}
	observe := func(role string, from time.Time, answer string) *r4Observation {
		obs := r4PreparedNewObservation(role)
		obs.Window = identifierTimeWindow{Start: from, End: from.Add(time.Minute)}
		side := strings.ToLower(role)
		own := r4PreparedListenerOwn{machine: "idref-" + side, stream: "stream-" + side, starts: [2]int64{consumerStart[side], consumerStart[side]}}
		r4PreparedObserveListenerAnswer(t, obs, "v0|listener", http.MethodGet, own, httpAnswer{status: http.StatusOK, header: http.Header{}, body: []byte(answer)}, from.Add(30*time.Second))
		return obs
	}
	b := observe("B", start, body("b", start.Add(time.Second), start.Add(2*time.Second), ""))
	compare := func(h *r4Observation) identifierComparisonResult {
		cfg := r4Control(r4ComparisonConfig{})
		r4PreparedBindOwnReadings(&cfg, b, h)
		return compareR4BToH(*b, *h, cfg)
	}
	hStart := start.Add(time.Hour)
	if res := compare(observe("H", hStart, body("h", hStart.Add(time.Second), hStart.Add(2*time.Second), ""))); !res.Equal {
		t.Fatalf("two listener records compared unequal: %v", res.Differences)
	}
	hOwn := body("h", hStart.Add(time.Second), hStart.Add(2*time.Second), "")
	for name, c := range map[string]struct{ answer, at string }{
		"a-time-before-its-window":  {body("h", hStart.Add(time.Second), hStart.Add(-time.Second), ""), "$.last_seen"},
		"the-other-side's-machine":  {strings.Replace(hOwn, "idref-h", "idref-b", 1), "$.machine_id"},
		"the-other-side's-stream":   {strings.Replace(hOwn, "stream-h", "stream-b", 1), "$.delivery.stream_id"},
		"the-other-side's-start":    {strings.Replace(hOwn, `"consumer_start":6`, `"consumer_start":5`, 1), "$.delivery.consumer_start"},
		"a-member-one-side-carries": {body("h", hStart.Add(time.Second), hStart.Add(2*time.Second), `,"plugin":"p"`), "$.plugin"},
	} {
		if res := compare(observe("H", hStart, c.answer)); res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.Contains(d, c.at) }) {
			t.Errorf("%s: no difference at %s: %v", name, c.at, res.Differences)
		}
	}
}

// TestPreparedLiveFrameRevisionsBindThroughTheirOwnBytes holds a snapshot frame observed whole as
// an answer (r4PreparedLiveRevisionsConfig) to binding each revision through its own side's bytes:
// two frames that differ in one component title differ at that title alone, not at the revision of
// the component's entry, and a revision that is not its own frame's, or one the other side does not
// carry, differs at that revision.
func TestPreparedLiveFrameRevisionsBindThroughTheirOwnBytes(t *testing.T) {
	start := time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC)
	const pr, waiting = `{"id":"acme/widgets#1","title":"feat: R4 delivery"}`, `[]`
	engine := func(title string) string {
		quoted, _ := json.Marshal(title)
		return `{"title":` + string(quoted) + `}`
	}
	frame := func(title, engineRev, extraField string) []byte {
		revs := fmt.Sprintf(`{"items":{"prs":{"acme/widgets#1":%q}},"maps":{"components":{"engine":%q}},"counts":{},"fields":{"waiting":%q%s}}`,
			identifierLiveRevision([]byte(pr)), engineRev, identifierLiveRevision([]byte(waiting)), extraField)
		return []byte(`{"type":"snapshot","sub":"r4-prepared-fixed-window","seq":"1","changed_at":null,"body":{"components":{"engine":` +
			engine(title) + `},"prs":[` + pr + `],"waiting":` + waiting + `},"revs":` + revs + `}`)
	}
	ownRev := func(title string) string { return identifierLiveRevision([]byte(engine(title))) }
	observe := func(role string, from time.Time, raw []byte) *r4Observation {
		obs := r4PreparedNewObservation(role)
		obs.Window = identifierTimeWindow{Start: from, End: from.Add(time.Minute)}
		obs.Answers["live timeline"] = identifierObservedAnswer{Method: http.MethodGet, Status: http.StatusOK, Header: http.Header{}, Body: raw,
			Window: identifierTimeWindow{Start: from, End: from.Add(time.Second)}}
		r4PreparedRememberReading(t, obs, "live timeline", r4PreparedOwnReading{frame: &identifierLiveFrame{View: identifierLiveView{Kind: "timeline"}, Raw: raw}})
		return obs
	}
	b := observe("B", start, frame("R4ATA\rR4ATB", ownRev("R4ATA\rR4ATB"), ""))
	compare := func(raw []byte) identifierComparisonResult {
		cfg := r4Control(r4ComparisonConfig{})
		h := observe("H", start.Add(time.Hour), raw)
		r4PreparedBindOwnReadings(&cfg, b, h)
		return compareR4BToH(*b, *h, cfg)
	}
	res := compare(frame("R4ATA\nR4ATB", ownRev("R4ATA\nR4ATB"), ""))
	if !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.Contains(d, "$.body.components.engine.title") }) ||
		slices.ContainsFunc(res.Differences, func(d string) bool { return strings.Contains(d, "$.revs") }) {
		t.Fatalf("a changed title must differ at the title alone, its entry's revision bound through each side's bytes: %v", res.Differences)
	}
	for name, c := range map[string]struct {
		raw []byte
		at  string
	}{
		"a-revision-not-its-own-frame's": {frame("R4ATA\nR4ATB", ownRev("R4ATA\rR4ATB"), ""), "$.revs.maps.components.engine"},
		"a-revision-one-side-carries":    {frame("R4ATA\rR4ATB", ownRev("R4ATA\rR4ATB"), `,"measures":"0"`), "$.revs.fields"},
	} {
		if res := compare(c.raw); res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.Contains(d, c.at) }) {
			t.Errorf("%s: no difference at %s: %v", name, c.at, res.Differences)
		}
	}
}
