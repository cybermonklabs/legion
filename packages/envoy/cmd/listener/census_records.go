package main

import (
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/credentialform"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/listenerwire"
)

const censusRecordMessage = "envoy census record"

const (
	censusRecordRegistration = "registration"
	censusRecordSocketOpened = "relay_socket_opened"
	censusRecordSocketClosed = "relay_socket_closed"
	censusRecordProcess      = "process"
	censusRecordStopping     = "stopping"
)

const (
	censusSocketEndedByListener = "listener"
	censusSocketEndedByClient   = "client_or_connection"
)

const (
	censusBodyDecoded   = "decoded"
	censusBodyUndecoded = "undecoded"
)

const censusSuppliedBytes = 256

const censusProcessRecordInterval = 60 * time.Second

var censusProcessRecordIntervalBuild string

func listenerCensusProcessRecordInterval() time.Duration {
	return listenerBuildDuration("censusProcessRecordIntervalBuild", censusProcessRecordIntervalBuild, censusProcessRecordInterval)
}

type censusRecords struct {
	handler      slog.Handler
	lifetime     string
	start        time.Time
	replica      string
	issued       atomic.Uint64
	pairings     atomic.Uint64
	hooks        censusRecordHooks
	stop, ticked chan struct{}
}

func newCensusRecords(logger *logging.Logger, lifetime string, start time.Time, replica string, interval time.Duration) *censusRecords {
	c := &censusRecords{handler: logger.Slog().Handler(), lifetime: lifetime, start: start.UTC(), replica: replica, hooks: startCensusRecordHooks(logger),
		stop: make(chan struct{}), ticked: make(chan struct{})}
	go c.tick(interval)
	return c
}

func (c *censusRecords) write(kind string, attrs ...slog.Attr) {
	number := c.issued.Add(1)
	now := time.Now()
	record := slog.NewRecord(now, slog.LevelInfo, censusRecordMessage, 0)
	record.AddAttrs(
		slog.String("ts", now.UTC().Format(time.RFC3339Nano)),
		slog.String("kind", kind),
		slog.Uint64("record_seq", number),
		slog.String("replica", c.replica),
		slog.String("lifetime_id", c.lifetime),
		slog.String("lifetime_start", c.start.Format(time.RFC3339Nano)),
	)
	record.AddAttrs(attrs...)
	eventline.Hand(c.handler, record)
}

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

func (c *censusRecords) testHooks() censusRecordHooks {
	if c == nil {
		return noCensusRecordHooks{}
	}
	return c.hooks
}

func (c *censusRecords) socketOpened(sessionID string) uint64 {
	if c == nil {
		return 0
	}
	pairing := c.pairings.Add(1)
	c.write(censusRecordSocketOpened, slog.Uint64("pairing", pairing), slog.String("session_id", sessionID))
	return pairing
}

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

func (c *censusRecords) registrationRoute(next http.Handler) http.Handler {
	if c == nil {
		return next
	}
	return c.hooks.registrationRoute(func(w http.ResponseWriter, r *http.Request) {
		note := &registrationNote{}
		returned := false
		record := sync.OnceFunc(func() { c.registration(note, returned) })
		defer record()
		next.ServeHTTP(&registrationWriter{ResponseWriter: w, note: note, record: record}, r)
		returned = true
	}, next)
}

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
		attrs = append(attrs, slog.String("refusal_fields", strings.Join(note.refusalFields, ",")))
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

type registrationWriter struct {
	http.ResponseWriter
	note   *registrationNote
	record func()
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

func nativeWriter(w http.ResponseWriter) http.ResponseWriter {
	if wrapped, ok := w.(*registrationWriter); ok {
		return wrapped.ResponseWriter
	}
	return w
}

// recordRegistrationAnswer writes the record of a registration whose answer is sent while its handler
// still has a wait before it returns, so the record's number and time are the answer's.
func recordRegistrationAnswer(w http.ResponseWriter) {
	if wrapped, ok := w.(*registrationWriter); ok {
		wrapped.record()
	}
}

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

func censusSupplied(s string) string {
	s, _ = credentialform.Mask(s)
	cut := len(s)
	if cut > censusSuppliedBytes {
		cut = censusSuppliedBytes
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
	}
	return s[:cut]
}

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
