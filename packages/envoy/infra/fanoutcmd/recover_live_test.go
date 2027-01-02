//go:build natslive

package fanoutcmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/testnatscallout"
	"github.com/sjawhar/envoy/topology"
)

const (
	operatorAccount = "system:serviceaccount:example-ns:example-operator"
	topologyAccount = "system:serviceaccount:example-ns:example-topology"
)

type recoverRig struct {
	js   map[string]nats.JetStreamContext
	env  map[string]string
	args []string
}

func startRecoverRig(t *testing.T) *recoverRig {
	t.Helper()
	issued := time.Now().Truncate(time.Second)
	operator, operatorFile := testnatscallout.ServiceToken(t, operatorAccount, issued)
	applier, applierFile := testnatscallout.ServiceToken(t, topologyAccount, issued)
	accounts := map[string]string{operator: operatorAccount, applier: topologyAccount}
	start := func() *testnatscallout.Hub {
		return testnatscallout.Start(t, "operator/-/*="+operatorAccount+" topology/-/*="+topologyAccount, func(_ context.Context, raw string) (string, bool, time.Time, time.Time, error) {
			if accounts[raw] == "" {
				return "", false, time.Time{}, time.Time{}, errors.New("no token of this test")
			}
			return accounts[raw], false, issued, issued.Add(50 * time.Minute), nil
		})
	}
	log, mail := start(), start()
	r := &recoverRig{
		js:   map[string]nats.JetStreamContext{},
		env:  map[string]string{logURLsSetting: log.URL(), nativeURLsSetting: mail.URL()},
		args: []string{"--token-file", operatorFile, "--topology-token-file", applierFile},
	}
	for stream, hub := range map[string]*testnatscallout.Hub{bus.Stream: log, native.MailboxStream: mail, notesStream: mail} {
		js, err := hub.Admin(t).JetStream(testnats.MaxWait(t))
		require.NoError(t, err)
		r.js[stream] = js
	}
	return r
}

func (r *recoverRig) reset(t *testing.T) {
	t.Helper()
	for stream, config := range map[string]nats.StreamConfig{
		bus.Stream:           {Subjects: []string{"notifications.envoy.issue.>"}, Metadata: map[string]string{bus.StreamIDMetadataKey: "log", "fixture": "keep"}},
		native.MailboxStream: {Subjects: []string{native.SessionMailboxPrefix + ">"}, Metadata: map[string]string{bus.StreamIDMetadataKey: "mail", "fixture": "keep"}},
	} {
		if err := r.js[stream].DeleteStream(stream); err != nil {
			require.ErrorIs(t, err, nats.ErrStreamNotFound)
		}
		config.Name = stream
		_, err := r.js[stream].AddStream(&config)
		require.NoError(t, err)
	}
	if err := r.js[notesStream].DeleteKeyValue(native.FanoutBucket); err != nil {
		require.ErrorIs(t, err, nats.ErrStreamNotFound)
	}
	_, err := r.js[notesStream].CreateKeyValue(&nats.KeyValueConfig{Bucket: native.FanoutBucket})
	require.NoError(t, err)
}

func (r *recoverRig) store(t *testing.T, stream string, msg *nats.Msg) *nats.RawStreamMsg {
	t.Helper()
	ack, err := r.js[stream].PublishMsg(msg)
	require.NoError(t, err)
	stored, err := r.js[stream].GetMsg(stream, ack.Sequence)
	require.NoError(t, err)
	return stored
}

func (r *recoverRig) message(t *testing.T) *nats.RawStreamMsg {
	t.Helper()
	return r.store(t, bus.Stream, &nats.Msg{Subject: subject, Data: envelope("m")})
}

func (r *recoverRig) copied(t *testing.T) *nats.RawStreamMsg {
	t.Helper()
	header, err := native.CopyHeader{MailboxID: mailboxID, LogSeq: 1, LogID: logID, ListSeq: 1, MessageID: digestOf(t, "m"), Kind: native.SessionMailCopyKindMessage, LogTime: 1}.Encode()
	require.NoError(t, err)
	return r.store(t, native.MailboxStream, &nats.Msg{Subject: native.SessionMailboxPrefix + "ses_1", Header: header, Data: []byte(`{}`)})
}

func twoMoments(t *testing.T, store func(*testing.T) *nats.RawStreamMsg) (whole, damaged *nats.RawStreamMsg) {
	t.Helper()
	whole = store(t)
	damaged = testwait.Until(t, "a message of a later millisecond", func() (*nats.RawStreamMsg, bool) {
		next := store(t)
		if next.Time.UnixMilli() > whole.Time.UnixMilli() {
			return next, true
		}
		whole = next
		return next, false
	})
	return whole, damaged
}

func (r *recoverRig) note(t *testing.T, slice int, store string, storedAt time.Time) {
	t.Helper()
	value, err := native.FanoutSign{Store: store, Bucket: "bucket", Seq: 1, PublicationDigest: digestOf(t, "gone"), StoredAt: uint64(storedAt.UnixMilli())}.Encode()
	require.NoError(t, err)
	r.store(t, notesStream, &nats.Msg{Subject: noteSubject(slice), Data: value})
}

func (r *recoverRig) config(t *testing.T, stream string) nats.StreamConfig {
	t.Helper()
	info, err := r.js[stream].StreamInfo(stream)
	require.NoError(t, err)
	return info.Config
}

func (r *recoverRig) stores(t *testing.T) []any {
	t.Helper()
	notes, err := r.js[notesStream].StreamInfo(notesStream)
	require.NoError(t, err)
	return []any{r.config(t, bus.Stream), r.config(t, native.MailboxStream), notes.State.LastSeq, notes.State.Msgs}
}

func (r *recoverRig) run(t *testing.T, atLine string, act func(interrupt func()), args ...string) outcome {
	t.Helper()
	ctx, interrupt := context.WithCancel(testwait.Context(t))
	defer interrupt()
	stdout, stderr := actingOutput{at: atLine}, bytes.Buffer{}
	if act != nil {
		stdout.act = func() { act(interrupt) }
	}
	code := recoverStores(ctx, args, func(name string) string { return r.env[name] }, &stdout, &stderr)
	t.Logf("exit %d\n%s%s", code, stdout.String(), stderr.String())
	require.NotContains(t, stdout.String()+stderr.String(), messageText)
	return outcome{code: code, stdout: stdout.String(), stderr: stderr.String()}
}

func (r *recoverRig) write(t *testing.T) outcome {
	t.Helper()
	return r.run(t, "", nil, append(slices.Clone(r.args), "--write")...)
}

func (r *recoverRig) requireRenewed(t *testing.T, was nats.StreamConfig, through uint64, at time.Time) {
	t.Helper()
	now := r.config(t, was.Name)
	before := was.Metadata[bus.StreamIDMetadataKey]
	next := now.Metadata[bus.StreamIDMetadataKey]
	require.NotEmpty(t, next)
	require.NotEqual(t, before, next)
	want := map[string]string{}
	for key, value := range was.Metadata {
		want[key] = value
	}
	want[bus.StreamIDMetadataKey] = next
	want[topology.RecoveryMetadataPrefix+"before"] = before
	want[topology.RecoveryMetadataPrefix+"through"] = strconv.FormatUint(through, 10)
	want[topology.RecoveryMetadataPrefix+"at"] = at.UTC().Format(time.RFC3339Nano)
	require.Equal(t, want, now.Metadata)
	now.Metadata, was.Metadata = nil, nil
	require.Equal(t, was, now)
}

func TestRecover(t *testing.T) {
	t.Parallel()
	r := startRecoverRig(t)

	t.Run("the-log-lost-messages", func(t *testing.T) {
		r.reset(t)
		whole, damaged := twoMoments(t, r.message)
		r.message(t)
		r.copied(t)
		newest := r.copied(t)
		r.note(t, 3, logID, damaged.Time.Add(10*time.Minute))
		r.note(t, 7, logID, damaged.Time.Add(20*time.Minute))
		log, mail, stores := r.config(t, bus.Stream), r.config(t, native.MailboxStream), r.stores(t)

		shown := r.run(t, "", nil, r.args...)
		require.Equal(t, 0, shown.code)
		require.Contains(t, shown.stdout, fmt.Sprintf("%s: %sthrough: %d, ", bus.Stream, topology.RecoveryMetadataPrefix, whole.Sequence))
		require.Contains(t, shown.stdout, logWarning)
		require.Contains(t, shown.stdout, "nothing is changed: run the command again with --write")
		require.Equal(t, stores, r.stores(t))

		require.Equal(t, 0, r.write(t).code)
		r.requireRenewed(t, log, whole.Sequence, whole.Time)
		r.requireRenewed(t, mail, newest.Sequence, newest.Time)
		require.Equal(t, stores[2:], r.stores(t)[2:])

		stores = r.stores(t)
		again := r.write(t)
		require.Equal(t, 0, again.code)
		require.Contains(t, again.stdout, "nothing is left to do")
		require.Equal(t, stores, r.stores(t))
	})

	t.Run("the-mailboxes-alone-lost-messages", func(t *testing.T) {
		r.reset(t)
		r.message(t)
		whole, damaged := twoMoments(t, r.copied)
		r.note(t, 3, mailboxID, damaged.Time.Add(10*time.Minute))
		log, mail := r.config(t, bus.Stream), r.config(t, native.MailboxStream)
		got := r.write(t)
		require.Equal(t, 0, got.code)
		require.NotContains(t, got.stdout, logWarning)
		r.requireRenewed(t, mail, whole.Sequence, whole.Time)
		require.Equal(t, log, r.config(t, bus.Stream))
		require.Contains(t, r.write(t).stdout, "nothing is left to do")
	})

	t.Run("no-message-is-older-than-the-loss", func(t *testing.T) {
		r.reset(t)
		r.note(t, 3, logID, r.message(t).Time)
		log, mail := r.config(t, bus.Stream), r.config(t, native.MailboxStream)
		require.Equal(t, 0, r.write(t).code)
		r.requireRenewed(t, log, 0, time.Time{})
		r.requireRenewed(t, mail, 0, time.Time{})
	})

	t.Run("broken-off-between-the-stores", func(t *testing.T) {
		r.reset(t)
		whole, damaged := twoMoments(t, r.message)
		newest := r.copied(t)
		r.note(t, 3, logID, damaged.Time.Add(10*time.Minute))
		log, mail := r.config(t, bus.Stream), r.config(t, native.MailboxStream)
		got := r.run(t, native.MailboxStream+": written", func(interrupt func()) { interrupt() }, append(slices.Clone(r.args), "--write")...)
		require.Equal(t, 1, got.code)
		r.requireRenewed(t, mail, newest.Sequence, newest.Time)
		require.Equal(t, log, r.config(t, bus.Stream))

		mail = r.config(t, native.MailboxStream)
		require.Equal(t, 0, r.write(t).code)
		r.requireRenewed(t, log, whole.Sequence, whole.Time)
		require.Equal(t, mail, r.config(t, native.MailboxStream))
	})

	t.Run("the-mailboxes-lose-the-only-copies-since-their-last-recovery", func(t *testing.T) {
		for _, c := range []struct {
			name  string
			notes map[int]string
			isLog bool
		}{
			{"alone", map[int]string{3: "again.one"}, false},
			{"with-the-log", map[int]string{3: "again.one", 7: logID}, true},
		} {
			t.Run(c.name, func(t *testing.T) {
				r.reset(t)
				message := r.message(t)
				newest := r.copied(t)
				config := r.config(t, native.MailboxStream)
				config.Metadata = map[string]string{
					bus.StreamIDMetadataKey: "again", topology.RecoveryMetadataPrefix + "before": "mail",
					topology.RecoveryMetadataPrefix + "through": "1", topology.RecoveryMetadataPrefix + "at": newest.Time.UTC().Format(time.RFC3339Nano),
				}
				_, err := r.js[native.MailboxStream].UpdateStream(&config)
				require.NoError(t, err)
				for slice, store := range c.notes {
					r.note(t, slice, store, newest.Time.Add(20*time.Minute))
				}
				log, mail := r.config(t, bus.Stream), r.config(t, native.MailboxStream)
				require.Equal(t, 0, r.write(t).code)
				r.requireRenewed(t, mail, newest.Sequence, newest.Time)
				if c.isLog {
					r.requireRenewed(t, log, message.Sequence, message.Time)
				} else {
					require.Equal(t, log, r.config(t, bus.Stream))
				}
			})
		}
	})

	for _, c := range []struct {
		name    string
		notes   map[int]string
		args    []string
		during  func(t *testing.T)
		problem string
	}{
		{name: "no-note", problem: "no note of a loss stands, so there is nothing to end"},
		{name: "a-note-about-another-store", notes: map[int]string{3: "other.one"}, problem: "no note is about a store that these servers hold"},
		{name: "two-names-of-one-store", notes: map[int]string{3: logID, 7: "log.two"}, problem: "sign.3 names the store log.one and sign.7 names it log.two"},
		{name: "a-note-that-cannot-be-read", notes: map[int]string{3: logID, 7: ""}, problem: "sign.7 stays: its note has a form that this release does not know"},
		{name: "other-settings-before-the-write", notes: map[int]string{3: logID}, problem: "its settings changed since they were read: see that no topology run", during: func(t *testing.T) {
			config := r.config(t, native.MailboxStream)
			config.MaxAge = time.Hour
			_, err := r.js[native.MailboxStream].UpdateStream(&config)
			require.NoError(t, err)
		}},
		{name: "another-note-before-the-write", notes: map[int]string{3: logID}, problem: "since a note changed after it was read: run the command again", during: func(t *testing.T) {
			r.note(t, 5, logID, time.Now())
		}},
		{name: "the-two-tokens-swapped", notes: map[int]string{3: logID}, args: []string{r.args[0], r.args[3], r.args[2], r.args[1]}, problem: "ermissions"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r.reset(t)
			r.message(t)
			r.copied(t)
			for slice, store := range c.notes {
				if store == "" {
					r.store(t, notesStream, &nats.Msg{Subject: noteSubject(slice), Data: []byte("{}")})
					continue
				}
				r.note(t, slice, store, time.Now())
			}
			stores := r.stores(t)
			var act func(func())
			if c.during != nil {
				act = func(func()) {
					c.during(t)
					stores = r.stores(t)
				}
			}
			args := c.args
			if args == nil {
				args = r.args
			}
			got := r.run(t, "envoy_stream_id: a new random identity", act, append(slices.Clone(args), "--write")...)
			require.Equal(t, 1, got.code)
			require.Contains(t, got.stderr, c.problem)
			require.Equal(t, stores, r.stores(t))
		})
	}
}

func TestRecoverTrustsOnlyASettledLeader(t *testing.T) {
	t.Parallel()
	r := startClosedRig(t)
	r.makeMailSide(t)
	_, err := r.js[bus.Stream].AddStream(&nats.StreamConfig{
		Name: bus.Stream, Subjects: []string{"notifications.envoy.issue.>"}, Replicas: 3, Metadata: map[string]string{bus.StreamIDMetadataKey: "log"},
	})
	require.NoError(t, err)
	r.note(t, 3, logID, r.message(t).Time)
	r.env = map[string]string{logURLsSetting: r.env[nativeURLsSetting]}
	before := r.config(t, bus.Stream)
	for name, args := range map[string][]string{"noted": {"--token-file", r.secret, "--topology-token-file", r.secret}, "closed": r.args} {
		got := r.run(t, "", nil, append(slices.Clone(args), "--write")...)
		require.Equal(t, 1, got.code, name)
		require.Contains(t, got.stderr, "has led it for less than 1m0s", name)
		require.Contains(t, got.stderr, "run the command again in a minute", name)
		require.Equal(t, before, r.config(t, bus.Stream), name)
	}
}

func TestRecoverRefusesWhatItCannotUse(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), "missing")
	const url = "nats://127.0.0.1:1"
	whole := []string{"--token-file", missing, "--topology-token-file", missing}
	for _, c := range []struct {
		name        string
		args        []string
		log, native string
		code        int
		problem     string
	}{
		{"no-operators-token", whole[2:], url, "", 2, "--token-file and --topology-token-file are required"},
		{"no-topology-token", whole[:2], url, "", 2, "--token-file and --topology-token-file are required"},
		{"no-address", whole, "", url, 2, "NATS_URLS is required"},
		{"a-flag-of-sign", append(slices.Clone(whole), "--namespace", "hub"), url, "", 2, "a flag that it does not take"},
		{"a-word-after-the-flags", append(slices.Clone(whole), "write"), url, "", 2, "it takes flags alone"},
		{"address-with-a-credential", whole, url, "nats://somebody:not-to-be-shown@127.0.0.1:1", 2, "NATIVE_NATS_URLS entry 1: it holds a credential"},
		{"no-such-file", whole, url, "", 1, "could not be read"},
		{"closed-without-the-secret", []string{"--closed"}, url, "", 2, "--closed and --administrator-secret-file go together"},
		{"the-secret-of-open-servers", append(slices.Clone(whole), secretFileFlag, missing), url, "", 2, "--closed and --administrator-secret-file go together"},
		{"closed-with-tokens-alone", append(slices.Clone(whole), "--closed", secretFileFlag, missing), url, "", 2, "the two token files are for the servers of NATIVE_NATS_URLS"},
		{"closed-without-the-tokens-of-the-others", []string{"--closed", secretFileFlag, missing}, url, url, 2, "the two token files are for the servers of NATIVE_NATS_URLS"},
		{"closed-without-an-address", []string{"--closed", secretFileFlag, missing}, "", "", 2, "NATS_URLS or NATIVE_NATS_URLS is required"},
		{"no-such-secret-file", []string{"--closed", secretFileFlag, missing}, url, "", 1, "could not be read"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := &recoverRig{env: map[string]string{logURLsSetting: c.log, nativeURLsSetting: c.native}}
			got := r.run(t, "", nil, c.args...)
			require.Equal(t, c.code, got.code)
			require.Contains(t, got.stderr, c.problem)
			require.NotContains(t, got.stderr, "not-to-be-shown")
			require.Empty(t, got.stdout)
		})
	}
}
