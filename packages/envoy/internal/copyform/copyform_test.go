package copyform

import (
	"cmp"
	"encoding/json"
	"errors"
	"math"
	"os"
	"reflect"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/copyrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/frameprojects"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const storedAt = int64(1798387190123456789)

type storedMessages struct {
	Messages []storedMessage `json:"messages"`
	Refused  []struct {
		Name    string `json:"name"`
		Subject string `json:"subject"`
		Refusal string `json:"refusal"`
		Data    string `json:"data"`
	} `json:"refused"`
}

type storedMessage struct {
	Name         string              `json:"name"`
	LogID        string              `json:"log_id"`
	LogSeq       uint64              `json:"log_seq"`
	StoredAt     int64               `json:"stored_at"`
	Subject      string              `json:"subject"`
	FirstSubject string              `json:"first_subject"`
	Header       map[string][]string `json:"header"`
	Data         string              `json:"data"`
	Pad          int                 `json:"pad"`
	Shown        *string             `json:"shown"`
	Want         copyFields          `json:"want"`
}

type copyFields struct {
	Kind              string            `json:"kind"`
	MessageID         string            `json:"message_id"`
	FirstAt           uint64            `json:"first_at"`
	PublicationDigest string            `json:"publication_digest"`
	Publisher         string            `json:"publisher"`
	MentionDedupeKeys map[string]string `json:"mention_dedupe_keys"`
	OriginSubject     string            `json:"origin_subject"`
	OriginProject     string            `json:"origin_project"`
	ProtectedProjects []string          `json:"protected_projects"`
	Body              string            `json:"body"`
}

func readTable(t *testing.T) storedMessages {
	t.Helper()
	data, err := os.ReadFile("testdata/stored-messages.json")
	require.NoError(t, err)
	var table storedMessages
	require.NoError(t, json.Unmarshal(data, &table))
	require.NotEmpty(t, table.Messages)
	require.NotEmpty(t, table.Refused)
	return table
}

func storedFrame(t *testing.T, subject, data, refusal string) copyrules.StoredFrame {
	t.Helper()
	frame, got := copyrules.ReadStoredFrame(subject, []byte(data))
	if got != refusal {
		t.Fatalf("the message on %s is refused as %q, want %q", subject, got, refusal)
	}
	return frame
}

func TestStoredMessages(t *testing.T) {
	t.Parallel()
	for _, row := range readTable(t).Messages {
		t.Run(row.Name, func(t *testing.T) {
			t.Parallel()
			full := strings.NewReplacer("%PAD%", strings.Repeat("x", row.Pad))
			form, err := Read(Message{
				LogID: row.LogID, Seq: row.LogSeq, StoredAt: row.StoredAt, Header: row.Header,
				Frame: storedFrame(t, row.Subject, full.Replace(row.Data), ""),
			}, row.FirstSubject)
			if err != nil {
				t.Fatalf("stored message %q: unread: %v", row.Name, err)
			}
			var got Copy
			if row.Shown == nil {
				got, err = form.Whole()
			} else {
				got, err = form.Cut([]byte(full.Replace(*row.Shown)), nil)
			}
			if err != nil {
				t.Fatalf("stored message %q: no copy: %v", row.Name, err)
			}
			want := row.Want
			want.Body = full.Replace(want.Body)
			compare(t, row.Name, want, copyFields{
				Kind: got.Kind, MessageID: form.ID(), FirstAt: got.Body.FirstAt, PublicationDigest: got.Body.PublicationDigest,
				Publisher: got.Body.Publisher, MentionDedupeKeys: got.Body.MentionDedupeKeys, OriginSubject: got.Body.OriginSubject,
				OriginProject: got.Body.OriginProject, ProtectedProjects: listed(got.Body.ProtectedProjects), Body: got.Body.Body,
			})
			stored, err := native.DecodeCopyBody(got.Kind, got.Encoded)
			require.NoError(t, err)
			compare(t, row.Name+", as stored", want, copyFields{
				Kind: got.Kind, MessageID: form.ID(), FirstAt: stored.FirstAt, PublicationDigest: stored.PublicationDigest,
				Publisher: stored.Publisher, MentionDedupeKeys: stored.MentionDedupeKeys, OriginSubject: stored.OriginSubject,
				OriginProject: stored.OriginProject, ProtectedProjects: listed(stored.ProtectedProjects), Body: stored.Body,
			})
		})
	}
}

func listed(protected native.ProtectedProjects) []string {
	if protected.Login == "" {
		return protected.Projects
	}
	return append(slices.Clone(protected.Projects), string(protected.Login))
}

func compare(t *testing.T, name string, want, got copyFields) {
	t.Helper()
	if len(got.MentionDedupeKeys) == 0 && len(want.MentionDedupeKeys) == 0 {
		got.MentionDedupeKeys = want.MentionDedupeKeys
	}
	if len(got.ProtectedProjects) == 0 && len(want.ProtectedProjects) == 0 {
		got.ProtectedProjects = want.ProtectedProjects
	}
	wanted, is := reflect.ValueOf(want), reflect.ValueOf(got)
	for i := range wanted.NumField() {
		if a, b := wanted.Field(i).Interface(), is.Field(i).Interface(); !reflect.DeepEqual(a, b) {
			t.Errorf("stored message %q: %s = %.900v, want %.900v", name, wanted.Type().Field(i).Tag.Get("json"), b, a)
		}
	}
}

func TestNobodyGetsACopyOfARefusedMessage(t *testing.T) {
	t.Parallel()
	for _, row := range readTable(t).Refused {
		t.Run(row.Name, func(t *testing.T) {
			t.Parallel()
			_, err := Read(Message{LogID: "lNOTIFICATIONS.0a1b", Seq: 1, StoredAt: storedAt, Frame: storedFrame(t, row.Subject, row.Data, row.Refusal)}, row.Subject)
			if err == nil || !strings.Contains(err.Error(), row.Refusal) {
				t.Fatalf("refused message %q: error %v, want one that names %q", row.Name, err, row.Refusal)
			}
		})
	}
}

func TestASubjectThatTheCodecRefusesGivesAnErrorAndNoWord(t *testing.T) {
	t.Parallel()
	const subject = "notifications.github.acme.widgets.push.branch.a\u00a0b"
	for _, payload := range []string{"x", strings.Repeat("x", copyrules.MaxFinishedBody)} {
		form, err := Read(Message{LogID: "lNOTIFICATIONS.0a1b", Seq: 1, StoredAt: storedAt, Frame: storedFrame(t, subject, envelopeText(t, subject, payload, nil), "")}, subject)
		require.NoError(t, err)
		got, err := form.Whole()
		require.ErrorContains(t, err, "origin_subject is not a subject")
		require.Empty(t, got)
	}
}

func TestATextAtTheBoundFitsBesideTheLongestOfEveryOtherField(t *testing.T) {
	t.Parallel()
	const prefix = "notifications.team."
	subject := prefix + strings.Repeat(`"`, native.SubjectMaxBytes-len(prefix))
	for _, row := range []struct{ past, kept int }{{0, 1}, {1, 0}} {
		mentions := map[string]string{"s": strings.Repeat("m", native.CopyMentionKeysMaxBytes-len(`{"s":""}`)+row.past)}
		short, _ := copyrules.FinishedText([]byte(envelopeText(t, subject, "x", mentions)))
		text := envelopeText(t, subject, strings.Repeat("x", copyrules.MaxFinishedBody-int(short)+1), mentions)
		form, err := Read(Message{LogID: "lNOTIFICATIONS.0a1b", Seq: 1, StoredAt: math.MaxInt64, Frame: storedFrame(t, subject, text, "")}, "notifications.role.A123456789.reviewer")
		require.NoError(t, err)
		got, err := form.Whole()
		require.NoError(t, err)
		require.Equal(t, native.SessionMailCopyKindMessage, got.Kind)
		require.Len(t, got.Body.MentionDedupeKeys, row.kept)
		if row.kept == 1 {
			unused := len(prefix) + len(native.CopyPublisherLegionDaemon) - len(native.CopyPublisherAgent) + len(strconv.FormatUint(native.JSONSequenceMax, 10)) - len(strconv.FormatUint(got.Body.FirstAt, 10)) +
				native.CopyProtectedProjectsMax*len(`"A123456789",`) - len(",") + len(`,"login:"`) +
				len(`,"source_projects":[]`) + native.CopySourceProjectsMax*len(`"A123456789",`) - len(",")
			require.Equal(t, native.CopyBodyMaxBytes, len(got.Encoded)+unused, "the codec's bound for a whole copy is not the sum of the bounds of its fields")
		}
	}
}

func TestEachCopyNamesTheProjectsThatProtectItsMessage(t *testing.T) {
	t.Parallel()
	const subject = "notifications.dispatch.agent.ACME.ses_a"
	for _, row := range []struct {
		kind string
		pad  int
	}{{native.SessionMailCopyKindMessage, 1}, {native.SessionMailCopyKindTooLarge, copyrules.MaxFinishedBody}} {
		read := func(protected string) (Form, error) {
			text := envelopeText(t, subject, `{"type":"issue.updated","issue_key":"ACME-1","protected_projects":`+protected+
				`,"actor":{"kind":"user","id":"alice"},"payload":{"title":"`+strings.Repeat("x", row.pad)+`"}}`, nil)
			return Read(Message{
				LogID: "lNOTIFICATIONS.0a1b", Seq: 1, StoredAt: storedAt,
				Frame: storedFrame(t, subject, strings.Replace(text, `"source":"agent"`, `"source":"dispatch"`, 1), ""),
			}, subject)
		}
		const asked = "login:ACME,CORE"
		form, err := read(`["HIDE","PRIV","` + asked + `"]`)
		require.NoError(t, err)
		whole, err := form.Whole()
		require.NoError(t, err)
		cut, err := form.Cut([]byte(envelopeText(t, subject, strings.Repeat("x", row.pad), nil)), nil)
		require.NoError(t, err)
		for _, got := range []Copy{whole, cut} {
			require.Equal(t, row.kind, got.Kind)
			require.Equal(t, native.ProtectedProjects{Projects: []string{"HIDE", "PRIV"}, Login: asked}, got.Body.ProtectedProjects)
			stored, err := native.DecodeCopyBody(got.Kind, got.Encoded)
			require.NoError(t, err)
			require.Equal(t, got.Body.ProtectedProjects, stored.ProtectedProjects)
		}
		for _, broken := range []string{`"HIDE"`, `["login:ACME,"]`} {
			if _, err := read(broken); !errors.Is(err, frameprojects.ErrProtectedProjectsUnread) {
				t.Fatalf("a %s whose list of protecting projects cannot be read gives the error %v, want %v: the list is %s", row.kind, err, frameprojects.ErrProtectedProjectsUnread, broken)
			}
		}
	}
}

func envelopeText(t *testing.T, subject, payload string, mentions map[string]string) string {
	t.Helper()
	text, err := json.Marshal(contracts.Envelope{
		EventID: "evt-1", Source: "agent", SourceEventID: "src-1", Topic: subject, DedupeKey: "dedupe-1", IssuedAt: storedAt / 1e6,
		PayloadSummary: "a summary", Payload: payload, TraceID: "trace-1", MentionDedupeKeys: mentions,
	})
	require.NoError(t, err)
	return string(text)
}

func TestTheFieldsOfAnIDCannotRunIntoEachOther(t *testing.T) {
	t.Parallel()
	first := NewIDWriter("a-tag")
	first.Text("ab")
	first.Text("c")
	second := NewIDWriter("a-tag")
	second.Text("a")
	second.Text("bc")
	require.NotEqual(t, first.Sum(), second.Sum())
}

func TestThePackageLinksNoNATSModule(t *testing.T) {
	t.Parallel()
	info, ok := debug.ReadBuildInfo()
	require.True(t, ok)
	var modules []string
	for _, module := range info.Deps {
		modules = append(modules, module.Path)
	}
	require.Contains(t, modules, "github.com/stretchr/testify")
	for _, module := range modules {
		require.False(t, strings.HasPrefix(module, "github.com/nats-io/"), "the package or a package it imports links %s", module)
	}
}

func TestPublisherOfEachSourcesLanes(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../../contracts/fixtures/envoy-native/publisher-source.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Vectors []struct {
			Source        string `json:"source"`
			OriginSubject string `json:"origin_subject"`
			Allowed       bool   `json:"allowed"`
		} `json:"vectors"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	publishers := make(map[string]string)
	for _, v := range fixture.Vectors {
		if !v.Allowed {
			continue
		}
		publisher := v.Source
		for _, first := range []string{"github", "legion-daemon"} {
			if native.PublisherSourceAllowed(first, v.OriginSubject) {
				publisher = first
			}
		}
		if publisher != "" && publisher != "agent" || publishers[v.OriginSubject] == "" {
			publishers[v.OriginSubject] = cmp.Or(publisher, "agent")
		}
	}
	for subject, publisher := range publishers {
		if got := publisherOf(subject); got != publisher {
			t.Errorf("publisherOf(%s) = %q, want %q", subject, got, publisher)
		}
	}
}
