package stores

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestEveryValueReadRejectsASequenceAboveTheSettledEnd(t *testing.T) {
	for _, form := range []string{"log", "mailbox", "list", "bucket", "record"} {
		for _, seq := range []uint64{9, 12} {
			t.Run(fmt.Sprintf("%s/%d", form, seq), func(t *testing.T) {
				stream, subject := bus.Stream, native.SessionListPrefix+"ses_a"
				if form == "mailbox" {
					stream, subject = native.MailboxStream, "mailbox.ses_a"
				}
				if form == "bucket" {
					stream, subject = "KV_"+native.FanoutBucket, "$KV.envoy_fanout.owner.4"
				}
				info := string(snapshotInfo(stream, "current", 9))
				replies := []string{info, string(snapshotValue(subject, seq)), info}
				if form == "record" {
					replies = []string{recordInfo, storedRecord(t, `{"v":1}`, seq), recordInfo}
				}
				s := recordStore(t, replies...)
				var got uint64
				var err error
				switch form {
				case "log", "mailbox":
					var reading bus.ExactReading
					if form == "log" {
						reading, err = s.ReadLog(t.Context(), seq)
					} else {
						reading, err = s.ReadMailbox(t.Context(), seq)
					}
					got = reading.Value.Seq
				case "list":
					var reading MessageReading
					reading, err = s.ReadList(t.Context(), "ses_a")
					got = reading.Value.Seq
				case "bucket":
					var reading BucketReading
					reading, err = s.readBucket(t.Context(), native.FanoutBucket, "owner.4")
					got = reading.Value.Seq
				case "record":
					var reading Record
					reading, err = s.ReadRecord(t.Context(), "session.ses_a")
					got = reading.Value.Seq
				}
				if seq == 12 {
					require.ErrorIs(t, err, bus.ErrStreamWentBack)
					require.Zero(t, got)
				} else {
					require.NoError(t, err)
					require.Equal(t, uint64(9), got)
				}
			})
		}
	}
}

func TestRecordKeysValidateTheIndexIdentityAndEnd(t *testing.T) {
	for _, row := range []struct {
		name     string
		identity string
		last     uint64
		want     error
	}{
		{name: "settled", identity: "records-a", last: 9},
		{name: "above_end", identity: "records-a", last: 12, want: bus.ErrStreamWentBack},
		{name: "older_end", identity: "records-a", last: 8, want: bus.ErrStreamWentBack},
		{name: "other_store", identity: "records-b", last: 9, want: bus.ErrStreamIdentityChanged},
	} {
		t.Run(row.name, func(t *testing.T) {
			index := strings.Replace(recordInfo, `"last_seq":9`, fmt.Sprintf(`"last_seq":%d,"subjects":{"$KV.envoy_session_records.session.ses_a":1}`, row.last), 1)
			index = strings.Replace(index, `"records-a"`, `"`+row.identity+`"`, 1)
			s := recordStore(t, recordInfo, index, recordInfo)
			keys, err := s.RecordKeys(t.Context(), "session")
			if row.want != nil {
				require.ErrorIs(t, err, row.want)
				require.Empty(t, keys)
			} else {
				require.NoError(t, err)
				require.Equal(t, []string{"session.ses_a"}, keys)
			}
		})
	}
}

func TestAnAbsentKeyNeedsAnIndexOfTheSettledStore(t *testing.T) {
	const missing = `{"error":{"code":404,"err_code":10037,"description":"no message found"}}`
	index := func(identity string, last uint64, subjects string) string {
		body := strings.Replace(recordInfo, `"last_seq":9`, fmt.Sprintf(`"last_seq":%d,"subjects":{%s}`, last, subjects), 1)
		return strings.Replace(body, `"records-a"`, `"`+identity+`"`, 1)
	}
	for form, read := range map[string]struct {
		stream  string
		subject string
		unnamed error
		value   func(*Store) (bus.StreamValue, error)
	}{
		"record": {recordsStream, recordsSubject + "session.ses_a", bus.ErrNoStreamID, func(s *Store) (bus.StreamValue, error) {
			got, err := s.ReadRecord(t.Context(), "session.ses_a")
			return got.Value, err
		}},
		"bucket": {"KV_" + native.FanoutBucket, "$KV.envoy_fanout.owner.4", bus.ErrStreamIdentityChanged, func(s *Store) (bus.StreamValue, error) {
			got, err := s.readBucket(t.Context(), native.FanoutBucket, "owner.4")
			return got.Value, err
		}},
		"list": {bus.Stream, native.SessionListPrefix + "ses_a", bus.ErrStreamIdentityChanged, func(s *Store) (bus.StreamValue, error) {
			got, err := s.ReadList(t.Context(), "ses_a")
			return got.Value, err
		}},
	} {
		for _, row := range []struct {
			name    string
			answers []string
			want    error
		}{
			{"settled", []string{index("records-a", 9, "")}, nil},
			{"above_end", []string{index("records-a", 12, "")}, bus.ErrStreamWentBack},
			{"older_leader", []string{index("records-a", 3, "")}, bus.ErrStreamWentBack},
			{"other_store", []string{index("records-b", 9, "")}, bus.ErrStreamIdentityChanged},
			{"unnamed_store", []string{index("", 9, "")}, read.unnamed},
			{"older_leader_after_a_listing", []string{index("records-a", 9, `"`+read.subject+`":1`), missing, index("records-a", 3, "")}, bus.ErrStreamWentBack},
		} {
			t.Run(form+"/"+row.name, func(t *testing.T) {
				answers := append(append([]string{recordInfo, missing}, row.answers...), recordInfo)
				for i, answer := range answers {
					answers[i] = strings.Replace(answer, `"`+recordsStream+`"`, `"`+read.stream+`"`, 1)
				}
				got, err := read.value(recordStore(t, answers...))
				require.ErrorIs(t, err, row.want)
				require.Zero(t, got)
			})
		}
	}
}
