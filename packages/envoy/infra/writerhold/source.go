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
// deployed source and the origin's epoch consumer must both be the declared ones.
func sourceAdmission(ctx context.Context, nc *nats.Conn, step string, row streamset.Stream, info streamset.Info) (bool, error) {
	origin, found, err := StreamInfo(ctx, nc, row.Source.Origin)
	if err != nil {
		return false, unknownf(step, err, "read %s's source origin %s", row.Name, row.Source.Origin)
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
// the proof that nothing the source copies is still in flight (proveSourceDrain). The preflight,
// which runs before the hold stops any writer, reads the streams alone.
func readBeforeChange(ctx context.Context, nc *nats.Conn, names, absent []string) ([]StreamReading, error) {
	before, err := readStreams(ctx, nc, names, absent)
	if err != nil {
		return nil, err
	}
	for _, row := range streamDeclarations(ctx) {
		if row.Source != nil {
			if err := proveSourceDrain(ctx, nc, row); err != nil {
				return nil, err
			}
		}
	}
	return before, nil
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
// UNKNOWN. The proof changes nothing, and adds no copy to the postcheck's accounting.
func proveSourceDrain(ctx context.Context, nc *nats.Conn, row streamset.Stream) error {
	refuse := func(format string, args ...any) error {
		return refusef(StepPreflight, "%s's source from %s: %s", row.Name, row.Source.Origin, fmt.Sprintf(format, args...))
	}
	unknown := func(err error, format string, args ...any) error {
		return unknownf(StepPreflight, err, "%s's source from %s: %s", row.Name, row.Source.Origin, fmt.Sprintf(format, args...))
	}
	dest, found, err := StreamInfo(ctx, nc, row.Name)
	if err != nil {
		return unknown(err, "unreadable lag: STREAM.INFO of %s", row.Name)
	}
	if !found || len(dest.Config.Sources) == 0 {
		// An absent or unsourced destination has no server-originated copy in flight.
		return nil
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
	destinations := make([]string, len(row.Source.Transforms))
	for i, transform := range row.Source.Transforms {
		destinations[i] = transform.Destination
	}
	route := row.Source.Origin + ":C=" + sourceHash(row.Source.ConsumerName(epoch))
	filters := " " + strings.Join(row.Source.Filters(), "\f") + " " + strings.Join(destinations, "\f") + " "
	identity := sourceHash(origin.Created.UTC().Format(time.RFC3339Nano))
	copies := map[string][]sourceCopy{}
	seen := map[uint64]bool{}
	var boundary uint64
	for _, transform := range row.Source.Transforms {
		mapping, err := natsserver.NewSubjectTransform(transform.Source, transform.Destination)
		if err != nil {
			return refuse("unproved boundary: the declared transform of %q: %v", transform.Source, err)
		}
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
			provenance := route + " " + strconv.FormatUint(record.Seq, 10) + filters + record.Subject + " " + identity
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
	return nil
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
