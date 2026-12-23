// Command natstail writes Dispatch and Envoy envelopes from a NATS subject to stdout. It reads the
// NATS servers from NATS_URLS where that variable is set, else from envoy.natsUrls in
// ${XDG_CONFIG_HOME:-~/.config}/legion/envoy.json, and connects with the credential bus.Connect
// reads from its environment: the service token NATS_SERVICE_TOKEN_FILE names, or one minted for
// NATS_SERVICE_GOOGLE_AUDIENCE, else the nkey user NATS_NKEY_SEED_FILE (or NATS_NKEY_SEED) names; a
// service variable set beside any other of these is an error. It never uses envoy.natsSeed, whether
// that holds a seed or a `!` command, so a run against a NATS that requires a credential needs one
// of those variables.
//
// It is an operator tool: no image or release ships it.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/config"
)

func main() {
	flags := flag.NewFlagSet("natstail", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	flags.Usage = func() {
		// The usage goes out as the run ends on a bad flag or -h; a stderr that refuses it leaves no
		// channel to report that on, and the exit status is the same either way.
		_, _ = fmt.Fprintln(flags.Output(), "usage: natstail -subject <pattern> [-count <n>] [-timeout <duration>]")
		_, _ = fmt.Fprintln(flags.Output(), "Reads the NATS servers from NATS_URLS where it is set, else from envoy.natsUrls in")
		_, _ = fmt.Fprintln(flags.Output(), "${XDG_CONFIG_HOME:-~/.config}/legion/envoy.json, and connects with the service token")
		_, _ = fmt.Fprintln(flags.Output(), "NATS_SERVICE_TOKEN_FILE names (or one minted for NATS_SERVICE_GOOGLE_AUDIENCE), else as the nkey")
		_, _ = fmt.Fprintln(flags.Output(), "user NATS_NKEY_SEED_FILE (or NATS_NKEY_SEED) names; a service variable set beside any other of")
		_, _ = fmt.Fprintln(flags.Output(), "these is an error. It never uses envoy.natsSeed, so a run against a NATS that requires a")
		_, _ = fmt.Fprintln(flags.Output(), "credential needs one of these variables.")
		flags.PrintDefaults()
	}
	subject := flags.String("subject", "", "NATS subject pattern to subscribe to")
	count := flags.Int("count", 1, "number of envelopes to print")
	timeout := flags.Duration("timeout", 30*time.Second, "maximum time to wait for envelopes")
	if err := flags.Parse(os.Args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		os.Exit(2)
	}
	if *subject == "" || *count <= 0 || *timeout <= 0 {
		fmt.Fprintln(os.Stderr, "natstail: -subject, a positive -count, and a positive -timeout are required")
		os.Exit(2)
	}

	cfg, err := config.Load(os.LookupEnv, config.LoadOptions{})
	if err != nil {
		fmt.Fprintf(os.Stderr, "natstail: load envoy config: %v\n", err)
		os.Exit(1)
	}
	for _, warning := range cfg.Warnings {
		fmt.Fprintf(os.Stderr, "natstail: %s\n", warning.Fix)
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	if err := tail(ctx, cfg.Envoy.NatsURLs, *subject, *count, os.Stdout); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			fmt.Fprintln(os.Stderr, "natstail: timed out waiting for envelopes")
		} else {
			fmt.Fprintf(os.Stderr, "natstail: %v\n", err)
		}
		os.Exit(1)
	}
}

// tail writes count envelopes received on subject as one JSON line each. The listener's connection
// probe (bus.ConnectionProbeHeader), a header-only request on a session's relay subject that a
// pattern such as notifications.> also matches, carries no envelope: tail passes it over without
// answering, since a tail is no session and must not answer for one, and does not count it.
func tail(ctx context.Context, urls []string, subject string, count int, out io.Writer) error {
	if count <= 0 {
		return fmt.Errorf("count must be positive")
	}
	client, err := bus.Connect(urls)
	if err != nil {
		return fmt.Errorf("connect NATS: %w", err)
	}
	defer client.Close()

	messages := make(chan []byte)
	done := make(chan struct{})
	// The client's Close, deferred above, ends the subscription with the connection.
	_, err = client.SubscribeCore(subject, func(message *natsgo.Msg) {
		if message.Header.Get(bus.ConnectionProbeHeader) == "1" {
			return
		}
		select {
		case messages <- message.Data:
		case <-done:
		}
	})
	if err != nil {
		return fmt.Errorf("subscribe %q: %w", subject, err)
	}
	defer close(done)
	if err := client.Conn.Flush(); err != nil {
		return fmt.Errorf("flush subscription: %w", err)
	}

	encoder := json.NewEncoder(out)
	for range count {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case data := <-messages:
			if err := encoder.Encode(json.RawMessage(data)); err != nil {
				return fmt.Errorf("write envelope: %w", err)
			}
		}
	}
	return nil
}
