// listenerfence-hub renders and provisions the disposable proof's real NATS
// server. It neither writes a notification nor serves the auth callout.
package main

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
)

func run(args []string) error {
	switch {
	case len(args) == 2 && args[0] == "render":
		return render(args[1])
	case len(args) == 3 && args[0] == "provision":
		return provision(args[1], args[2])
	default:
		return fmt.Errorf("usage: listenerfence-hub render DIRECTORY | provision LOOPBACK_NATS_URL SEED_FILE")
	}
}

func render(dir string) error {
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	keys, err := testnats.MakeCalloutKeys()
	if err != nil {
		return err
	}
	if err := keys.WriteSeeds(dir); err != nil {
		return err
	}
	observer, err := nkeys.CreateUser()
	if err != nil {
		return err
	}
	defer observer.Wipe()
	seed, err := observer.Seed()
	if err != nil {
		return err
	}
	defer clear(seed)
	if err := os.WriteFile(filepath.Join(dir, "observer.seed"), seed, 0o600); err != nil {
		return err
	}
	public, err := observer.PublicKey()
	if err != nil {
		return err
	}
	// Requests to the JetStream API are sufficient to create buckets/streams and inspect
	// stored events. The observer must not have a publish grant on any delivery subject.
	config := testnats.CalloutConfig(keys, testnats.StaticUser{
		NKey: public, Publish: []string{"$JS.API.>"},
		Subscribe: []string{"_INBOX.>", "notifications.envoy.deliver.registered.*", bus.RelayReplyPrefix + ">"},
	})
	auth, ok := strings.CutPrefix(config, "jetstream {}\n")
	if !ok {
		return fmt.Errorf("unexpected callout config topology")
	}
	config = "listen: 0.0.0.0:4222\njetstream { store_dir: /var/nats }\n" + auth
	return os.WriteFile(filepath.Join(dir, "nats.conf"), []byte(config), 0o600)
}

func provision(origin, seedFile string) error {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "nats" || u.Hostname() != "127.0.0.1" || u.Port() == "" ||
		u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("require the isolated hub's loopback port-forward")
	}
	seedOptions, err := nats.NkeyOptionFromSeed(seedFile)
	if err != nil {
		return err
	}
	conn, err := nats.Connect(origin, seedOptions, nats.NoReconnect(), nats.Timeout(5*time.Second))
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := bustest.Provision(conn, 1); err != nil {
		return err
	}
	seed, err := os.ReadFile(seedFile)
	if err != nil {
		return err
	}
	defer clear(seed)
	client, err := bus.ConnectOwningStream([]string{origin}, bus.WithReplicas(1),
		bus.WithEnvironment(testnats.SeedOnly(strings.TrimSpace(string(seed)))))
	if err != nil {
		return err
	}
	client.Close()
	js, err := conn.JetStream(nats.MaxWait(5 * time.Second))
	if err != nil {
		return err
	}
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		return err
	}
	if info.Config.Metadata[bus.StreamIDMetadataKey] == "" || info.State.Msgs != 0 {
		return fmt.Errorf("notification stream is missing its lifetime or is not fresh")
	}
	return nil
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		if _, ok := err.(*net.OpError); ok {
			fmt.Fprintln(os.Stderr, "listenerfence-hub: loopback connection failed")
		} else {
			fmt.Fprintln(os.Stderr, "listenerfence-hub:", err)
		}
		os.Exit(1)
	}
}
