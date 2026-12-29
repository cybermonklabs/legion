package proxy

import (
	"bytes"
	"container/list"
	"encoding/binary"
	"iter"
	"math/bits"
	"net/http"
	"strings"
	"unsafe"
)

// Entries retain only the mandatory representation fields and their answer's Vary.
// A zero value digest denotes an absent field, distinct from any present value list.
type githubHeaderDigest struct {
	name, value githubDigest
}

var githubRepresentationHeaders = [...]string{"Accept", "Accept-Encoding", "X-GitHub-Api-Version"}

func githubVaryHeaders(header http.Header) iter.Seq[string] {
	return func(yield func(string) bool) {
		for _, value := range header.Values("Vary") {
			for name := range strings.SplitSeq(value, ",") {
				if name = strings.TrimSpace(name); name != "" && !yield(name) {
					return
				}
			}
		}
	}
}

// githubVarySize counts an upper bound before allocating matching metadata.
// Duplicate fields consume no additional matching slot, but remain charged.
func githubVarySize(header http.Header) (int, bool) {
	fields := len(githubRepresentationHeaders)
	for name := range githubVaryHeaders(header) {
		if name == "*" {
			return 0, false
		}
		fields++
	}
	return fields, true
}

func githubMatchingHeaders(request githubRequestHeaders, header http.Header, capacity int) []githubHeaderDigest {
	out := make([]githubHeaderDigest, 0, capacity)
	add := func(name string) {
		digest := githubHeaderName(name)
		for _, field := range out {
			if field.name == digest {
				return
			}
		}
		out = append(out, githubHeaderDigest{name: digest, value: request[digest]})
	}
	for _, name := range githubRepresentationHeaders {
		add(name)
	}
	for name := range githubVaryHeaders(header) {
		add(name)
	}
	return out
}

// Different Vary sets can describe overlapping representations. Without retaining
// unrelated request fields, discard an older overlapping entry rather than leave an
// ambiguous match. Variants with conflicting matching fields remain independent.
func (e *githubEntry) overlaps(other *githubEntry) bool {
	for _, left := range e.request {
		for _, right := range other.request {
			if left.name == right.name && left.value != right.value {
				return false
			}
		}
	}
	return true
}

// The packed form owns every header name and value in one pointer-free allocation.
// Each field is a length-prefixed name, a value count, and length-prefixed values.
// It preserves arbitrary fields and the order of each field's multiple values.
type githubStoredHeaders []byte

func githubStoredHeaderSize(header http.Header) int {
	size := 0
	for name, values := range header {
		size += 16 + len(name)
		for _, value := range values {
			size += 8 + len(value)
		}
	}
	return size
}

func githubPackHeaders(header http.Header) githubStoredHeaders {
	out := make(githubStoredHeaders, 0, githubStoredHeaderSize(header))
	for name, values := range header {
		out = binary.BigEndian.AppendUint64(out, uint64(len(name)))
		out = append(out, name...)
		out = binary.BigEndian.AppendUint64(out, uint64(len(values)))
		for _, value := range values {
			out = binary.BigEndian.AppendUint64(out, uint64(len(value)))
			out = append(out, value...)
		}
	}
	return out
}

func githubReadHeaderBytes(data []byte) (value, rest []byte) {
	size := int(binary.BigEndian.Uint64(data))
	return data[8 : 8+size], data[8+size:]
}

func (header githubStoredHeaders) Get(field string) string {
	field = http.CanonicalHeaderKey(field)
	for data := []byte(header); len(data) != 0; {
		name, rest := githubReadHeaderBytes(data)
		count := int(binary.BigEndian.Uint64(rest))
		data = rest[8:]
		for i := range count {
			value, rest := githubReadHeaderBytes(data)
			if i == 0 && bytes.Equal(name, []byte(field)) {
				return string(value)
			}
			data = rest
		}
	}
	return ""
}

func (header githubStoredHeaders) Clone() http.Header {
	out := make(http.Header)
	for data := []byte(header); len(data) != 0; {
		name, rest := githubReadHeaderBytes(data)
		count := int(binary.BigEndian.Uint64(rest))
		data = rest[8:]
		values := make([]string, count)
		for i := range values {
			value, rest := githubReadHeaderBytes(data)
			values[i], data = string(value), rest
		}
		out[string(name)] = values
	}
	return out
}

// Pointer-free backing allocations round up to a Go size class (small objects) or
// an 8 KiB page (large objects). The next power of two bounds both without copying
// the runtime's size-class table. Tiny allocations are charged at least 16 bytes.
func githubAllocationCharge(size int) int {
	if size == 0 {
		return 0
	}
	return 1 << bits.Len(uint(max(size, 16)-1))
}

// Pointer-containing allocations can also need one allocator-header word.
func githubPointerCharge(size uintptr) int {
	return githubAllocationCharge(int(size + unsafe.Sizeof(uintptr(0))))
}

// An entry covers its structs, both ordering nodes, body owner and active readers.
// Four variant pointers allow spare capacity and compaction copies. Another 1024
// bytes cover key-index growth and compaction. remove keeps that index dense.
// Pointer-free metadata and body backing allocations are charged separately.
var githubEntryOverhead = githubPointerCharge(unsafe.Sizeof(githubEntry{})) +
	2*githubPointerCharge(unsafe.Sizeof(list.Element{})) +
	githubAllocationCharge(int(unsafe.Sizeof(githubBodyBuffer{}))) +
	githubPointerCharge(unsafe.Sizeof(githubStoreBody{})) +
	githubPointerCharge(unsafe.Sizeof(githubReplayBody{})) +
	githubPointerCharge(unsafe.Sizeof(bytes.Reader{})) +
	githubPointerCharge(4*unsafe.Sizeof((*list.Element)(nil))) + 1024

func githubEntryCharge(fields int, header http.Header) int {
	return githubEntryOverhead + githubAllocationCharge(fields*int(unsafe.Sizeof(githubHeaderDigest{}))) + githubAllocationCharge(githubStoredHeaderSize(header))
}
