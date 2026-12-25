package auditreader

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/auditreader/audithub"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	accounts = "system:serviceaccount:example-ns:"
	rows     = "audit-read/-/*=" + accounts + "audit-reader dispatch/example/*=" + accounts + "dispatch listener/example-hub/*=" + accounts + "listener" +
		" audit-drill/-/*=" + accounts + "worker audit-drill-control/-/*=" + accounts + "worker"
	maker, outsider   = "dispatch/example", "listener/example-hub"
	drill, drillMaker = "audit-drill/" + accounts + "worker", "audit-drill-control/" + accounts + "worker"
	writer            = "writer"
)

var quick = Timing{
	Minute: time.Second, UserLife: 15 * time.Minute, RenewBefore: 3 * time.Second,
	Retry: 500 * time.Millisecond, Settle: 300 * time.Millisecond, Ping: 500 * time.Millisecond,
}

type hub struct {
	*audithub.Hub
	ctx context.Context
}

func startHub(t *testing.T, change func(*audithub.Settings)) hub {
	t.Helper()
	services, err := config.ParseNATSServices(rows, boot.Settings{})
	require.NoError(t, err)
	anyStream := natsgrant.Permissions{Publish: []string{"$JS.API.STREAM.>", "$JS.SNAPSHOT.>"}, Subscribe: []string{"_INBOX.>"}}
	settings := audithub.Settings{
		Dir: audithub.MemoryDir(t), Services: services,
		Granted: map[string]natsgrant.Permissions{maker: anyStream, outsider: anyStream},
		Static:  []testnats.StaticUser{audithub.Flow(), {NKey: audithub.StaticPublic(writer), Publish: anyStream.Publish, Subscribe: anyStream.Subscribe}},
	}
	if change != nil {
		change(&settings)
	}
	ctx := testwait.Context(t)
	started, err := audithub.Start(ctx, settings)
	require.NoError(t, err)
	t.Cleanup(started.Close)
	return hub{Hub: started, ctx: ctx}
}

func (h hub) flow(t *testing.T) {
	t.Helper()
	stop, err := h.KeepAsking()
	require.NoError(t, err)
	t.Cleanup(stop)
}

func (h hub) connect(t *testing.T, server int, name string, options ...nats.Option) *nats.Conn {
	t.Helper()
	conn, err := nats.Connect(h.URLs(server)[0], append(options, nats.Name(name), nats.MaxReconnects(-1), nats.ReconnectWait(50*time.Millisecond))...)
	require.NoError(t, err, "connect %s", name)
	t.Cleanup(conn.Close)
	return conn
}

func (h hub) as(t *testing.T, kind config.NATSServiceKind) nats.Option {
	t.Helper()
	service, listed := h.Service(kind)
	require.True(t, listed, "%s", kind)
	return h.AsService(service)
}

type output struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (o *output) Write(line []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.text.Write(line)
}

func (o *output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.text.String()
}

type line struct {
	EventID                                                     string `json:"event_id"`
	Schema, Kind, Replica, Subject, Server, Verb, Answer, Cause string
	StreamName                                                  string `json:"stream_name"`
	ErrorCode                                                   int    `json:"error_code"`
	Client                                                      struct {
		User, Host, Name string
		Start            time.Time
	}
	Maker         bool
	Start, End    time.Time
	EventsRead    int    `json:"events_read"`
	EventsDropped int    `json:"events_dropped"`
	MakersDigest  string `json:"makers_digest"`
}

func (o *output) lines(t testing.TB, kind string) []line {
	t.Helper()
	var lines []line
	for text := range strings.Lines(o.String()) {
		var read line
		require.NoError(t, json.Unmarshal([]byte(text), &read), "%s", text)
		if read.Kind == kind {
			lines = append(lines, read)
		}
	}
	return lines
}

func (o *output) gaps(t testing.TB) []line {
	t.Helper()
	var whole []line
	for _, gap := range o.lines(t, "gap") {
		if last := len(whole) - 1; last >= 0 && gap.Cause == "disconnect" && whole[last].Cause == gap.Cause && whole[last].End.Equal(gap.Start) {
			whole[last].End = gap.End
			continue
		}
		whole = append(whole, gap)
	}
	return whole
}

type running struct {
	out, log output
	address  string
	token    string
	stop     func()
}

func (h hub) read(t *testing.T, replica string, timing Timing, servers []string, life time.Duration) *running {
	t.Helper()
	return h.start(t, replica, timing, servers, func(path string) error {
		service, _ := h.Service(config.NATSAuditRead)
		return os.WriteFile(path, []byte(h.Token(service, life)), 0o600)
	})
}

func (h hub) start(t *testing.T, replica string, timing Timing, servers []string, token func(path string) error) *running {
	t.Helper()
	r := &running{token: filepath.Join(t.TempDir(), "token")}
	require.NoError(t, os.WriteFile(r.token, []byte("not read"), 0o600))
	require.NoError(t, token(r.token))
	listening := make(chan string, 1)
	command := Command{Stdout: &r.out, Stderr: &r.log, Timing: timing, Listening: func(address string) { listening <- address }}
	ctx, cancel := context.WithCancel(t.Context())
	exited := make(chan int, 1)
	go func() {
		exited <- command.Run(ctx, []string{
			"--servers", strings.Join(servers, ","), "--service-token-file", r.token, "--replica", replica, "--listen", "127.0.0.1:0",
			"--maker", maker, "--maker", drillMaker,
		})
	}()
	r.stop = sync.OnceFunc(func() {
		cancel()
		require.Zero(t, testwait.Receive(t, "the reader's exit", exited), "%s", &r.log)
	})
	t.Cleanup(r.stop)
	r.address = testwait.Receive(t, "the reader's address", listening)
	return r
}

func (h hub) refresh(t *testing.T, r *running, life time.Duration) {
	t.Helper()
	service, _ := h.Service(config.NATSAuditRead)
	next := r.token + ".next"
	assert.NoError(t, os.WriteFile(next, []byte(h.Token(service, life)), 0o600))
	assert.NoError(t, os.Rename(next, r.token))
}

func (h hub) keepFresh(t *testing.T, r *running, life time.Duration) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		<-done
	})
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				h.refresh(t, r, life)
			}
		}
	}()
}

func (r *running) ready() string {
	answer, err := http.Get("http://" + r.address + "/readyz")
	if err != nil {
		return err.Error()
	}
	defer func() { _ = answer.Body.Close() }()
	body, _ := io.ReadAll(answer.Body)
	if answer.StatusCode == http.StatusOK {
		return ""
	}
	return string(body)
}

func (r *running) awaitReady(t *testing.T) {
	t.Helper()
	testwait.Until(t, "the reader to be ready", func() (string, bool) {
		why := r.ready()
		return why + r.log.String(), why == ""
	})
}

func (h hub) answer(t *testing.T, conn *nats.Conn, subject, body string) (code int, leader string) {
	t.Helper()
	msg, err := conn.RequestWithContext(h.ctx, subject, []byte(body))
	require.NoError(t, err, "%s", subject)
	var answer struct {
		Error struct {
			ErrCode int `json:"err_code"`
		}
		Cluster struct{ Leader string }
	}
	require.NoError(t, json.Unmarshal(msg.Data, &answer), "%s: %s", subject, msg.Data)
	return answer.Error.ErrCode, answer.Cluster.Leader
}

func TestEachStreamWriteGivesItsLinesWithTheMakersVerdict(t *testing.T) {
	t.Parallel()
	h := startHub(t, nil)
	h.flow(t)
	r := h.read(t, "reader-0", quick, h.URLs(0), time.Hour)
	r.awaitReady(t)

	find := func(t *testing.T, what string, is func(line) bool) line {
		t.Helper()
		return testwait.Until(t, what, func() (line, bool) {
			for _, read := range r.out.lines(t, "write") {
				if is(read) {
					return read, true
				}
			}
			return line{}, false
		})
	}
	const body = `{"name":%q,"num_replicas":3,"storage":"file","description":"%s"}`
	for _, row := range []struct {
		user   string
		kind   config.NATSServiceKind
		stream string
	}{{maker, config.NATSDispatch, "BY_A_MAKER"}, {outsider, config.NATSListener, "BY_AN_OUTSIDER"}} {
		first := h.connect(t, 0, "first of "+row.user, h.as(t, row.kind))
		code, leader := h.answer(t, first, "$JS.API.STREAM.CREATE."+row.stream, fmt.Sprintf(body, row.stream, "a body's words"))
		require.Zero(t, code)

		elsewhere := slices.IndexFunc([]string{"n1", "n2", "n3"}, func(name string) bool { return name != leader })
		from := time.Now()
		conn := h.connect(t, elsewhere, "envoy a release's commit, "+row.user, h.as(t, row.kind))
		until := time.Now()
		by := func(verb string, subject string) func(line) bool {
			return func(read line) bool {
				return read.Verb == verb && read.Subject == subject && read.StreamName == row.stream && read.Client.User == row.user && read.Client.Name == conn.Opts.Name
			}
		}
		check := func(read line, server string) {
			t.Helper()
			require.Equal(t, "success", read.Answer)
			require.Equal(t, row.user == maker, read.Maker, "%s's verdict", row.user)
			require.NotEmpty(t, read.Client.Host)
			require.False(t, read.Client.Start.Before(from.Add(-time.Second)) || read.Client.Start.After(until), "the connection started at %s, not in [%s, %s]", read.Client.Start, from, until)
			if server != "" {
				require.Equal(t, server, read.Server, "the stream's leader answers, and the requester is on %s", conn.ConnectedServerName())
			}
		}

		code, _ = h.answer(t, conn, "$JS.API.STREAM.UPDATE."+row.stream, fmt.Sprintf(body, row.stream, "a body's other words"))
		require.Zero(t, code)
		check(find(t, "the update's line", by("update", "$JS.API.STREAM.UPDATE."+row.stream)), leader)

		snapshot, err := testnats.SnapshotStream(h.ctx, conn, row.stream)
		require.NoError(t, err)
		code, _ = h.answer(t, conn, "$JS.API.STREAM.DELETE."+row.stream, "")
		require.Zero(t, code)
		check(find(t, "the delete's line", by("delete", "$JS.API.STREAM.DELETE."+row.stream)), leader)

		testwait.Until(t, "the restore", func() (error, bool) {
			err := testnats.RestoreStream(h.ctx, conn, row.stream, snapshot)
			return err, err == nil
		})
		check(find(t, "the line of the restore's first answer, which has no subject", by("restore", "")), "")
		check(find(t, "the line of the restore's end", by("restore", "$JS.API.STREAM.RESTORE."+row.stream)), "")
	}

	for user, kind := range map[string]config.NATSServiceKind{drill: config.NATSAuditDrill, drillMaker: config.NATSAuditDrillControl} {
		inbox := natsgrant.AuditDrillInbox
		if kind == config.NATSAuditDrillControl {
			inbox = natsgrant.AuditDrillControlInbox
		}
		conn := h.connect(t, 0, "drill", h.as(t, kind), nats.CustomInboxPrefix(inbox))
		code, _ := h.answer(t, conn, "$JS.API.STREAM.DELETE.audit/drill", "")
		require.Equal(t, 10059, code)
		read := find(t, "the drill's line", func(read line) bool { return read.Client.User == user })
		require.Equal(t, []any{"delete", "audit/drill", "error", 10059, user == drillMaker}, []any{read.Verb, read.StreamName, read.Answer, read.ErrorCode, read.Maker})
	}

	r.stop()
	require.NotContains(t, r.out.String(), "body's", "a line holds words of a request's or an answer's body")
	require.Empty(t, r.out.lines(t, "gap"))
	var digest output
	require.Zero(t, Command{Stdout: &digest, Stderr: &digest}.Run(t.Context(), []string{"--digest", "--maker", drillMaker, "--maker", maker}))
	for _, beat := range r.out.lines(t, "heartbeat") {
		require.Equal(t, strings.TrimSpace(digest.String()), beat.MakersDigest)
	}
}

func (h hub) hubsOwnAnswers(t *testing.T, observer string) func() []natsserver.JSAPIAudit {
	t.Helper()
	var mu sync.Mutex
	var own []natsserver.JSAPIAudit
	conn := h.connect(t, 0, observer, audithub.AsStatic(observer))
	_, err := conn.Subscribe(natsgrant.AuditSubject, func(msg *nats.Msg) {
		var event natsserver.JSAPIAudit
		if !assert.NoError(t, json.Unmarshal(msg.Data, &event)) {
			return
		}
		moved := strings.Contains(event.Response, natsserver.JSApiStreamUpdateResponseType)
		purged := strings.HasPrefix(event.Subject, "$JS.API.ACCOUNT.PURGE.") && strings.Contains(event.Response, natsserver.JSApiStreamDeleteResponseType)
		if moved || purged {
			mu.Lock()
			defer mu.Unlock()
			own = append(own, event)
		}
	})
	require.NoError(t, err)
	require.NoError(t, conn.FlushWithContext(h.ctx))
	return func() []natsserver.JSAPIAudit {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(own)
	}
}

func TestTheHubsOwnAnswersAreWrittenAsTheyCome(t *testing.T) {
	t.Parallel()
	const system, observer = "system", "observer"
	h := startHub(t, func(settings *audithub.Settings) {
		settings.System = []testnats.StaticUser{{NKey: audithub.StaticPublic(system), Publish: []string{"$JS.API.ACCOUNT.PURGE.$G"}, Subscribe: []string{"_INBOX.>"}}}
		settings.Static = append(settings.Static, testnats.StaticUser{NKey: audithub.StaticPublic(observer), Publish: []string{"_INBOX.>"}, Subscribe: []string{natsgrant.AuditSubject}})
	})
	h.flow(t)
	own := h.hubsOwnAnswers(t, observer)
	r := h.read(t, "reader-0", quick, h.URLs(0), time.Hour)
	r.awaitReady(t)

	writers := map[string]config.NATSServiceKind{maker: config.NATSDispatch, outsider: config.NATSListener}
	streams := map[string]string{maker: "BY_A_MAKER", outsider: "BY_AN_OUTSIDER"}
	create := func() map[string]time.Time {
		began := map[string]time.Time{}
		for user, kind := range writers {
			conn := h.connect(t, 0, "creates as "+user, h.as(t, kind))
			code, _ := h.answer(t, conn, "$JS.API.STREAM.CREATE."+streams[user], fmt.Sprintf(`{"name":%q,"storage":"file"}`, streams[user]))
			require.Zero(t, code)
			began[user] = h.LastStart(conn.Opts.Name)
		}
		return began
	}
	moveAndPurge := func(began map[string]time.Time) {
		t.Helper()
		before := len(own())
		conn := h.connect(t, 0, "moves", audithub.AsStatic(writer))
		leader := func(stream, not string) string {
			return testwait.Until(t, fmt.Sprintf("a leader of %s other than %q", stream, not), func() (string, bool) {
				var info natsserver.JSApiStreamInfoResponse
				msg, err := conn.Request("$JS.API.STREAM.INFO."+stream, nil, time.Second)
				if err != nil || json.Unmarshal(msg.Data, &info) != nil || info.StreamInfo == nil || info.Cluster == nil {
					return "", false
				}
				return info.Cluster.Leader, info.Cluster.Leader != "" && info.Cluster.Leader != not
			})
		}
		for _, stream := range streams {
			from := leader(stream, "")
			code, _ := h.answer(t, conn, "$JS.API.STREAM.PEER.EVACUATE."+stream, fmt.Sprintf(`{"peer":%q}`, from))
			require.Zero(t, code)
			leader(stream, from)
		}
		_, _ = h.answer(t, h.connect(t, 0, "purges", audithub.AsStatic(system)), "$JS.API.ACCOUNT.PURGE.$G", "")

		answers := testwait.Until(t, "the hub's answers to its moves and to the purge of both streams", func() ([]natsserver.JSAPIAudit, bool) {
			answers, purged := own()[before:], 0
			for _, answer := range answers {
				if strings.HasPrefix(answer.Subject, "$JS.API.ACCOUNT.") {
					purged++
				}
			}
			return answers, purged >= len(streams) && len(answers) >= 2*len(streams)
		})
		users := map[string]bool{}
		for _, answer := range answers {
			read := testwait.Until(t, fmt.Sprintf("the line of the event %s on %q as %q", answer.ID, answer.Subject, answer.Client.User), func() (line, bool) {
				for _, read := range r.out.lines(t, "write") {
					if read.EventID == answer.ID {
						return read, true
					}
				}
				return line{}, false
			})
			purge := strings.HasPrefix(answer.Subject, "$JS.API.ACCOUNT.")
			users[read.Client.User] = true
			require.Equal(t, answer.Client.User, read.Client.User)
			require.Equal(t, read.Client.User == maker && !purge, read.Maker, "%s of %q by %q", read.Verb, read.Subject, read.Client.User)
			require.True(t, read.Client.Start.Equal(began[read.Client.User]), "%q started at %s, and its line says %s", read.Client.User, began[read.Client.User], read.Client.Start)
		}
		want := map[string]bool{"": true}
		if len(began) > 0 {
			want = map[string]bool{maker: true, outsider: true}
		}
		require.Equal(t, want, users, "whom the hub's own answers name")
	}

	moveAndPurge(create())

	create()
	h.StopServers(0, 1, 2)
	require.NoError(t, h.StartServers(h.ctx, 0, 1, 2))
	r.awaitReady(t)
	moveAndPurge(nil)
}

func TestARenewalWritesNoGapAndMissesNoWrite(t *testing.T) {
	t.Parallel()
	const renewals = 3
	for _, row := range []struct {
		name   string
		life   time.Duration
		change func(*audithub.Settings)
		timing func(*Timing)
		during func(t *testing.T, h hub, r *running)
	}{
		{"the user's end", time.Hour, func(s *audithub.Settings) { s.UserLife = 7 * time.Second }, func(timing *Timing) { timing.UserLife = 6 * time.Second }, nil},
		{"the token's end", 6 * time.Second, nil, nil, nil},
		{"a server that retires", time.Hour, func(s *audithub.Settings) { s.LameDuck, s.LameDuckGrace = 4*time.Second, 3*time.Second }, nil,
			func(t *testing.T, h hub, r *running) {
				on := h.ClientsOf("envoy-audit-reader reader-0")
				require.Len(t, on, 1)
				server := slices.Index([]string{"n1", "n2", "n3"}, on[0])
				h.RetireServer(server)
				require.NoError(t, h.StartServers(h.ctx, server))
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := startHub(t, row.change)
			h.flow(t)
			timing := quick
			if row.timing != nil {
				row.timing(&timing)
			}
			r := h.read(t, "reader-0", timing, h.URLs(0), row.life)
			if row.life < time.Minute {
				h.keepFresh(t, r, row.life)
			}
			r.awaitReady(t)

			conn := h.connect(t, 1, "writer", audithub.AsStatic(writer))
			stop, wrote := make(chan struct{}), make(chan []string)
			go func() {
				var streams []string
				defer func() { wrote <- streams }()
				ticker := time.NewTicker(10 * time.Millisecond)
				defer ticker.Stop()
				for i := 0; ; i++ {
					select {
					case <-stop:
						return
					case <-ticker.C:
					}
					stream := fmt.Sprintf("NONE_%d", i)
					if _, err := conn.Request("$JS.API.STREAM.DELETE."+stream, nil, time.Second); err == nil {
						streams = append(streams, stream)
					}
				}
			}()
			connections := func() int { return strings.Count(r.log.String(), "connected to the hub") }
			for range renewals {
				before := connections()
				if row.during != nil {
					row.during(t, h, r)
				}
				testwait.Until(t, "another connection of the reader", func() (string, bool) {
					require.Empty(t, r.ready(), "a renewal leaves the reader ready: %v\n%s", r.out.lines(t, "gap"), &r.log)
					return r.log.String(), connections() > before && len(h.ClientsOf("envoy-audit-reader reader-0")) == 1
				})
			}
			close(stop)
			streams := testwait.Receive(t, "the writes", wrote)
			require.Greater(t, len(streams), 100)
			last := streams[len(streams)-1]
			testwait.Until(t, "the line of the last write", func() (string, bool) { return last, strings.Contains(r.out.String(), last+`"`) })
			r.stop()

			written, events := map[string]bool{}, map[string]bool{}
			for _, read := range r.out.lines(t, "write") {
				require.False(t, events[read.EventID], "two lines of the event %s", read.EventID)
				events[read.EventID], written[read.StreamName] = true, true
			}
			for _, stream := range streams {
				require.True(t, written[stream], "no line of the write of %s, one of %d", stream, len(streams))
			}
			require.Empty(t, r.out.lines(t, "gap"))
		})
	}
}

func TestAReaderThatTheHubRefusesReadsOnceAdmitted(t *testing.T) {
	t.Parallel()
	h := startHub(t, nil)
	service, _ := h.Service(config.NATSAuditRead)
	h.Refuse(service.Name())
	r := h.read(t, "reader-0", quick, h.URLs(0), time.Hour)
	testwait.Until(t, "four refusals", func() (int, bool) { return h.Refusals(), h.Refusals() >= 4 })
	require.Contains(t, r.ready(), "not reading")
	require.Equal(t, 1, strings.Count(r.log.String(), "\n"), "the log lines of %d refusals in a few seconds: %s", h.Refusals(), &r.log)

	h.Refuse("")
	testwait.Until(t, "a connection, which reads nothing yet", func() (string, bool) {
		return r.log.String(), strings.Contains(r.log.String(), "connected to the hub")
	})
	require.Contains(t, r.ready(), "not reading")
	require.Empty(t, r.out.String())

	h.flow(t)
	r.awaitReady(t)
	require.Empty(t, r.out.lines(t, "gap"), "a reader that has not read yet is in no gap")
}

func TestARefusedRenewalIsTriedAgain(t *testing.T) {
	t.Parallel()
	const life = 9 * time.Second
	h := startHub(t, func(settings *audithub.Settings) { settings.UserLife = life })
	h.flow(t)
	timing := quick
	timing.UserLife, timing.RenewBefore = life, life-2*time.Second
	r := h.read(t, "reader-0", timing, h.URLs(0), time.Hour)
	connections := func() int { return strings.Count(r.log.String(), "connected to the hub") }
	testwait.Until(t, "the reader's connection", func() (string, bool) { return r.log.String(), connections() == 1 })
	ends := h.LastStart("envoy-audit-reader reader-0").Add(life)
	service, _ := h.Service(config.NATSAuditRead)
	h.Refuse(service.Name())
	testwait.Until(t, "three refused renewals", func() (int, bool) { return h.Refusals(), h.Refusals() >= 3 })
	r.awaitReady(t)
	require.Equal(t, 1, connections(), "the hub refused each renewal")

	h.Refuse("")
	testwait.Until(t, "the renewal, and the old connection's end", func() (string, bool) {
		return r.log.String(), connections() == 2 && len(h.ClientsOf("envoy-audit-reader reader-0")) == 1
	})
	require.True(t, time.Now().Before(ends), "the reader has another connection at %s, after its first user ended at %s", time.Now(), ends)
	require.Empty(t, r.ready(), "%s", &r.log)
	require.Empty(t, r.out.lines(t, "gap"))
}

func TestAReaderWaitsForItsTokensFile(t *testing.T) {
	t.Parallel()
	h := startHub(t, nil)
	h.flow(t)
	for what, before := range map[string]func(path string) error{
		"missing": os.Remove,
		"empty":   func(path string) error { return os.WriteFile(path, nil, 0o600) },
	} {
		t.Run(what, func(t *testing.T) {
			r := h.start(t, "reader-0", quick, h.URLs(0), before)
			testwait.Until(t, "the reader to name the setting", func() (string, bool) {
				return r.log.String(), strings.Contains(r.log.String(), "--service-token-file")
			})
			require.Contains(t, r.ready(), "not reading")
			h.refresh(t, r, time.Hour)
			r.awaitReady(t)
		})
	}
}

func TestAReaderWhoseServerStopsAndStartsWritesOneGap(t *testing.T) {
	t.Parallel()
	h := startHub(t, nil)
	h.flow(t)
	there, elsewhere := h.read(t, "there", quick, h.URLs(2)[:1], time.Hour), h.read(t, "elsewhere", quick, h.URLs(1)[:1], time.Hour)
	there.awaitReady(t)
	elsewhere.awaitReady(t)

	stopped := time.Now()
	h.StopServers(2)
	testwait.Until(t, "the reader to be unready", func() (string, bool) { why := there.ready(); return why, why != "" })
	started := time.Now()
	require.NoError(t, h.StartServers(h.ctx, 2))
	there.awaitReady(t)

	gaps := there.out.gaps(t)
	require.Len(t, gaps, 1, "%s", &there.out)
	require.Equal(t, []string{"there", "disconnect"}, []string{gaps[0].Replica, gaps[0].Cause})
	require.False(t, gaps[0].Start.Before(stopped) || gaps[0].Start.After(started), "the gap starts at %s, not in the stop [%s, %s]", gaps[0].Start, stopped, started)
	reads := h.LastStart("envoy-audit-reader there").Add(quick.Settle)
	require.False(t, gaps[0].End.Before(reads), "the gap ends at %s, and the new connection counts as reading at %s at the earliest", gaps[0].End, reads)
	require.Empty(t, elsewhere.out.lines(t, "gap"))
	beats := there.out.lines(t, "heartbeat")
	for i := 1; i < len(beats); i++ {
		require.Equal(t, beats[i-1].End, beats[i].Start, "a minute without a heartbeat")
	}
}

func (h hub) reader(t *testing.T, out io.Writer, servers []string, buffer int) *Reader {
	t.Helper()
	service, _ := h.Service(config.NATSAuditRead)
	makers, err := NewMakers([]string{maker})
	require.NoError(t, err)
	token := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(token, []byte(h.Token(service, time.Hour)), 0o600))
	reader := New(Config{
		Servers: servers, Token: natscred.ServiceFile(token, "token"), Replica: "reader-0", Makers: makers,
		Out: out, Log: slog.New(slog.DiscardHandler), Timing: quick,
	})
	reader.buffer = buffer
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- reader.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		require.NoError(t, testwait.Receive(t, "the reader's end", done))
	})
	return reader
}

func TestAStoppedSubscriptionStopsTheCount(t *testing.T) {
	t.Parallel()
	h := startHub(t, nil)
	h.flow(t)
	var out output
	reader := h.reader(t, &out, h.URLs(0), eventBuffer)
	testwait.Until(t, "the reader to be ready", func() (error, bool) {
		err := reader.Ready(h.ctx)
		return err, err == nil
	})
	require.NoError(t, reader.current.sub.Unsubscribe())
	testwait.Until(t, "a heartbeat of a minute in which the reader read nothing", func() (string, bool) {
		beats := out.lines(t, "heartbeat")
		return out.String(), beats[len(beats)-1].EventsRead == 0
	})
	require.Error(t, reader.Ready(h.ctx))
}

type slow struct {
	output
	ticker *time.Ticker
}

func (s *slow) Write(line []byte) (int, error) {
	if bytes.Contains(line, []byte(`"kind":"write"`)) {
		<-s.ticker.C
	}
	return s.output.Write(line)
}

func TestEveryDroppedEventIsCountedInItsMinute(t *testing.T) {
	t.Parallel()
	h := startHub(t, nil)
	out := &slow{ticker: time.NewTicker(20 * time.Millisecond)}
	t.Cleanup(out.ticker.Stop)
	reader := h.reader(t, out, h.URLs(0)[:1], 8)
	conn := h.connect(t, 1, "writer", audithub.AsStatic(writer))
	const write = "$JS.API.STREAM.DELETE.NONE"
	counted := func() (read, dropped, minutes int) {
		for _, beat := range out.lines(t, "heartbeat") {
			read, dropped = read+beat.EventsRead, dropped+beat.EventsDropped
			if beat.EventsDropped > 0 {
				minutes++
			}
		}
		return read, dropped, minutes
	}
	ask := h.connect(t, 1, "asks", audithub.AsStatic(audithub.FlowUser))
	testwait.Until(t, "a heartbeat that counts an event", func() (string, bool) {
		_, _ = ask.Request("$JS.API.INFO", nil, time.Second)
		read, _, _ := counted()
		return out.String(), read > 0
	})
	testwait.Until(t, "a minute with no event", func() (string, bool) {
		beats := out.lines(t, "heartbeat")
		return out.String(), beats[len(beats)-1].EventsRead == 0
	})
	_ = reader.Ready(h.ctx)
	link := reader.current.conn
	readBefore, droppedBefore, _ := counted()
	require.Zero(t, droppedBefore)
	receivedBefore := link.Stats().InMsgs

	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				_ = conn.PublishRequest(write, "_INBOX.ignored", nil)
			}
		}
	}()
	t.Cleanup(func() { <-stopped })
	defer close(stop)
	began := time.Now()
	testwait.Until(t, "two minutes with drops", func() (string, bool) {
		read, dropped, minutes := counted()
		return fmt.Sprintf("read %d, dropped %d, in %d minutes", read, dropped, minutes), minutes >= 2
	})
	h.StopServers(0)
	testwait.Until(t, "the connection's close", func() (string, bool) { return link.Status().String(), link.IsClosed() })
	received := int(link.Stats().InMsgs - receivedBefore)
	closed := time.Now()
	beats := testwait.Until(t, "the heartbeat of a minute after the connection's close", func() ([]line, bool) {
		beats := out.lines(t, "heartbeat")
		return beats, beats[len(beats)-1].Start.After(closed)
	})
	read, dropped, _ := counted()
	require.GreaterOrEqual(t, read-readBefore+dropped, received, "read %d and dropped %d events", read-readBefore, dropped)
	require.LessOrEqual(t, read-readBefore+dropped, received+len(beats), "an event whose minute is not known counts in each minute that may have lost it")
	var inGaps int
	for _, gap := range out.lines(t, "gap") {
		if gap.Cause == "drop" {
			inGaps += gap.EventsDropped
			require.False(t, gap.Start.Before(began.Add(-time.Second)) || gap.End.Before(gap.Start), "a gap from %s to %s, of drops since %s", gap.Start, gap.End, began)
		}
	}
	require.Equal(t, dropped, inGaps, "the drops that the gap lines hold")
}

type gate struct {
	output
	shut sync.Mutex
}

func (g *gate) Write(line []byte) (int, error) {
	g.shut.Lock()
	defer g.shut.Unlock()
	return g.output.Write(line)
}

func TestTheReaderIsReadyOnlyWhileItReads(t *testing.T) {
	t.Parallel()
	h := startHub(t, func(s *audithub.Settings) { s.LameDuck, s.LameDuckGrace = 4*time.Second, 3*time.Second })
	service, _ := h.Service(config.NATSAuditRead)
	h.Refuse(service.Name())
	out := &gate{}
	reader := h.reader(t, out, h.URLs(0), eventBuffer)
	ready := func() error {
		ctx, cancel := context.WithTimeout(h.ctx, time.Second)
		defer cancel()
		return reader.Ready(ctx)
	}
	becomes := func(when string, from time.Time) {
		t.Helper()
		testwait.Until(t, "the reader to be ready "+when, func() (error, bool) {
			err := ready()
			return err, err == nil
		})
		whole := from.Truncate(quick.Minute).Add(2 * quick.Minute)
		require.False(t, time.Now().Before(whole), "%s, the reader is ready at %s, before it read a whole minute since %s", when, time.Now(), from)
	}

	testwait.Until(t, "a refusal", func() (int, bool) { return h.Refusals(), h.Refusals() > 0 })
	require.ErrorContains(t, ready(), "not reading", "the hub refuses the reader")
	h.Refuse("")
	testwait.Until(t, "the reader's connection", func() ([]string, bool) {
		on := h.ClientsOf("envoy-audit-reader reader-0")
		return on, len(on) == 1
	})
	connected := time.Now()
	testwait.Until(t, "two minutes of a subscription with no event", func() (error, bool) {
		err := ready()
		require.ErrorContains(t, err, "not reading", "the hub publishes no audit event")
		return err, time.Since(connected) > 2*quick.Minute
	})

	began := time.Now()
	h.flow(t)
	becomes("after its first event", began)
	first := out.lines(t, "heartbeat")[0]
	require.False(t, first.Start.Before(began), "the first heartbeat's minute starts at %s, before the first event after %s", first.Start, began)

	server := slices.Index([]string{"n1", "n2", "n3"}, h.ClientsOf("envoy-audit-reader reader-0")[0])
	h.StopServers(server)
	lost := time.Now()
	require.NoError(t, h.StartServers(h.ctx, server))
	testwait.Until(t, "the gap", func() (string, bool) { return out.String(), len(out.lines(t, "gap")) > 0 })
	becomes("after a gap", lost)

	server = slices.Index([]string{"n1", "n2", "n3"}, h.ClientsOf("envoy-audit-reader reader-0")[0])
	retired := make(chan struct{})
	go func() {
		defer close(retired)
		h.RetireServer(server)
	}()
	testwait.Until(t, "the renewal", func() ([]string, bool) {
		require.NoError(t, ready(), "a renewal")
		on := h.ClientsOf("envoy-audit-reader reader-0")
		return on, len(on) == 1 && on[0] != audithub.Name(server)
	})
	testwait.Receive(t, "the server's end", retired)
	require.NoError(t, ready())
	require.Len(t, out.gaps(t), 1)

	out.shut.Lock()
	testwait.Until(t, "the reader to be unready while its output takes no line", func() (error, bool) {
		err := ready()
		return err, err != nil
	})
	out.shut.Unlock()
	becomes("once its output takes lines", time.Time{})
}

func TestNoMinuteOfOneEpisodeOfDropsCounts(t *testing.T) {
	t.Parallel()
	h := startHub(t, nil)
	h.flow(t)
	out := &gate{}
	reader := h.reader(t, out, h.URLs(0)[:1], 8)
	testwait.Until(t, "the reader to be ready", func() (error, bool) {
		err := reader.Ready(h.ctx)
		return err, err == nil
	})
	conn := h.connect(t, 1, "writer", audithub.AsStatic(writer))
	middle := time.Now().Truncate(quick.Minute).Add(quick.Minute + quick.Minute/4)
	testwait.Until(t, "the first quarter of a minute", func() (time.Time, bool) { return middle, time.Now().After(middle) })
	out.shut.Lock()
	blocked, last := time.Now(), middle.Add(quick.Minute)
	testwait.Until(t, "one episode of drops from one minute into the next", func() (int, bool) {
		for range 20 {
			_ = conn.PublishRequest("$JS.API.STREAM.DELETE.NONE", "_INBOX.ignored", nil)
		}
		return 0, time.Now().After(last)
	})
	out.shut.Unlock()
	freed := time.Now()
	testwait.Until(t, "the heartbeats of both minutes", func() (string, bool) {
		beats := out.lines(t, "heartbeat")
		return out.String(), beats[len(beats)-1].Start.After(freed)
	})
	for _, beat := range out.lines(t, "heartbeat") {
		if beat.End.After(blocked) && beat.Start.Before(freed) {
			require.False(t, beat.EventsRead > 0 && beat.EventsDropped == 0, "the minute from %s counts, with %d events read and none dropped, and the reader dropped events from %s to %s", beat.Start, beat.EventsRead, blocked, freed)
		}
	}
}

type proxy struct {
	listener net.Listener
	passes   sync.RWMutex
}

func startProxy(t *testing.T, server string) *proxy {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	p := &proxy{listener: listener}
	var open sync.WaitGroup
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			upstream, err := net.Dial("tcp", strings.TrimPrefix(server, "nats://"))
			if err != nil {
				_ = client.Close()
				return
			}
			t.Cleanup(func() { _, _ = client.Close(), upstream.Close() })
			open.Go(func() { p.pass(client, upstream) })
			open.Go(func() { p.pass(upstream, client) })
		}
	}()
	return p
}

func (p *proxy) pass(from, to net.Conn) {
	buffer := make([]byte, 32<<10)
	for {
		n, err := from.Read(buffer)
		if err != nil {
			return
		}
		p.passes.RLock()
		_, err = to.Write(buffer[:n])
		p.passes.RUnlock()
		if err != nil {
			return
		}
	}
}

func TestASilentConnectionsGapStartsAtTheLastEvent(t *testing.T) {
	t.Parallel()
	h := startHub(t, nil)
	h.flow(t)
	between := startProxy(t, h.URLs(0)[0])
	r := h.read(t, "reader-0", quick, []string{"nats://" + between.listener.Addr().String(), h.URLs(1)[0]}, time.Hour)
	r.awaitReady(t)

	require.NoError(t, between.listener.Close())
	between.passes.Lock()
	frozen := time.Now()
	t.Cleanup(between.passes.Unlock)
	testwait.Until(t, "the gap", func() (string, bool) { return r.log.String(), len(r.out.lines(t, "gap")) > 0 })
	r.awaitReady(t)
	gaps := r.out.gaps(t)
	require.Len(t, gaps, 1)
	gap := gaps[0]
	require.False(t, gap.Start.After(frozen), "the gap starts at %s, after the connection froze at %s: the events between them are lost unseen", gap.Start, frozen)
	require.WithinDuration(t, frozen, gap.Start, time.Second)
	require.True(t, gap.End.After(frozen.Add(quick.Ping)), "the gap ends at %s, before a silent connection can be told", gap.End)
}

const processArguments = "AUDIT_READER_PROCESS"

type process struct {
	out, log output
	kill     func()
}

func (h hub) process(t *testing.T, servers ...string) *process {
	t.Helper()
	service, _ := h.Service(config.NATSAuditRead)
	token := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(token, []byte(h.Token(service, time.Hour)), 0o600))
	binary, err := os.Executable()
	require.NoError(t, err)
	p := &process{}
	cmd := exec.Command(binary, "-test.run=^TestAKilledReaderLeavesTheGapOfEachMinuteItEndedDisconnected$")
	cmd.Env = append(os.Environ(), processArguments+"="+strings.Join([]string{
		"--servers", strings.Join(servers, ","), "--service-token-file", token, "--replica", "killed", "--listen", "127.0.0.1:0", "--maker", maker,
	}, "\n"))
	cmd.Stdout, cmd.Stderr = &p.out, &p.log
	require.NoError(t, cmd.Start())
	p.kill = sync.OnceFunc(func() {
		assert.NoError(t, cmd.Process.Kill())
		assert.ErrorContains(t, cmd.Wait(), "killed")
	})
	t.Cleanup(p.kill)
	testwait.Until(t, "a heartbeat that counts", func() (string, bool) {
		beats := p.out.lines(t, "heartbeat")
		return p.log.String(), len(beats) > 0 && beats[len(beats)-1].EventsRead > 0
	})
	return p
}

func TestAKilledReaderLeavesTheGapOfEachMinuteItEndedDisconnected(t *testing.T) {
	if arguments := os.Getenv(processArguments); arguments != "" {
		os.Exit(Command{Stdout: os.Stdout, Stderr: os.Stderr, Timing: quick}.Run(t.Context(), strings.Split(arguments, "\n")))
	}
	t.Parallel()
	const minutes = 2
	left := func(t *testing.T, p *process, stopped time.Time) {
		t.Helper()
		after := func() (beats []line) {
			for _, beat := range p.out.lines(t, "heartbeat") {
				if beat.End.After(stopped) {
					beats = append(beats, beat)
				}
			}
			return beats
		}
		testwait.Until(t, "minutes that end in the gap", func() (string, bool) { return p.log.String(), len(after()) >= minutes })
		p.kill()
		beats, gaps := after(), p.out.gaps(t)
		require.Len(t, gaps, 1, "%s", &p.out)
		require.WithinDuration(t, stopped, gaps[0].Start, time.Second)
		require.False(t, gaps[0].End.Before(beats[len(beats)-1].End), "the gap's lines end at %s, and the reader closed the minute to %s in the gap", gaps[0].End, beats[len(beats)-1].End)
	}

	t.Run("no connection", func(t *testing.T) {
		t.Parallel()
		h := startHub(t, nil)
		h.flow(t)
		p := h.process(t, h.URLs(0)...)
		service, _ := h.Service(config.NATSAuditRead)
		h.Refuse(service.Name())
		stopped := time.Now()
		h.StopServers(0)
		left(t, p, stopped)
	})

	t.Run("a new connection that reads nothing yet", func(t *testing.T) {
		t.Parallel()
		h := startHub(t, nil)
		stopAsking, err := h.KeepAsking()
		require.NoError(t, err)
		t.Cleanup(stopAsking)
		p := h.process(t, h.URLs(0)...)
		stopAsking()
		stopped := time.Now()
		h.StopServers(0)
		testwait.Until(t, "the new connection", func() (string, bool) {
			return p.log.String(), strings.Count(p.log.String(), "connected to the hub") == 2
		})
		left(t, p, stopped)
	})

	t.Run("a gap that starts before the minute it is noticed in", func(t *testing.T) {
		t.Parallel()
		h := startHub(t, nil)
		h.flow(t)
		between := startProxy(t, h.URLs(0)[0])
		p := h.process(t, "nats://"+between.listener.Addr().String())
		require.NoError(t, between.listener.Close())
		between.passes.Lock()
		t.Cleanup(between.passes.Unlock)
		frozen := time.Now()
		testwait.Until(t, "the gap", func() (string, bool) { return p.log.String(), len(p.out.lines(t, "gap")) > 0 })
		p.kill()
		var noticed struct{ Time time.Time }
		for entry := range strings.Lines(p.log.String()) {
			if strings.Contains(entry, "lost its connection") {
				require.NoError(t, json.Unmarshal([]byte(entry), &noticed))
			}
		}
		gap := p.out.lines(t, "gap")[0]
		require.WithinDuration(t, frozen, gap.Start, time.Second)
		require.True(t, gap.End.Before(noticed.Time), "the reader noticed the close at %s, and waited with the line of the earlier minutes to %s", noticed.Time, gap.End)
	})
}
