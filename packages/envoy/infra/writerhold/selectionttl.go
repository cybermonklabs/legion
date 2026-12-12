package writerhold

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/holdrecord"
)

// The selection bucket's TTL audit and its held rewrite, two words of `envoy-infra hold`, since each
// runs as the hold's operator: a record of envoy_session_consumers written before the build that
// writes each record with a Nats-TTL carries none and never leaves, so the bucket's 30-day bound
// stands only once no session's or durable's record without one is left, and only after the writer
// cutoff (packages/envoy/scripts/selection-ttl-cutoff.sh, BROKER_NATS_REQUIRE_SELECTION_TTL), since
// an older build still writes such records: an audit made before the cutoff admits no bound.
//
// selection-ttl-audit reads every key of the bucket with STREAM.MSG.GET on the operator's own
// connection outside any hold, under the released grant (natsgrant.Operator, whose every phase
// holds the bucket's stored-message get), and writes nothing; the topology's grant
// (natsgrant.Topology), which `topology check` runs under, holds no stored-message get and cannot
// read a header. selection-ttl-rewrite writes each such record again, as it is, with the record
// TTL, each at the revision it read, inside a selection-ttl hold (RunHeld), and leaves the sentinel
// and the barrier as they are; it never deletes or makes the bucket again.

// sessionConsumersStream is the selection bucket's stream, KV_envoy_session_consumers.
const sessionConsumersStream = kvStreamPrefix + consumernames.SessionBucket

// cutoffNote is the line a clean audit prints before its verdict.
const cutoffNote = "this audit admits the 30-day bound of " + sessionConsumersStream + " only when it was made after a passing final cutoff read " +
	"(packages/envoy/scripts/selection-ttl-cutoff.sh final): an older build writes records without a Nats-TTL until then"

// readSelectionTTL is the audit's read of the selection bucket on nc
// (consumernames.KVStore.AuditTTL). A permissions violation the server sends nc ends the read at
// once, with the violation, which names the subject refused, in its error: a request the server
// refuses under the connection's grant draws no answer, only that asynchronous error, and would
// otherwise wait out its bound.
func readSelectionTTL(ctx context.Context, nc *nats.Conn) (consumernames.TTLAudit, error) {
	work, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	previous := nc.ErrorHandler()
	nc.SetErrorHandler(func(c *nats.Conn, s *nats.Subscription, err error) {
		if errors.Is(err, nats.ErrPermissionViolation) {
			cancel(err)
		}
		if previous != nil {
			previous(c, s, err)
		}
	})
	defer nc.SetErrorHandler(previous)
	audit, err := consumernames.NewKVStore(consumernames.ConnRequester{Conn: nc}).AuditTTL(work)
	if cause := context.Cause(work); err != nil && errors.Is(cause, nats.ErrPermissionViolation) {
		return consumernames.TTLAudit{}, fmt.Errorf("%w (%w)", cause, err)
	}
	return audit, err
}

// releasedTTLAudit is the audit's read on an operator connection of its own, closed before it
// returns. Anything it cannot read is UNKNOWN.
func releasedTTLAudit(ctx context.Context, op *Operator) (consumernames.TTLAudit, error) {
	nc, err := op.Connect(ctx)
	if err != nil {
		return consumernames.TTLAudit{}, unknownf(StepTTLAudit, err, "connect to the hub as the operator")
	}
	defer nc.Close()
	audit, err := readSelectionTTL(ctx, nc)
	if err != nil {
		return consumernames.TTLAudit{}, unknownf(StepTTLAudit, err, "read every key of %s", sessionConsumersStream)
	}
	return audit, nil
}

// selectionTTLAudit is `hold selection-ttl-audit`: the audit's read as the operator outside any
// hold, its report, and its verdict, CLEAN when the bucket is absent or keeps no session's or
// durable's record for good, and otherwise a refusal naming how many it keeps (exit 1).
func selectionTTLAudit(ctx context.Context, op *Operator, stdout io.Writer) error {
	audit, err := releasedTTLAudit(ctx, op)
	if err != nil {
		return err
	}
	printTTLAudit(stdout, audit)
	if n := len(audit.Untimed); n > 0 {
		fmt.Fprintln(stdout, "selection-ttl-audit: UNTIMED")
		return refusef(StepTTLAudit, "%d session or durable records of %s carry no Nats-TTL and never leave: once the final cutoff read passes, envoy-infra hold selection-ttl-rewrite writes each again with one",
			n, sessionConsumersStream)
	}
	fmt.Fprintln(stdout, cutoffNote)
	fmt.Fprintln(stdout, "selection-ttl-audit: CLEAN")
	return nil
}

// printTTLAudit prints audit: each system key as read, each key of no kind this build writes, each
// record kept for good, each by its key and revision and never its value, and a count of what it
// read. A key and a TTL are quoted, since any client holding a JetStream API grant can choose them.
func printTTLAudit(stdout io.Writer, audit consumernames.TTLAudit) {
	if audit.Absent {
		fmt.Fprintf(stdout, "ABSENT %s: the bucket's stream does not exist, so it keeps no record\n", sessionConsumersStream)
		return
	}
	for _, k := range audit.System {
		fmt.Fprintf(stdout, "%s %q: revision %d, %s (a system key, which carries no Nats-TTL by design)\n", strings.ToUpper(string(k.Kind)), k.Key, k.Revision, ttlText(k))
	}
	for _, k := range audit.Other {
		fmt.Fprintf(stdout, "OTHER %q: revision %d, %s (no session's or durable's record, not counted)\n", k.Key, k.Revision, ttlText(k))
	}
	for _, k := range audit.Untimed {
		fmt.Fprintf(stdout, "UNTIMED %s %q: revision %d, %s\n", k.Kind, k.Key, k.Revision, ttlText(k))
	}
	fmt.Fprintf(stdout, "read %d session records and %d durable records of %s through sequence %d: %d kept for good\n",
		audit.Counts[consumernames.KindSession], audit.Counts[consumernames.KindDurable], sessionConsumersStream, audit.LastSeq, len(audit.Untimed))
}

// ttlText is k's Nats-TTL as a report line names it, and its marker's kind for a marker.
func ttlText(k consumernames.StoredKey) string {
	text := "no Nats-TTL"
	if k.TTL != "" {
		text = "Nats-TTL " + strconv.Quote(k.TTL)
	}
	if k.Marker != "" {
		text += ", a " + strconv.Quote(k.Marker) + " marker"
	}
	return text
}

// The final cutoff read's text, as packages/envoy/scripts/lib/selection-ttl-cutoff-judge.jq prints
// it: its verdict line, the finding lines that fail or stop a read, and the part of its one PASS
// line that only the final read prints, around the switch time it was given (--switched-at) and
// the whole minutes it began after it.
const (
	cutoffPassVerdict   = "selection-ttl-cutoff: PASS"
	cutoffSwitchedText  = ", each opened after the switch at "
	cutoffBeganText     = ", the read began "
	cutoffMinutesText   = " min after it"
	cutoffSwitchedForm  = "2006-01-02T15:04:05Z"
	cutoffFinalReadWait = time.Hour
)

// cutoffRead is the passing final cutoff read the rewrite takes as its evidence (readCutoffRead):
// the SHA-256 of the read's whole output, when the setting went on, and the earliest the read
// began by its own account, the switch and the whole minutes it names after it.
type cutoffRead struct {
	SHA256     string
	SwitchedAt time.Time
	Began      time.Time
}

// inputs are the rewrite's intent's inputs: the cutoff read it was given and the bucket.
func (c cutoffRead) inputs() map[string]string {
	return map[string]string{
		"bucket":             consumernames.SessionBucket,
		"cutoff_read_sha256": c.SHA256,
		"cutoff_switched_at": c.SwitchedAt.Format(time.RFC3339),
		"cutoff_read_began":  c.Began.Format(time.RFC3339),
	}
}

// readCutoffRead reads the file at path, the standard output of `selection-ttl-cutoff.sh final`
// saved whole, as the rewrite's evidence that the writer cutoff passed, whose order the decision
// sets: the TTL build everywhere, the setting on (switchedAt, the read's own --switched-at), an
// hour, the final read, and only then the audit and the rewrite. The operator's grant reads no
// hub server's monitoring port, so the rewrite cannot make the read itself; it takes the read's
// own text, and its intent records the text's SHA-256 and times, so the signed journal names the
// read that admitted it. The file must end with the verdict `selection-ttl-cutoff: PASS`, hold no
// FAIL, UNKNOWN or STATIC WRITER line, and hold exactly one PASS line, the final read's after the
// switch at switchedAt, which began at least an hour after it and not after now. Anything else is a
// refusal naming why, and nothing connects: a pre-switch read, a read of another switch, a failed
// or unknown read, and an audit before the cutoff each admit no bound.
func readCutoffRead(path, switchedAt string, now time.Time) (cutoffRead, error) {
	switched, err := time.Parse(cutoffSwitchedForm, switchedAt)
	if err != nil {
		return cutoffRead{}, refusef(StepPreflight, "--cutoff-switched-at %q is no time of the form YYYY-MM-DDTHH:MM:SSZ, the form the cutoff read's --switched-at takes", switchedAt)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return cutoffRead{}, refusef(StepPreflight, "read the cutoff read --cutoff-read %s: %v", path, err)
	}
	var lines []string
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 || lines[len(lines)-1] != cutoffPassVerdict {
		return cutoffRead{}, refusef(StepPreflight, "the cutoff read %s does not end with %q: only a passing final read admits the rewrite", path, cutoffPassVerdict)
	}
	var passes []string
	for _, line := range lines[:len(lines)-1] {
		for _, finding := range []string{"FAIL: ", "UNKNOWN: ", "STATIC WRITER: "} {
			if strings.HasPrefix(line, finding) {
				return cutoffRead{}, refusef(StepPreflight, "the cutoff read %s holds a %s line: only a passing final read admits the rewrite", path, strings.TrimSuffix(finding, ": "))
			}
		}
		if strings.HasPrefix(line, "PASS: ") {
			passes = append(passes, line)
		}
	}
	if len(passes) != 1 {
		return cutoffRead{}, refusef(StepPreflight, "the cutoff read %s holds %d PASS lines, and a read prints one", path, len(passes))
	}
	_, began, ok := strings.Cut(passes[0], cutoffSwitchedText+switchedAt+cutoffBeganText)
	if !ok {
		return cutoffRead{}, refusef(StepPreflight, "the cutoff read %s is no final read after the switch at %s: a pre-switch read, or a read of another switch, admits no rewrite", path, switchedAt)
	}
	minutesText, _, ok := strings.Cut(began, cutoffMinutesText)
	minutes, err := strconv.Atoi(minutesText)
	if !ok || err != nil || minutes < 0 {
		return cutoffRead{}, refusef(StepPreflight, "the cutoff read %s does not say how many minutes after the switch it began", path)
	}
	after := time.Duration(minutes) * time.Minute
	if after < cutoffFinalReadWait {
		return cutoffRead{}, refusef(StepPreflight, "the cutoff read %s began %s after the switch at %s, less than the %s the final read waits", path, after, switchedAt, cutoffFinalReadWait)
	}
	start := switched.Add(after)
	if start.After(now) {
		return cutoffRead{}, refusef(StepPreflight, "the cutoff read %s began at %s by its own account, after now (%s)", path, start.Format(time.RFC3339), now.UTC().Format(time.RFC3339))
	}
	sum := sha256.Sum256(data)
	return cutoffRead{SHA256: hex.EncodeToString(sum[:]), SwitchedAt: switched, Began: start}, nil
}

// selectionTTLRewrite is `hold selection-ttl-rewrite`, given evidence, the passing final cutoff
// read. With no --hold it first makes the audit outside a hold, and when the bucket is absent or
// keeps no record for good, it says so and sets no hold, as `buckets create` sets none when every
// bucket exists. Otherwise it runs the rewrite (ttlRewrite) inside the hold --hold names, or a
// selection-ttl hold it prepares and sets (RunHeld), whose intent records the evidence. The hold
// stays set: `hold release` ends it, and an audit after the release admits the bound once it reads
// CLEAN.
func selectionTTLRewrite(ctx context.Context, records *holdrecord.Client, op *Operator, o options, evidence cutoffRead, stdout io.Writer) error {
	if o.holdID == "" {
		audit, err := releasedTTLAudit(ctx, op)
		if err != nil {
			return err
		}
		if len(audit.Untimed) == 0 {
			printTTLAudit(stdout, audit)
			fmt.Fprintf(stdout, "%s keeps no record without a Nats-TTL: nothing to rewrite, so no hold is set\n", sessionConsumersStream)
			return nil
		}
	}
	r := &ttlRewrite{stdout: stdout}
	_, err := RunHeld(ctx, records, op, HeldCommand{
		Workflow: holdrecord.WorkflowSelectionTTL,
		Command:  holdrecord.CommandSelectionTTLRewrite,
		HoldID:   o.holdID,
		Reason:   o.reason,
		// A bucket that does not exist keeps no record: the rewrite reads it absent and writes
		// nothing, and it is never made here.
		Absent: []string{sessionConsumersStream},
		Inputs: evidence.inputs(),
		Change: r.change,
		Reads:  r.reads,
	}, stdout)
	if err != nil {
		return err
	}
	fmt.Fprintln(stdout, "once the hold is released, envoy-infra hold selection-ttl-audit must read CLEAN: the bound stands on that audit")
	return nil
}

// ttlRewrite is the rewrite's change inside its hold: what it prints to, and whether its audit
// read the bucket, which a stop after an UNKNOWN names.
type ttlRewrite struct {
	stdout io.Writer
	read   bool
}

// reads is what the rewrite read since its intent (HeldCommand.Reads).
func (r *ttlRewrite) reads() []string {
	if r.read {
		return []string{"every key of " + sessionConsumersStream}
	}
	return nil
}

// change is the rewrite on nc, the operator's connection under the held grant: the audit again,
// inside the hold, and for each session's or durable's record it names kept for good,
// consumernames.KVStore.RewriteWithTTL at the revision the audit read. A record written again since
// that read (consumernames.ErrConflict) is left as that newer write, and one gone since
// (consumernames.ErrNoRecord) as it is, each counted and printed. The sentinel, the barrier and
// every other key are left as they are, and so is every record that expires already. Each rewrite
// replaces its key's one message, so the change states its writes to the postcheck, each a
// replaced key. Its done entry's outputs count what it read and did, through which sequence it
// read, and the SHA-256 of its REWRITTEN lines, each `REWRITTEN <kind> <key>: revision <read>, now
// revision <new> with Nats-TTL <RecordTTL>`, which it prints. A rewrite it cannot read or whose
// answer did not come stops it UNKNOWN, its stop naming what it rewrote before (a *Left): such a
// write may have landed.
func (r *ttlRewrite) change(ctx context.Context, nc *nats.Conn, _ string) (map[string]Change, map[string]string, error) {
	audit, err := readSelectionTTL(ctx, nc)
	if err != nil {
		return nil, nil, unknownf(StepTTLAudit, err, "read every key of %s under the held grant", sessionConsumersStream)
	}
	r.read = true
	printTTLAudit(r.stdout, audit)
	store := consumernames.NewKVStore(consumernames.ConnRequester{Conn: nc})
	digest := sha256.New()
	var rewritten, newer, gone uint64
	for _, k := range audit.Untimed {
		revision, err := store.RewriteWithTTL(ctx, k.Key, k.Revision)
		switch {
		case err == nil:
			rewritten++
			line := fmt.Sprintf("REWRITTEN %s %q: revision %d, now revision %d with Nats-TTL %s", k.Kind, k.Key, k.Revision, revision, consumernames.RecordTTL)
			fmt.Fprintln(r.stdout, line)
			fmt.Fprintln(digest, line)
		case errors.Is(err, consumernames.ErrConflict):
			newer++
			fmt.Fprintf(r.stdout, "NEWER %s %q: written again since revision %d, and left as that write\n", k.Kind, k.Key, k.Revision)
		case errors.Is(err, consumernames.ErrNoRecord):
			gone++
			fmt.Fprintf(r.stdout, "GONE %s %q: gone since revision %d\n", k.Kind, k.Key, k.Revision)
		default:
			return nil, nil, &Left{
				What: fmt.Sprintf("%s: %d records written again with Nats-TTL %s (sha256 %s of their REWRITTEN lines), and the rewrite of %q at revision %d unanswered, which may have landed",
					sessionConsumersStream, rewritten, consumernames.RecordTTL, digestHex(digest), k.Key, k.Revision),
				Err: unknownf(StepTTLAudit, err, "write %q again at revision %d", k.Key, k.Revision),
			}
		}
	}
	fmt.Fprintf(r.stdout, "%s: %d records written again with Nats-TTL %s, %d written again since the read, %d gone since\n",
		sessionConsumersStream, rewritten, consumernames.RecordTTL, newer, gone)
	outputs := map[string]string{
		"untimed_read":     strconv.Itoa(len(audit.Untimed)),
		"rewritten":        strconv.FormatUint(rewritten, 10),
		"newer":            strconv.FormatUint(newer, 10),
		"gone":             strconv.FormatUint(gone, 10),
		"read_through_seq": strconv.FormatUint(audit.LastSeq, 10),
		"rewritten_sha256": digestHex(digest),
	}
	if rewritten == 0 {
		return nil, outputs, nil
	}
	return map[string]Change{sessionConsumersStream: {Kind: ChangeKept, Writes: rewritten, Replaced: rewritten}}, outputs, nil
}

// digestHex is the hex SHA-256 digest holds so far.
func digestHex(digest hash.Hash) string { return hex.EncodeToString(digest.Sum(nil)) }
