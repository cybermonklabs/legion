package builder

import (
	"context"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"strconv"
)

func (b jobStorage) stageSourceBundle(ctx context.Context, target string) (int64, error) {
	bundle := b.request.Bundle
	object := b.store.Client.Bucket(bundle.Bucket).Object(bundle.Object)
	pinned := bundle.Generation > 0
	if pinned {
		object = object.Generation(bundle.Generation)
		attrs, err := object.Attrs(ctx)
		if err != nil {
			return 0, fmt.Errorf("read staged source bundle metadata: %w", err)
		}
		if attrs.Generation != bundle.Generation || attrs.Size != bundle.Size || attrs.CRC32C != bundle.CRC32C ||
			attrs.Metadata["repo"] != b.request.Repo || attrs.Metadata["commit"] != b.request.Commit ||
			attrs.Metadata["repository-id"] != strconv.FormatInt(b.request.RepositoryID, 10) ||
			attrs.Metadata["size"] != strconv.FormatInt(bundle.Size, 10) ||
			attrs.Metadata["crc32c"] != strconv.FormatUint(uint64(bundle.CRC32C), 10) {
			return 0, errors.New("staged source bundle metadata differs from the sealed attempt")
		}
	}
	reader, err := object.NewReader(ctx)
	if err != nil {
		return 0, fmt.Errorf("read staged source bundle: %w", err)
	}
	defer reader.Close()
	file, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		return 0, err
	}
	var count int64
	if pinned {
		count, err = copyPinnedBundle(file, reader, bundle)
	} else {
		count, err = io.Copy(file, reader)
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return count, fmt.Errorf("stage source bundle: %w", err)
	}
	return count, nil
}

func copyPinnedBundle(out io.Writer, in io.Reader, bundle *SourceBundle) (int64, error) {
	crc := crc32.New(crc32.MakeTable(crc32.Castagnoli))
	count, err := io.CopyN(io.MultiWriter(out, crc), in, bundle.Size)
	if err != nil {
		return count, err
	}
	if _, err := io.CopyN(io.Discard, in, 1); err != io.EOF {
		return count, errors.New("source bundle did not end at the sealed size")
	}
	if crc.Sum32() != bundle.CRC32C {
		return count, errors.New("source bundle CRC32C differs from the sealed attempt")
	}
	return count, nil
}
