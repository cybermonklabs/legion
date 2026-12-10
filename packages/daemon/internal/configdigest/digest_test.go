package configdigest

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"slices"
	"testing"
)

// vectorRecords are the three records of the contract's canonical vector, in the order it lists
// them.
func vectorRecords() []Record {
	return []Record{
		{Input{"legion-acme", "operator-route", "models.json", KindFile, "/etc/legion/route/models.json"}, []byte("{\"default\":\"m1\"}\n")},
		{Input{"legion-acme", "legion-kubeconfigs", "central", KindFile, "/etc/legion/kubeconfigs/central"}, []byte("apiVersion: v1\n")},
		{Input{"legion-acme", "operator-route", "blob.bin", KindFile, "/etc/legion/route/blob.bin"}, []byte{0x00, 0x01, 0x02, 0xff}},
	}
}

const (
	emptyVector = "e0bdfc8539f6b877208e91f8661cb683f06b09ff75aedc8f7387a0c0a6d1bbf7"
	threeVector = "b52058c35b5e3cf53ac2ced04fa24807860de6d7f0b99a49a07325c4f109972b"
)

// The contract's two vectors: no records, and the three records in every one of their six orders.
func TestDigestReproducesTheCanonicalVectors(t *testing.T) {
	t.Parallel()
	for _, records := range [][]Record{nil, {}} {
		if got, err := Digest(records); err != nil || got != emptyVector {
			t.Errorf("Digest(%#v) = %s, %v, want %s", records, got, err, emptyVector)
		}
	}
	for _, order := range [][3]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}} {
		listed := vectorRecords()
		records := []Record{listed[order[0]], listed[order[1]], listed[order[2]]}
		if got, err := Digest(records); err != nil || got != threeVector {
			t.Errorf("Digest of the vector in order %v = %s, %v, want %s", order, got, err, threeVector)
		}
	}
}

// referenceDigest encodes records in the order given, as the contract's encoding reads, with no
// sorting of its own: the test names the sorted order itself.
func referenceDigest(records []Record) string {
	var input bytes.Buffer
	field := func(b []byte) {
		input.Write(binary.BigEndian.AppendUint64(nil, uint64(len(b))))
		input.Write(b)
	}
	field([]byte("legion.config_digest.v1"))
	input.Write(binary.BigEndian.AppendUint64(nil, uint64(len(records))))
	for _, r := range records {
		for _, s := range []string{r.Namespace, r.ConfigMap, r.Key, r.DestinationKind, r.Destination} {
			field([]byte(s))
		}
		field(r.Value)
	}
	sum := sha256.Sum256(input.Bytes())
	return hex.EncodeToString(sum[:])
}

// Records sort bytewise by namespace, then ConfigMap, key, destination kind and destination, with
// no normalization: an upper-case letter before a lower-case one, a plain letter before one of
// several UTF-8 bytes, a string before a longer one it begins, and each field deciding only where
// those before it are equal, whatever the later fields or the bytes say.
func TestDigestSortsRecordsBytewiseByTheirFiveStrings(t *testing.T) {
	t.Parallel()
	sorted := []Record{
		{Input{"Zeta", "z", "z", KindFile, "/z"}, []byte("1")},
		{Input{"alpha", "Map", "z", KindFile, "/a"}, []byte("2")},
		{Input{"alpha", "map", "key", KindEnv, "A"}, []byte("3")},
		{Input{"alpha", "map", "key", KindFile, "/b"}, []byte("4")},
		{Input{"alpha", "map", "key", KindFile, "/b/c"}, []byte("5")},
		{Input{"alpha", "map", "key2", KindFile, "/a"}, []byte("6")},
		{Input{"alpha", "map", "keyz", KindFile, "/a"}, []byte("7")},
		{Input{"alpha", "map", "keyé", KindFile, "/a"}, []byte("0")},
		{Input{"alpha", "mapé", "a", KindFile, "/a"}, []byte("8")},
	}
	want := referenceDigest(sorted)
	for _, reorder := range []func([]Record){
		func(r []Record) { slices.Reverse(r) },
		func(r []Record) { r[0], r[4], r[8] = r[8], r[0], r[4] },
	} {
		records := slices.Clone(sorted)
		reorder(records)
		got, err := Digest(records)
		if err != nil || got != want {
			t.Errorf("Digest = %s, %v, want %s, the digest of the records in bytewise order", got, err, want)
		}
		if !slices.EqualFunc(records, sorted, func(a, b Record) bool { return a.Input == b.Input }) {
			t.Errorf("Digest left the records in the order %v, want them sorted in place", records)
		}
	}
}

// Every field of a record and its bytes reach the digest, each length-prefixed, so moving a byte
// from one field to the next changes it too.
func TestDigestEncodesEveryFieldWithItsLength(t *testing.T) {
	t.Parallel()
	base := Record{Input{"ns", "route", "key", KindFile, "/etc/key"}, []byte("value\x00\xff\n")}
	want, err := Digest([]Record{base})
	if err != nil {
		t.Fatal(err)
	}
	if reference := referenceDigest([]Record{base}); want != reference {
		t.Fatalf("Digest = %s, want %s", want, reference)
	}
	changes := map[string]func(*Record){
		"namespace":        func(r *Record) { r.Namespace += "é" },
		"ConfigMap":        func(r *Record) { r.ConfigMap += "é" },
		"key":              func(r *Record) { r.Key += "é" },
		"destination kind": func(r *Record) { r.DestinationKind = KindEnv },
		"destination":      func(r *Record) { r.Destination += "é" },
		"bytes":            func(r *Record) { r.Value = append(bytes.Clone(r.Value), 0) },
		"a field boundary": func(r *Record) { r.Namespace, r.ConfigMap = "nsr", "oute" },
	}
	for name, change := range changes {
		changed := base
		change(&changed)
		if got, err := Digest([]Record{changed}); err != nil || got == want {
			t.Errorf("changing the %s gave %s, %v: the digest must change", name, got, err)
		}
	}
}

// Two records of one identity are refused whether their bytes agree or not, and so is a destination
// kind other than file or env.
func TestDigestRefusesDuplicateRecordsAndOtherKinds(t *testing.T) {
	t.Parallel()
	base := Record{Input{"ns", "route", "key", KindFile, "/etc/key"}, []byte("value")}
	other := base
	other.Value = []byte("other")
	elsewhere := base
	elsewhere.Destination = "/etc/other"
	for name, tc := range map[string]struct {
		records []Record
		want    error
	}{
		"one identity, one value":     {[]Record{base, elsewhere, base}, ErrDuplicateRecord},
		"one identity, two values":    {[]Record{base, other}, ErrDuplicateRecord},
		"a volume kind":               {[]Record{{Input{"ns", "route", "key", "volume", "/etc/key"}, nil}}, ErrDestinationKind},
		"an empty kind":               {[]Record{{Input{"ns", "route", "key", "", "/etc/key"}, nil}}, ErrDestinationKind},
		"a kind in another case only": {[]Record{{Input{"ns", "route", "key", "File", "/etc/key"}, nil}}, ErrDestinationKind},
	} {
		if got, err := Digest(tc.records); !errors.Is(err, tc.want) {
			t.Errorf("%s: Digest = %s, %v, want %v", name, got, err, tc.want)
		}
	}
	if _, err := Digest([]Record{base, elsewhere}); err != nil {
		t.Errorf("one key at two destinations: %v, want two records", err)
	}
}
