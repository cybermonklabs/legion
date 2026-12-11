package archivecheck_test

import (
	"errors"
	"io"
	"testing"

	"github.com/klauspost/compress/s2"
	"github.com/nats-io/nats-server/v2/server/archive"

	"github.com/sjawhar/envoy/infra/archivecheck"
)

// Both producers stream real archive.Writer/S2 output through pipes. No large
// body or compressed snapshot is retained by the fixture or the comparator.
func TestCompareStreamsLargeBodies(t *testing.T) {
	original, originalDone := streamingSnapshot()
	restored, restoredDone := streamingSnapshot()
	got, err := archivecheck.Compare(shortReads{original}, shortReads{restored}, policy())
	_ = original.Close()
	_ = restored.Close()
	originalErr, restoredErr := <-originalDone, <-restoredDone
	if err != nil {
		t.Fatal(err)
	}
	if originalErr != nil || restoredErr != nil {
		t.Fatalf("snapshot producers: original %v, restored %v", originalErr, restoredErr)
	}
	if got.Present != 1 || got.Original.Records != 1 || got.Restored.Records != 1 || got.Original.LastSeq != 7 || got.Restored.LastSeq != 7 {
		t.Fatalf("wrong streamed observations: %+v", got)
	}
}

func streamingSnapshot() (*io.PipeReader, <-chan error) {
	reader, writer := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := writeStreamingSnapshot(writer)
		_ = writer.CloseWithError(err)
		done <- err
	}()
	return reader, done
}

func writeStreamingSnapshot(destination io.Writer) (err error) {
	compressed := s2.NewWriter(destination, s2.WriterConcurrency(1))
	writer := archive.NewWriter(compressed)
	defer func() { err = errors.Join(err, writer.Close(), compressed.Close()) }()
	const state = `{"messages":1,"first_seq":1,"last_seq":7,"consumer_count":0}`
	if err := writer.WriteHeader(&archive.Header{Name: "state.json", Timestamp: recordTime.UnixNano(), PayloadSize: int64(len(state))}); err != nil {
		return err
	}
	if _, err := io.WriteString(writer, state); err != nil {
		return err
	}
	const bodySize = 16*1024*1024 + 17
	if err := writer.WriteHeader(&archive.Header{Name: "events.item", Sequence: 1, Timestamp: recordTime.UnixNano(), PayloadSize: bodySize}); err != nil {
		return err
	}
	var block [32 * 1024]byte
	for i := range block {
		block[i] = byte(i)
	}
	for remaining := bodySize; remaining > 0; {
		n := min(remaining, len(block))
		if _, err := writer.Write(block[:n]); err != nil {
			return err
		}
		remaining -= n
	}
	return writer.WriteHeader(&archive.Header{})
}

type shortReads struct {
	io.Reader
}

func (r shortReads) Read(buf []byte) (int, error) {
	return r.Reader.Read(buf[:min(len(buf), 7)])
}
