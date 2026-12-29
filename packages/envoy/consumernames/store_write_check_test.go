package consumernames

import (
	"errors"
	"strings"
	"testing"
	"time"
)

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
