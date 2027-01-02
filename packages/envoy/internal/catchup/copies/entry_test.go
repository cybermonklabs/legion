package copies

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/copyform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/copyrules"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	own      = "ses_c"
	replaced = "ses_a"

	firstAt  = 1_798_387_100_000
	loggedAt = 1_798_387_200_000
	storedAt = 1_798_387_202_345
)

func headerOf(kind string) native.CopyHeader {
	header := native.CopyHeader{
		MailboxID: "mail-1", MailboxBefore: 40, LogSeq: 900, LogID: "log-1", ListSeq: 7, MessageID: strings.Repeat("a", 64),
		Kind: kind, LogTime: time.UnixMilli(loggedAt).UnixNano(), Change: 2,
	}
	if kind == native.SessionLiveGap {
		header.LogSeq, header.ListSeq, header.LogTime = 0, 0, 0
	}
	return header
}

func bodyOf(subject, text string) native.CopyBody {
	return native.CopyBody{
		FirstAt: firstAt, PublicationDigest: strings.Repeat("b", 64), Publisher: native.CopyPublisherAgent,
		MentionDedupeKeys: map[string]string{own: "mention-1"}, OriginSubject: subject, ProtectedProjects: native.ProtectedProjects{Projects: []string{}}, Body: text,
	}
}

func headerLines(t *testing.T, header native.CopyHeader) map[string][]string {
	t.Helper()
	lines, err := header.Encode()
	require.NoError(t, err)
	return lines
}

func laterLines(t *testing.T) map[string][]string {
	t.Helper()
	lines := headerLines(t, headerOf(native.SessionMailCopyKindMessage))
	lines[native.HeaderKind] = []string{"later_kind"}
	return lines
}

func encodedBody(t *testing.T, kind string, body native.CopyBody) []byte {
	t.Helper()
	data, err := body.Encode(kind)
	require.NoError(t, err)
	return data
}

func stored(t *testing.T, lines map[string][]string, data []byte) bus.StreamValue {
	t.Helper()
	subject, err := native.SessionMailboxSubject(own, strings.Repeat("c", 64))
	require.NoError(t, err)
	var block bytes.Buffer
	block.WriteString("NATS/1.0\r\n")
	require.NoError(t, http.Header(lines).Write(&block))
	block.WriteString("\r\n")
	return bus.StreamValue{Subject: subject, Seq: 41, Header: block.Bytes(), Data: data, StoredAt: time.UnixMilli(storedAt)}
}

func TestEachStoredFormIsRead(t *testing.T) {
	t.Parallel()
	body := bodyOf("notifications.agent."+own, `{ "topic": "notifications.agent.ses_c" }`)
	later, recovered := headerOf(native.SessionMailCopyKindMessage), headerOf(native.SessionMailCopyKindMessage)
	later.Kind, recovered.MailboxID = "later_kind", "mail-0"
	for _, row := range []struct {
		name  string
		lines map[string][]string
		data  []byte
		want  Entry
		fault string
	}{
		{name: "message", lines: headerLines(t, headerOf(native.SessionMailCopyKindMessage)), data: encodedBody(t, native.SessionMailCopyKindMessage, body),
			want: Entry{Header: headerOf(native.SessionMailCopyKindMessage), Body: &body}},
		{name: "too_large", lines: headerLines(t, headerOf(native.SessionMailCopyKindTooLarge)), data: encodedBody(t, native.SessionMailCopyKindTooLarge, body),
			want: Entry{Header: headerOf(native.SessionMailCopyKindTooLarge), Body: &body}},
		{name: "project_removed", lines: headerLines(t, headerOf(native.SessionMailCopyKindProjectRemoved)), data: []byte(`{"first_at":1798387100000,"origin_project":"INFRA"}`),
			want: Entry{Header: headerOf(native.SessionMailCopyKindProjectRemoved), Removed: &native.RemovalBody{FirstAt: firstAt, OriginProject: "INFRA"}}},
		{name: "gap", lines: headerLines(t, headerOf(native.SessionLiveGap)), data: []byte(`{"reason":"list_missing","last_lost_log_seq":"899","since":1798387100000}`),
			want: Entry{Header: headerOf(native.SessionLiveGap), Gap: &native.FanoutGap{Reason: native.FanoutGapListMissing, LastLostLogSeq: 899, Since: firstAt}}},
		{name: "gap of a missing copy", lines: headerLines(t, headerOf(native.SessionLiveGap)), data: []byte(`{"reason":"copy_missing","log_seq":"899","log_time":"1798387100000000001","since":1798387100000}`),
			want: Entry{Header: headerOf(native.SessionLiveGap), Gap: &native.FanoutGap{Reason: native.FanoutGapCopyMissing, LogSeq: 899, LogTime: 1798387100000000001, Since: firstAt}}},
		{name: "from before a recovery", lines: headerLines(t, recovered), data: encodedBody(t, native.SessionMailCopyKindMessage, body),
			want: Entry{Header: recovered, Body: &body}},
		{name: "later kind", lines: laterLines(t), data: []byte("any bytes"),
			want: Entry{Header: later}, fault: "later release"},
		{name: "damaged message", lines: headerLines(t, headerOf(native.SessionMailCopyKindMessage)), data: []byte(`{"first_at":17983`),
			want: Entry{Header: headerOf(native.SessionMailCopyKindMessage)}, fault: "CopyBody"},
		{name: "damaged project_removed", lines: headerLines(t, headerOf(native.SessionMailCopyKindProjectRemoved)), data: []byte(`{"first_at":1798387100000}`),
			want: Entry{Header: headerOf(native.SessionMailCopyKindProjectRemoved)}, fault: "RemovalBody"},
		{name: "damaged gap", lines: headerLines(t, headerOf(native.SessionLiveGap)), data: nil,
			want: Entry{Header: headerOf(native.SessionLiveGap), Gap: &native.FanoutGap{Since: storedAt}}, fault: "FanoutGap"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			value := stored(t, row.lines, row.data)
			row.want.Seq, row.want.Session, row.want.Subject, row.want.StoredAt = 41, own, value.Subject, storedAt
			got, err := Read(value)
			require.NoError(t, err)
			if row.fault == "" {
				require.NoError(t, got.Fault)
			} else {
				require.ErrorContains(t, got.Fault, row.fault)
			}
			got.Fault = nil
			require.Equal(t, row.want, got)
		})
	}

	whole := stored(t, headerLines(t, headerOf(native.SessionMailCopyKindMessage)), encodedBody(t, native.SessionMailCopyKindMessage, body))
	without := func(name string) []byte {
		lines := maps.Clone(headerLines(t, headerOf(native.SessionMailCopyKindMessage)))
		delete(lines, name)
		return stored(t, lines, nil).Header
	}
	for name, change := range map[string]func(value *bus.StreamValue){
		"no header":               func(value *bus.StreamValue) { value.Header = nil },
		"a header of other bytes": func(value *bus.StreamValue) { value.Header = []byte("Envoy-Kind: message\r\n\r\n") },
		"no kind":                 func(value *bus.StreamValue) { value.Header = without(native.HeaderKind) },
		"no number in the log":    func(value *bus.StreamValue) { value.Header = without(native.HeaderLogSeq) },
		"a role's mailbox":        func(value *bus.StreamValue) { value.Subject = native.RoleMailboxPrefix + "INFRA.worker" },
		"a subject of the log":    func(value *bus.StreamValue) { value.Subject = "notifications.agent." + own },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			value := whole
			change(&value)
			got, err := Read(value)
			require.ErrorIs(t, err, ErrNoEntry)
			require.Zero(t, got)
		})
	}
}

func TestACopyStoredWithoutItsMentionKeysStillMentionsItsSession(t *testing.T) {
	t.Parallel()
	const subject = "notifications.github.acme.widgets.pr.1.comment"
	text, err := json.Marshal(contracts.Envelope{
		EventID: "evt-1", Source: "github", SourceEventID: "src-1", Topic: subject, DedupeKey: "dedupe-1", IssuedAt: firstAt,
		PayloadSummary: "a summary", Payload: "{}", TraceID: "trace-1", MentionDedupeKeys: map[string]string{own: strings.Repeat("m", native.CopyMentionKeysMaxBytes)},
	})
	require.NoError(t, err)
	frame, _ := copyrules.ReadStoredFrame(subject, text)
	form, err := copyform.Read(copyform.Message{LogID: "log-1", Seq: 900, StoredAt: time.UnixMilli(loggedAt).UnixNano(), Frame: frame}, subject)
	require.NoError(t, err)
	whole, err := form.Whole()
	require.NoError(t, err)
	require.Empty(t, whole.Body.MentionDedupeKeys)

	entry, err := Read(stored(t, headerLines(t, headerOf(whole.Kind)), whole.Encoded))
	require.NoError(t, err)
	require.NoError(t, entry.Fault)
	require.True(t, entry.Mentions(own))
	require.False(t, entry.Mentions(replaced), "it mentions no other session")
}

func TestAReasonThatIsNotKnownIsAGapAllTheSame(t *testing.T) {
	t.Parallel()
	longest := strings.Repeat("later_", 10) + "word"
	for _, row := range []struct {
		name, data string
		want       native.FanoutGap
		damaged    bool
	}{
		{"a later word", `{"reason":"later_word","since":1798387100000}`, native.FanoutGap{Reason: "later_word", Since: firstAt}, false},
		{"the longest word", `{"reason":"` + longest + `","last_lost_log_seq":"9007199254740991","since":1798387100000}`,
			native.FanoutGap{Reason: longest, LastLostLogSeq: 9007199254740991, Since: firstAt}, false},
		{"a later field", `{"reason":"later_word","since":1798387100000,"later":true}`, native.FanoutGap{Reason: "later_word", Since: firstAt}, false},
		{"a later field beside a missing copy", `{"reason":"copy_missing","log_seq":"899","log_time":"1798387100000000001","since":1798387100000,"later":true}`,
			native.FanoutGap{Reason: native.FanoutGapCopyMissing, LogSeq: 899, LogTime: 1798387100000000001, Since: firstAt}, false},
		{"a later word that names one message", `{"reason":"later_word","log_seq":"899","log_time":"1798387100000000001","since":1798387100000}`,
			native.FanoutGap{Reason: "later_word", Since: firstAt}, false},
		{"a missing copy without its number", `{"reason":"copy_missing","since":1798387100000}`, native.FanoutGap{Since: storedAt}, true},
		{"no word", `{"reason":"No word","since":1798387100000}`, native.FanoutGap{Since: storedAt}, true},
		{"no time", `{"reason":"later_word"}`, native.FanoutGap{Since: storedAt}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got, err := Read(stored(t, headerLines(t, headerOf(native.SessionLiveGap)), []byte(row.data)))
			require.NoError(t, err)
			require.Equal(t, &row.want, got.Gap)
			require.Equal(t, row.damaged, got.Fault != nil, "%v", got.Fault)
		})
	}
}

func TestACopyWhoseListOfProtectingProjectsCannotBeReadGivesNoText(t *testing.T) {
	t.Parallel()
	body := bodyOf("notifications.agent."+own, `{"topic":"notifications.agent.ses_c","body":"the secret words"}`)
	body.ProtectedProjects.Projects = []string{"OWN"}
	whole := encodedBody(t, native.SessionMailCopyKindMessage, body)
	require.Contains(t, string(whole), `"protected_projects":["OWN"]`)
	require.True(t, json.Valid(whole))
	for name, list := range map[string]string{
		"read": `["OWN"]`, "null": `null`, "text": `"OWN"`, "a number in it": `[1]`, "an empty name": `[""]`, "an object": `{"OWN":true}`,
		"a login entry of another form": `["login"]`, "a login of a lower-case project": `["login:own"]`, "two login entries": `["login:OWN","login:OWN"]`, "no list": "",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			data := bytes.Replace(whole, []byte(`"protected_projects":["OWN"]`), []byte(`"protected_projects":`+list), 1)
			if list == "" {
				data = bytes.Replace(whole, []byte(`"protected_projects":["OWN"],`), nil, 1)
			}
			entry, err := Read(stored(t, headerLines(t, headerOf(native.SessionMailCopyKindMessage)), data))
			require.NoError(t, err)
			for who, v := range map[string]Viewer{"limited": viewer("OWN"), "full": ofFullMember(viewer("OWN"))} {
				judged := Judge(v, entry)
				shown, err := json.Marshal(judged)
				require.NoError(t, err)
				require.Equal(t, name == "read", strings.Contains(string(shown), "the secret words"), "%s: %s", who, shown)
			}
		})
	}
}
