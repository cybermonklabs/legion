package bus

import (
	"fmt"
	"strconv"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

// CheckPrivateProjectsDeletion refuses block, the header block stored with a deletion in the private-projects
// bucket, unless it holds what Dispatch's own deletion stores and nothing else: the operation, and the number of
// the message that it replaced. Any other client can delete a key without that number.
func CheckPrivateProjectsDeletion(block []byte) error {
	const operation = "KV-Operation"
	header, err := listenerwire.CheckStoredHeaderBlock(block, []string{operation, nats.ExpectedLastSubjSeqHdr})
	if err != nil {
		return err
	}
	if len(header) != 2 || header[operation][0] != "DEL" {
		return fmt.Errorf("the header block %q is not that of a conditional deletion", block)
	}
	if _, err := strconv.ParseUint(header[nats.ExpectedLastSubjSeqHdr][0], 10, 62); err != nil {
		return fmt.Errorf("the deletion names no message that it replaced: %w", err)
	}
	return nil
}
