package store

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/sjawhar/envoy/infra/archivecheck"
)

// checkSourceArchive refuses an archive of a consumer-source route that contains a consumer.
// The data file's framed consumer entries decide this; STREAM.INFO's consumer count describes the
// live stream at the snapshot's start, not what a restore would recreate. The check reads and
// validates the whole archive before the command reaches the hub, so a refusal leaves every target
// as it was.
func checkSourceArchive(ctx context.Context, archive unpacked) error {
	file, err := os.Open(archive.data)
	if err != nil {
		return err
	}
	defer file.Close()
	snapshot, err := archivecheck.Inspect(contextFileReader{ctx: ctx, reader: file})
	if err != nil {
		return fmt.Errorf("its snapshot data does not validate: %w", err)
	}
	if snapshot.LastSeq != archive.meta.LastSeq {
		return fmt.Errorf("its snapshot last sequence is %d, not the archive's %d", snapshot.LastSeq, archive.meta.LastSeq)
	}
	if snapshot.Consumers != 0 {
		return fmt.Errorf("its snapshot holds %d consumers, and a consumer-source restore would recreate each one", snapshot.Consumers)
	}
	return nil
}

// contextFileReader stops archive inspection at the command's cancellation.
type contextFileReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r contextFileReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}
