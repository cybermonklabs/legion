package stores

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/copyrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/visible"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func privateProjectsIndex(last uint64) string {
	return fmt.Sprintf(`{"config":{"name":"KV_envoy_private_projects","metadata":{"envoy_stream_id":"private-a"}},"state":{"subjects":{"$KV.envoy_private_projects.PRJ":1,"$KV.envoy_private_projects.synced":1},"first_seq":1,"last_seq":%d},"total":2,"cluster":{"leader":"n1"}}`, last)
}

func privateProjectsMessage(t *testing.T, key string, seq uint64, value, header string) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{"message": map[string]any{
		"subject": "$KV.envoy_private_projects." + key, "seq": seq,
		"data": []byte(value), "hdrs": []byte(header),
	}})
	require.NoError(t, err)
	return string(body)
}

func TestEveryValueReadRejectsASequenceAboveTheSettledEnd(t *testing.T) {
	for _, form := range []string{"log", "mailbox", "list", "bucket", "record", "private_project", "private_synced"} {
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
				if strings.HasPrefix(form, "private_") {
					info = string(snapshotInfo("KV_"+bus.PrivateProjectsBucket, "private-a", 9))
					project, synced := uint64(7), uint64(8)
					if form == "private_project" {
						project = seq
					} else {
						synced = seq
					}
					replies = []string{info, privateProjectsIndex(9),
						privateProjectsMessage(t, "PRJ", project, "123 preparing", ""),
						privateProjectsMessage(t, "synced", synced, "", "NATS/1.0\r\nNats-Expected-Last-Subject-Sequence: 0\r\n\r\n"), info}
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
				case "private_project", "private_synced":
					var reading PrivateProjects
					reading, err = s.ReadPrivateProjects(t.Context())
					if err == nil {
						require.Equal(t, []string{"PRJ"}, reading.Projects)
						got = seq
					} else {
						require.Zero(t, reading)
					}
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
		value   func(*Store) (bus.StreamValue, error)
	}{
		"record": {recordsStream, recordsSubject + "session.ses_a", func(s *Store) (bus.StreamValue, error) {
			got, err := s.ReadRecord(t.Context(), "session.ses_a")
			return got.Value, err
		}},
		"bucket": {"KV_" + native.FanoutBucket, "$KV.envoy_fanout.owner.4", func(s *Store) (bus.StreamValue, error) {
			got, err := s.readBucket(t.Context(), native.FanoutBucket, "owner.4")
			return got.Value, err
		}},
		"list": {bus.Stream, native.SessionListPrefix + "ses_a", func(s *Store) (bus.StreamValue, error) {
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
			{"unnamed_store", []string{index("", 9, "")}, bus.ErrStreamIdentityChanged},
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

func TestEachKeyIsAPrivateProjectWhateverItsValueSays(t *testing.T) {
	t.Parallel()
	reader := visible.Reader{Session: "ses_a", Projects: []string{"INFRA"}, RightsKnown: true, Member: visible.FullMember, ScopeOpensMail: true}
	eventOf := func(project string) visible.Copy {
		subject := contracts.DispatchIssueSubject(project, project+"-1", "issue.updated")
		envelope, err := json.Marshal(map[string]string{
			"topic": subject, "source": "dispatch",
			"payload": `{"type":"issue.updated","issue_key":"` + project + `-1","actor":{"kind":"user","id":"alice"},"payload":{}}`,
		})
		require.NoError(t, err)
		frame, refusal := copyrules.ReadStoredFrame(subject, envelope)
		require.Empty(t, refusal)
		copied := visible.CopyOf(frame, subject)
		copied.ProjectsKnown = true
		return copied
	}
	private, public := eventOf("PRJ"), eventOf("PUB")
	for name, value := range map[string]string{
		"preparing":     "123 preparing",
		"committed":     "124 committed",
		"unknown_word":  "x",
		"zero_revision": "0 committed",
		"channels":      `124 committed ["C0123456789"]`,
		"nothing":       "",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			info := string(snapshotInfo("KV_"+bus.PrivateProjectsBucket, "private-a", 9))
			s := recordStore(t, info, privateProjectsIndex(9),
				privateProjectsMessage(t, "PRJ", 7, value, ""),
				privateProjectsMessage(t, "synced", 8, "", "NATS/1.0\r\nNats-Expected-Last-Subject-Sequence: 0\r\n\r\n"), info)
			got, err := s.ReadPrivateProjects(t.Context())
			require.NoError(t, err)
			require.Equal(t, []string{"PRJ"}, got.Projects)
			require.Equal(t, uint64(8), got.Synced.Seq)
			list := visible.PrivateList{State: visible.ListWhole, Projects: got.Projects}
			require.Equal(t, visible.Withheld, visible.Judge(reader, list, private).Answer)
			require.Equal(t, visible.Whole, visible.Judge(reader, list, public).Answer, "a message of another public project")
		})
	}
}
