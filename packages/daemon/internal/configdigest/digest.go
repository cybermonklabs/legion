// Package configdigest computes the canonical config_digest of the nonsecret ConfigMap data that
// issue pods and the daemon-launched controller's pod read at startup, and validates a producer's
// startup configuration bundle against the pod configuration and ConfigMaps it carries. The daemon
// does not import it: the daemon takes runtime.kubernetes.pod.config_digest as given and reads no
// ConfigMap.
package configdigest

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"slices"
)

// The two destination kinds a record may have: a container path, or an environment variable.
const (
	KindFile = "file"
	KindEnv  = "env"
)

// digestVersion separates this encoding from other digest formats.
const digestVersion = "legion.config_digest.v1"

var (
	// ErrDuplicateRecord is two records with one identity, whatever their bytes.
	ErrDuplicateRecord = errors.New("two records have one namespace, ConfigMap, key, destination kind and destination")
	// ErrDestinationKind is a record whose destination kind is neither KindFile nor KindEnv.
	ErrDestinationKind = errors.New("a record's destination kind is neither file nor env")
)

// Input is the identity of one ConfigMap input a pod consumes: the five strings records are sorted
// and told apart by. Its JSON is an entry of a bundle's inputs file, which carries no value.
type Input struct {
	Namespace       string `json:"namespace"`
	ConfigMap       string `json:"configmap"`
	Key             string `json:"key"`
	DestinationKind string `json:"destination_kind"`
	Destination     string `json:"destination"`
}

func (in Input) String() string {
	return fmt.Sprintf("%s/%s key %q at %s %s", in.Namespace, in.ConfigMap, in.Key, in.DestinationKind, in.Destination)
}

// Record is a consumed input with the raw bytes the pod reads: a data value's UTF-8 bytes, or a
// binaryData value's decoded bytes.
type Record struct {
	Input
	Value []byte
}

func compareInputs(a, b Input) int {
	return cmp.Or(cmp.Compare(a.Namespace, b.Namespace), cmp.Compare(a.ConfigMap, b.ConfigMap),
		cmp.Compare(a.Key, b.Key), cmp.Compare(a.DestinationKind, b.DestinationKind), cmp.Compare(a.Destination, b.Destination))
}

func sortRecords(records []Record) {
	slices.SortFunc(records, func(a, b Record) int { return compareInputs(a.Input, b.Input) })
}

// Digest is the canonical digest of records, 64 lowercase hex digits: the SHA-256 of the version
// field, the record count as an unsigned 64-bit big-endian integer, then each record's five
// identifying strings and its bytes as fields, the records sorted bytewise by those strings. A
// field is its length as an unsigned 64-bit big-endian integer followed by its bytes. Digest sorts
// records in place.
func Digest(records []Record) (string, error) {
	sortRecords(records)
	h := sha256.New()
	writeString(h, digestVersion)
	var count [8]byte
	binary.BigEndian.PutUint64(count[:], uint64(len(records)))
	h.Write(count[:])
	for i, r := range records {
		if i > 0 && r.Input == records[i-1].Input {
			return "", fmt.Errorf("%w: %s", ErrDuplicateRecord, r.Input)
		}
		if r.DestinationKind != KindFile && r.DestinationKind != KindEnv {
			return "", fmt.Errorf("%w: %s", ErrDestinationKind, r.Input)
		}
		for _, field := range [...]string{r.Namespace, r.ConfigMap, r.Key, r.DestinationKind, r.Destination} {
			writeString(h, field)
		}
		writeField(h, r.Value)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func writeString(h hash.Hash, value string) {
	var size [8]byte
	binary.BigEndian.PutUint64(size[:], uint64(len(value)))
	h.Write(size[:])
	io.WriteString(h, value)
}

func writeField(h hash.Hash, value []byte) {
	var size [8]byte
	binary.BigEndian.PutUint64(size[:], uint64(len(value)))
	h.Write(size[:])
	h.Write(value)
}
