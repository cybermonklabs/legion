package consumernames

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// EncodeRecord, which every store's write encodes through, refuses a record every read of the key
// would refuse, as ErrMalformedRecord naming the key, so a writer outside Names that builds one,
// such as an operator's cleanup that drops a retired name from Retired alone, fails at its own
// write and the key stays readable for every other reader. The records: an abandoned name that is
// not retired, an abandoned name with no time, and an operation reserved at no time. Before, each
// was written, and every later read of the key, every listener's among them, was
// ErrMalformedRecord. The control is the same record with the abandoned name retired, which is
// encoded and reads back as written. (That each store writes nothing for such a record is
// TestEachStoreKeepsTheRecordContract's.)
func TestEncodeRecordRefusesARecordNoReaderWouldRead(t *testing.T) {
	const key = "ses-1"
	until := time.Unix(1_700_000_000, 0)
	a, x := "session~AAAAAAAAAAAAAAAAAAAAAA", "session~XXXXXXXXXXXXXXXXXXXXXX"
	for _, c := range []struct {
		name   string
		record Record
	}{
		{name: "an abandoned name that is not retired", record: Record{Key: key, Start: 1, Retired: []string{a}, Abandoned: []Abandoned{{Name: x, Until: until}}}},
		{name: "an abandoned name with no time", record: Record{Key: key, Start: 1, Retired: []string{a, x}, Abandoned: []Abandoned{{Name: x}}}},
		{name: "an operation reserved at no time", record: Record{Key: key, Start: 1, Op: &Op{Kind: OpCreate, Candidate: x}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			data, err := EncodeRecord(c.record)
			if !errors.Is(err, ErrMalformedRecord) || !strings.Contains(err.Error(), key) || data != nil {
				t.Fatalf("EncodeRecord of %+v = %q, %v; want ErrMalformedRecord naming %s, and nothing encoded", c.record, data, err, key)
			}
		})
	}
	t.Run("control: the abandoned name retired too", func(t *testing.T) {
		sound := Record{Key: key, Start: 1, Retired: []string{a, x}, Abandoned: []Abandoned{{Name: x, Until: until}}}
		data, err := EncodeRecord(sound)
		if err != nil {
			t.Fatalf("EncodeRecord of %+v = %v", sound, err)
		}
		if record, err := DecodeRecord(key, data); err != nil || len(record.Abandoned) != 1 || len(record.Retired) != 2 {
			t.Fatalf("DecodeRecord of the encoded record = %+v, %v; want it as written", record, err)
		}
	})
}
