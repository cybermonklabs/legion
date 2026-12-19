//go:build multiprocess

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/auditexport"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

// auditRoundFailed is the line an exporter logs for a round that left work unexported
// (auditexport.Exporter.Run); its error field says why, in text that can carry row positions,
// object keys and server messages, so evidence keeps only its class (auditRoundErrorClass).
const auditRoundFailed = "audit export: a round left work unexported"

// auditSQLState finds the code pgx's PgError writes at the end of its text.
var auditSQLState = regexp.MustCompile(`\(SQLSTATE ([0-9A-Z]{5})\)`)

// auditProjectionCode finds the fixed code audit.ProjectionError writes, the pure projection's
// own refusal: a word of its source, never of the row.
var auditProjectionCode = regexp.MustCompile(`audit projection: ([a-z0-9_]+) at output byte [0-9]+`)

// auditBatchPosition is the batch's refusal of a row that does not follow its last position
// (auditexport.Batch.Add): the row's position and the batch's, each a phase letter and its
// fixed-width transaction and audit ids.
var auditBatchPosition = regexp.MustCompile(`audit archive row ([a-z])-([0-9]{20}-[0-9]{19}): not after the batch's last position ([a-z])-([0-9]{20}-[0-9]{19})`)

// auditBatchPositionClass is every class auditBatchPositionRelation names.
var auditBatchPositionClass = regexp.MustCompile(`^batch-position-(same|behind|ahead)-[a-z]{2}$`)

// auditBatchPositionRelation is the class of a batch-position refusal: how the refused row's
// position stands to the batch's last one, the same, behind it, or after it in the order the text
// gives, which leaves a row of another generation as the refusal's one cause, then the two
// phases' letters. It keeps neither position.
func auditBatchPositionRelation(m []string) string {
	relation := "same"
	switch strings.Compare(m[1]+m[2], m[3]+m[4]) {
	case -1:
		relation = "behind"
	case 1:
		relation = "ahead"
	}
	return "batch-position-" + relation + "-" + m[1] + m[3]
}

// auditRoundErrorClasses are the classes auditRoundErrorClass names after a SQLSTATE, each with
// the text it is matched by, first match winning. Where this module or the standard library names
// the error, the text is that error's own, which a wrapping error carries as errors.Is matches it:
// the exporter's and the store's refusals first, then the transport's failures, then any other
// archive storage failure, then a bare end of input.
var auditRoundErrorClasses = []struct{ class, text string }{
	{"cursor-ahead", store.ErrAuditExportCursorAhead.Error()},
	{"cursor-anchor-missing", store.ErrAuditExportAnchorMissing.Error()},
	{"beyond-horizon", store.ErrAuditExportBeyondHorizon.Error()},
	{"projection-row-missing", store.ErrAuditProjectionRowMissing.Error()},
	{"run-left", store.ErrAuditProjectionRunLeft.Error()},
	{"run-ended", store.ErrAuditProjectionRunEnded.Error()},
	{"unsupported-version", auditexport.ErrUnsupportedVersion.Error()},
	{"archive-size-limit", auditexport.ErrTooLarge.Error()},
	{"archive-collision", auditexport.ErrCollision.Error()},
	{"archive-incomplete", "audit archive " + auditexport.ErrIncomplete.Error() + ":"},
	{"archive-corrupt", "audit archive " + auditexport.ErrCorrupt.Error() + ":"},
	{"archive-foreign", "audit archive " + auditexport.ErrForeign.Error() + ":"},
	{"projection-no-progress", "projection window made no valid progress"},
	{"projection-continuity", "store: the projection"},
	{"projection-continuity", "store: a projection FETCH answered"},
	{"projection-continuity", "store: a projection span row"},
	{"projection-continuity", "store: an invalid projection source position"},
	{"projection-continuity", "store: the run's cursor"},
	{"projection-continuity", "store: a run's"},
	{"projection-continuity", "store: the run read"},
	{"projection-continuity", "store: a projection native row"},
	{"projection-continuity", "store: an audit projection read of a run row"},
	{"run-not-candidate", "is not a candidate of the batch after the last one its runs read"},
	{"context-deadline", context.DeadlineExceeded.Error()},
	{"canceled", context.Canceled.Error()},
	{"unexpected-eof", io.ErrUnexpectedEOF.Error()},
	{"connection-reset", syscall.ECONNRESET.Error()},
	{"connection-refused", syscall.ECONNREFUSED.Error()},
	{"broken-pipe", syscall.EPIPE.Error()},
	{"io-timeout", "i/o timeout"},
	{"closed-connection", "use of closed network connection"},
	{"conn-closed", "conn closed"},
	{"conn-busy", "conn busy"},
	{"pool-closed", "closed pool"},
	{"archive-framing", "audit archive batch: candidate framing"},
	{"archive-storage", "archive object"},
	{"eof", io.EOF.Error()},
}

// auditRoundErrorOther is the class of an error no class matches: "other:" and that error's
// format words (auditFormatWords).
const auditRoundErrorOther = "other"

// auditQuoted is a quoted value in an error's text: a value a format put between quotes.
var auditQuoted = regexp.MustCompile("\"[^\"]*\"|'[^']*'|`[^`]*`")

// auditFormatWords is what of an error's text names which failure it was and holds none of its
// values: its words of two to fourteen lowercase letters, in order, at most twenty, once each in
// a row. Every quoted value is dropped first, and so is every word holding a capital letter, a
// digit or other punctuation, which is where a position, key, identity, URL or credential shape
// of a format's values stands.
func auditFormatWords(err string) string {
	var words []string
	for _, word := range strings.FieldsFunc(auditQuoted.ReplaceAllString(err, " "), func(r rune) bool { return r == ' ' || r == ':' || r == ',' || r == ';' || r == '(' || r == ')' }) {
		plain := len(word) >= 2 && len(word) <= 14
		for _, r := range word {
			plain = plain && r >= 'a' && r <= 'z'
		}
		if plain && (len(words) == 0 || words[len(words)-1] != word) {
			words = append(words, word)
		}
		if len(words) == 20 {
			break
		}
	}
	return strings.Join(words, " ")
}

// auditRoundErrorClass classifies a failed round's logged error and keeps none of its values:
// "sqlstate-" and the code of the first `(SQLSTATE XXXXX)` it carries, otherwise the batch's
// position refusal by its relation (auditBatchPositionRelation), otherwise the first class of
// auditRoundErrorClasses whose text it holds, otherwise "projection-" and the pure projection's
// code, otherwise "other:" and its format words; "" for no error.
func auditRoundErrorClass(err string) string {
	if err == "" {
		return ""
	}
	if code := auditSQLState.FindStringSubmatch(err); code != nil {
		return "sqlstate-" + code[1]
	}
	if m := auditBatchPosition.FindStringSubmatch(err); m != nil {
		return auditBatchPositionRelation(m)
	}
	for _, c := range auditRoundErrorClasses {
		if strings.Contains(err, c.text) {
			return c.class
		}
	}
	if code := auditProjectionCode.FindStringSubmatch(err); code != nil {
		return "projection-" + code[1]
	}
	return auditRoundErrorOther + ":" + auditFormatWords(err)
}

// auditFailedRoundClasses is the class of each round log reports failing after its first after
// such rounds, in order.
func auditFailedRoundClasses(log string, after int) []string {
	rows := recordsWith(log, auditRoundFailed, nil)
	if len(rows) <= after {
		return nil
	}
	classes := make([]string, 0, len(rows)-after)
	for _, row := range rows[after:] {
		err, _ := row["error"].(string)
		classes = append(classes, auditRoundErrorClass(err))
	}
	return classes
}

// A failed round's error is kept as its class: the code of a server error, or one fixed class of
// the exporter's own refusals, the transport's failures, archive storage and end of input,
// matched in the text each wrapping keeps, or, for an error no class names, its lowercase format
// words; none of its values, which are row positions, object keys, server messages, connection
// parameters and credentials.
func TestAuditRoundErrorClassKeepsNoValueOfTheText(t *testing.T) {
	t.Parallel()
	key := "audit/0b1c/row-7/part-0"
	for _, c := range []struct{ err, want string }{
		{"", ""},
		{"audit generation 0b1c: audit archive row 1/7: audit projection of audit row 7: ERROR: cursor can only scan forward (SQLSTATE 55000)", "sqlstate-55000"},
		{"audit generation 0b1c: audit row 1/7: context canceled: ERROR: canceling statement due to user request (SQLSTATE 57014)", "sqlstate-57014"},
		{fmt.Errorf("audit generation 0b1c: %w", fmt.Errorf("%w: generation 0b1c's cursor 9/7, snapshot xmax 5", store.ErrAuditExportCursorAhead)).Error(), "cursor-ahead"},
		{fmt.Errorf("%w: generation 0b1c's cursor 9/7", store.ErrAuditExportAnchorMissing).Error(), "cursor-anchor-missing"},
		{fmt.Errorf("%w: generation 0b1c's range through 9/7, snapshot xmin 4", store.ErrAuditExportBeyondHorizon).Error(), "beyond-horizon"},
		{fmt.Errorf("audit projection of audit row 7: %w", store.ErrAuditProjectionRowMissing).Error(), "projection-row-missing"},
		{fmt.Errorf("audit projection of audit row 7: %w", store.ErrAuditProjectionRunLeft).Error(), "run-left"},
		{fmt.Errorf("audit projection of audit row 7: %w", store.ErrAuditProjectionRunEnded).Error(), "run-ended"},
		{fmt.Errorf("audit archive batch: version %d: %w", 9, auditexport.ErrUnsupportedVersion).Error(), "unsupported-version"},
		{fmt.Errorf("create archive object %q: %d bytes, limit %d: %w", key, 9<<20, 8<<20, auditexport.ErrTooLarge).Error(), "archive-size-limit"},
		{fmt.Errorf("create archive object %q: %w: %w", key, auditexport.ErrCollision, errors.New("googleapi: Error 412: conditionNotMet")).Error(), "archive-collision"},
		{(&auditexport.ArchiveError{Kind: auditexport.ErrIncomplete, Key: key, Code: "missing-part"}).Error(), "archive-incomplete"},
		{(&auditexport.ArchiveError{Kind: auditexport.ErrCorrupt, Key: key, Code: "sha256"}).Error(), "archive-corrupt"},
		{(&auditexport.ArchiveError{Kind: auditexport.ErrForeign, Key: key, Code: "identity"}).Error(), "archive-foreign"},
		{"audit generation 0b1c: audit row 1/7: projection window made no valid progress", "projection-no-progress"},
		{"audit archive row 1/7: audit projection of audit row 7: store: the projection header counts 3 spans in segment 2", "projection-continuity"},
		{"audit archive row 1/7: store: a projection FETCH answered 2 of the 3 rows its header counts", "projection-continuity"},
		{"audit archive row 1/7: audit projection of audit row 7: audit projection run: store: the run's cursor ended 3 native rows short of audit row 7's header counts", "projection-continuity"},
		{"audit archive row 1/7: audit projection of audit row 7: audit projection run: store: a run's native row belongs to none of the rows it has still to read", "projection-continuity"},
		{"audit archive row 1/7: audit projection of audit row 7: audit projection run: store: the run read audit row 7's header twice", "projection-continuity"},
		{"audit archive row 1/7: audit projection of audit row 7: timeout: context deadline exceeded", "context-deadline"},
		{"list the audit generations: context canceled", "canceled"},
		{"audit archive row 1/7: audit projection of audit row 7: unexpected EOF", "unexpected-eof"},
		{"read tcp 127.0.0.1:41000->127.0.0.1:5432: read: connection reset by peer", "connection-reset"},
		{"failed to connect to `user=audit database=scenario`: 127.0.0.1:5432 (localhost): dial error: dial tcp 127.0.0.1:5432: connect: connection refused", "connection-refused"},
		{"write tcp 127.0.0.1:41000->127.0.0.1:5432: write: broken pipe", "broken-pipe"},
		{"read tcp 127.0.0.1:41000->127.0.0.1:5432: i/o timeout", "io-timeout"},
		{"audit archive row 1/7: audit projection of audit row 7: read tcp 127.0.0.1:41000->127.0.0.1:5432: use of closed network connection", "closed-connection"},
		{"audit archive row 1/7: audit projection of audit row 7: conn closed", "conn-closed"},
		{"audit archive row 1/7: audit projection of audit row 7: audit projection: structure at output byte 4194310", "projection-structure"},
		{fmt.Errorf("create archive object %q: %w", key, errors.New("googleapi: Error 503: backendError")).Error(), "archive-storage"},
		{"audit archive row 1/7: audit projection of audit row 7: EOF", "eof"},
		{"audit generation 0b1c: something no class names", "other:audit generation something no class names"},
		{fmt.Sprintf("audit generation 0b1c: audit archive row 1/7: fixture %q at https://stand.internal.example/b/k?x=1 user=audit: %s token_%s failed",
			"caller text", exportAWSShape, strings.Repeat("Z", 12)), "other:audit generation audit archive row fixture at https failed"},
		{"audit generation 0b1c: audit archive row " + exportPosition('x', 4681, 8) + ": not after the batch's last position " + exportPosition('x', 4681, 8), "batch-position-same-xx"},
		{"audit generation 0b1c: audit archive row " + exportPosition('x', 4681, 7) + ": not after the batch's last position " + exportPosition('x', 4681, 8), "batch-position-behind-xx"},
		{"audit generation 0b1c: audit archive row " + exportPosition('x', 4682, 1) + ": not after the batch's last position " + exportPosition('x', 4681, 8), "batch-position-ahead-xx"},
		{"audit generation 0b1c: audit archive row " + exportPosition('l', 0, 9) + ": not after the batch's last position " + exportPosition('x', 4681, 8), "batch-position-behind-lx"},
	} {
		got := auditRoundErrorClass(c.err)
		if got != c.want {
			t.Errorf("auditRoundErrorClass(%q) = %q, want %q", c.err, got, c.want)
		}
		words := strings.TrimPrefix(got, auditRoundErrorOther+":")
		known := got == "" || strings.HasPrefix(got, auditRoundErrorOther+":") && words == auditFormatWords(words) && !strings.ContainsAny(words, "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ\"'/_.=?-") ||
			strings.HasPrefix(got, "sqlstate-") && auditSQLState.MatchString("(SQLSTATE "+strings.TrimPrefix(got, "sqlstate-")+")") ||
			strings.HasPrefix(got, "projection-") && auditProjectionCode.MatchString("audit projection: "+strings.TrimPrefix(got, "projection-")+" at output byte 0") ||
			auditBatchPositionClass.MatchString(got) ||
			slices.ContainsFunc(auditRoundErrorClasses, func(k struct{ class, text string }) bool { return k.class == got })
		if !known {
			t.Errorf("auditRoundErrorClass(%q) = %q, which is no fixed class", c.err, got)
		}
	}
}

// exportPosition is a cursor position as audit.Cursor.Position writes it: the phase letter, then
// the transaction id and the audit id, zero-padded to their fixed widths.
func exportPosition(phase byte, xact, id uint64) string {
	return fmt.Sprintf("%c-%020d-%019d", phase, xact, id)
}
