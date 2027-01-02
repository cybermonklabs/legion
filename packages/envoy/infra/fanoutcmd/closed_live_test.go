//go:build natslive

package fanoutcmd

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const recordsStream = "KV_" + topology.SessionRecordsBucket

type closedRig struct {
	*recoverRig
	cluster *testnats.Cluster
	secret  string
}

func startClosedRig(t *testing.T) *closedRig {
	t.Helper()
	const secret = "the-recoverys-secret"
	r := &closedRig{recoverRig: &recoverRig{}, secret: filepath.Join(t.TempDir(), "secret")}
	require.NoError(t, os.WriteFile(r.secret, []byte(secret+"\n"), 0o600))
	r.cluster = testnats.StartClusterConfig(t, 3, `
no_auth_user: admin
authorization { users: [ { user: admin, password: admin }, { user: administrator, password: "`+secret+`" }, { user: service, password: "`+secret+`" } ] }
`)
	conn := testnats.Connect(t, r.cluster.URL())
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	r.js = map[string]nats.JetStreamContext{}
	for _, stream := range []string{bus.Stream, native.MailboxStream, notesStream, recordsStream} {
		r.js[stream] = js
	}
	r.env = map[string]string{nativeURLsSetting: strings.Join(r.cluster.URLs(), ",")}
	r.args = []string{"--closed", secretFileFlag, r.secret}
	return r
}

func (r *closedRig) makeStore(t *testing.T, stream string, subjects ...string) {
	t.Helper()
	if err := r.js[stream].DeleteStream(stream); err != nil {
		require.ErrorIs(t, err, nats.ErrStreamNotFound)
	}
	if len(subjects) == 0 {
		return
	}
	_, err := r.js[stream].AddStream(&nats.StreamConfig{
		Name: stream, Subjects: subjects, AllowDirect: true, Metadata: map[string]string{bus.StreamIDMetadataKey: "id-of-" + stream},
	})
	require.NoError(t, err)
}

func (r *closedRig) makeMailSide(t *testing.T) {
	t.Helper()
	r.makeStore(t, bus.Stream)
	r.makeStore(t, native.MailboxStream, native.SessionMailboxPrefix+">")
	r.makeStore(t, recordsStream, "$KV."+topology.SessionRecordsBucket+".>")
	r.makeStore(t, notesStream, "$KV."+native.FanoutBucket+".>")
}

func (r *closedRig) configs(t *testing.T, streams ...string) []nats.StreamConfig {
	t.Helper()
	var configs []nats.StreamConfig
	for _, stream := range streams {
		configs = append(configs, r.config(t, stream))
	}
	return configs
}

func (r *closedRig) record(t *testing.T) *nats.RawStreamMsg {
	t.Helper()
	return r.store(t, recordsStream, &nats.Msg{Subject: "$KV." + topology.SessionRecordsBucket + ".record.ses_1", Data: []byte("{}")})
}

func (r *closedRig) tookUp(t *testing.T, mailboxes string) {
	t.Helper()
	key, err := native.FanoutLossKey(native.FanoutLossStoreMailboxes)
	require.NoError(t, err)
	value, err := native.FanoutLoss{Value: strings.Repeat("ab", 16), At: 1, StreamID: mailboxes}.Encode()
	require.NoError(t, err)
	r.store(t, notesStream, &nats.Msg{Subject: "$KV." + native.FanoutBucket + "." + key, Data: value})
}

func TestRecoverOfClosedServers(t *testing.T) {
	t.Parallel()
	r := startClosedRig(t)
	mailSide := []string{native.MailboxStream, recordsStream, notesStream}

	t.Run("every-store-with-an-identity-gets-a-new-one", func(t *testing.T) {
		r.makeMailSide(t)
		r.tookUp(t, "id-of-"+native.MailboxStream)
		r.copied(t)
		copied, record := r.copied(t), r.record(t)
		was := r.configs(t, mailSide...)
		shown := r.run(t, "", nil, r.args...)
		require.Equal(t, 0, shown.code)
		require.Equal(t, was, r.configs(t, mailSide...))
		written := r.write(t)
		require.Equal(t, 0, written.code)
		for _, stream := range mailSide[1:] {
			require.Contains(t, written.stdout, stream+": written")
			require.Less(t, strings.Index(written.stdout, stream+": written"), strings.Index(written.stdout, native.MailboxStream+": written"))
		}
		r.requireRenewed(t, was[0], copied.Sequence, copied.Time)
		r.requireRenewed(t, was[1], record.Sequence, record.Time)
		require.NotEqual(t, was[2].Metadata, r.config(t, notesStream).Metadata)

		now := r.configs(t, mailSide...)
		again := r.write(t)
		require.Equal(t, 0, again.code)
		require.Contains(t, again.stdout, "nothing is left to do")
		require.Equal(t, now, r.configs(t, mailSide...))

		r.tookUp(t, now[0].Metadata[bus.StreamIDMetadataKey])
		require.Equal(t, 0, r.write(t).code)
		r.requireRenewed(t, now[0], copied.Sequence, copied.Time)
		require.Equal(t, now[1], r.config(t, recordsStream))
	})

	t.Run("broken-off-between-the-stores", func(t *testing.T) {
		r.makeMailSide(t)
		record := r.record(t)
		was := r.configs(t, mailSide...)
		got := r.run(t, ": written", func(interrupt func()) { interrupt() }, append(slices.Clone(r.args), "--write")...)
		require.Equal(t, 1, got.code)
		between := r.configs(t, mailSide...)
		require.Equal(t, was[0], between[0])
		require.Equal(t, 0, r.write(t).code)
		r.requireRenewed(t, was[0], 0, time.Time{})
		r.requireRenewed(t, was[1], record.Sequence, record.Time)
		kept := 0
		for i, config := range r.configs(t, mailSide...) {
			if reflect.DeepEqual(config, between[i]) {
				kept++
			}
		}
		require.Equal(t, 1, kept, "the store that the broken-off run had written keeps that identity")
	})

	t.Run("an-absent-store-gets-a-line", func(t *testing.T) {
		r.makeMailSide(t)
		r.makeStore(t, recordsStream)
		mail := r.config(t, native.MailboxStream)
		got := r.write(t)
		require.Equal(t, 0, got.code)
		require.Contains(t, got.stdout, recordsStream+": absent from the closed servers")
		r.requireRenewed(t, mail, 0, time.Time{})
	})

	t.Run("a-store-that-a-note-counts-for-stays", func(t *testing.T) {
		r.makeMailSide(t)
		record := r.record(t)
		r.note(t, 3, "id-of-"+native.MailboxStream+".one", time.Now())
		was := r.configs(t, mailSide...)
		got := r.write(t)
		require.Equal(t, 0, got.code)
		require.Contains(t, got.stdout, native.MailboxStream+": stays as it is, since a note counts for it")
		require.Equal(t, was[0], r.config(t, native.MailboxStream))
		r.requireRenewed(t, was[1], record.Sequence, record.Time)
	})

	t.Run("only-servers-that-show-that-they-are-closed", func(t *testing.T) {
		r.makeMailSide(t)
		was := r.configs(t, mailSide...)
		info, err := r.js[native.MailboxStream].StreamInfo(native.MailboxStream)
		require.NoError(t, err)
		var others []string
		for _, server := range r.cluster.Servers {
			conn := testnats.Connect(t, server.URL())
			if conn.ConnectedServerName() != info.Cluster.Leader {
				others = append(others, server.URL())
			}
			conn.Close()
		}
		require.Len(t, others, 2)
		part := &recoverRig{js: r.js, args: r.args, env: map[string]string{nativeURLsSetting: strings.Join(others, ",")}}
		got := part.write(t)
		require.Equal(t, 1, got.code)
		require.Contains(t, got.stderr, native.MailboxStream+" stands on "+info.Cluster.Leader+" too, and nothing shows that this server is closed")
		require.Equal(t, was, r.configs(t, mailSide...))
	})

	t.Run("the-log-after-the-mailboxes-on-open-servers", func(t *testing.T) {
		r.makeMailSide(t)
		for _, stream := range mailSide {
			r.makeStore(t, stream)
		}
		r.makeStore(t, bus.Stream, "notifications.envoy.issue.>")
		message := r.message(t)
		closed := strings.Join(r.cluster.URLs(), ",")
		alone := &recoverRig{js: r.js, args: r.args, env: map[string]string{logURLsSetting: closed}}
		log := r.config(t, bus.Stream)
		got := alone.write(t)
		require.Equal(t, 1, got.code)
		require.Contains(t, got.stderr, "the mailboxes stand on other servers, and get their new identity before the log")

		open := startRecoverRig(t)
		open.reset(t)
		newest := open.copied(t)
		mail := open.config(t, native.MailboxStream)
		both := &recoverRig{
			js: r.js, args: append(slices.Clone(r.args), open.args...),
			env: map[string]string{logURLsSetting: closed, nativeURLsSetting: open.env[nativeURLsSetting]},
		}
		got = both.write(t)
		require.Equal(t, 0, got.code)
		require.Contains(t, got.stdout, logWarning)
		require.Less(t, strings.Index(got.stdout, native.MailboxStream+": written"), strings.Index(got.stdout, bus.Stream+": written"))
		open.requireRenewed(t, mail, newest.Sequence, newest.Time)
		r.requireRenewed(t, log, message.Sequence, message.Time)
		require.Contains(t, both.write(t).stdout, "nothing is left to do")
	})
}

func TestRecoverRefusesServersThatAreOpen(t *testing.T) {
	t.Parallel()
	hub := startRecoverRig(t)
	hub.reset(t)
	secret := filepath.Join(t.TempDir(), "secret")
	require.NoError(t, os.WriteFile(secret, []byte("secret"), 0o600))
	stores := hub.stores(t)
	closed := &recoverRig{env: map[string]string{nativeURLsSetting: hub.env[nativeURLsSetting]}, args: []string{"--closed", secretFileFlag, secret}}
	got := closed.write(t)
	require.Equal(t, 1, got.code)
	require.Contains(t, got.stderr, "refuses the administrator: it is not closed")
	require.Equal(t, stores, hub.stores(t))
}
