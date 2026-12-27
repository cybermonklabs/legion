//go:build unix

package envoybus_test

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
)

func retirementRecord() listenerwire.LegacyRelayRetirementRecord {
	return listenerwire.LegacyRelayRetirementRecord{
		Stack:         "prod",
		GrantRevision: "0123456789abcdef0123456789abcdef01234567",
		LastRestartAt: time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC),
		WaitEndedAt:   time.Date(2026, 12, 26, 2, 0, 0, 0, time.UTC),
		Build: listenerwire.LegacyRelayRetirementBuild{
			Name: "auth", Release: "v1.2.3", Image: "registry.example/envoy:v1.2.3",
		},
	}
}

func retirementBody(t *testing.T) []byte {
	t.Helper()
	body, err := listenerwire.EncodeLegacyRelayRetirementRecord(retirementRecord())
	if err != nil {
		t.Fatalf("encode the retirement record: %v", err)
	}
	return body
}

func connectRetirement(t *testing.T, uri, seed string) *envoybus.LegacyRelayRetirementReader {
	t.Helper()
	reader, err := envoybus.ConnectLegacyRelayRetirement(t.Name(), []string{uri}, testnats.SeedOnly(seed))
	if err != nil {
		t.Fatalf("connect the retirement reader: %v", err)
	}
	t.Cleanup(func() {
		if err := reader.Close(); err != nil {
			t.Errorf("close the retirement reader: %v", err)
		}
	})
	return reader
}

func readRetirement(t *testing.T, reader *envoybus.LegacyRelayRetirementReader) (listenerwire.LegacyRelayRetirementRecord, bool, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), servedReadDeadline)
	defer cancel()
	return reader.Read(ctx)
}

func requireRetirementError(t *testing.T, reader *envoybus.LegacyRelayRetirementReader) {
	t.Helper()
	record, found, err := readRetirement(t, reader)
	if err == nil || found || record != (listenerwire.LegacyRelayRetirementRecord{}) {
		t.Fatalf("read answered (%+v, %v, %v), want (zero, false, error)", record, found, err)
	}
}

func TestDispatchReadsOnlyTheCanonicalLegacyRelayRetirement(t *testing.T) {
	t.Parallel()
	full := natsgrant.Dispatch("example-dispatch")
	direct := listenerwire.LegacyRelayRetirementDirectGetSubject()
	lacking := full
	lacking.Publish = slices.DeleteFunc(slices.Clone(full.Publish), func(row string) bool { return row == direct })
	if len(lacking.Publish) != len(full.Publish)-1 {
		t.Fatalf("Dispatch's grant must hold exactly one retirement direct get")
	}
	seed, public := testnats.User(t)
	lackingSeed, lackingPublic := testnats.User(t)
	server := testnats.StartGranted(t,
		testnats.GrantedUser{Public: public, Grant: servedServerGrant(full)},
		testnats.GrantedUser{Public: lackingPublic, Grant: servedServerGrant(lacking)},
	)
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	reader := connectRetirement(t, server.URL(), seed)
	lackingReader := connectRetirement(t, server.URL(), lackingSeed)

	t.Run("missing bucket", func(t *testing.T) { requireRetirementError(t, reader) })

	t.Run("caller timeout", func(t *testing.T) {
		responder, err := admin.SubscribeSync(direct)
		if err != nil {
			t.Fatal(err)
		}
		defer responder.Unsubscribe()
		if err := admin.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), servedReadDeadline)
		defer cancel()
		deadline, _ := ctx.Deadline()
		record, found, err := reader.Read(ctx)
		if !errors.Is(err, context.DeadlineExceeded) || found || record != (listenerwire.LegacyRelayRetirementRecord{}) {
			t.Fatalf("read answered (%+v, %v, %v), want (zero, false, deadline exceeded)", record, found, err)
		}
		if late := time.Since(deadline); late > time.Second {
			t.Fatalf("read returned %v past the caller's deadline", late)
		}
		if _, err := responder.NextMsg(0); err != nil {
			t.Fatalf("the responder received no request: %v", err)
		}
	})

	for _, bad := range []struct {
		name   string
		change func(*nats.Msg)
	}{
		{"wrong subject", func(m *nats.Msg) { m.Header.Set(nats.JSSubject, "$KV.envoy_retirements.other") }},
		{"wrong stream", func(m *nats.Msg) { m.Header.Set(nats.JSStream, "KV_other") }},
		{"missing sequence", func(m *nats.Msg) { m.Header.Del(nats.JSSequence) }},
		{"zero sequence", func(m *nats.Msg) { m.Header.Set(nats.JSSequence, "0") }},
		{"malformed time", func(m *nats.Msg) { m.Header.Set(nats.JSTimeStamp, "yesterday") }},
		{"duplicate stream", func(m *nats.Msg) { m.Header.Add(nats.JSStream, listenerwire.LegacyRelayRetirementStream) }},
		{"stored no-message status", func(m *nats.Msg) { m.Header.Set("Status", "404") }},
		{"permission refusal", func(m *nats.Msg) {
			m.Header = nats.Header{"Status": []string{"403"}}
			m.Data = nil
		}},
		{"sourced record", func(m *nats.Msg) { m.Header.Set("Nats-Stream-Source", "other 1") }},
		{"unknown operation", func(m *nats.Msg) { m.Header.Set("KV-Operation", "OTHER") }},
	} {
		t.Run(bad.name, func(t *testing.T) {
			answer := &nats.Msg{Header: nats.Header{
				nats.JSStream:               []string{listenerwire.LegacyRelayRetirementStream},
				nats.JSSubject:              []string{"$KV.envoy_retirements.legacy-relay"},
				nats.JSSequence:             []string{"1"},
				nats.JSTimeStamp:            []string{"2026-12-26T02:00:00Z"},
				nats.ExpectedLastSubjSeqHdr: []string{"0"},
			}, Data: retirementBody(t)}
			bad.change(answer)
			responder, err := admin.Subscribe(direct, func(request *nats.Msg) { _ = request.RespondMsg(answer) })
			if err != nil {
				t.Fatal(err)
			}
			defer responder.Unsubscribe()
			if err := admin.FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatal(err)
			}
			requireRetirementError(t, reader)
		})
	}

	kv := testnats.CreateKeyValueOn(t, admin, &nats.KeyValueConfig{Bucket: listenerwire.LegacyRelayRetirementBucket})
	clearKey := func(t *testing.T) {
		t.Helper()
		if err := js.PurgeStream(listenerwire.LegacyRelayRetirementStream, &nats.StreamPurgeRequest{Subject: "$KV.envoy_retirements.legacy-relay"}); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("absent key", func(t *testing.T) {
		record, found, err := readRetirement(t, reader)
		if err != nil || found || record != (listenerwire.LegacyRelayRetirementRecord{}) {
			t.Fatalf("read answered (%+v, %v, %v), want (zero, false, nil)", record, found, err)
		}
	})
	t.Run("canonical writer put", func(t *testing.T) {
		if _, err := kv.Create(listenerwire.LegacyRelayRetirementKey, retirementBody(t)); err != nil {
			t.Fatal(err)
		}
		record, found, err := readRetirement(t, reader)
		if err != nil || !found || record != retirementRecord() {
			t.Fatalf("read answered (%+v, %v, %v), want (%+v, true, nil)", record, found, err, retirementRecord())
		}
	})
	t.Run("grant without the exact read", func(t *testing.T) { requireRetirementError(t, lackingReader) })

	for _, mark := range []struct {
		name string
		put  func(string) error
	}{
		{"delete marker", func(key string) error { return kv.Delete(key) }},
		{"purge marker", func(key string) error { return kv.Purge(key) }},
	} {
		t.Run(mark.name, func(t *testing.T) {
			clearKey(t)
			if _, err := kv.Create(listenerwire.LegacyRelayRetirementKey, retirementBody(t)); err != nil {
				t.Fatal(err)
			}
			if err := mark.put(listenerwire.LegacyRelayRetirementKey); err != nil {
				t.Fatal(err)
			}
			requireRetirementError(t, reader)
		})
	}

	for _, bad := range []struct {
		name string
		put  func() error
	}{
		{"empty body", func() error {
			_, err := kv.Create(listenerwire.LegacyRelayRetirementKey, nil)
			return err
		}},
		{"malformed body", func() error {
			_, err := kv.Create(listenerwire.LegacyRelayRetirementKey, []byte(`{"v":`))
			return err
		}},
		{"duplicate-member body", func() error {
			body := append([]byte(`{"s":"duplicate",`), retirementBody(t)[1:]...)
			_, err := kv.Create(listenerwire.LegacyRelayRetirementKey, body)
			return err
		}},
		{"oversize canonical body", func() error {
			body := append(retirementBody(t), bytes.Repeat([]byte(" "), listenerwire.LegacyRelayRetirementMaxBytes)...)
			_, err := kv.Create(listenerwire.LegacyRelayRetirementKey, body)
			return err
		}},
		{"put without writer expectation", func() error {
			_, err := kv.Put(listenerwire.LegacyRelayRetirementKey, retirementBody(t))
			return err
		}},
	} {
		t.Run(bad.name, func(t *testing.T) {
			clearKey(t)
			if err := bad.put(); err != nil {
				t.Fatal(err)
			}
			requireRetirementError(t, reader)
		})
	}

	const copied = "copied"
	if _, err := kv.Create(copied, retirementBody(t)); err != nil {
		t.Fatal(err)
	}
	for _, forged := range []struct {
		name string
		put  func(t *testing.T)
	}{
		{"server API answer", func(t *testing.T) {
			testnats.ServerWritesKey(t, admin, listenerwire.LegacyRelayRetirementBucket, listenerwire.LegacyRelayRetirementKey, testnats.StreamInfo(listenerwire.LegacyRelayRetirementStream), nil)
		}},
		{"server direct-get copy", func(t *testing.T) {
			testnats.ServerCopiesKey(t, admin, listenerwire.LegacyRelayRetirementBucket, listenerwire.LegacyRelayRetirementKey, listenerwire.LegacyRelayRetirementBucket, copied)
		}},
		{"server headerless copy", func(t *testing.T) {
			request := `{"last_by_subj":` + strconv.Quote("$KV.envoy_retirements.copied") + `,"no_hdr":true}`
			testnats.ServerWritesKey(t, admin, listenerwire.LegacyRelayRetirementBucket, listenerwire.LegacyRelayRetirementKey, "$JS.API.DIRECT.GET."+listenerwire.LegacyRelayRetirementStream, []byte(request))
		}},
		{"server status record", func(t *testing.T) {
			request, data := testnats.NoWaitPull(t, admin, listenerwire.LegacyRelayRetirementBucket)
			testnats.ServerWritesKey(t, admin, listenerwire.LegacyRelayRetirementBucket, listenerwire.LegacyRelayRetirementKey, request, data)
		}},
	} {
		t.Run(forged.name, func(t *testing.T) {
			clearKey(t)
			forged.put(t)
			requireRetirementError(t, reader)
		})
	}

	t.Run("exact-key grant controls", func(t *testing.T) {
		client, err := bus.Connect([]string{server.URL()}, bus.WithName(t.Name()), bus.WithEnvironment(testnats.SeedOnly(seed)))
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		for _, subject := range []string{
			"$JS.API.DIRECT.GET.KV_envoy_retirements.$KV.envoy_retirements.other",
			"$JS.API.DIRECT.GET.KV_envoy_retirements",
			"$JS.API.STREAM.INFO.KV_envoy_retirements",
			"$JS.API.STREAM.MSG.GET.KV_envoy_retirements",
			"$KV.envoy_retirements.legacy-relay",
		} {
			ctx, cancel := context.WithTimeout(t.Context(), servedReadDeadline)
			_, err := client.RequestCore(ctx, subject, client.Connection().NewInbox(), nil)
			cancel()
			if !errors.Is(err, bus.ErrPublishDenied) {
				t.Fatalf("request %s answered %v, want publish denial", subject, err)
			}
			refused, ok := bus.RefusedPublishSubject(err)
			if !ok || refused != subject {
				t.Fatalf("request %s answered %v (refused %q), want exact publish denial", subject, err, refused)
			}
		}
	})
}
