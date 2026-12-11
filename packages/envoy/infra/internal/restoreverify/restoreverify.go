// Package restoreverify verifies a restored stream against the archive it was restored from, record
// for record (archivecheck.Compare), inside a bracket of the stream leader's own time. T_r is the
// ts of the first STREAM.INFO reading taken after the restore returned and before any verification
// snapshot; T_c is the ts of a reading taken after the last chunk of a verification snapshot of the
// restored stream, so the whole snapshot lies inside the bracket. A record whose expiry deadline,
// by the archive configuration's max_age or its own Nats-TTL, is at or before T_r must be absent; one
// due after T_c, and one that never expires, must be present and byte-exact; one due inside the
// bracket may be absent or present, and when present it must be exact. No record, sequence or
// server marker the archive lacks may be present, and the archive's data file must still hash to
// the sha256 its backup recorded.
//
// Each reading must come from a leader that takes writes (bus.LeaderNotServing) and carry the
// server's ts, a ts not before the leader's leader_since. Every later reading must name the same
// leader, leader_since and raft_group as the first, so a lead that passed to another member and
// back fails as a lead that moved does, and must keep the first reading's created and
// configuration, the archive's last sequence and a ts not before the previous reading's.
//
// A verification that finds records due by T_r still present, with every other check passed, is
// made again until SettleLimit after the restore returned. Any other failure, and that one at the
// limit, ends the verifier: every later Verify answers the same failure with no request.
package restoreverify

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"time"

	"github.com/nats-io/jsm.go"
	"github.com/nats-io/jsm.go/api"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/infra/archivecheck"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/streamset"
)

// SettleLimit is how long after a restore returned its verification may still find records due by
// T_r present and be made again. nats-server removes expired records one at a time once the
// restored store's first age check runs, which the restore arms just before it answers; the
// limit is a bound the verification keeps, not a time the server promises. It starts when the
// restore returns (Start) and is never extended or started again, by a later Verify either.
const SettleLimit = 60 * time.Second

// settlePoll is the pause between two verifications of a restore whose expired records were still
// present.
const settlePoll = time.Second

// snapshotRequest bounds each request jsm.go sends for a verification snapshot, the stream's load
// and the snapshot's start, as the store backup's own bound does. The chunks after the start take
// the caller's context alone.
const snapshotRequest = 30 * time.Second

// Source is the archive a restored stream is verified against, each part checked before the
// restore: the restored stream's name, the path of the archive's original compressed data file
// (jsm.SnapshotDataPath), the sha256 the backup recorded for that file, the archive's last
// sequence, and the max_age of the archive's own configuration. MaxAge is never read from the
// restored stream, whose configuration a faulty restore could have changed to excuse a lost
// record.
type Source struct {
	Stream  string
	Data    string
	SHA256  string
	LastSeq uint64
	MaxAge  time.Duration
}

// Verifier is the verification of one restored stream, from its restore's return on. It is not
// safe for use by more than one goroutine at once.
type Verifier struct {
	nc     *nats.Conn
	source Source
	// limit is the settle limit and settled the moment it ends, on the monotonic clock.
	limit   time.Duration
	settled time.Time
	// first is T_r's reading, the first one taken; its TimeStamp is zero until then. last is the
	// ts of the latest reading accepted.
	first streamset.Info
	last  time.Time
	// jsm retains newer configuration fields that legacy nats.StreamInfo does not expose.
	config api.StreamConfig
	// failed is the verifier's failure, once it has one, which every later Verify answers.
	failed error
}

// Start begins the verification of source's stream on nc, the connection the restore's command
// reads the hub on, at the moment its restore returned: the settle limit (SettleLimit) runs from
// now. It sends nothing; Verify does.
func Start(nc *nats.Conn, source Source) *Verifier {
	return start(nc, source, SettleLimit)
}

// start is Start with limit as the settle limit.
func start(nc *nats.Conn, source Source, limit time.Duration) *Verifier {
	return &Verifier{nc: nc, source: source, limit: limit, settled: time.Now().Add(limit)}
}

// Verify checks the restored stream using owned connections with nc's options and caller context,
// and answers the exact T_c STREAM.INFO taken after the verification snapshot's last chunk.
// Its first call fixes T_r before any snapshot. Each call takes a snapshot of
// its own into a scratch directory, compares it with the archive's data file, and removes the
// directory whatever happens. Records due by T_r found still present, with every other check
// passed, send it to take another snapshot and reading, settlePoll later, until the settle limit;
// past it, and at any other failure, the verifier fails for good, and this and every later call
// answer that failure with no request.
func (v *Verifier) Verify(ctx context.Context) (streamset.Info, error) {
	if v.failed != nil {
		return streamset.Info{}, v.failed
	}
	closing, err := v.verify(ctx)
	if err != nil {
		v.failed = fmt.Errorf("the restored %s does not verify against its archive: %w", v.source.Stream, err)
		return streamset.Info{}, v.failed
	}
	return closing, nil
}

// verify is one Verify: T_r's reading first when none was taken, then attempts until one passes,
// fails other than with expired records still present, or the settle limit ends the attempts.
func (v *Verifier) verify(ctx context.Context) (streamset.Info, error) {
	for {
		closing, err := v.attempt(ctx)
		if !errors.Is(err, archivecheck.ErrExpiredStillPresent) {
			return closing, err
		}
		if err := v.settle(ctx, err); err != nil {
			return streamset.Info{}, err
		}
	}
}

// settle waits settlePoll, or until the settle limit when that comes first, after an attempt that
// found expired records still present (expired), and fails once the limit has passed, before or
// after the wait, so no attempt starts at or after the limit.
func (v *Verifier) settle(ctx context.Context, expired error) error {
	wait := min(settlePoll, time.Until(v.settled))
	if wait > 0 {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w, and the wait for their removal ended: %w", expired, context.Cause(ctx))
		case <-timer.C:
		}
	}
	if time.Now().Before(v.settled) {
		return nil
	}
	return fmt.Errorf("%w %s after the restore returned, its settle limit", expired, v.limit)
}

// attempt uses jsm.go's snapshot path on an owned connection with the operator's exact
// credential, inbox prefix, client name and dialer. Closing that connection on cancellation also
// cancels jsm's LoadStream/start requests, which otherwise use context.Background internally.
// Requests keep their own bounds; the whole transfer takes only the caller's context.
// Every return closes the connection and removes the owned snapshot directory.
func (v *Verifier) attempt(ctx context.Context) (closing streamset.Info, err error) {
	if err := ctx.Err(); err != nil {
		return streamset.Info{}, err
	}
	if v.nc == nil {
		return streamset.Info{}, errors.New("verification has no NATS connection")
	}
	scratch, err := os.MkdirTemp("", "envoy-restore-verify-")
	if err != nil {
		return streamset.Info{}, err
	}
	defer func() {
		if removeErr := os.RemoveAll(scratch); removeErr != nil {
			closing, err = streamset.Info{}, notRemoved(scratch, removeErr, err)
		}
	}()
	opts := v.nc.Opts
	opts.AllowReconnect, opts.MaxReconnect = false, 0
	opts.DisconnectedErrCB, opts.ReconnectedCB, opts.ClosedCB = nil, nil, nil
	requestWait := snapshotRequest
	if deadline, ok := ctx.Deadline(); ok {
		requestWait = min(requestWait, time.Until(deadline))
		opts.Timeout = min(opts.Timeout, requestWait)
	}
	conn, err := opts.Connect()
	if err != nil {
		return streamset.Info{}, fmt.Errorf("connect for verification of %s: %w", v.source.Stream, err)
	}
	stop := context.AfterFunc(ctx, conn.Close)
	defer stop()
	defer conn.Close()
	validation := snapshotValidation{v: v}
	mgr, err := jsm.New(conn, jsm.WithTimeout(requestWait), jsm.WithAPIValidation(&validation))
	if err != nil {
		return streamset.Info{}, err
	}
	stream, err := mgr.LoadStream(v.source.Stream)
	if err != nil {
		return streamset.Info{}, fmt.Errorf("load %s for its verification snapshot: %w", v.source.Stream, err)
	}
	dir := filepath.Join(scratch, "snapshot")
	if _, err := stream.SnapshotToDirectory(ctx, dir); err != nil {
		return streamset.Info{}, fmt.Errorf("the verification snapshot of %s: %w", v.source.Stream, err)
	}
	if _, err := mgr.LoadStream(v.source.Stream); err != nil {
		return streamset.Info{}, fmt.Errorf("T_c's reading: %w", err)
	}
	closing = validation.info
	data, err := jsm.SnapshotDataPath(dir)
	if err != nil {
		return streamset.Info{}, fmt.Errorf("the verification snapshot of %s: %w", v.source.Stream, err)
	}
	if err := v.compare(ctx, data, closing.TimeStamp); err != nil {
		return streamset.Info{}, err
	}
	return closing, nil
}

// snapshotValidation checks every jsm STREAM.INFO before LoadStream dereferences the response.
// Its first read fixes T_r; the read after the final snapshot chunk supplies the exact T_c info
// returned to Postcheck. The existing streamset decoder retains ts and schedules. Comparing the
// full jsm configuration also protects fields that legacy nats.StreamInfo does not expose.
type snapshotValidation struct {
	v    *Verifier
	info streamset.Info
}

func (s *snapshotValidation) ValidateStruct(data any, _ string) (bool, []string) {
	if err := s.validate(data); err != nil {
		return false, []string{err.Error()}
	}
	return true, nil
}

func (s *snapshotValidation) validate(data any) error {
	switch answer := data.(type) {
	case api.JSApiStreamInfoResponse:
		if answer.StreamInfo == nil {
			return errors.New("STREAM.INFO carried no stream info")
		}
		raw, err := json.Marshal(answer.StreamInfo)
		if err != nil {
			return err
		}
		var info streamset.Info
		if err := json.Unmarshal(raw, &info); err != nil {
			return err
		}
		if err := s.v.accept(info); err != nil {
			return err
		}
		if s.v.config.Name != "" && !reflect.DeepEqual(s.v.config, answer.Config) {
			return fmt.Errorf("the reading of %s shows another configuration than T_r's", s.v.source.Stream)
		}
		if s.v.config.Name == "" {
			s.v.config = answer.Config
		}
		s.info = info
		return nil
	case api.JSApiStreamSnapshotResponse:
		if answer.Config.Name != s.v.source.Stream || answer.State.LastSeq != s.v.source.LastSeq {
			return fmt.Errorf("verification snapshot names stream %q at last_seq %d, want %s at %d",
				answer.Config.Name, answer.State.LastSeq, s.v.source.Stream, s.v.source.LastSeq)
		}
		return nil
	default:
		return fmt.Errorf("unexpected verification API response %T", data)
	}
}

// notRemoved is the failure of an attempt whose scratch directory could not be removed, after the
// attempt's own failure, attempted, when it had one. attempted is written as text, not wrapped,
// so expired records it found do not send the verifier to another attempt.
func notRemoved(scratch string, removeErr, attempted error) error {
	removed := fmt.Errorf("remove the verification snapshot's directory %s: %w", scratch, removeErr)
	if attempted == nil {
		return removed
	}
	return fmt.Errorf("%w, after the attempt failed: %v", removed, attempted)
}

// accept refuses a reading the verification cannot take, and else records it: as T_r's when it is
// the first, and as the latest. Each reading needs a leader that takes writes
// (bus.LeaderNotServing), the server's ts, a raft group when the stream has more than one copy, a
// ts not before its leader_since, and the archive's last sequence. A later reading also needs the
// first reading's leader, leader_since and raft group, created and configuration, and a ts not
// before the previous reading's.
func (v *Verifier) accept(info streamset.Info) error {
	name := v.source.Stream
	if info.Config.Name != name {
		return fmt.Errorf("the reading of %s names stream %q", name, info.Config.Name)
	}
	if why := bus.LeaderNotServing(&info.StreamInfo); why != "" {
		return fmt.Errorf("the reading of %s has no leader that takes writes: %s", name, why)
	}
	at, cluster := info.TimeStamp, info.Cluster
	switch {
	case at.IsZero():
		return fmt.Errorf("the reading of %s carries no server ts", name)
	case info.Created.IsZero():
		return fmt.Errorf("the reading of %s carries no created identity", name)
	case info.Config.Replicas < 1:
		return fmt.Errorf("the reading of %s carries no valid replica count", name)
	case info.Config.Replicas > 1 && cluster.RaftGroup == "":
		return fmt.Errorf("the reading of %s, a stream of %d copies, names no raft group", name, info.Config.Replicas)
	case cluster.LeaderSince != nil && cluster.LeaderSince.IsZero():
		return fmt.Errorf("the reading of %s carries a zero leader_since", name)
	case cluster.LeaderSince != nil && at.Before(*cluster.LeaderSince):
		return fmt.Errorf("the reading of %s has ts %s, before its leader's leader_since %s", name, stamp(at), stamp(*cluster.LeaderSince))
	case info.State.LastSeq != v.source.LastSeq:
		return fmt.Errorf("the reading of %s shows last_seq %d, and its archive's is %d", name, info.State.LastSeq, v.source.LastSeq)
	}
	if v.first.TimeStamp.IsZero() {
		v.first, v.last = info, at
		return nil
	}
	first := v.first
	switch {
	case !sameTenure(first.Cluster, cluster):
		return fmt.Errorf("the reading of %s is of %s, and T_r's of %s", name, tenure(cluster), tenure(first.Cluster))
	case at.Before(v.last):
		return fmt.Errorf("the reading of %s has ts %s, before the previous reading's %s", name, stamp(at), stamp(v.last))
	case !info.Created.Equal(first.Created):
		return fmt.Errorf("the reading of %s shows created %s, and T_r's %s: another stream holds its name", name, stamp(info.Created), stamp(first.Created))
	case !reflect.DeepEqual(info.Config, first.Config) || info.AllowMsgSchedules != first.AllowMsgSchedules:
		return fmt.Errorf("the reading of %s shows another configuration than T_r's", name)
	}
	v.last = at
	return nil
}

// sameTenure reports whether a and b name the same lead: the same leader, leader_since and raft
// group. A lead that passed to another member and back has another leader_since.
func sameTenure(a, b *nats.ClusterInfo) bool {
	if a.Leader != b.Leader || a.RaftGroup != b.RaftGroup || (a.LeaderSince == nil) != (b.LeaderSince == nil) {
		return false
	}
	return a.LeaderSince == nil || a.LeaderSince.Equal(*b.LeaderSince)
}

// tenure names cluster's lead as a reading reports it.
func tenure(cluster *nats.ClusterInfo) string {
	since := "no leader_since"
	if cluster.LeaderSince != nil {
		since = "leader_since " + stamp(*cluster.LeaderSince)
	}
	return fmt.Sprintf("leader %s with %s in raft group %q", cluster.Leader, since, cluster.RaftGroup)
}

// compare compares the restored stream's snapshot data file at restored with the archive's data
// file (archivecheck.Compare), records due by T_r required absent and records due after through,
// T_c, required present, at the archive's max_age. It reads the archive's file whole even when the
// comparison stops early, and refuses it unless it hashes to the archive's sha256, before any
// result of the comparison; then the comparison's failure; then an archive whose data does not end
// at the archive's last sequence. Cancellation or an unreadable file fails closed rather than
// claiming a full hash from a partial read.
func (v *Verifier) compare(ctx context.Context, restored string, through time.Time) error {
	original, err := os.Open(v.source.Data)
	if err != nil {
		return fmt.Errorf("open the archive's data file: %w", err)
	}
	defer original.Close()
	snapshot, err := os.Open(restored)
	if err != nil {
		return fmt.Errorf("open the verification snapshot's data file: %w", err)
	}
	defer snapshot.Close()
	hash := sha256.New()
	archive := io.TeeReader(contextReader{ctx: ctx, r: original}, hash)
	observed, compared := archivecheck.Compare(archive, contextReader{ctx: ctx, r: snapshot}, archivecheck.Policy{
		MustBeAbsentThrough: v.first.TimeStamp, MustBePresentAfter: through, MaxAge: v.source.MaxAge,
	})
	if _, err := io.Copy(io.Discard, archive); err != nil {
		return fmt.Errorf("read the archive's data file %s: %w", v.source.Data, err)
	}
	if sum := hex.EncodeToString(hash.Sum(nil)); sum != v.source.SHA256 {
		found := ""
		if compared != nil {
			found = ", and the comparison found: " + compared.Error()
		}
		return fmt.Errorf("the archive's data file %s hashes to %s, not the sha256 its backup recorded, %s%s", v.source.Data, sum, v.source.SHA256, found)
	}
	if compared != nil {
		return compared
	}
	if observed.Original.LastSeq != v.source.LastSeq {
		return fmt.Errorf("the archive's data ends at last_seq %d, and the archive records %d", observed.Original.LastSeq, v.source.LastSeq)
	}
	return nil
}

// contextReader keeps disk comparison and full-original draining within the caller's cancellation.
type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

// stamp is t in UTC as RFC 3339 with its nanoseconds.
func stamp(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}
