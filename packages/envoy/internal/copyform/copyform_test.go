package copyform

import (
	"encoding/json"
	"os"
	"reflect"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type storedMessages struct {
	Messages []storedMessage `json:"messages"`
	Refused  []struct {
		Name string `json:"name"`
		Data string `json:"data"`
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

func TestStoredMessages(t *testing.T) {
	t.Parallel()
	for _, row := range readTable(t).Messages {
		t.Run(row.Name, func(t *testing.T) {
			t.Parallel()
			full := strings.NewReplacer("%PAD%", strings.Repeat("x", row.Pad))
			form, err := Read(Message{
				LogID: row.LogID, Seq: row.LogSeq, StoredAt: row.StoredAt, Subject: row.Subject,
				Header: row.Header, Data: []byte(full.Replace(row.Data)),
			}, row.FirstSubject)
			if err != nil {
				t.Fatalf("stored message %q: unread: %v", row.Name, err)
			}
			var got Copy
			if row.Shown == nil {
				got, err = form.Whole()
			} else {
				got, err = form.Cut([]byte(full.Replace(*row.Shown)))
			}
			if err != nil {
				t.Fatalf("stored message %q: no copy: %v", row.Name, err)
			}
			want := row.Want
			want.Body = full.Replace(want.Body)
			compare(t, row.Name, want, copyFields{
				Kind: got.Kind, MessageID: form.ID(), FirstAt: got.Body.FirstAt, PublicationDigest: got.Body.PublicationDigest,
				Publisher: got.Body.Publisher, MentionDedupeKeys: got.Body.MentionDedupeKeys, OriginSubject: got.Body.OriginSubject,
				OriginProject: got.Body.OriginProject, Body: got.Body.Body,
			})
			stored, err := native.DecodeCopyBody(got.Kind, got.Encoded)
			require.NoError(t, err)
			compare(t, row.Name+", as stored", want, copyFields{
				Kind: got.Kind, MessageID: form.ID(), FirstAt: stored.FirstAt, PublicationDigest: stored.PublicationDigest,
				Publisher: stored.Publisher, MentionDedupeKeys: stored.MentionDedupeKeys, OriginSubject: stored.OriginSubject,
				OriginProject: stored.OriginProject, Body: stored.Body,
			})
		})
	}
}

func compare(t *testing.T, name string, want, got copyFields) {
	t.Helper()
	if len(got.MentionDedupeKeys) == 0 && len(want.MentionDedupeKeys) == 0 {
		got.MentionDedupeKeys = want.MentionDedupeKeys
	}
	wanted, is := reflect.ValueOf(want), reflect.ValueOf(got)
	for i := range wanted.NumField() {
		if a, b := wanted.Field(i).Interface(), is.Field(i).Interface(); !reflect.DeepEqual(a, b) {
			t.Errorf("stored message %q: %s = %.900v, want %.900v", name, wanted.Type().Field(i).Tag.Get("json"), b, a)
		}
	}
}

func TestNoCopyIsMadeOfATextThatIsNoEnvelope(t *testing.T) {
	t.Parallel()
	for _, row := range readTable(t).Refused {
		t.Run(row.Name, func(t *testing.T) {
			t.Parallel()
			_, err := Read(Message{LogID: "lNOTIFICATIONS.0a1b", Seq: 1, StoredAt: 1, Subject: "notifications.team.alpha", Data: []byte(row.Data)}, "notifications.team.alpha")
			require.Error(t, err)
		})
	}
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
