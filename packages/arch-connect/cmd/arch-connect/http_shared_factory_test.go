package main

import (
	"fmt"
	"testing"
)

// A command's action reaches the daemon through a shared factory: Runs(do) returns a closure that
// calls do, and every command is made with Runs. The call of do in Runs' closure is shared by all
// of them (the pin's clicmd.go:59 runs in every legion command), so the row stays in the
// command's own closure and never sits at that shared call.
func TestHTTPSharedFactoryCallKeepsTheCommandsRow(t *testing.T) {
	w := fixture(t, "", `
import ("context"; "net/http")
type Action func(ctx context.Context, args []string) int
func Runs(do Action) func(ctx context.Context, args []string) error {
	return func(ctx context.Context, args []string) error {
		if code := do(ctx, args); code != 0 {
			return nil
		}
		return nil
	}
}
type Config struct{ DaemonURL string }
type reports struct {
	url    string
	client *http.Client
}
func startReports(cfg Config) *reports {
	return &reports{url: cfg.DaemonURL + "/legion/v1/claims/turn-outcome", client: &http.Client{}}
}
func (r *reports) post(ctx context.Context) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, r.url, nil)
	r.client.Do(req)
}
func run(ctx context.Context, cfg Config) int {
	r := startReports(cfg)
	r.post(ctx)
	return 0
}
func bridge(ctx context.Context, args []string) int { return run(ctx, Config{DaemonURL: args[0]}) }
type Command struct{ RunE func(ctx context.Context, args []string) error }
func NewBridge() *Command {
	cmd := &Command{}
	cmd.RunE = Runs(func(ctx context.Context, args []string) int { return bridge(ctx, args) })
	return cmd
}
func NewVersion() *Command {
	cmd := &Command{}
	cmd.RunE = Runs(func(ctx context.Context, args []string) int { return 0 })
	return cmd
}
`)
	rows := w.httpClients(w.routes())
	if len(rows) != 1 || len(rows[0].From) != 1 || rows[0].From[0].Symbol != "example.org/fixture.NewBridge$1" || rows[0].From[0].Expr != "bridge(ctx, args)" {
		var at []string
		for _, r := range rows {
			at = append(at, fmt.Sprintf("%s from %+v", r.Name, r.From))
		}
		t.Errorf("one row, at the bridge command's own closure, not at Runs' shared call: %v", at)
	}
}
