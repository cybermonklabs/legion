// The census records (docs/architecture.md, "Census records"): INFO lines for the count of
// registrations that name no client instance, always written, apart from the relay log's records
// in message and keys. Each record carries the lifetime id and start of the process's eventline
// Log, which main gives the process's one metrics.ProcessIdentity, and takes the next number of
// the process's one record sequence (metrics.ProcessIdentity.Issue) before it is written, a
// sequence apart from the Log's line sequence. No record carries a payload, a body, a frame, a
// token or a proof, and none changes an answer, a wait, a close frame or the panic handling of
// net/http.

package main

import (
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire"
)

// censusRecordMessage is the message of every census record; its kind field says which.
const censusRecordMessage = "envoy census record"

// The kinds of census record.
const (
	censusRecordRegistration = "registration"
	censusRecordSocketOpened = "relay_socket_opened"
	censusRecordSocketClosed = "relay_socket_closed"
	censusRecordProcess      = "process"
	censusRecordStopping     = "stopping"
)

// The two ends a relay_socket_closed record names: the listener closed the socket with a code and
// a reason, or the socket's read or write failed, which a client's close frame and a lost
// connection both are.
const (
	censusSocketEndedByListener = "listener"
	censusSocketEndedByClient   = "client_or_connection"
)

// The bodies a registration record names: one the route decoded, or one it never decoded (a
// method it refuses, a body past the limit, a body that is no JSON).
const (
	censusBodyDecoded   = "decoded"
	censusBodyUndecoded = "undecoded"
)

// censusSuppliedBytes bounds each string a client supplies that a registration record keeps: the
// session id, the plugin and its version. A record waits in the eventline Log's queue while standard
// error takes nothing, and a body can hold megabytes, so a longer string is cut to it. A Legion
// agent's session id, at most 128 bytes (internal/legionagents), is kept whole.
const censusSuppliedBytes = 256

// censusProcessRecordInterval is how often a process record is written while the process runs.
const censusProcessRecordInterval = 60 * time.Second

// censusProcessRecordIntervalBuild is a test build's process-record interval, as
// time.ParseDuration reads it, which a test that runs the listener's binary sets with
// -ldflags "-X main.censusProcessRecordIntervalBuild=<d>". It is empty in every other build, which
// keeps censusProcessRecordInterval.
var censusProcessRecordIntervalBuild string

// listenerCensusProcessRecordInterval is the process-record interval this binary runs with.
func listenerCensusProcessRecordInterval() time.Duration {
	return listenerBuildDuration("censusProcessRecordIntervalBuild", censusProcessRecordIntervalBuild, censusProcessRecordInterval)
}

// censusRecords writes the census records of one process: the registrations, the relay sockets'
// opens and ends, a process record each interval and the stopping record of a graceful shutdown.
// pairings is the relay sockets' pairing counter, one for the process and apart from the record
// sequence. A nil censusRecords writes nothing: a handler a test builds with no writer.
type censusRecords struct {
	// handler is the listener logger's handler, with its machine_id and instance, which the
	// eventline Log's writer writes each record through (eventline.Hand), so no record waits for
	// standard error.
	handler  slog.Handler
	process  *metrics.ProcessIdentity
	replica  string
	pairings atomic.Uint64
	// hooks are where the observation build holds, panics or signals (censusRecordHooks).
	hooks censusRecordHooks
	// stop ends the process-record ticker, which closes ticked once it has returned.
	stop, ticked chan struct{}
}

// newCensusRecords is the writer of the census records of process on logger, naming replica, with
// the process-record ticker started at every interval.
func newCensusRecords(logger *logging.Logger, process *metrics.ProcessIdentity, replica string, interval time.Duration) *censusRecords {
	c := &censusRecords{handler: logger.Slog().Handler(), process: process, replica: replica, hooks: startCensusRecordHooks(logger),
		stop: make(chan struct{}), ticked: make(chan struct{})}
	go c.tick(interval)
	return c
}

// write issues the next record sequence number and only then hands the record of kind with attrs,
// after the keys every record carries, to be written.
func (c *censusRecords) write(kind string, attrs ...slog.Attr) {
	stamp := c.process.Issue()
	now := time.Now()
	record := slog.NewRecord(now, slog.LevelInfo, censusRecordMessage, 0)
	record.AddAttrs(
		logging.TS(now),
		slog.String("kind", kind),
		slog.Uint64("record_seq", stamp.Sequence()),
		slog.String("replica", c.replica),
		slog.String("lifetime_id", stamp.Lifetime()),
		slog.String("lifetime_start", stamp.Start().Format(time.RFC3339Nano)),
	)
	record.AddAttrs(attrs...)
	eventline.Hand(c.handler, record)
}

// tick writes a process record at every interval until stop.
func (c *censusRecords) tick(interval time.Duration) {
	defer close(c.ticked)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-c.stop:
			return
		case <-ticker.C:
			c.write(censusRecordProcess)
		}
	}
}

// stopping writes the stopping record of a graceful shutdown, once its existing steps are done:
// it stops the process-record ticker and waits for its goroutine, so a write in progress has
// finished, then names whether the HTTP server's Shutdown returned with no error (shutdownErr),
// whether the listener serves relay sockets (sockets, nil on every listener but an edge one), and
// how many of them are open, so a reading can tell whether a record may follow it. The observation
// build may hold it after the ticker's end, before the record is written
// (censusRecordHooks.stoppingBeforeRecord).
func (c *censusRecords) stopping(shutdownErr error, sockets *relaySockets) {
	if c == nil {
		return
	}
	close(c.stop)
	<-c.ticked
	c.hooks.stoppingBeforeRecord()
	attrs := []slog.Attr{slog.Bool("shutdown_completed", shutdownErr == nil), slog.Bool("serves_relay_sockets", sockets != nil)}
	if sockets != nil {
		attrs = append(attrs, slog.Int("relay_sockets_open", sockets.openCount()))
	}
	c.write(censusRecordStopping, attrs...)
}

// testHooks is c's hooks (censusRecordHooks), and none for a nil writer.
func (c *censusRecords) testHooks() censusRecordHooks {
	if c == nil {
		return noCensusRecordHooks{}
	}
	return c.hooks
}

// socketOpened writes the relay_socket_opened record of a socket of sessionID whose upgrade
// succeeded and answers the socket's pairing number, 0 from a nil writer.
func (c *censusRecords) socketOpened(sessionID string) uint64 {
	if c == nil {
		return 0
	}
	pairing := c.pairings.Add(1)
	c.write(censusRecordSocketOpened, slog.Uint64("pairing", pairing), slog.String("session_id", sessionID))
	return pairing
}

// socketClosed writes the relay_socket_closed record of the socket of sessionID opened under
// pairing: ended by the listener with code and reason, or by its client or its connection where
// code is 0.
func (c *censusRecords) socketClosed(pairing uint64, sessionID string, code int, reason string) {
	if c == nil {
		return
	}
	attrs := []slog.Attr{slog.Uint64("pairing", pairing), slog.String("session_id", sessionID)}
	if code == 0 {
		attrs = append(attrs, slog.String("ended_by", censusSocketEndedByClient))
	} else {
		attrs = append(attrs, slog.String("ended_by", censusSocketEndedByListener), slog.Int("code", code), slog.String("reason", reason))
	}
	c.write(censusRecordSocketClosed, attrs...)
}

// registrationRoute is the registration route's handler next behind the record wrapper: the
// wrapper's deferred function writes one registration record on a return and while a panic
// unwinds, with no recover and no status of its own. The observation build's hold of a request
// before it enters the wrapper stands outside it, and so does its one registration served by next
// alone, which a test compares the wrapper with (censusRecordHooks.registrationRoute).
func (c *censusRecords) registrationRoute(next http.Handler) http.Handler {
	if c == nil {
		return next
	}
	return c.hooks.registrationRoute(func(w http.ResponseWriter, r *http.Request) {
		note := &registrationNote{}
		returned := false
		defer func() { c.registration(note, returned) }()
		next.ServeHTTP(&registrationWriter{ResponseWriter: w, note: note}, r)
		returned = true
	}, next)
}

// registration writes the record of a registration the route's handler answered: committed with
// its status where a status was committed, or where the handler returned with none, which net/http
// answers 200; uncommitted with no status where a panic unwound before any status.
func (c *censusRecords) registration(note *registrationNote, returned bool) {
	attrs := make([]slog.Attr, 0, 12)
	switch {
	case note.status != 0:
		attrs = append(attrs, slog.Bool("committed", true), slog.Int("status", note.status))
	case returned:
		attrs = append(attrs, slog.Bool("committed", true), slog.Int("status", http.StatusOK))
	default:
		attrs = append(attrs, slog.Bool("committed", false))
	}
	if note.refusalCode != "" {
		attrs = append(attrs, slog.String("refusal_code", note.refusalCode))
	}
	if len(note.refusalFields) > 0 {
		attrs = append(attrs, slog.Any("refusal_fields", note.refusalFields))
	}
	if !note.decoded {
		attrs = append(attrs, slog.String("body", censusBodyUndecoded))
	} else {
		attrs = append(attrs, slog.String("body", censusBodyDecoded), slog.String("session_id", note.sessionID),
			slog.String("plugin", note.plugin), slog.String("plugin_version", note.pluginVersion),
			slog.Int("topics", note.topics), slog.Bool("resume", note.resume),
			slog.Bool("client_instance_id_empty", note.instanceEmpty))
	}
	c.write(censusRecordRegistration, attrs...)
}

// registrationNote is what the record wrapper learns of one registration: the first status the
// handler committed, the refusal's code and named fields, and the decoded body's fields.
type registrationNote struct {
	status        int
	refusalCode   string
	refusalFields []string
	decoded       bool
	sessionID     string
	plugin        string
	pluginVersion string
	topics        int
	resume        bool
	instanceEmpty bool
}

// registrationWriter is the record wrapper's writer: it notes the first status WriteHeader or a
// first Write commits, and hands every call to the writer under it.
type registrationWriter struct {
	http.ResponseWriter
	note *registrationNote
}

func (w *registrationWriter) WriteHeader(status int) {
	if w.note.status == 0 && status >= http.StatusOK {
		w.note.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *registrationWriter) Write(p []byte) (int, error) {
	if w.note.status == 0 {
		w.note.status = http.StatusOK
	}
	return w.ResponseWriter.Write(p)
}

// Unwrap is the writer under the wrapper, which http.ResponseController reaches through.
func (w *registrationWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// nativeWriter is w without the record wrapper's writer: the writer http.MaxBytesReader is given,
// so a body past the limit closes its connection as it does with no wrapper.
func nativeWriter(w http.ResponseWriter) http.ResponseWriter {
	if wrapped, ok := w.(*registrationWriter); ok {
		return wrapped.ResponseWriter
	}
	return w
}

// noteRegistrationBody gives the record wrapper behind w the decoded body's fields: the session
// id, the plugin and its version, each cut to censusSuppliedBytes (censusSupplied), the number of
// its topics, whether it carries a resume point and whether the trimmed client_instance_id is
// empty.
func noteRegistrationBody(w http.ResponseWriter, body listenerwire.SubscribeRequest) {
	wrapped, ok := w.(*registrationWriter)
	if !ok {
		return
	}
	note := wrapped.note
	note.decoded = true
	note.sessionID, note.plugin, note.pluginVersion = censusSupplied(body.SessionID), censusSupplied(body.Plugin), censusSupplied(body.PluginVersion)
	note.topics = len(body.Topics)
	note.resume = body.Delivery != nil && body.Delivery.Resume != nil
	note.instanceEmpty = strings.TrimSpace(body.ClientInstanceID) == ""
}

// censusSupplied is s cut to at most censusSuppliedBytes, at a character boundary, in memory of its
// own: a trimmed session id shares the memory of the whole string the body decoded, which a record
// that kept it would hold while it waits in the queue.
func censusSupplied(s string) string {
	cut := len(s)
	if cut > censusSuppliedBytes {
		cut = censusSuppliedBytes
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
	}
	return strings.Clone(s[:cut])
}

// noteRegistrationAnswer gives the record wrapper behind w the code and named fields of the
// refusal value an answer writes.
func noteRegistrationAnswer(w http.ResponseWriter, value any) {
	wrapped, ok := w.(*registrationWriter)
	if !ok {
		return
	}
	note := wrapped.note
	switch answer := value.(type) {
	case listenerwire.APIError:
		note.refusalCode, note.refusalFields = answer.Code, answer.Expected
	case listenerwire.EdgeRefusal:
		note.refusalCode, note.refusalFields = answer.Reason, answer.Expected
	case listenerwire.DeliveryRefusal:
		note.refusalCode = answer.Reason
	}
}
