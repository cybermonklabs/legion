//go:build natslive

package nativeclient_test

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/positions"
	"github.com/sjawhar/envoy/presence"
)

// go-v-library-codecs, the forms the library writes to a bucket: a native position and a legacy
// position written through package positions' writers, and a presence written through package
// presence's, each of the shared vector's record, on a JetStream server of the test's own, are
// stored byte for byte as the vector's value under the vector's key. Catches: a writer that encodes
// a position or a presence through a codec of its own.
func TestTheLibraryCodecsOfTheValuesItStores(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	ctx := testnats.Context(t)
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatal(err)
	}
	bucket := func(name string) jetstream.KeyValue {
		t.Helper()
		kv, err := js.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: name})
		if err != nil {
			t.Fatalf("create bucket %s: %v", name, err)
		}
		return kv
	}
	stored := func(kv jetstream.KeyValue, file, list, name string) {
		t.Helper()
		key, want := nativeVector(t, file, list, name, "key"), nativeVector(t, file, list, name, "value")
		entry, err := kv.Get(ctx, key)
		if err != nil {
			t.Fatalf("read %s's key %s: %v", file, key, err)
		}
		if string(entry.Value()) != want {
			t.Fatalf("the library stored %s %q as\n  %s\nwant the shared vector\n  %s", file, name, entry.Value(), want)
		}
	}

	positionsKV := bucket(native.PositionsBucket)
	accountedAt, err := time.Parse(time.RFC3339Nano, "2026-12-11T21:58:03.5Z")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := positions.UpdateNative(ctx, conn, native.NativePosition{
		MailboxStreamID:    "m4Hs8vBnYe2cXqRu",
		MailboxSubject:     "notifications.envoy.mailbox.session.ses_a.c20b9f433fbd8005ec339bde4e04de0363a672a4750190b6c8e6be7c6ebfbace",
		MailboxSeq:         41,
		RegistrationSeq:    7,
		RegistrationStream: "2c3596b84cfb3598b099f13dc35ff7b798617747dbf10c6cf10d571bd0eac8c6",
		ReadSeq:            39,
		SourceStreamID:     "n7Kd2pQwZr9xLmTa",
		SourceSeq:          1203,
		AccountedSeq:       30,
		AccountedAt:        accountedAt,
		Outcome:            native.OutcomeHandled,
		Repeats:            2,
	}, 0); err != nil {
		t.Fatalf("write the native position: %v", err)
	}
	stored(positionsKV, "position", "native", "a context after a handled copy")
	if _, err := positions.UpdateLegacy(ctx, conn, "ses_a", native.LegacyPosition{SourceStreamID: "n7Kd2pQwZr9xLmTa", SourceSeq: 1187}, 0); err != nil {
		t.Fatalf("write the legacy position: %v", err)
	}
	stored(positionsKV, "position", "legacy", "a session's legacy position")

	presenceKV := bucket(native.PresenceBucket)
	if _, err := presence.Write(ctx, conn, "ses_a", native.Presence{
		SessionID:        "ses_a",
		ClientInstanceID: "6f1c0d8a2b3e4f5061728394a5b6c7d8",
		Plugin:           "@sjawhar/pi-envoy",
		PluginVersion:    "0.42.0",
		Host:             "devbox",
		Dir:              "/home/agent/legion",
		Title:            "INFRA-8631 implementer",
		Capabilities:     []string{"aside", "btw", "steer"},
		TmuxPlace: &native.TmuxPlace{
			Socket: "/tmp/tmux-1000/default", ServerPID: "4242", SessionName: "legion", WindowID: "@3", WindowIndex: 2,
			WindowName: "implementer", PaneID: "%7", PaneIndex: 1, Layout: "b25d,80x24,0,0,7",
		},
	}); err != nil {
		t.Fatalf("write the presence: %v", err)
	}
	stored(presenceKV, "presence", "valid", "an instance of ses_a, with a tmux place")
}
