package writerhold

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/kvrecords"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/natsgrant"
)

// barrierAttempts bounds how many times a barrier and its listing, or a bucket barrier and its
// read, are made again when the leader that answered them changed in between.
const barrierAttempts = 3

// barrierWithin bounds each wait of a barrier: the barrier stream listed after its create, and no
// longer listed after its delete, a bucket barrier's acknowledgement, a stream leader's answer.
const barrierWithin = 30 * time.Second

// barrierSubjectPrefix begins the barrier stream's one subject, _ENVOY_HOLD_BARRIER.<hold id>.
const barrierSubjectPrefix = "_ENVOY_HOLD_BARRIER."

// metaGroupName is the Raft group of JetStream's meta layer, as /raftz names it.
const metaGroupName = "_meta_"

// MetaBarrier is step 5, the barrier in the operator's account before a listing that relies on
// it: in the cutover, after the hold's own restart and before convert lists. The barrier is the
// stream natsgrant.HoldBarrierStream, a meta proposal, so it takes no consumer slot: its create is
// answered once the meta layer applied it, and STREAM.NAMES, answered by the meta leader from the
// assignments it applied, lists it only once that leader applied every entry before it. A
// consumer create that a disconnected client left in the meta log is applied before the barrier,
// so the listing that follows sees it; one only a minority stored never lands.
//
// The listing counts only when one meta leader answered the barrier and the listing: before the
// barrier and after the listing every declared server's /raftz?group=_meta_ must answer the same
// term and leader (a term has at most one leader and never goes back). Any other answer, a changed
// term, no leader or a server that does not answer, discards the listing, and the barrier and the
// listing are made again.
type MetaBarrier struct {
	Hub      Hub
	Declared Declared
	HoldID   string
	// waits are the Operator's (Operator.metaBarrier).
	waits holdWaits
}

// metaBarrier is the meta barrier of hold holdID on the servers of declared, within op's waits.
func (op *Operator) metaBarrier(declared Declared, holdID string) MetaBarrier {
	return MetaBarrier{Hub: op.Hub, Declared: declared, HoldID: holdID, waits: op.waits}
}

// MetaTerm is the meta group's term and leader, as every declared server answered them.
type MetaTerm struct {
	Term   uint64
	Leader string
}

// Run makes the barrier on nc, the operator's connection, and then runs listing, the caller's own
// listing that relies on it, between the two readings of the meta group. It returns listing's error
// as listing returned it. Before the barrier it waits, within barrierWithin, until every declared
// server answers one meta term and leader (a meta group just restarted has none yet). A barrier
// that fails, or a barrier and listing not held in one term and leader, is made again, and after
// barrierAttempts the step is UNKNOWN. A barrier the hub refuses the login is UNKNOWN at once. A
// nil listing is the barrier alone.
func (b MetaBarrier) Run(ctx context.Context, nc *nats.Conn, listing func(context.Context) error) error {
	if err := oneToken("hold id", b.HoldID); err != nil {
		return unknownf(StepBarrier, err, "the barrier's subject")
	}
	if nc == nil {
		return unknownf(StepBarrier, nil, "the barrier has no operator connection")
	}
	js, err := jetstream.New(nc)
	if err != nil {
		return unknownf(StepBarrier, err, "the operator's JetStream context")
	}
	var last error
	for range barrierAttempts {
		before, err := b.awaitMeta(ctx)
		if err != nil {
			return err
		}
		if err := b.barrier(ctx, nc, js); err != nil {
			if loginDenied(err) {
				return err
			}
			last = err
			continue
		}
		if listing != nil {
			if err := listing(ctx); err != nil {
				return err
			}
		}
		after, err := b.readMeta(ctx)
		switch {
		case err != nil:
			last = err
		case after != before:
			last = fmt.Errorf("the meta group was at term %d, leader %s, before the barrier, and at term %d, leader %s, after the listing", before.Term, before.Leader, after.Term, after.Leader)
		default:
			return nil
		}
	}
	return unknownf(StepBarrier, last, "no barrier and listing were answered by one meta leader in %d attempts", barrierAttempts)
}

// awaitMeta is readMeta read again until every declared server answers one term and leader, and
// UNKNOWN, naming the last reading, when none do within the barrier's wait.
func (b MetaBarrier) awaitMeta(ctx context.Context) (MetaTerm, error) {
	limit := b.waits.orProduction().barrier
	within, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	for {
		term, err := b.readMeta(within)
		if err == nil {
			return term, nil
		}
		select {
		case <-within.Done():
			return MetaTerm{}, unknownf(StepBarrier, err, "the declared servers answered no one meta term and leader within %s", limit)
		case <-time.After(restartPoll):
		}
	}
}

// readMeta reads /raftz?group=_meta_ on every declared server, and returns the term and leader they
// all answer. A server that does not answer, has no meta group, or no leader, or two that differ,
// is UNKNOWN.
func (b MetaBarrier) readMeta(ctx context.Context) (MetaTerm, error) {
	var agreed MetaTerm
	first := ""
	for _, server := range b.Declared {
		monitor, stop, err := b.Hub.Monitor(ctx, server.Pod)
		if err != nil {
			return MetaTerm{}, unknownf(StepBarrier, err, "declared server %s's monitoring port", server.Pod)
		}
		var raftz Raftz
		err = monitor.Get(ctx, "/raftz?group="+metaGroupName, &raftz)
		stop()
		if err != nil {
			return MetaTerm{}, unknownf(StepBarrier, err, "declared server %s's /raftz", server.Pod)
		}
		group, ok := metaGroup(raftz)
		switch {
		case !ok:
			return MetaTerm{}, unknownf(StepBarrier, nil, "declared server %s answers no meta group", server.Pod)
		case group.Leader == "":
			return MetaTerm{}, unknownf(StepBarrier, nil, "declared server %s's meta group has no leader in term %d", server.Pod, group.Term)
		}
		term := MetaTerm{Term: group.Term, Leader: group.Leader}
		if first == "" {
			agreed, first = term, server.Pod
			continue
		}
		if term != agreed {
			return MetaTerm{}, unknownf(StepBarrier, nil, "declared server %s answers meta term %d, leader %s, and %s term %d, leader %s",
				first, agreed.Term, agreed.Leader, server.Pod, term.Term, term.Leader)
		}
	}
	if first == "" {
		return MetaTerm{}, unknownf(StepBarrier, nil, "no declared server to read the meta group on")
	}
	return agreed, nil
}

// metaGroup is the meta group of one server's /raftz, in whichever account holds it (the system
// account), and false when none does.
func metaGroup(raftz Raftz) (RaftzGroup, bool) {
	for _, groups := range raftz {
		if group, ok := groups[metaGroupName]; ok {
			return group, true
		}
	}
	return RaftzGroup{}, false
}

// barrier creates the barrier stream, waits for the create's answer, pages STREAM.NAMES until it is
// listed, deletes it, and pages STREAM.NAMES until it is no longer listed. A barrier stream left by
// another hold, with another subject, is deleted and made again. The delete is answered by the
// member that holds the stream's one copy, which can be before the meta leader applies it: until
// the meta leader does, its STREAM.LIST still names the stream and, with no member left to answer
// its info, answers it missing, which the listing after the barrier refuses (streams.ListStreams),
// and its STREAM.NAMES, answered from the same assignments, still lists it
// (TestForcedOrderHoldTheMetaBarrierListsOnceItsStreamIsGone).
func (b MetaBarrier) barrier(ctx context.Context, nc *nats.Conn, js jetstream.JetStream) error {
	name, limit := natsgrant.HoldBarrierStream, b.waits.orProduction().barrier
	cfg := jetstream.StreamConfig{
		Name:     name,
		Subjects: []string{barrierSubjectPrefix + b.HoldID},
		Replicas: 1,
		Storage:  jetstream.MemoryStorage,
		MaxMsgs:  1,
	}
	create := func() error {
		return jsCall(ctx, nc, fmt.Sprintf(natsserver.JSApiStreamCreateT, name), func(ctx context.Context) error { _, err := js.CreateStream(ctx, cfg); return err })
	}
	remove := func() error {
		return jsCall(ctx, nc, fmt.Sprintf(natsserver.JSApiStreamDeleteT, name), func(ctx context.Context) error { return js.DeleteStream(ctx, name) })
	}
	err := create()
	if errors.Is(err, jetstream.ErrStreamNameAlreadyInUse) {
		if err := remove(); err != nil {
			return unknownf(StepBarrier, err, "delete the barrier stream %s another hold left", name)
		}
		err = create()
	}
	if err != nil {
		return unknownf(StepBarrier, err, "create the barrier stream %s", name)
	}
	if err := awaitListed(ctx, nc, name, true, "create", limit); err != nil {
		return err
	}
	if err := remove(); err != nil {
		return unknownf(StepBarrier, err, "delete the barrier stream %s", name)
	}
	return awaitListed(ctx, nc, name, false, "delete", limit)
}

// awaitListed pages STREAM.NAMES on nc, within limit, until it lists the barrier stream
// name (listed) or no longer lists it (!listed); after names the call the wait follows, the
// stream's create or its delete, in its errors.
func awaitListed(ctx context.Context, nc *nats.Conn, name string, listed bool, after string, limit time.Duration) error {
	within, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	for {
		names, err := streams.ListStreamNames(within, deniable{nc})
		if err != nil {
			return unknownf(StepBarrier, err, "STREAM.NAMES after the barrier stream %s's %s", name, after)
		}
		if slices.Contains(names, name) == listed {
			return nil
		}
		select {
		case <-within.Done():
			if listed {
				return unknownf(StepBarrier, within.Err(), "STREAM.NAMES did not list the barrier stream %s within %s of its %s", name, limit, after)
			}
			return unknownf(StepBarrier, within.Err(), "STREAM.NAMES still listed the barrier stream %s %s after its %s", name, limit, after)
		case <-time.After(restartPoll):
		}
	}
}

// jsCall runs call, one JetStream request on nc's subject, within streams.RequestWait.
func jsCall(ctx context.Context, nc *nats.Conn, subject string, call func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, streams.RequestWait)
	defer cancel()
	return untilDenied(ctx, nc, subject, call)
}

// oneToken refuses a value that is not one subject token.
func oneToken(what, token string) error {
	if token == "" || strings.ContainsAny(token, ".*> \t\r\n") {
		return fmt.Errorf("the %s %q is not one subject token", what, token)
	}
	return nil
}

// ReadBucket is a held command's read of bucket behind the bucket barrier: holdrecord.Barrier puts
// hold.barrier in the bucket with holdID as its value and returns once the stream's leader
// acknowledged it, which it does only once it has applied every entry before it, a stale write
// that a quorum stored before the restart included; then ReadBucket reads hold.barrier back via
// STREAM.MSG.GET (last_by_subj) until it observes its own holdID; then read reads the bucket. The
// leader that acknowledged the barrier must be the one that answered the read: the stream's
// leader, from STREAM.INFO, is read before the barrier and after the read, and when it changed,
// the barrier is written again and the read made again (a new leader on nats-server 2.10.29 can
// answer before it has applied its log). A barrier put that no stream leader takes yet (no
// responders, or no acknowledgement) is sent again within barrierWithin. It returns read's last
// error, and is UNKNOWN when the leader changed at each of barrierAttempts reads. A step that
// passes its bound is UNKNOWN naming that step and its attempt (the stream's leader before the
// barrier, the barrier, reading the barrier's hold id back, or the leader after the read), so a
// read that takes too long says which step took the time; readBucketWithin is the whole run's
// bound.
func ReadBucket(ctx context.Context, nc *nats.Conn, bucket, holdID string, read func(context.Context) error) error {
	return readBucket(ctx, nc, bucket, holdID, barrierWithin, read)
}

// readBucket is ReadBucket with limit for each wait of its barrier.
func readBucket(ctx context.Context, nc *nats.Conn, bucket, holdID string, limit time.Duration, read func(context.Context) error) error {
	if nc == nil {
		return unknownf(StepBarrier, nil, "the bucket barrier has no operator connection")
	}
	js, err := jetstream.New(nc)
	if err != nil {
		return unknownf(StepBarrier, err, "the operator's JetStream context")
	}
	stream := kvStreamPrefix + bucket
	var changed error
	for attempt := 1; attempt <= barrierAttempts; attempt++ {
		of := fmt.Sprintf("(attempt %d of %d)", attempt, barrierAttempts)
		before, err := streamLeader(ctx, nc, stream, "before the barrier "+of, limit)
		if err != nil {
			return err
		}
		if err := bucketBarrier(ctx, js, bucket, holdID, of, limit); err != nil {
			return err
		}
		if err := awaitBucketBarrier(ctx, nc, bucket, holdID, of, limit); err != nil {
			return err
		}
		readErr := read(ctx)
		after, err := streamLeader(ctx, nc, stream, "after the read "+of, limit)
		if err != nil {
			return err
		}
		if after == before {
			return readErr
		}
		changed = fmt.Errorf("stream %s's leader was %s at the barrier and %s after the read", stream, before, after)
	}
	return unknownf(StepBarrier, changed, "bucket %s's leader changed between the barrier and the read at each of %d attempts", bucket, barrierAttempts)
}

// readBucketWithin is the longest ReadBucket runs, by its own bounds, when its read answers within
// readWithin: at each of barrierAttempts attempts, the stream's leader before the barrier, the
// barrier's acknowledgement, reading the barrier's hold id back, and the stream's leader after the
// read, each within barrierWithin, and the read.
func readBucketWithin(readWithin time.Duration) time.Duration {
	return barrierAttempts * (4*barrierWithin + readWithin)
}

// bucketBarrier is holdrecord.Barrier, sent again while no stream leader takes it, within
// limit. Its errors name it, with of, its attempt.
func bucketBarrier(ctx context.Context, js jetstream.JetStream, bucket, holdID, of string, limit time.Duration) error {
	within, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	for {
		err := jsCall(within, js.Conn(), "$KV."+bucket+"."+kvrecords.HoldBarrierKey, func(ctx context.Context) error {
			return holdrecord.Barrier(ctx, js, bucket, holdID)
		})
		if err == nil {
			return nil
		}
		untaken := errors.Is(err, jetstream.ErrNoStreamResponse) || errors.Is(err, nats.ErrNoResponders) || errors.Is(err, context.DeadlineExceeded)
		if !untaken {
			return unknownf(StepBarrier, err, "the bucket barrier of %s %s", bucket, of)
		}
		if within.Err() != nil {
			return unknownf(StepBarrier, err, "the bucket barrier of %s %s was not acknowledged within %s", bucket, of, limit)
		}
		select {
		case <-within.Done():
			return unknownf(StepBarrier, err, "the bucket barrier of %s %s was not acknowledged within %s", bucket, of, limit)
		case <-time.After(restartPoll):
		}
	}
}

// streamLeader is the server_name of stream's leader, from its STREAM.INFO, asked again within
// limit while no leader answers it. A lone server's stream has no cluster and reads "".
// Its errors name which reading it is.
func streamLeader(ctx context.Context, nc *nats.Conn, stream, which string, limit time.Duration) (string, error) {
	within, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	for {
		info, found, err := streams.StreamInfo(within, deniable{nc}, stream)
		switch {
		case loginDenied(err):
			return "", unknownf(StepBarrier, err, "the hub refused the read of stream %s's leader %s", stream, which)
		case err == nil && !found:
			return "", unknownf(StepBarrier, nil, "stream %s is not found, read %s", stream, which)
		case err == nil && info.Cluster == nil:
			return "", nil
		case err == nil && info.Cluster.Leader != "":
			return info.Cluster.Leader, nil
		case err == nil:
			err = fmt.Errorf("stream %s answers no leader", stream)
		}
		select {
		case <-within.Done():
			return "", unknownf(StepBarrier, err, "stream %s's leader %s did not answer within %s", stream, which, limit)
		case <-time.After(restartPoll):
		}
	}
}

// awaitBucketBarrier reads $KV.<bucket>.hold.barrier back with STREAM.MSG.GET (last_by_subj) until
// it holds holdID, within limit. It is UNKNOWN naming the bucket, attempt and last error
// if holdID is not observed in time.
func awaitBucketBarrier(ctx context.Context, nc *nats.Conn, bucket, holdID, of string, limit time.Duration) error {
	within, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	for {
		got, err := lastBySubject(within, nc, bucket, kvrecords.HoldBarrierKey)
		if err == nil && got == holdID {
			return nil
		}
		if loginDenied(err) {
			return unknownf(StepBarrier, err, "the hub refused the read of the bucket barrier of %s %s", bucket, of)
		}
		if err == nil {
			err = fmt.Errorf("barrier key %s of %s holds %q, want %q", kvrecords.HoldBarrierKey, bucket, got, holdID)
		}
		if within.Err() != nil {
			return unknownf(StepBarrier, err, "the bucket barrier of %s %s did not read back hold id %q within %s", bucket, of, holdID, limit)
		}
		select {
		case <-within.Done():
			return unknownf(StepBarrier, err, "the bucket barrier of %s %s did not read back hold id %q within %s", bucket, of, holdID, limit)
		case <-time.After(restartPoll):
		}
	}
}

// lastBySubject is the last record of key in bucket, read with STREAM.MSG.GET, which the stream's
// leader alone answers. The held grant names that read for the session consumers' bucket and for
// each copied bucket (natsgrant.Operator's held phase), the buckets ReadBucket barrier-reads.
func lastBySubject(ctx context.Context, nc *nats.Conn, bucket, key string) (string, error) {
	var answer struct {
		Message *struct {
			Data []byte `json:"data"`
		} `json:"message,omitempty"`
	}
	if err := streams.Request(ctx, deniable{nc}, "$JS.API.STREAM.MSG.GET."+kvStreamPrefix+bucket, map[string]string{"last_by_subj": "$KV." + bucket + "." + key}, &answer); err != nil {
		return "", err
	}
	if answer.Message == nil {
		return "", fmt.Errorf("STREAM.MSG.GET of %s answered no message", key)
	}
	return string(answer.Message.Data), nil
}

// readBarrierKey reads bucket's fixed barrier key and reports whether a record exists.
// Only `message not found` (err_code 10037) means the key is absent.
func readBarrierKey(ctx context.Context, nc *nats.Conn, bucket string) (string, bool, error) {
	value, err := lastBySubject(ctx, nc, bucket, kvrecords.HoldBarrierKey)
	var apiErr *jetstream.APIError
	if errors.As(err, &apiErr) && apiErr.ErrorCode == jetstream.JSErrCodeMessageNotFound {
		return "", false, nil
	}
	return value, err == nil, err
}

// BarrierBuckets are the buckets a hold's barrier key can be in, the buckets the held grant names
// its put, its read back and its purge for: the session consumers' records and each copied bucket.
func BarrierBuckets() []string {
	return append([]string{bus.SessionConsumersBucket}, bus.CopiedBuckets()...)
}

// removeBarriers runs purgeBarriers on op's own connection under the held grant, last before
// hold release or hold abort moves the row out of held.
func removeBarriers(ctx context.Context, op *Operator) error {
	nc, err := op.Connect(ctx)
	if err != nil {
		return unknownf(StepBarrier, err, "connect to remove the barrier key %s", kvrecords.HoldBarrierKey)
	}
	defer nc.Close()
	return purgeBarriers(ctx, nc, op.waits.orProduction().replies)
}

// purgeBarriers removes the barrier key, $KV.<bucket>.hold.barrier, from every bucket it can be
// in (BarrierBuckets), on nc, the operator's connection under the held grant. STREAM.NAMES
// (streams.ListStreamNames) is read once, and must be whole. A bucket it lists takes the purge and
// the read back (purgeBarrier), whatever its STREAM.INFO would answer: while a stream's group has
// no leader, a member without a local copy answers that STREAM.INFO `stream not found`, so one
// reply says nothing of the stream, and the purge sent to a leaderless group draws no answer or an
// error, which keeps the row held. A bucket it does not list holds no key, and takes no purge,
// only under the census's absence rule (absentOnEveryMember): every reply to its STREAM.INFO
// answers `stream not found` (err_code 10059), with at least one. Every other reading is UNKNOWN
// naming the bucket. The purge removes every record of the key, whichever hold left it, and leaves
// no marker (a KV delete or purge of the key writes one, which the bucket's history of 1 keeps and
// an older reader reads). Removal runs before ordinary clients are admitted, so no reader meets
// the key. A failed removal writes the command's stop and keeps the row held. A rerun purges again,
// and a purge that finds no key is no change. Each absence reading waits its whole window
// (streamInfoReplies), so the buckets STREAM.NAMES does not list are read at once, in one window,
// before any purge, and the hub's refusal of one reading ends them all.
func purgeBarriers(ctx context.Context, nc *nats.Conn, window time.Duration) error {
	names, err := streams.ListStreamNames(ctx, deniable{nc})
	if err != nil {
		return unknownf(StepBarrier, err, "the stream names, read before the removal of the barrier key %s", kvrecords.HoldBarrierKey)
	}
	var listed, unlisted []string
	for _, bucket := range BarrierBuckets() {
		if slices.Contains(names, kvStreamPrefix+bucket) {
			listed = append(listed, bucket)
		} else {
			unlisted = append(unlisted, bucket)
		}
	}
	within, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	absent := make([]error, len(unlisted))
	var reads sync.WaitGroup
	for i, bucket := range unlisted {
		reads.Go(func() {
			stream := kvStreamPrefix + bucket
			absent[i] = absentOnEveryMember(within, nc, StepBarrier, window, stream, fmt.Sprintf("%s does not list %s", natsserver.JSApiStreams, stream))
			if loginDenied(absent[i]) {
				cancel(absent[i])
			}
		})
	}
	reads.Wait()
	if cause := context.Cause(within); loginDenied(cause) {
		return cause
	}
	for _, err := range absent {
		if err != nil {
			return err
		}
	}
	for _, bucket := range listed {
		if err := purgeBarrier(ctx, nc, bucket); err != nil {
			return err
		}
	}
	return nil
}

// purgeBarrier removes bucket's barrier key with a subject-filtered stream purge and read-back,
// as purgeBarriers requires for a listed stream.
func purgeBarrier(ctx context.Context, nc *nats.Conn, bucket string) error {
	stream := kvStreamPrefix + bucket
	subject := "$KV." + bucket + "." + kvrecords.HoldBarrierKey
	var purged struct {
		Success bool `json:"success"`
	}
	if err := streams.Request(ctx, deniable{nc}, fmt.Sprintf(natsserver.JSApiStreamPurgeT, stream), map[string]string{"filter": subject}, &purged); err != nil {
		return unknownf(StepBarrier, err, "the purge of %s from %s", subject, stream)
	}
	if !purged.Success {
		return unknownf(StepBarrier, nil, "the purge of %s from %s answered no success", subject, stream)
	}
	value, found, err := readBarrierKey(ctx, nc, bucket)
	switch {
	case err != nil:
		return unknownf(StepBarrier, err, "the read back of %s from %s after its purge", subject, stream)
	case found:
		return unknownf(StepBarrier, nil, "%s still holds %s after its purge, holding %q", stream, subject, value)
	default:
		return nil
	}
}
