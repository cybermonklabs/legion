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
	"net/http/httptest"
	"net/url"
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

	"github.com/cybermonklabs/legion/packages/envoy/internal/auditreader/audithub"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/boot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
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
	Ask: 400 * time.Millisecond,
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

func (h hub) start(t *testing.T, replica string, timing Timing, servers []string, token func(path string) error, extra ...string) *running {
	t.Helper()
	r := &running{token: filepath.Join(t.TempDir(), "token")}
	require.NoError(t, os.WriteFile(r.token, []byte("not read"), 0o600))
	require.NoError(t, token(r.token))
	listening := make(chan string, 1)
	command := Command{Stdout: &r.out, Stderr: &r.log, Timing: timing, Listening: func(address string) { listening <- address }}
	ctx, cancel := context.WithCancel(t.Context())
	exited := make(chan int, 1)
	go func() {
		exited <- command.Run(ctx, append([]string{
			"--servers", strings.Join(servers, ","), "--service-token-file", r.token, "--replica", replica, "--listen", "127.0.0.1:0",
			"--maker", maker, "--maker", drillMaker,
		}, extra...))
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
	h := startHub(t, func(settings *audithub.Settings) {
		settings.Static = append(settings.Static, audithub.ObserverUser())
	})
	h.flow(t)
	observer, err := h.Observe(h.ctx)
	require.NoError(t, err)
	t.Cleanup(observer.Close)
	r := h.read(t, "reader-0", quick, h.URLs(0), time.Hour)
	r.awaitReady(t)

	find := func(what string, is func(natsserver.JSAPIAudit) bool) natsserver.JSAPIAudit {
		t.Helper()
		return testwait.Until(t, what, func() (natsserver.JSAPIAudit, bool) {
			for _, event := range observer.Events() {
				if is(event) {
					return event, true
				}
			}
			return natsserver.JSAPIAudit{}, false
		})
	}
	const body = `{"name":%q,"num_replicas":3,"storage":"file","description":"%s"}`
	for _, row := range []struct {
		user   string
		kind   config.NATSServiceKind
		stream string
	}{{maker, config.NATSDispatch, "BY_A_MAKER"}, {outsider, config.NATSListener, "BY_AN_OUTSIDER"}} {
		first := h.connect(t, 0, "first of "+row.user, h.as(t, row.kind))
		code, _ := h.answer(t, first, "$JS.API.STREAM.CREATE."+row.stream, fmt.Sprintf(body, row.stream, "a body's words"))
		require.Zero(t, code)

		var conn *nats.Conn
		var members []*nats.Conn
		var from, until time.Time
		remote := false
		check := func(verb, subject string) {
			t.Helper()
			event := find("the hub's "+verb+" answer on "+subject, func(event natsserver.JSAPIAudit) bool {
				return event.Subject == subject && event.Client != nil && event.Client.User == row.user && event.Client.Name == conn.Opts.Name
			})
			read := r.wroteEvent(t, event)
			require.Equal(t, []string{verb, subject, row.stream, row.user, conn.Opts.Name},
				[]string{read.Verb, read.Subject, read.StreamName, read.Client.User, read.Client.Name})
			require.Equal(t, "success", read.Answer)
			require.Equal(t, row.user == maker, read.Maker, "%s's verdict", row.user)
			require.NotEmpty(t, read.Client.Host)
			require.False(t, read.Client.Start.Before(from.Add(-time.Second)) || read.Client.Start.After(until), "the connection started at %s, not in [%s, %s]", read.Client.Start, from, until)
			require.NotEmpty(t, event.Client.Server)
			remote = remote || event.Server != event.Client.Server
		}

		for server := range audithub.Servers {
			from = time.Now()
			conn = h.connect(t, server, "envoy a release's commit, "+row.user+" via "+audithub.Name(server), h.as(t, row.kind))
			until = time.Now()
			members = append(members, conn)
			code, _ = h.answer(t, conn, "$JS.API.STREAM.UPDATE."+row.stream, fmt.Sprintf(body, row.stream, "a body's other words"))
			require.Zero(t, code)
			check("update", "$JS.API.STREAM.UPDATE."+row.stream)
		}

		snapshot, err := testnats.SnapshotStream(h.ctx, conn, row.stream)
		require.NoError(t, err)
		code, _ = h.answer(t, conn, "$JS.API.STREAM.DELETE."+row.stream, "")
		require.Zero(t, code)
		check("delete", "$JS.API.STREAM.DELETE."+row.stream)

		require.NoError(t, h.AwaitDeleted(h.ctx, row.stream))
		require.NoError(t, testnats.RestoreStream(h.ctx, conn, row.stream, snapshot, members...))
		check("restore", "")
		check("restore", "$JS.API.STREAM.RESTORE."+row.stream)
		require.True(t, remote, "%s's observed answers must include a responder on another server than its requester", row.user)
	}

	for user, kind := range map[string]config.NATSServiceKind{drill: config.NATSAuditDrill, drillMaker: config.NATSAuditDrillControl} {
		inbox := natsgrant.AuditDrillInbox
		if kind == config.NATSAuditDrillControl {
			inbox = natsgrant.AuditDrillControlInbox
		}
		conn := h.connect(t, 0, "drill", h.as(t, kind), nats.CustomInboxPrefix(inbox))
		code, _ := h.answer(t, conn, "$JS.API.STREAM.DELETE.audit/drill", "")
		require.Equal(t, 10059, code)
		event := find("the drill's answer", func(event natsserver.JSAPIAudit) bool {
			return event.Subject == "$JS.API.STREAM.DELETE.audit/drill" && event.Client != nil && event.Client.User == user && event.Client.Name == conn.Opts.Name
		})
		read := r.wroteEvent(t, event)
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

func (h hub) evacuate(t *testing.T, conn *nats.Conn, stream string) {
	t.Helper()
	leader := func() string {
		var info natsserver.JSApiStreamInfoResponse
		msg, err := conn.Request("$JS.API.STREAM.INFO."+stream, nil, time.Second)
		if err != nil || json.Unmarshal(msg.Data, &info) != nil || info.StreamInfo == nil || info.Cluster == nil {
			return ""
		}
		return info.Cluster.Leader
	}
	from := testwait.Until(t, "a leader of "+stream, func() (string, bool) { on := leader(); return on, on != "" })
	testwait.Until(t, "the hub to take the evacuation of "+stream, func() (string, bool) {
		var taken natsserver.JSApiStreamEvacuatePeerResponse
		msg, err := conn.Request("$JS.API.STREAM.PEER.EVACUATE."+stream, fmt.Appendf(nil, `{"peer":%q}`, from), time.Second)
		if err != nil {
			return err.Error(), false
		}
		return string(msg.Data), json.Unmarshal(msg.Data, &taken) == nil && taken.Success
	})
	testwait.Until(t, "a leader of "+stream+" other than "+from, func() (string, bool) { on := leader(); return on, on != "" && on != from })
}

func moveOf(event natsserver.JSAPIAudit) (stream string, is bool) {
	var answer natsserver.JSApiStreamUpdateResponse
	if json.Unmarshal([]byte(event.Response), &answer) != nil || answer.Type != natsserver.JSApiStreamUpdateResponseType || answer.StreamInfo == nil {
		return "", false
	}
	return answer.Config.Name, true
}

func isPurge(event natsserver.JSAPIAudit) bool {
	var answer natsserver.JSApiStreamDeleteResponse
	return strings.HasPrefix(event.Subject, "$JS.API.ACCOUNT.PURGE.") && json.Unmarshal([]byte(event.Response), &answer) == nil && answer.Type == natsserver.JSApiStreamDeleteResponseType
}

func (r *running) wroteEvent(t *testing.T, event natsserver.JSAPIAudit) line {
	t.Helper()
	read := testwait.Until(t, fmt.Sprintf("the line of the event %s on %q", event.ID, event.Subject), func() (line, bool) {
		for _, read := range r.out.lines(t, "write") {
			if read.EventID == event.ID {
				return read, true
			}
		}
		return line{}, false
	})
	require.NotEmpty(t, event.Server)
	require.NotNil(t, event.Client)
	require.Equal(t, []string{event.Server, event.Subject, event.Client.User, event.Client.Host, event.Client.Name},
		[]string{read.Server, read.Subject, read.Client.User, read.Client.Host, read.Client.Name}, "the responder, subject and client metadata of event %s", event.ID)
	var start time.Time
	if event.Client.Start != nil {
		start = *event.Client.Start
	}
	require.True(t, read.Client.Start.Equal(start), "the event says that %q started at %s, and its line says %s", event.Client.User, start, read.Client.Start)
	require.Equal(t, read.Client.User == "", read.Client.Start.IsZero(), "a line names a user and its start, or neither")
	return read
}

func (r *running) wroteAsTheyCame(t *testing.T, events []natsserver.JSAPIAudit) {
	t.Helper()
	for _, event := range events {
		read := r.wroteEvent(t, event)
		verb := "update"
		if isPurge(event) {
			verb = "delete"
		} else if request, named := strings.CutPrefix(event.Subject, "$JS.API.STREAM."); named {
			verb, _, _ = strings.Cut(strings.ToLower(request), ".")
		}
		require.Equal(t, []any{verb, event.Client.User == maker && !isPurge(event)},
			[]any{read.Verb, read.Maker}, "the verb and the verdict")
	}
}

func TestTheHubsOwnAnswersAreWrittenAsTheyCome(t *testing.T) {
	t.Parallel()
	const system, tries = "system", 3
	h := startHub(t, func(settings *audithub.Settings) {
		settings.System = []testnats.StaticUser{{NKey: audithub.StaticPublic(system), Publish: []string{"$JS.API.ACCOUNT.PURGE.$G"}, Subscribe: []string{"_INBOX.>"}}}
		settings.Static = append(settings.Static, audithub.ObserverUser())
	})
	h.flow(t)
	observer, err := h.Observe(h.ctx)
	require.NoError(t, err)
	t.Cleanup(observer.Close)
	r := h.read(t, "reader-0", quick, h.URLs(0), time.Hour)
	r.awaitReady(t)

	kinds := map[string]config.NATSServiceKind{maker: config.NATSDispatch, outsider: config.NATSListener}
	streams := map[string]string{maker: "BY_A_MAKER", outsider: "BY_AN_OUTSIDER"}
	create := func() {
		for user, kind := range kinds {
			require.NoError(t, h.AwaitDeleted(h.ctx, streams[user]))
			code, _ := h.answer(t, h.connect(t, 0, "creates as "+user, h.as(t, kind)), "$JS.API.STREAM.CREATE."+streams[user], fmt.Sprintf(`{"name":%q,"storage":"file"}`, streams[user]))
			require.Zero(t, code)
		}
	}
	move := func() []natsserver.JSAPIAudit {
		before := len(observer.Events())
		conn := h.connect(t, 0, "moves", audithub.AsStatic(writer))
		for _, stream := range streams {
			h.evacuate(t, conn, stream)
		}
		moves := testwait.Until(t, "the hub's answers to the move of each stream", func() ([]natsserver.JSAPIAudit, bool) {
			var moves []natsserver.JSAPIAudit
			moved := map[string]bool{}
			for _, event := range observer.Events()[before:] {
				if stream, is := moveOf(event); is {
					moves, moved[stream] = append(moves, event), true
				}
			}
			return moves, len(moved) == len(streams)
		})
		r.wroteAsTheyCame(t, moves)
		return moves
	}
	purge := func() []natsserver.JSAPIAudit {
		before := len(observer.Events())
		_, _ = h.answer(t, h.connect(t, 0, "purges", audithub.AsStatic(system)), "$JS.API.ACCOUNT.PURGE.$G", "")
		purges := testwait.Until(t, "the hub's answers to the purge of each stream", func() ([]natsserver.JSAPIAudit, bool) {
			purges := slices.DeleteFunc(observer.Events()[before:], func(event natsserver.JSAPIAudit) bool { return !isPurge(event) })
			return purges, len(purges) >= len(streams)
		})
		r.wroteAsTheyCame(t, purges)
		return purges
	}
	names := func(user string) func(natsserver.JSAPIAudit) bool {
		return func(event natsserver.JSAPIAudit) bool { return event.Client.User == user }
	}

	named := false
	for try := 0; try < tries && !named; try++ {
		create()
		moves, purges := move(), purge()
		named = slices.ContainsFunc(moves, names(outsider)) && slices.ContainsFunc(purges, names(maker))
	}
	require.True(t, named, "in %d tries, the hub did not name the last writer both on a move and on a purge", tries)

	create()
	nobody := false
	for try := 0; try < tries && !nobody; try++ {
		h.StopServers(0, 1, 2)
		require.NoError(t, h.StartServers(h.ctx, 0, 1, 2))
		r.awaitReady(t)
		read := observer.Read()
		testwait.Until(t, "the observer to read again", func() (int, bool) { return read, observer.Read() > read })
		nobody = slices.ContainsFunc(move(), func(event natsserver.JSAPIAudit) bool { return event.Client.User == "" && event.Subject == "" })
	}
	require.True(t, nobody, "after each of %d restarts, the hub still named the last writer on each move", tries)
	purge()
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
			type requestAttempt struct {
				Subject          string
				Issued, Returned time.Time
				Error            string
			}
			var attempts []requestAttempt
			var joined bool
			var queriedAt, failedAt time.Time
			var readyResult, stdout, stderr string
			ready := func() string {
				queriedAt = time.Now()
				readyResult = r.ready()
				return readyResult
			}
			captureFailure := sync.OnceFunc(func() {
				failedAt = time.Now()
				stdout, stderr = r.out.String(), r.log.String()
			})
			t.Cleanup(func() {
				if !t.Failed() {
					return
				}
				captureFailure()
				t.Logf("first failure at %s; last readiness query at %s: %q", failedAt.Format(time.RFC3339Nano), queriedAt.Format(time.RFC3339Nano), readyResult)
				t.Logf("reader stdout:\n%s\nreader stderr:\n%s", stdout, stderr)
				if !joined {
					t.Logf("writer did not join during cleanup; request history unavailable")
					return
				}
				for _, attempt := range attempts {
					t.Logf("writer request subject=%q issued=%s returned=%s transport_error=%q", attempt.Subject, attempt.Issued.Format(time.RFC3339Nano), attempt.Returned.Format(time.RFC3339Nano), attempt.Error)
				}
			})
			testwait.Until(t, "the reader to be ready", func() (string, bool) {
				why := ready()
				return why, why == ""
			})

			conn := h.connect(t, 1, "writer", audithub.AsStatic(writer))
			type writerResult struct {
				streams  []string
				attempts []requestAttempt
			}
			stop, wrote := make(chan struct{}), make(chan writerResult, 1)
			go func() {
				var result writerResult
				defer func() { wrote <- result }()
				ticker := time.NewTicker(10 * time.Millisecond)
				defer ticker.Stop()
				for i := 0; ; i++ {
					select {
					case <-stop:
						return
					case <-ticker.C:
					}
					stream := fmt.Sprintf("NONE_%d", i)
					attempt := requestAttempt{Subject: "$JS.API.STREAM.DELETE." + stream, Issued: time.Now()}
					_, err := conn.Request(attempt.Subject, nil, time.Second)
					attempt.Returned = time.Now()
					if err != nil {
						attempt.Error = err.Error()
					}
					result.attempts = append(result.attempts, attempt)
					if err == nil {
						result.streams = append(result.streams, stream)
					}
				}
			}()
			var streams []string
			closeWriter := sync.OnceFunc(func() { close(stop) })
			stopWriter := func() []string {
				closeWriter()
				if !joined {
					var result writerResult
					if t.Failed() {
						var ok bool
						result, ok = testwait.Within(wrote, testwait.CleanupShare())
						if !ok {
							t.Errorf("the renewal writer did not return its request history during cleanup; history unavailable")
							return nil
						}
					} else {
						result = testwait.Receive(t, "the renewal writer to stop and return its request history", wrote)
					}
					streams, attempts, joined = result.streams, result.attempts, true
				}
				return streams
			}
			t.Cleanup(func() {
				if t.Failed() {
					captureFailure()
				}
				stopWriter()
			})
			connections := func() int {
				r.log.mu.Lock()
				defer r.log.mu.Unlock()
				return bytes.Count(r.log.text.Bytes(), []byte("connected to the hub"))
			}
			for range renewals {
				before := connections()
				if row.during != nil {
					row.during(t, h, r)
				}
				testwait.Until(t, "another connection of the reader", func() (int, bool) {
					why := ready()
					if why != "" {
						captureFailure()
					}
					require.Empty(t, why, "a renewal leaves the reader ready")
					count := connections()
					return count, count > before && len(h.ClientsOf("envoy-audit-reader reader-0")) == 1
				})
			}
			streams = stopWriter()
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
	testwait.Until(t, "a third try, since a try asks each server", func() (int, bool) { return h.Refusals(), h.Refusals() > 2*audithub.Servers })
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
	const life = 14 * time.Second
	h := startHub(t, func(settings *audithub.Settings) { settings.UserLife = life })
	h.flow(t)
	timing := quick
	timing.UserLife, timing.RenewBefore = life, life-2*time.Second
	r := h.read(t, "reader-0", timing, h.URLs(0), time.Hour)
	testwait.Until(t, "the reader's connection", func() (string, bool) { return r.log.String(), strings.Contains(r.log.String(), "connected to the hub") })
	ends := h.LastStart("envoy-audit-reader reader-0").Add(life)
	service, _ := h.Service(config.NATSAuditRead)
	h.Refuse(service.Name())
	testwait.Until(t, "a third refused renewal, since each asks every server", func() (int, bool) { return h.Refusals(), h.Refusals() > 2*audithub.Servers })
	h.Refuse("")
	require.True(t, time.Now().Before(ends), "the hub ended the first user before it admitted the reader again")
	testwait.Until(t, "the end of the first user", func() (time.Time, bool) { return ends, time.Now().After(ends.Add(time.Second)) })
	r.awaitReady(t)
	require.Empty(t, r.out.lines(t, "gap"), "%s", &r.log)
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

func TestAReaderRefusesSettingsThatWouldChangeItsIdentity(t *testing.T) {
	t.Parallel()
	userinfo := url.UserPassword("other-user", "private-password")
	for _, row := range []struct {
		name, servers, replica string
		refused                bool
	}{
		{"empty server entries", " , , ", "reader-0", true},
		{"a server without a host", "nats://", "reader-0", true},
		{"a port without a host", "nats://:4222", "reader-0", true},
		{"a bare port without a host", ":4222", "reader-0", true},
		{"whitespace around a hostless server", " \tnats:// \n", "reader-0", true},
		{"whitespace around a hostless port", " \tnats://:4222 \n", "reader-0", true},
		{"a later server without a host", "nats://hub.example:4222,nats://:4222", "reader-0", true},
		{"a websocket without a host", "ws://", "reader-0", true},
		{"a websocket path without a host", "ws:///nats", "reader-0", true},
		{"a secure websocket port without a host", "wss://:443/nats", "reader-0", true},
		{"a server username and password", (&url.URL{Scheme: "nats", User: userinfo, Host: "hub.example:4222"}).String(), "reader-0", true},
		{"an implicit-scheme token", "private-token@hub.example:4222", "reader-0", true},
		{"credentials on a later server", "nats://hub.example:4222," + (&url.URL{Scheme: "tls", User: userinfo, Host: "other.example:4222"}).String(), "reader-0", true},
		{"an empty username", (&url.URL{Scheme: "ws", User: url.UserPassword("", "private-password"), Host: "hub.example:8080", Path: "/nats"}).String(), "reader-0", true},
		{"encoded userinfo", "wss://" + strings.ReplaceAll(userinfo.String(), "-", "%2D") + "@hub.example:443/nats", "reader-0", true},
		{"one byte beyond the replica bound", "nats://hub.example:4222", strings.Repeat("r", replicaBytes-1), true},
		{"escaped replica beyond the bound", "nats://hub.example:4222", strings.Repeat(`"`, replicaBytes/2), true},
		{"control replica beyond the bound", "nats://hub.example:4222", strings.Repeat("\x01", 86), true},
		{"replacement runes beyond the replica bound", "nats://hub.example:4222", strings.Repeat("\ufffd", 171), true},
		{"replacement runes one byte beyond the bound", "nats://hub.example:4222", strings.Repeat("\ufffd", 170) + "r", true},
		{"invalid bytes beyond the normalization bound", "nats://hub.example:4222", strings.Repeat("\xff", 171), true},
		{"invalid bytes one byte beyond the bound", "nats://hub.example:4222", strings.Repeat("\xff", 170) + "r", true},
		{"mixed replacement encodings beyond the bound", "nats://hub.example:4222", strings.Repeat("\ufffd", 170) + "\xff", true},
		{"HTML replica beyond the bound", "nats://hub.example:4222", strings.Repeat("<>&", 170) + "<", true},
		{"line separators beyond the bound", "nats://hub.example:4222", strings.Repeat("\u2028", 86), true},
		{"an explicit server", "nats://hub.example:4222", "reader-0", false},
		{"a bare server", "hub.example:4222", "reader-0", false},
		{"an explicit loopback server", "nats://127.0.0.1:4222", "reader-0", false},
		{"an IPv6 server", "nats://[::1]:4222", "reader-0", false},
		{"a websocket path", "wss://hub.example:443/nats", "reader-0", false},
		{"an unencrypted websocket path", "ws://127.0.0.1:8080/nats", "reader-0", false},
		{"empty entries around a server", " , nats://hub.example:4222 , ", "reader-0", false},
		{"replica at the byte bound", "nats://hub.example:4222", strings.Repeat("r", replicaBytes-2), false},
		{"escaped replica at the bound", "nats://hub.example:4222", strings.Repeat(`"`, (replicaBytes-2)/2), false},
		{"control replica at the bound", "nats://hub.example:4222", strings.Repeat("\x01", 85), false},
		{"replacement runes at the replica bound", "nats://hub.example:4222", strings.Repeat("\ufffd", 170), false},
		{"invalid bytes at the normalization bound", "nats://hub.example:4222", strings.Repeat("\xff", 170), false},
		{"mixed replacement encodings at the bound", "nats://hub.example:4222", strings.Repeat("\ufffd", 169) + "\xff", false},
		{"HTML replica at the bound", "nats://hub.example:4222", strings.Repeat("<>&", 170), false},
		{"line separators at the bound", "nats://hub.example:4222", strings.Repeat("\u2028", 85), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			listened := false
			command := Command{
				Stdout: &stdout, Stderr: &stderr, Timing: Deployed(),
				Listening: func(string) { listened = true },
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			args := []string{
				"--servers", row.servers, "--service-token-file", filepath.Join(t.TempDir(), "absent-token"),
				"--replica", row.replica, "--maker", "dispatch/example", "--listen", "127.0.0.1:0",
			}
			code := command.Run(ctx, args)
			if row.refused {
				require.Equal(t, exitUsage, code, "%s", stderr.String())
				require.False(t, listened, "invalid identity settings started the reader")
				require.Empty(t, stdout.String())
			} else {
				require.Equal(t, exitDone, code, "%s", stderr.String())
				require.True(t, listened, "valid identity settings were refused")
				given, err := command.parse(args)
				require.NoError(t, err)
				require.Equal(t, row.replica, given.replica, "accepted replica identities must remain whole")
			}
			for _, secret := range []string{"other-user", "private-password", "private-token", "other%2Duser", "private%2Dpassword"} {
				require.NotContains(t, stderr.String(), secret)
			}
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
	testwait.Until(t, "the heartbeat of a minute after the connection's close", func() ([]line, bool) {
		beats := out.lines(t, "heartbeat")
		return beats, beats[len(beats)-1].Start.After(closed)
	})
	read, dropped, minutes := counted()
	require.GreaterOrEqual(t, read-readBefore+dropped, received, "read %d and dropped %d events", read-readBefore, dropped)
	require.LessOrEqual(t, read-readBefore+dropped, received+minutes, "an event whose minute is not known counts in each minute that may have lost it")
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

func TestTheTestHubRefusesUnsupportedSessionsAndKeepsServing(t *testing.T) {
	const child = "AUDIT_HUB_UNSUPPORTED_SESSION"
	if os.Getenv(child) != "1" {
		t.Parallel()
		binary, err := os.Executable()
		require.NoError(t, err)
		stdout, stderr, err := testwait.RunChild(t, binary, 20*time.Second,
			"^TestTheTestHubRefusesUnsupportedSessionsAndKeepsServing$", child+"=1")
		require.NoError(t, err, "stdout:\n%s\nstderr:\n%s", stdout, stderr)
		return
	}
	h := startHub(t, nil)
	conn, err := nats.Connect(h.URLs(0)[0], nats.NoReconnect(), nats.Timeout(2*time.Second),
		nats.UserJWT(func() (string, error) { return "-", nil }, func([]byte) ([]byte, error) {
			return []byte("synthetic-unsupported-proof"), nil
		}), nats.Token("synthetic-unsupported-session"))
	if conn != nil {
		conn.Close()
	}
	require.ErrorIs(t, err, nats.ErrAuthorization)
	service := h.connect(t, 0, "service-after-session-refusal", h.as(t, config.NATSDispatch))
	code, _ := h.answer(t, service, "$JS.API.STREAM.CREATE.AFTER_REFUSAL",
		`{"name":"AFTER_REFUSAL","subjects":["after-refusal"],"storage":"memory","num_replicas":1}`)
	require.Zero(t, code)
}

func TestTheReaderIsReadyOnlyWhileItReads(t *testing.T) {
	t.Parallel()
	t.Run("live renewal and recovery", func(t *testing.T) {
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
		lost := time.Now()
		h.StopServers(server)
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
	})
	t.Run("replacement confirmation does not block healthy midminute readiness", func(t *testing.T) {
		for _, delayed := range []bool{false, true} {
			t.Run(fmt.Sprint(delayed), func(t *testing.T) {
				t.Parallel()
				d, _, _ := fenceDriven(t)
				now := at("90s")
				d.at = now
				d.ledger.counting, d.ledger.heartbeatFrom = at("60s"), noon
				d.ledger.readingSince, d.ledger.lastRead, d.ledger.counted = noon, now, true
				d.current.earned, d.current.currentSince = noon, noon
				url, pendingPeer := newFencePeer(t)
				if delayed {
					pendingPeer.block()
				}
				d.config.Servers, d.config.Token = []string{url}, tokenText("synthetic-token")
				d.config.Timing.Ping = time.Hour
				d.dialNext, d.current.lameDuck = time.Time{}, true
				d.now = func() time.Time { return now }
				ctx, cancel := context.WithCancel(t.Context())
				done := make(chan error, 1)
				go func() { done <- d.Run(ctx) }()
				t.Cleanup(cancel)
				testwait.Receive(t, "only B's subscription PONG pending", pendingPeer.subscriptionPing)
				server := httptest.NewServer(readyz(d.Reader))
				defer server.Close()
				began := time.Now()
				pace := time.NewTicker(beat)
				defer pace.Stop()
				for time.Since(began) <= readyTimeout+2*beat {
					requested := time.Now()
					response, err := http.Get(server.URL + "/readyz")
					require.NoError(t, err)
					body, err := io.ReadAll(response.Body)
					require.NoError(t, err)
					require.NoError(t, response.Body.Close())
					assert.Less(t, time.Since(requested), readyTimeout, "healthy A must answer while B's PONG is held")
					assert.Equal(t, http.StatusOK, response.StatusCode, "%s", body)
					testwait.Receive(t, "the next ordinary progress tick", pace.C)
				}
				cancel()
				require.NoError(t, testwait.Receive(t, "the same incomplete attempt to stop before PONG", done))
				pendingPeer.unblock()
				require.Empty(t, d.out.heartbeats(t), "no minute boundary or current fence was due")
				require.Empty(t, d.out.gaps(t))
			})
		}
	})
	t.Run("a late CONNECT after stop closes without subscribing", func(t *testing.T) {
		t.Parallel()
		d, _, _ := fenceDriven(t)
		url, peer := newFencePeer(t)
		peer.mu.Lock()
		peer.blockConnect = true
		peer.mu.Unlock()
		d.config.Servers, d.config.Token = []string{url}, tokenText("synthetic-token")
		d.dialNext, d.current.lameDuck = time.Time{}, true
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- d.Run(ctx) }()
		t.Cleanup(cancel)
		testwait.Receive(t, "B's CONNECT handshake without any SUB", peer.connectPing)
		cancel()
		require.NoError(t, testwait.Receive(t, "shutdown before B's CONNECT completes", done))
		peer.unblock()
		testwait.Receive(t, "the late CONNECT to close", peer.ended)
		peer.mu.Lock()
		subjectID := peer.sid
		peer.mu.Unlock()
		require.Empty(t, subjectID, "a late CONNECT must never make an audit subscription")
		require.Empty(t, d.out.lines(t, "write"))
		require.Empty(t, d.out.gaps(t))
		require.Empty(t, d.out.heartbeats(t))
	})
	t.Run("readiness reconciles closure during its heartbeat output", func(t *testing.T) {
		for _, closeDuringOutput := range []bool{false, true} {
			t.Run(fmt.Sprint(closeDuringOutput), func(t *testing.T) {
				t.Parallel()
				d, peer, _ := fenceDriven(t)
				d.receives(t, peer, "59s", "READ")
				d.dialling = true
				current := d.current
				d.asks = make(chan chan error, 1)
				answer := make(chan error, 1)
				d.asks <- answer
				clock := at("60s")
				d.now = func() time.Time {
					if len(d.asks) != 0 {
						return at("59s")
					}
					return clock
				}
				closedDuringOutput := false
				d.ledger.out = advancingOutput{written: d.out, before: func() {
					if !closeDuringOutput || closedDuringOutput {
						return
					}
					closedDuringOutput = true
					peer.mu.Lock()
					err := peer.conn.Close()
					peer.mu.Unlock()
					require.NoError(t, err)
					closed := testwait.Receive(t, "the independent close before readiness replies", current.closed)
					closed.at = at("61s")
					current.closed <- closed
					clock = at("62s")
				}}
				ctx, cancel := context.WithCancel(t.Context())
				done := make(chan error, 1)
				go func() { done <- d.Run(ctx) }()
				reply := testwait.Receive(t, "the readiness branch's reply", answer)
				cancel()
				require.NoError(t, testwait.Receive(t, "the reader to stop", done))
				if closeDuringOutput {
					require.Error(t, reply, "the same request must notice the known close")
					gaps := d.out.lines(t, "gap")
					require.Len(t, gaps, 1)
					require.Equal(t, at("61s").Format(time.RFC3339Nano), gaps[0]["start"])
					require.Equal(t, at("62s").Format(time.RFC3339Nano), gaps[0]["end"])
				} else {
					require.NoError(t, reply, "healthy output still establishes readiness")
				}
			})
		}
	})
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
	t.Run("a slow-consumer close noticed after the minute", func(t *testing.T) {
		d := drive(t)
		d.current = d.link(t, "0s")
		d.ledger.reading(at("0s"))
		d.reads(d.current, "40s", "the last before the hub cut the reader")
		d.current.closed <- closure{at: at("58s"), err: io.EOF}
		d.at = at("61s")
		d.ledger.roll(d.at)
		require.Equal(t, []string{"disconnect 12:00:40 to 12:01:00"}, d.out.gaps(t))
		require.Equal(t, []string{"12:00:00 to 12:01:00 read 1 dropped 0"}, d.out.heartbeats(t))
		require.Less(t, strings.Index(d.out.String(), `"kind":"gap"`), strings.Index(d.out.String(), `"kind":"heartbeat"`))
		require.Error(t, d.ledger.ready(d.at))
	})
	t.Run("a hub that stops answering the connection the reader dials", func(t *testing.T) {
		url, peer := newFencePeer(t)
		peer.mu.Lock()
		peer.silentAfterDial = true
		peer.mu.Unlock()
		r := New(Config{Servers: []string{url}, Timing: Timing{Ping: 20 * time.Millisecond}})
		last := time.Now()
		l, err := r.dial(fenceCredential)
		require.NoError(t, err)
		t.Cleanup(l.close)
		l.read(last, last)
		closed := testwait.Receive(t, "the close of the silent connection", l.closures())
		require.Equal(t, last, l.lostFrom(closed), "the gap starts at the last event, and the close at %s says %v", closed.at, closed.err)
		require.ErrorIs(t, closed.err, nats.ErrStaleConnection)
		testwait.Receive(t, "the peer to read every ping", peer.ended)
		require.LessOrEqual(t, time.Duration(peer.waiting+1)*Deployed().Ping, 10*time.Second, "a deployed reader notices the silence after %d unanswered pings", peer.waiting)
	})
	h := startHub(t, nil)
	h.flow(t)
	between := startProxy(t, h.URLs(0)[0])
	r := h.read(t, "reader-0", quick, []string{"nats://" + between.listener.Addr().String(), h.URLs(1)[0]}, time.Hour)
	r.awaitReady(t)
	ready := time.Now()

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
	require.True(t, gap.Start.After(ready.Add(-quick.Minute)), "the gap starts at %s, and the reader had read an event in the minute before %s", gap.Start, ready)
	require.True(t, gap.End.After(frozen.Add(quick.Ping)), "the gap ends at %s, before a silent connection can be told", gap.End)
}

const processArguments = "AUDIT_READER_PROCESS"

type process struct {
	out, log output
	kill     func()
}

func (h hub) process(t *testing.T, servers ...string) *process {
	t.Helper()
	p := h.spawnProcess(t, servers...)
	testwait.Until(t, "a heartbeat that counts", func() (string, bool) {
		beats := p.out.lines(t, "heartbeat")
		return p.log.String(), len(beats) > 0 && beats[len(beats)-1].EventsRead > 0
	})
	return p
}

func (h hub) spawnProcess(t *testing.T, servers ...string) *process {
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
	return p
}

func (p *process) noticed(t *testing.T) time.Time {
	t.Helper()
	return testwait.Until(t, "the reader to notice that its connection ended", func() (time.Time, bool) {
		var entry struct{ Time time.Time }
		for text := range strings.Lines(p.log.String()) {
			if strings.Contains(text, "lost its connection") && json.Unmarshal([]byte(text), &entry) == nil {
				return entry.Time, true
			}
		}
		return time.Time{}, false
	})
}

func TestAKilledReaderLeavesTheGapOfEachMinuteItEndedDisconnected(t *testing.T) {
	if arguments := os.Getenv(processArguments); arguments != "" {
		os.Exit(Command{Stdout: os.Stdout, Stderr: os.Stderr, Timing: quick}.Run(t.Context(), strings.Split(arguments, "\n")))
	}
	t.Parallel()
	const minutes = 2
	left := func(t *testing.T, p *process, stopped time.Time) {
		t.Helper()
		noticed := p.noticed(t)
		after := func() (beats []line) {
			for _, beat := range p.out.lines(t, "heartbeat") {
				if beat.End.After(noticed) {
					beats = append(beats, beat)
				}
			}
			return beats
		}
		testwait.Until(t, "minutes that end in the gap", func() (string, bool) { return p.log.String(), len(after()) >= minutes })
		p.kill()
		beats, gaps := after(), p.out.gaps(t)
		require.Len(t, gaps, 1, "%s", &p.out)
		require.False(t, gaps[0].Start.Before(stopped) || gaps[0].Start.After(noticed), "the gap starts at %s, not from the stop at %s to its notice at %s", gaps[0].Start, stopped, noticed)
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
		h := startHub(t, func(settings *audithub.Settings) {
			settings.Static = append(settings.Static, audithub.ObserverUser())
		})
		observer, err := h.Observe(h.ctx)
		require.NoError(t, err)
		t.Cleanup(observer.Close)
		between := startProxy(t, h.URLs(0)[0])
		p := h.spawnProcess(t, "nats://"+between.listener.Addr().String())
		server := testwait.Until(t, "the reader's confirmed audit subscription", func() (string, bool) {
			var entry struct{ Server string }
			for text := range strings.Lines(p.log.String()) {
				if strings.Contains(text, "connected to the hub") && json.Unmarshal([]byte(text), &entry) == nil {
					return entry.Server, true
				}
			}
			return p.log.String(), false
		})
		require.NoError(t, h.AwaitAuditInterest(h.ctx, server))

		type prefixRecord struct {
			line
			EventTime time.Time `json:"event_time"`
		}
		records := func() []prefixRecord {
			t.Helper()
			text := p.out.String()
			text = text[:strings.LastIndexByte(text, '\n')+1]
			var records []prefixRecord
			for text := range strings.Lines(text) {
				var record prefixRecord
				require.NoError(t, json.Unmarshal([]byte(text), &record), "%s", text)
				records = append(records, record)
			}
			return records
		}
		type answeredRequest struct {
			code int
			id   string
		}
		requests := map[string]answeredRequest{}
		user := audithub.StaticPublic(writer)
		conn := h.connect(t, 1, "the finite prefix before the reader freezes", audithub.AsStatic(writer))
		write := func() natsserver.JSAPIAudit {
			t.Helper()
			subject := fmt.Sprintf("$JS.API.STREAM.DELETE.COUNTED_PREFIX_%d", len(requests))
			code, _ := h.answer(t, conn, subject, "")
			require.Equal(t, 10059, code, "%s", subject)
			event := testwait.Until(t, "the observer's answered "+subject, func() (natsserver.JSAPIAudit, bool) {
				for _, event := range observer.Events() {
					if event.Subject == subject && event.Client != nil && event.Client.User == user && event.Client.Name == conn.Opts.Name {
						return event, true
					}
				}
				return natsserver.JSAPIAudit{}, false
			})
			require.NotEmpty(t, event.ID)
			requests[subject] = answeredRequest{code: code, id: event.ID}
			testwait.Until(t, "the child's line of "+event.ID, func() ([]prefixRecord, bool) {
				read := records()
				return read, slices.ContainsFunc(read, func(record prefixRecord) bool {
					return record.Kind == "write" && record.EventID == event.ID
				})
			})
			return event
		}
		counts := func(record prefixRecord) bool {
			return record.Kind == "heartbeat" && record.EventsRead > 0 && record.EventsDropped == 0
		}
		testwait.Until(t, "the initial counted heartbeat", func() ([]prefixRecord, bool) {
			read := records()
			if slices.ContainsFunc(read, counts) {
				return read, true
			}
			write()
			return read, false
		})
		var final natsserver.JSAPIAudit
		covered := testwait.Until(t, "a final write whose first following heartbeat counts it", func() (prefixRecord, bool) {
			final = write()
			beat := testwait.Until(t, "the first heartbeat after "+final.ID, func() (prefixRecord, bool) {
				wrote := false
				for _, record := range records() {
					if wrote && record.Kind == "heartbeat" {
						return record, true
					}
					wrote = wrote || record.EventID == final.ID
				}
				return prefixRecord{}, false
			})
			return beat, counts(beat) && beat.End.After(final.Time)
		})
		conn.Close()

		events := observer.Events()
		require.Equal(t, len(requests), observer.Read(), "every raw read must belong to the finite request prefix, including any filtered INFO")
		require.Len(t, events, len(requests))
		audited := map[string]natsserver.JSAPIAudit{}
		subjects := map[string]bool{}
		for _, event := range events {
			request, issued := requests[event.Subject]
			require.True(t, issued, "an audit outside the issued prefix: %s", event.Subject)
			require.Equal(t, 10059, request.code)
			require.Equal(t, request.id, event.ID, "%s", event.Subject)
			require.NotEmpty(t, event.ID)
			require.False(t, subjects[event.Subject], "two audits answered %s", event.Subject)
			_, duplicate := audited[event.ID]
			require.False(t, duplicate, "duplicate raw event %s", event.ID)
			require.NotNil(t, event.Client)
			require.Equal(t, []string{user, conn.Opts.Name}, []string{event.Client.User, event.Client.Name})
			var answer natsserver.JSApiStreamDeleteResponse
			require.NoError(t, json.Unmarshal([]byte(event.Response), &answer))
			require.NotNil(t, answer.Error)
			require.Equal(t, 10059, int(answer.Error.ErrCode))
			require.False(t, event.Time.IsZero())
			subjects[event.Subject], audited[event.ID] = true, event
		}
		require.Len(t, subjects, len(requests))
		beforeFreeze := records()
		written := map[string]bool{}
		var last prefixRecord
		lastWrite, counted := -1, -1
		for i, record := range beforeFreeze {
			switch record.Kind {
			case "write":
				event, known := audited[record.EventID]
				require.True(t, known, "a child write outside the raw prefix: %s", record.EventID)
				require.False(t, written[record.EventID], "duplicate child write %s", record.EventID)
				require.Equal(t, []string{event.Subject, event.Server, event.Client.User, event.Client.Name, "delete", "error"},
					[]string{record.Subject, record.Server, record.Client.User, record.Client.Name, record.Verb, record.Answer})
				require.Equal(t, strings.TrimPrefix(event.Subject, "$JS.API.STREAM.DELETE."), record.StreamName)
				require.Equal(t, 10059, record.ErrorCode)
				require.True(t, record.EventTime.Equal(event.Time), "event %s's raw time is %s, not %s", event.ID, event.Time, record.EventTime)
				written[record.EventID], last, lastWrite = true, record, i
			case "heartbeat":
				if record.End.Equal(covered.End) {
					require.Equal(t, -1, counted, "two heartbeats close %s", covered.End)
					counted = i
				}
			default:
				t.Fatalf("unexpected %q before the freeze: %s", record.Kind, p.out.String())
			}
		}
		require.Len(t, written, len(audited), "all raw IDs must have exactly one child write")
		require.Equal(t, final.ID, last.EventID, "the last child write must be the final answered request")
		gapStart := audited[last.EventID].Time
		require.True(t, gapStart.Before(covered.End), "the final child event at %s must precede the counted boundary %s", gapStart, covered.End)
		require.Greater(t, counted, lastWrite, "no event may follow the counted heartbeat before the freeze")
		require.NoError(t, between.listener.Close())
		between.passes.Lock()
		t.Cleanup(between.passes.Unlock)
		frozen := time.Now()
		noticed := p.noticed(t)
		p.kill()
		gaps := p.out.lines(t, "gap")
		require.NotEmpty(t, gaps, "the reader noticed the close at %s, and waited with the line of the earlier minutes", noticed)
		require.False(t, gaps[0].Start.After(frozen), "the gap starts at %s, after the connection froze at %s", gaps[0].Start, frozen)
		require.True(t, gaps[0].End.Before(noticed), "the reader noticed the close at %s, and waited with the line of the earlier minutes to %s", noticed, gaps[0].End)
		require.Equal(t, []string{Schema, "killed", "disconnect"}, []string{gaps[0].Schema, gaps[0].Replica, gaps[0].Cause})
		require.True(t, gaps[0].Start.Equal(gapStart), "the gap starts at %s, not the final child event's raw time %s", gaps[0].Start, gapStart)
		var preceding time.Time
		for _, record := range records() {
			if record.Kind == "gap" {
				break
			}
			if record.Kind == "heartbeat" {
				preceding = record.End
			}
		}
		require.False(t, preceding.Before(covered.End), "the gap must follow the established counted heartbeat")
		require.True(t, gaps[0].End.Equal(preceding), "the first gap ends at %s, not the latest preceding heartbeat's boundary %s", gaps[0].End, preceding)
	})
}
