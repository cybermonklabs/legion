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

// A prefix table keeps matching linear and carries partial credentials across
// scanner windows and gzip members, even when a credential exceeds one window.
// The strings remain owned by the request, never by a stored entry.
type githubCredentialMatcher struct {
	credential string
	prefix     []uint32
	matched    int
}

func (m *githubCredentialMatcher) contains(data []byte) bool {
	for _, value := range data {
		for m.matched > 0 && value != m.credential[m.matched] {
			m.matched = int(m.prefix[m.matched-1])
		}
		if value == m.credential[m.matched] {
			m.matched++
			if m.matched == len(m.credential) {
				return true
			}
		}
	}
	return false
}

func (c *githubConditionalCache) safeToStore(body []byte, encoding string, credentials []string) bool {
	for _, credential := range credentials {
		if credential != "" && bytes.Contains(body, []byte(credential)) {
			return false
		}
	}
	if encoding == "" {
		return true
	}

	// The storage checks accept only gzip as an explicit encoding. Reserve every
	// inspection allocation against the same budget as the held compressed body.
	charge := githubGzipWorkingCharge + githubAllocationCharge(githubScanWindow)
	count := 0
	for _, credential := range credentials {
		if len(credential) > 0 && len(credential) <= githubBodyLimit {
			count++
			charge += githubAllocationCharge(len(credential) * 4)
		}
	}
	charge += githubAllocationCharge(count * 48) // matcher structs on 64-bit Go
	if !c.reserve(charge) {
		return false
	}
	defer c.unreserve(charge)

	matchers := make([]githubCredentialMatcher, 0, count)
	for _, credential := range credentials {
		if len(credential) == 0 || len(credential) > githubBodyLimit {
			continue
		}
		prefix := make([]uint32, len(credential))
		for i, matched := 1, 0; i < len(credential); i++ {
			for matched > 0 && credential[i] != credential[matched] {
				matched = int(prefix[matched-1])
			}
			if credential[i] == credential[matched] {
				matched++
			}
			prefix[i] = uint32(matched)
		}
		matchers = append(matchers, githubCredentialMatcher{credential: credential, prefix: prefix})
	}
	decoder, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		return false
	}
	defer decoder.Close()
	window := make([]byte, githubScanWindow)
	decoded := 0
	for {
		// Read at most one byte beyond the eligibility limit, including at EOF.
		n, err := decoder.Read(window[:min(len(window), githubBodyLimit-decoded+1)])
		decoded += n
		if decoded > githubBodyLimit {
			return false
		}
		for i := range matchers {
			if matchers[i].contains(window[:n]) {
				return false
			}
		}
		if err != nil {
			return err == io.EOF
		}
	}
}
