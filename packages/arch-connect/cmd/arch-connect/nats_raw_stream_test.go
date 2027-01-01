package main

import (
	"fmt"
	"slices"
	"testing"
)

// A stream create or update sent as a plain JetStream API request, through an interface with
// nats.Conn.RequestWithContext's signature, defines the stream its subject names. The listener
// makes ENVOY_CI_EVENTS so (cmd/listener/ci_lane.go:46, reconcile.CreateOnly, whose makeStream
// sends $JS.API.STREAM.CREATE.<name> at internal/topology/apply.go:203 through topology.go:103),
// and the generator had no definition row for it. A STREAM.INFO request defines nothing, and a
// method of another signature is not read as such a request.
func TestNATSRawStreamRequestDefinesTheStreamItNames(t *testing.T) {
	w := fixture(t, natsResourceDeps, `
import (
	"context"
	"encoding/json"

	"github.com/nats-io/nats.go"
)

type Requester interface {
	RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error)
}

type Other interface {
	RequestWithContext(ctx context.Context, subject string) (string, error)
}

func request(ctx context.Context, conn Requester, subject string, body []byte) error {
	_, err := conn.RequestWithContext(ctx, subject, body)
	return err
}

func makeStream(ctx context.Context, conn Requester, config nats.StreamConfig) error {
	body, _ := json.Marshal(config)
	return request(ctx, conn, "$JS.API.STREAM.CREATE."+config.Name, body)
}

func MakeEvents(ctx context.Context, conn Requester) error {
	if err := makeStream(ctx, conn, nats.StreamConfig{Name: "S_EVENTS", Subjects: []string{"events.>"}}); err != nil {
		return err
	}
	return request(ctx, conn, "$JS.API.STREAM.UPDATE.S_EVENTS", nil)
}

func Info(ctx context.Context, conn Requester) error {
	return request(ctx, conn, "$JS.API.STREAM.INFO.S_INFO", nil)
}

func Elsewhere(ctx context.Context, conn Other) {
	conn.RequestWithContext(ctx, "$JS.API.STREAM.CREATE.S_OTHER")
}
`)
	rows := natsRows(w)
	var got []string
	for _, r := range rows {
		for _, v := range r.Via {
			if v.Defines != "" {
				got = append(got, fmt.Sprintf("%s %s %s %s %s", r.From[0].Expr, v.Medium, v.Role, v.Defines, v.Store))
			}
		}
	}
	slices.Sort(got)
	want := []string{
		"conn.RequestWithContext(ctx, subject, body) jetstream create stream S_EVENTS",
		"conn.RequestWithContext(ctx, subject, body) jetstream update stream S_EVENTS",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("definitions:\n got %q\nwant %q", got, want)
	}
}
