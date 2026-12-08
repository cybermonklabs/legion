package proxy

import (
	"bytes"
	"compress/gzip"
	"io"
)

const (
	githubScanWindow = 32 << 10
	// Go's gzip.Reader can hold two 64 KiB Extra fields while reading members,
	// plus its bounded Latin-1 name/comment conversions. flate owns a 32 KiB
	// dictionary, decoder state and two Huffman tables. Each table has at most
	// 512 links of 64 uint32s, plus link slices and size-class rounding. One MiB
	// conservatively covers all of these, including coexistence during resets.
	// A bytes.Reader supplies ReadByte, so neither decoder needs a bufio buffer.
	githubGzipWorkingCharge = 1 << 20
)

func githubBytesContainCredential(data []byte, credentials []string) bool {
	for _, credential := range credentials {
		if credential != "" && bytes.Contains(data, []byte(credential)) {
			return true
		}
	}
	return false
}

func (c *githubConditionalCache) safeToStore(body []byte, compressed bool, credentials []string) bool {
	if githubBytesContainCredential(body, credentials) {
		return false
	}
	if !compressed {
		return true
	}

	longest := 1
	for _, credential := range credentials {
		// Longer credentials cannot fit in an eligible decoded body.
		if len(credential) <= githubBodyLimit {
			longest = max(longest, len(credential))
		}
	}
	width := max(githubScanWindow, longest)
	capacity := width + longest - 1
	// Reserve inspection memory against the same budget as the compressed body.
	charge := githubGzipWorkingCharge + githubAllocationCharge(capacity)
	if !c.reserve(charge) {
		return false
	}
	defer c.unreserve(charge)

	decoder, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		return false
	}
	defer decoder.Close()
	window := make([]byte, capacity)
	decoded, overlap := 0, 0
	for {
		// Read at most one byte beyond the eligibility limit, including at EOF.
		n, err := io.ReadFull(decoder, window[overlap:overlap+min(width, githubBodyLimit-decoded+1)])
		decoded += n
		available := overlap + n
		if decoded > githubBodyLimit || githubBytesContainCredential(window[:available], credentials) {
			return false
		}
		if err == io.ErrUnexpectedEOF {
			// A short final fill must still end with gzip's checksum-verified EOF.
			n, err = decoder.Read(window[:1])
			return n == 0 && err == io.EOF
		}
		if err != nil {
			return err == io.EOF
		}
		overlap = min(longest-1, available)
		copy(window, window[available-overlap:available])
	}
}
