package archivecheck

import (
	"errors"
	"io"
)

// Inspect validates a complete compressed DATA stream with the same framing rules as Compare,
// without choosing an expiry policy or comparing payloads. Its consumer count is the number of
// framed consumer entries the archive actually holds, not STREAM.INFO's snapshot-start count.
// Only a fully read snapshot returns observations. Payloads are discarded through the reader's
// bounded header buffer, which next refills with each later record's headers.
func Inspect(compressed io.Reader) (Snapshot, error) {
	if compressed == nil {
		return Snapshot{}, errors.New("snapshot inspection requires a compressed DATA reader")
	}
	snapshot, err := openSnapshot(compressed, "archive")
	if err != nil {
		return Snapshot{}, err
	}
	for {
		header, err := snapshot.next()
		if err != nil {
			return Snapshot{}, err
		}
		if header == nil {
			return snapshot.observed, nil
		}
		if err := snapshot.discardPayload(snapshot.headerBuf[:]); err != nil {
			return Snapshot{}, err
		}
	}
}
