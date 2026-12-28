package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func (p *brokerProcess) sessionReread(t *testing.T, databaseURL, name string) (int, http.Header, map[string]any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), testwait.Remaining(t, testwait.Margin()))
	defer cancel()
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		p.failReread(t, ctx, "a connection to the broker's database", err)
	}
	defer conn.Close(ctx)
	insert := execUnder{ctx: ctx, conn: conn, failed: func(err error) {
		p.gaveUp(t, ctx, "the session's insert into the broker's database", err)
	}}
	enrollmentID, key := ciphertest.InsertSession(t, insert, ciphertest.RereaderOperator)
	url := "http://" + p.Addr + "/v1/secrets/" + name + "/reread"
	signed, err := proof.Sign(key, enrollmentID, http.MethodPost, url, time.Now())
	if err != nil {
		t.Fatalf("proof.Sign: %v", err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Proof", signed)
	resp, err := brokerHTTP.Do(request)
	if err != nil {
		p.failReread(t, ctx, "the broker's answer to POST "+url+" as a session", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		p.failReread(t, ctx, "the broker's answer to POST "+url+" as a session", err)
	}
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	return resp.StatusCode, resp.Header, body
}

func (p *brokerProcess) failReread(t *testing.T, ctx context.Context, what string, err error) {
	t.Helper()
	if line := p.gaveUp(t, ctx, what, err); line != "" {
		t.Fatalf("%s; the broker's log:\n%s", line, p.Log())
	}
	t.Fatalf("%s: %v; the broker's log:\n%s", what, err, p.Log())
}

func (p *brokerProcess) gaveUp(t *testing.T, ctx context.Context, what string, err error) string {
	if ctx.Err() == nil {
		return ""
	}
	line := "sessionReread: " + t.Name() + ": gave up waiting for " + what + " " + testwait.Margin().String() + " before the test binary's deadline: " + err.Error()
	_, _ = os.Stderr.WriteString(line + "; the broker's log:\n" + p.Log() + "\n")
	return line
}

// execUnder is conn with every Exec run under ctx, whatever context its caller passes:
// ciphertest.InsertSession writes under a context of its own with no deadline, and fails t itself
// on an error. failed runs with each error first, on the caller's goroutine, so the deadline's
// line reaches stderr before that failure (gaveUp).
type execUnder struct {
	ctx    context.Context
	conn   *pgx.Conn
	failed func(error)
}

func (e execUnder) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tag, err := e.conn.Exec(e.ctx, sql, args...)
	if err != nil {
		e.failed(err)
	}
	return tag, err
}
