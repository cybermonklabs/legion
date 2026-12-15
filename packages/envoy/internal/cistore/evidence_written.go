package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/cievidence"
)

// A legacy pull request's record (derivedExt nil) that a series bridges after its first change can
// predate the series: once a writer of the build before dropped Ext, nothing shows that it does not,
// so Option X guards its runs (bridgeRecord) unless the series knows the record. It knows the
// record of a pull request whose record a change of the series that committed bridged
// (evidenceValue.BridgedPulls), and of one this build wrote after such a change, which no bridge
// took because the record did not exist yet: that one joins the series' written key, a key of its
// own under the head's prefix, only once its record write has committed (Store.recordWritten). The
// written key is no source value: it changes no evidence, owes no revision and moves no ledger or
// deadline, so it never stands in the evidence record, whose rewrite would move the series'
// deadline. It goes with the series: a new series reads its own written key alone, and the bucket's
// MaxAge removes an expired series' key.

// maxWrittenBytes bounds a series' written key, about seventy pull requests where a head usually
// carries one to three: a write that would pass it is refused, the pull request stays out, and its
// next legacy record is guarded.
const maxWrittenBytes = 512

// errWrittenBound is the refusal of a written key's write past maxWrittenBytes.
var errWrittenBound = errors.New("cistore: the series' written key is full")

// writtenKey is the key of series' written key under its head's prefix.
func writtenKey(series string) string {
	return writtenKeyPrefix + series
}

// decodeWritten is msg's written key: the pull request numbers it holds, as a JSON array of strings.
func decodeWritten(head cievidence.Head, msg leaderMessage) ([]string, error) {
	var written []string
	if err := json.Unmarshal(msg.Data, &written); err != nil {
		return nil, fmt.Errorf("cistore: invalid written key of %s at %s: %w", head, msg.Subject, err)
	}
	return written, nil
}

// knowsPull reports whether value's series knows the record of pull request number: a change of the
// series that committed bridged it, or this build wrote it after one (writtenKey).
func (value evidenceValue) knowsPull(number string) bool {
	return slices.Contains(value.BridgedPulls, number) || slices.Contains(value.written, number)
}

// addPull adds number to pulls in pull request order, answering the set and whether it grew.
func addPull(pulls []string, number string) ([]string, bool) {
	if slices.Contains(pulls, number) {
		return pulls, false
	}
	pulls = append(slices.Clone(pulls), number)
	slices.SortFunc(pulls, comparePullNumbers)
	return pulls, true
}

// recordWritten adds pull request number to series' written key of head under the head fence, after
// this build's write of its record committed following a change of series that committed
// (writeHead). The series knowing the record already, or having ended, writes nothing, so a write
// whose acknowledgement was lost is decided again and finds its own. A key that would pass
// maxWrittenBytes is refused with errWrittenBound and the pull request stays out.
func (s *Store) recordWritten(ctx context.Context, head cievidence.Head, series, number string) error {
	refused := false
	_, err := s.changeHead(ctx, head, func(snap *headSnapshot, _ string) (*headWrite, error) {
		refused = false
		if snap.receipt != nil || snap.source.Series != series || snap.source.knowsPull(number) {
			return nil, nil
		}
		written, _ := addPull(snap.written, number)
		data, err := json.Marshal(written)
		if err != nil {
			return nil, err
		}
		if len(data) > maxWrittenBytes {
			refused = true
			return nil, nil
		}
		return &headWrite{key: writtenKey(series), data: data}, nil
	})
	if err == nil && refused {
		err = errWrittenBound
	}
	return err
}
