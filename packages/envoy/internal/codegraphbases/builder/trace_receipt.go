package builder

import (
	"bytes"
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

	"github.com/klauspost/compress/zstd"
)

const (
	parseCompletePrefix = "codegraph-parse-complete "
	maxParseFooterBytes = len(parseCompletePrefix) + 20 + 1 + sha256.Size*2 + 1
)

func compressParseTrace(ctx context.Context, path, target string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()

	verifier := &parseTraceVerifier{digest: sha256.New()}
	return writeCompressedFile(target, func(out io.Writer) error {
		encoder, err := zstd.NewWriter(out, zstd.WithEncoderLevel(zstd.EncoderLevelFromZstd(9)), zstd.WithEncoderConcurrency(1))
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(encoder, io.TeeReader(archiveReader{ctx, file}, verifier))
		if err := errors.Join(copyErr, encoder.Close()); err != nil {
			return err
		}
		return verifier.verify()
	})
}

type parseTraceVerifier struct {
	digest   hash.Hash
	size     uint64
	lastByte byte
	found    bool
	footer   []byte
}

func (v *parseTraceVerifier) Write(chunk []byte) (int, error) {
	n := len(chunk)
	if !v.found {
		var records []byte
		records, chunk, v.found = bytes.Cut(chunk, []byte{0})
		if len(records) > 0 {
			v.size += uint64(len(records))
			v.lastByte = records[len(records)-1]
			_, _ = v.digest.Write(records)
		}
	}
	v.footer = append(v.footer, chunk[:min(len(chunk), maxParseFooterBytes+1-len(v.footer))]...)
	return n, nil
}

func (v *parseTraceVerifier) verify() error {
	if !v.found {
		return errors.New("missing completion footer")
	}
	if v.size != 0 && v.lastByte != '\n' {
		return errors.New("completion footer is not on its own line")
	}

	body, hasPrefix := strings.CutPrefix(string(v.footer), parseCompletePrefix)
	body, hasNewline := strings.CutSuffix(body, "\n")
	byteCount, hash, hasSeparator := strings.Cut(body, " ")
	claimed, err := strconv.ParseUint(byteCount, 10, 64)
	if !hasPrefix || !hasNewline || !hasSeparator || err != nil || strconv.FormatUint(claimed, 10) != byteCount || !sha256ID.MatchString(hash) {
		return errors.New("malformed completion footer")
	}
	if claimed != v.size {
		// The claimed count is the engine's own text (ruling 145); the size read is the builder's.
		return fmt.Errorf("completion footer byte count differs from the %d record bytes read", v.size)
	}
	if hash != hex.EncodeToString(v.digest.Sum(nil)) {
		return errors.New("completion footer digest does not match the records")
	}
	return nil
}
