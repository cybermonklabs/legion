package writerhold

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/topology"
)

// sourceAdmission reports whether info, the stream of row, a row that declares a consumer source,
// holds the one source the hold admits (streamset.AdmitsSource), reading through nc, in step, the
// origin's STREAM.INFO for its copies and every consumer of the origin (CONSUMER.LIST, complete or
// UNKNOWN). An absent origin admits nothing. The declaration alone never admits a source: the
// deployed source and the origin's epoch consumer must both be the declared ones. With baseline,
// a kept destination's drain proof (sourceBaseline, nil for every other reading), this same
// origin reading must also be the incarnation the proof read: its envoy_stream_id and created
// time. One reading serves both the admission and that check, so the two cannot disagree.
func sourceAdmission(ctx context.Context, nc *nats.Conn, step string, row streamset.Stream, info streamset.Info, baseline *sourceBaseline) (bool, error) {
	origin, found, err := StreamInfo(ctx, nc, row.Source.Origin)
	if err != nil {
		return false, unknownf(step, err, "read %s's source origin %s", row.Name, row.Source.Origin)
	}
	if baseline != nil && (!found || origin.Config.Metadata[topology.StreamIDMetadataKey] != baseline.originID || !origin.Created.Equal(baseline.originCreated)) {
		return false, refusef(step, "%s's source from %s: the origin is incarnation %q created %s, and the drain proof before the change proved incarnation %q created %s, through origin sequence %d",
			row.Name, row.Source.Origin, origin.Config.Metadata[topology.StreamIDMetadataKey], origin.Created.UTC().Format(time.RFC3339Nano),
			baseline.originID, baseline.originCreated.UTC().Format(time.RFC3339Nano), baseline.originLastSeq)
	}
	if !found {
		return false, nil
	}
	consumers, err := streams.ListConsumers(ctx, nc, row.Source.Origin)
	if err != nil {
		return false, unknownf(step, err, "read %s's source consumers on %s", row.Name, row.Source.Origin)
	}
	return streamset.AdmitsSource(row, info, consumers, origin.Config.Replicas), nil
}

// readBeforeChange is a held command's reading right before its change callback (RunHeld): the
// protected streams by name (readStreams), then, for each row that declares a consumer source,
// its drain proof (proveSourceDrain). The destination's step-1 reading must equal the proof's
// reading; only that bound baseline permits Postcheck to count subsequent copies. The preflight,
// which runs before the hold stops any writer, reads the streams alone and carries no baseline.
func readBeforeChange(ctx context.Context, nc *nats.Conn, names, absent []string) ([]StreamReading, error) {
	before, err := readStreams(ctx, nc, names, absent)
	if err != nil {
		return nil, err
	}
	for _, row := range streamDeclarations(ctx) {
		if row.Source == nil {
			continue
		}
		baseline, err := proveSourceDrain(ctx, nc, row)
		if err != nil {
			return nil, err
		}
		if baseline == nil {
			continue
		}
		i := slices.IndexFunc(before, func(reading StreamReading) bool { return reading.Name == row.Name })
		if i < 0 {
			return nil, refusef(StepPreflight, "%s's source from %s: unproved boundary: step 1 read no %s", row.Name, row.Source.Origin, row.Name)
		}
		if step1, proved := before[i], baseline.destination; step1.Absent || !step1.Created.Equal(proved.Created) || step1.LastSeq != proved.LastSeq || step1.Messages != proved.Messages {
			return nil, refusef(StepPreflight, "%s's source from %s: unproved boundary: step 1 read the destination created %s with last_seq %d and %d messages (absent %t), and the drain proof read it created %s with last_seq %d and %d messages",
				row.Name, row.Source.Origin, step1.Created.UTC().Format(time.RFC3339Nano), step1.LastSeq, step1.Messages, step1.Absent,
				proved.Created.UTC().Format(time.RFC3339Nano), proved.LastSeq, proved.Messages)
		}
		before[i].source = baseline
	}
	return before, nil
}

// sourceBaseline is the drain proof's epoch, origin incarnation and boundary, and the
// destination reading to which readBeforeChange binds them. It is never supplied by preflight.
type sourceBaseline struct {
	epoch         uint64
	originID      string
	originCreated time.Time
	originLastSeq uint64
	destination   StreamReading
}

// sourceInactiveAfter is nats-server 2.15.1 and 2.15.3's sourceHealthCheckInterval:
// a source silent for this interval is stale even if its last lag reading was zero.
const sourceInactiveAfter = 10 * time.Second

// proveSourceDrain proves, at the destination's leader, that the destination stores a copy of
// every origin record the source's filters admit from its epoch's start through the origin's
// last sequence, before a held change runs. Reported lag zero is required but proves nothing by
// itself: the leader's lag is the origin consumer's pending count as of its last delivery.
//
// It reads the destination's STREAM.INFO, which only its group's leader answers, and refuses a
// reading with no leader, no unique state of the declared source, a source error, an inactive
// source or positive lag. It then reads the origin's STREAM.INFO: its envoy_stream_id, created
// time and last sequence bind the proof to one origin incarnation and boundary. The epoch's
// consumer, read by name, gives the epoch's explicit start sequence and must still have the
// declared shape. For each declared filter, in transform order, it reads every origin record
// from that start through the last sequence with STREAM.MSG.GET next_by_subj; the greatest
// sequence read is the filtered-origin boundary, and an origin tail no filter admits does not
// extend it. Each record's copy is the message nats-server stores with Nats-Stream-Source
// "<origin>:C=<consumer hash> <origin seq> <filters> <destinations> <origin subject>
// <origin identity>" (stream.go composeIName and genSourceHeader, identical on 2.15.1 and
// 2.15.3), under the transformed subject, with the record's payload and its other headers. So
// a copy names its own origin sequence, the epoch's consumer, the declared filters and
// transforms, and the origin incarnation nats-server knows (a hash of its created time). The
// proof finds each copy among the destination's messages on its transformed subject, read with
// STREAM.MSG.GET, which the stream's leader answers: the subject's last message for a subject
// with one eligible record, the common case of a bucket of one revision a key, else every message
// on that subject. A missing copy of any record, an earlier one included, is an unproved
// boundary, whatever the lag and the leader's last copied sequence say. Closing reads of both
// streams must find the origin's identity and state, and the destination's leader, state and
// source epoch, unchanged: the boundary did not move during the proof. An unreadable answer is
// UNKNOWN. It returns the baseline readBeforeChange must bind to step 1 before Postcheck may
// count subsequent copies; an absent or unsourced destination has no baseline. It changes nothing.
func proveSourceDrain(ctx context.Context, nc *nats.Conn, row streamset.Stream) (*sourceBaseline, error) {
	refuse := func(format string, args ...any) (*sourceBaseline, error) {
		return nil, refusef(StepPreflight, "%s's source from %s: %s", row.Name, row.Source.Origin, fmt.Sprintf(format, args...))
	}
	unknown := func(err error, format string, args ...any) (*sourceBaseline, error) {
		return nil, unknownf(StepPreflight, err, "%s's source from %s: %s", row.Name, row.Source.Origin, fmt.Sprintf(format, args...))
	}
	dest, found, err := StreamInfo(ctx, nc, row.Name)
	if err != nil {
		return unknown(err, "unreadable lag: STREAM.INFO of %s", row.Name)
	}
	if !found || len(dest.Config.Sources) == 0 {
		// An absent or unsourced destination has no server-originated copy in flight.
		return nil, nil
	}
	epoch, findings := row.Source.JudgeSources(dest.ConfigSources)
	if epoch == 0 || len(findings) > 0 {
		return refuse("unproved boundary: its sources are not the declared source")
	}
	if dest.Cluster == nil || dest.Cluster.Leader == "" {
		return refuse("unproved boundary: no leader answered, and only the leader runs the source")
	}
	if !dest.SourceStatusReadable || len(dest.Sources) != 1 || dest.Sources[0] == nil || dest.Sources[0].Name != row.Source.Origin {
		return refuse("unreadable lag: the leader reports no state of the declared source")
	}
	switch state := dest.Sources[0]; {
	case state.Error != nil:
		return refuse("source error: %v", state.Error)
	case state.Active < 0 || state.Active > sourceInactiveAfter:
		return refuse("inactive source: last heard %s ago", state.Active)
	case state.Lag != 0:
		return refuse("lag is %d, not zero", state.Lag)
	}
	origin, found, err := StreamInfo(ctx, nc, row.Source.Origin)
	if err != nil {
		return unknown(err, "STREAM.INFO of the origin")
	}
	id := origin.Config.Metadata[topology.StreamIDMetadataKey]
	if !found || id == "" || origin.Created.IsZero() {
		return refuse("unproved boundary: the origin is absent or carries no %s", topology.StreamIDMetadataKey)
	}
	var consumer nats.ConsumerInfo
	if err := streams.Request(ctx, nc, "$JS.API.CONSUMER.INFO."+row.Source.Origin+"."+row.Source.ConsumerName(epoch), nil, &consumer); err != nil {
		return unknown(err, "CONSUMER.INFO of epoch %d's consumer", epoch)
	}
	if consumer.Stream != row.Source.Origin || !streamset.AdmitsSource(row, dest, []*nats.ConsumerInfo{&consumer}, origin.Config.Replicas) {
		return refuse("unproved boundary: epoch %d's consumer is not the declared one", epoch)
	}
	route, err := newSourceRoute(row.Source, epoch, origin.Created)
	if err != nil {
		return refuse("unproved boundary: %v", err)
	}
	copies := map[string][]sourceCopy{}
	seen := map[uint64]bool{}
	var boundary uint64
	for i, transform := range row.Source.Transforms {
		mapping := route.transforms[i]
		for next := consumer.Config.OptStartSeq; next <= origin.State.LastSeq; {
			record, err := sourceRecord(ctx, nc, row.Source.Origin, recordRequest{Seq: next, Next: transform.Source})
			if err != nil {
				return unknown(err, "the origin's records its filter %q admits", transform.Source)
			}
			if record == nil || record.Seq > origin.State.LastSeq {
				break
			}
			next = record.Seq + 1
			if seen[record.Seq] {
				continue // An earlier transform takes the record, as nats-server's source does.
			}
			seen[record.Seq] = true
			subject, err := mapping.Match(record.Subject)
			if err != nil {
				return refuse("unproved boundary: origin sequence %d does not take its filter's transform: %v", record.Seq, err)
			}
			_, headers, err := sourceHeaders(record.Header)
			if err != nil {
				return unknown(err, "the headers of origin sequence %d", record.Seq)
			}
			provenance := route.provenance(record.Seq, record.Subject)
			copies[subject] = append(copies[subject], sourceCopy{provenance: provenance, data: record.Data, headers: headers})
			boundary = max(boundary, record.Seq)
		}
	}
	missing := 0
	for _, subject := range slices.Sorted(maps.Keys(copies)) {
		left, err := missingCopies(ctx, nc, row.Name, dest.State, subject, copies[subject])
		if err != nil {
			return unknown(err, "the destination's copies on its subject for origin records through %d", boundary)
		}
		missing += left
	}
	if missing > 0 {
		return refuse("unproved boundary: %d of the %d origin records its filters admit through origin sequence %d (origin %s, epoch %d) have no copy at the destination's leader",
			missing, len(seen), boundary, id, epoch)
	}
	closedOrigin, found, err := StreamInfo(ctx, nc, row.Source.Origin)
	if err != nil {
		return unknown(err, "the closing STREAM.INFO of the origin")
	}
	if !found || closedOrigin.Config.Metadata[topology.StreamIDMetadataKey] != id || readingOf(closedOrigin) != readingOf(origin) {
		return refuse("unproved boundary: the origin's incarnation or last sequence moved during the proof")
	}
	closedDest, found, err := StreamInfo(ctx, nc, row.Name)
	if err != nil {
		return unknown(err, "the closing STREAM.INFO of %s", row.Name)
	}
	if !found || closedDest.Cluster == nil || closedDest.Cluster.Leader != dest.Cluster.Leader || readingOf(closedDest) != readingOf(dest) {
		return refuse("unproved boundary: the destination's leader or state moved during the proof")
	}
	if closedEpoch, findings := row.Source.JudgeSources(closedDest.ConfigSources); closedEpoch != epoch || len(findings) > 0 {
		return refuse("unproved boundary: the source's epoch moved during the proof")
	}
	return &sourceBaseline{
		epoch:         epoch,
		originID:      id,
		originCreated: origin.Created,
		originLastSeq: origin.State.LastSeq,
		destination:   readingOf(dest),
	}, nil
}

// sourceRoute is the fixed provenance of a declared route at one epoch and origin incarnation,
// with the subject transforms compiled once in declaration order.
type sourceRoute struct {
	index      string
	filters    string
	identity   string
	transforms []natsserver.SubjectTransformer
}

// newSourceRoute is source's route at epoch from the origin incarnation created at created: the
// index name (the origin and the hash of epoch's consumer), the filters and destinations, and the
// identity (the hash of the origin's created time) that nats-server writes into every copy's
// Nats-Stream-Source (stream.go composeIName and genSourceHeader, identical on 2.15.1 and 2.15.3).
func newSourceRoute(source *topology.ConsumerSource, epoch uint64, created time.Time) (sourceRoute, error) {
	destinations := make([]string, len(source.Transforms))
	transforms := make([]natsserver.SubjectTransformer, len(source.Transforms))
	for i, transform := range source.Transforms {
		mapping, err := natsserver.NewSubjectTransform(transform.Source, transform.Destination)
		if err != nil {
			return sourceRoute{}, fmt.Errorf("the declared transform of %q: %w", transform.Source, err)
		}
		destinations[i], transforms[i] = transform.Destination, mapping
	}
	return sourceRoute{
		index:      source.Origin + ":C=" + sourceHash(source.ConsumerName(epoch)),
		filters:    " " + strings.Join(source.Filters(), "\f") + " " + strings.Join(destinations, "\f") + " ",
		identity:   sourceHash(created.UTC().Format(time.RFC3339Nano)),
		transforms: transforms,
	}, nil
}

// provenance is nats-server's Nats-Stream-Source for origin sequence seq on subject.
func (route sourceRoute) provenance(seq uint64, subject string) string {
	return route.index + " " + strconv.FormatUint(seq, 10) + route.filters + subject + " " + route.identity
}

// countSourceCopies is the postcheck's own count of the copies the source of row, a kept
// destination whose step-1 reading carries baseline, stored after step 1: it reads every
// destination record above step 1's last_seq through last, the postcheck's reading, with
// STREAM.MSG.GET and next_by_subj ">", which the stream's leader answers. A record with no
// Nats-Stream-Source is no copy, and only the command's own account can explain it. A record
// with one counts once, by its own destination sequence, even when another copy names the same
// origin sequence, when that header names the baseline epoch's route, a positive origin
// sequence, the declared filters and transforms, an original subject the first declared
// transform that takes it maps to the record's subject, and the baseline origin's identity, and
// the origin, the drain proof's incarnation still (sourceAdmission), stores that record at that
// sequence with the copy's payload and other headers; any other such record is refused. The
// count is never the sequence difference. Postcheck has checked the epoch, and serverWriters the
// origin incarnation, on the readings it compares.
func countSourceCopies(ctx context.Context, nc *nats.Conn, row streamset.Stream, baseline *sourceBaseline, last uint64) (uint64, error) {
	route, err := newSourceRoute(row.Source, baseline.epoch, baseline.originCreated)
	if err != nil {
		return 0, refusef(StepPostcheck, "%s's source: %v", row.Name, err)
	}
	var copies uint64
	for seq := baseline.destination.LastSeq; seq < last; {
		seq++
		record, err := sourceRecord(ctx, nc, row.Name, recordRequest{Seq: seq, Next: ">"})
		if err != nil {
			return 0, unknownf(StepPostcheck, err, "read %s's destination record at or after sequence %d", row.Name, seq)
		}
		if record == nil || record.Seq > last {
			break
		}
		seq = record.Seq
		stored, err := storedCopy(record)
		if err != nil {
			return 0, refusef(StepPostcheck, "%s's destination sequence %d has unreadable source headers: %v", row.Name, seq, err)
		}
		if stored.provenance == "" {
			continue // Only the command's independent write account can account for this record.
		}
		fields := strings.Split(stored.provenance, " ")
		if len(fields) != 6 {
			return 0, refusef(StepPostcheck, "%s's destination sequence %d has malformed source provenance %q", row.Name, seq, stored.provenance)
		}
		originSeq, err := strconv.ParseUint(fields[1], 10, 64)
		switch {
		case fields[0] != route.index:
			return 0, refusef(StepPostcheck, "%s's destination sequence %d names source %s, not epoch %d's declared route %s", row.Name, seq, fields[0], baseline.epoch, route.index)
		case fields[5] != route.identity:
			return 0, refusef(StepPostcheck, "%s's destination sequence %d names origin incarnation %s, not the drain proof's %s", row.Name, seq, fields[5], route.identity)
		case err != nil || originSeq == 0 || stored.provenance != route.provenance(originSeq, fields[4]):
			return 0, refusef(StepPostcheck, "%s's destination sequence %d names no positive origin sequence with the declared filters and transforms", row.Name, seq)
		}
		subject := ""
		for _, transform := range route.transforms {
			if mapped, err := transform.Match(fields[4]); err == nil {
				subject = mapped
				break
			}
		}
		if subject == "" || subject != record.Subject {
			return 0, refusef(StepPostcheck, "%s's destination sequence %d has original subject %s, which the declared transforms do not map to its subject %s",
				row.Name, seq, fields[4], record.Subject)
		}
		origin, err := sourceRecord(ctx, nc, row.Source.Origin, recordRequest{Seq: originSeq, Next: fields[4]})
		if err != nil {
			return 0, unknownf(StepPostcheck, err, "read %s's origin sequence %d for destination sequence %d", row.Name, originSeq, seq)
		}
		if origin == nil || origin.Seq != originSeq || origin.Subject != fields[4] {
			return 0, refusef(StepPostcheck, "%s's destination sequence %d has no matching origin record at sequence %d", row.Name, seq, originSeq)
		}
		_, headers, err := sourceHeaders(origin.Header)
		if err != nil {
			return 0, unknownf(StepPostcheck, err, "read %s's headers at origin sequence %d", row.Name, originSeq)
		}
		want := sourceCopy{provenance: stored.provenance, data: origin.Data, headers: headers}
		if !stored.equal(want) {
			return 0, refusef(StepPostcheck, "%s's destination sequence %d differs from origin sequence %d in payload or copied headers", row.Name, seq, originSeq)
		}
		copies++
	}
	return copies, nil
}

// sourceCopy is the destination message one eligible origin record must have: its
// Nats-Stream-Source, its payload and its other headers.
type sourceCopy struct {
	provenance string
	data       []byte
	headers    nats.Header
}

// storedCopy is message, a destination message, as the copy it stores: its headers decoded once
// (sourceHeaders), so each comparison with a wanted copy reads them as they are.
func storedCopy(message *sourceMessage) (sourceCopy, error) {
	provenance, headers, err := sourceHeaders(message.Header)
	return sourceCopy{provenance: provenance, data: message.Data, headers: headers}, err
}

// equal reports whether c and other carry the same Nats-Stream-Source, payload and headers.
func (c sourceCopy) equal(other sourceCopy) bool {
	return c.provenance == other.provenance && bytes.Equal(c.data, other.data) &&
		maps.EqualFunc(c.headers, other.headers, slices.Equal[[]string])
}

// missingCopies counts the copies of want that the destination stream, of state as read, does
// not store on subject: the subject's last message settles a subject with one copy to find,
// and otherwise every message on the subject is read.
func missingCopies(ctx context.Context, nc *nats.Conn, stream string, state nats.StreamState, subject string, want []sourceCopy) (int, error) {
	if len(want) == 1 {
		last, err := sourceRecord(ctx, nc, stream, recordRequest{Last: subject})
		if err != nil || last == nil {
			return 1, err
		}
		stored, err := storedCopy(last)
		if err != nil {
			return 0, err
		}
		if stored.equal(want[0]) {
			return 0, nil
		}
	}
	left := slices.Clone(want)
	for next := max(state.FirstSeq, 1); next <= state.LastSeq && len(left) > 0; {
		message, err := sourceRecord(ctx, nc, stream, recordRequest{Seq: next, Next: subject})
		if err != nil {
			return 0, err
		}
		if message == nil || message.Seq > state.LastSeq {
			break
		}
		next = message.Seq + 1
		stored, err := storedCopy(message)
		if err != nil {
			return 0, err
		}
		if i := slices.IndexFunc(left, stored.equal); i >= 0 {
			left = slices.Delete(left, i, i+1)
		}
	}
	return len(left), nil
}

// sourceMessage is one stored message as STREAM.MSG.GET answers it.
type sourceMessage struct {
	Subject string `json:"subject"`
	Seq     uint64 `json:"seq"`
	Header  []byte `json:"hdrs"`
	Data    []byte `json:"data"`
}

// recordRequest is a STREAM.MSG.GET body: the first message at or after Seq on the subject
// filter Next, or the last message on Last.
type recordRequest struct {
	Seq  uint64 `json:"seq,omitempty"`
	Next string `json:"next_by_subj,omitempty"`
	Last string `json:"last_by_subj,omitempty"`
}

// sourceRecord reads the message request names from stream name, which the stream's leader
// answers (nats-server jsMsgGetRequest), and nil for `message not found` (err_code 10037) alone.
// An answer with no message, one before the sequence asked for, or one on a subject outside the
// filter is an error: no such answer ends a proof's reading early.
func sourceRecord(ctx context.Context, nc *nats.Conn, name string, request recordRequest) (*sourceMessage, error) {
	var answer struct {
		Message *sourceMessage `json:"message"`
	}
	err := streams.Request(ctx, nc, "$JS.API.STREAM.MSG.GET."+name, request, &answer)
	var api *jetstream.APIError
	if errors.As(err, &api) && api.ErrorCode == jetstream.JSErrCodeMessageNotFound {
		return nil, nil
	}
	filter := request.Next + request.Last
	if err == nil && (answer.Message == nil || answer.Message.Seq < request.Seq || !natsserver.SubjectMatchesFilter(answer.Message.Subject, filter)) {
		err = fmt.Errorf("STREAM.MSG.GET of %s answered no message on %q at or after sequence %d", name, filter, request.Seq)
	}
	return answer.Message, err
}

// sourceHeaders splits raw, a message's headers, into its Nats-Stream-Source and the headers a
// source copies unchanged: nats-server's source replaces Nats-Stream-Source and strips every
// Nats-Expected- and Nats-Batch- header from the copy (processInboundSourceMsg, 2.15.1 and
// 2.15.3), so those are passed over on both sides of a comparison.
func sourceHeaders(raw []byte) (string, nats.Header, error) {
	if len(raw) == 0 {
		return "", nil, nil
	}
	headers, err := nats.DecodeHeadersMsg(raw)
	if err != nil {
		return "", nil, err
	}
	provenance := headers.Get(natsserver.JSStreamSource)
	for key := range headers {
		if key == natsserver.JSStreamSource || strings.HasPrefix(key, "Nats-Expected-") || strings.HasPrefix(key, "Nats-Batch-") {
			delete(headers, key)
		}
	}
	if len(headers) == 0 {
		headers = nil
	}
	return provenance, headers, nil
}

// sourceHash is nats-server's getHash (events.go, 2.15.1 and 2.15.3): eight base-62 characters
// of value's SHA-256, by which a source's index name holds its durable consumer and a source
// header holds its origin's identity.
func sourceHash(value string) string {
	const digits = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	digest := sha256.Sum256([]byte(value))
	var hash [8]byte
	for i := range hash {
		hash[i] = digits[int(digest[i])%len(digits)]
	}
	return string(hash[:])
}
