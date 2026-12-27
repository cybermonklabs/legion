package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const transfersSightingReadTimeout = 10 * time.Second

func transfersSightingRecord(ctx context.Context, args []string, env settingValues, stdout, stderr io.Writer) int {
	const name = "transfers-sighting-record"
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() {
		fmt.Fprintln(stderr, "usage: envoy-dispatch transfers-sighting-record")
		fmt.Fprintln(stderr, "Records the current creation time of KV_envoy_transfers in the database DATABASE_URL names, in place of the")
		fmt.Fprintln(stderr, "one Dispatch saw first, and prints both. Until then a removal answers 503 while the bucket was created again.")
		fmt.Fprintln(stderr, "Run it only once the owner of the session moves confirms that the bucket's transfer states are restored.")
		fmt.Fprintln(stderr, "Connects to NATS as the server does: NATS_URLS or envoy.json, the server's NATS credential settings and DISPATCH_INBOX_PREFIX.")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "%s: unexpected argument %q\n", name, flags.Arg(0))
		return 2
	}
	databaseURL := strings.TrimSpace(env.get("DATABASE_URL"))
	if databaseURL == "" {
		fmt.Fprintf(stderr, "%s: DATABASE_URL is required: the transfer bucket's sighting lives in Dispatch's database\n", name)
		return 2
	}
	inboxPrefix, err := dispatchInboxPrefix(env)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", name, err)
		return 2
	}
	envoyConfig, err := loadEnvoyConfig(env, config.LoadOptions{})
	if err != nil {
		fmt.Fprintf(stderr, "%s: load NATS configuration: %v\n", name, err)
		return 2
	}
	conn, err := envoybus.ConnectNativeRemoval("dispatch-transfers-sighting", envoyConfig.Envoy.NatsURLs, env.lookup, inboxPrefix)
	if err != nil {
		fmt.Fprintf(stderr, "%s: connect NATS: %v\n", name, err)
		return 1
	}
	defer conn.Close()
	readCtx, cancel := context.WithTimeout(ctx, transfersSightingReadTimeout)
	created, present, err := conn.TransferBucket(readCtx)
	cancel()
	if err != nil {
		fmt.Fprintf(stderr, "%s: read KV_envoy_transfers: %v\n", name, err)
		return 1
	}
	if !present {
		fmt.Fprintf(stderr, "%s: KV_envoy_transfers does not exist, so nothing was recorded\n", name)
		return 1
	}
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		fmt.Fprintf(stderr, "%s: open database: %v\n", name, err)
		return 1
	}
	defer database.Pool.Close()
	replaced, recorded, err := api.RecordTransfersSighting(ctx, database.Pool, created)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", name, err)
		return 1
	}
	old := "none"
	if replaced != nil {
		old = replaced.UTC().Format(time.RFC3339Nano)
	}
	fmt.Fprintf(stdout, "%s: KV_envoy_transfers' creation time: old %s, new %s\n", name, old, recorded.UTC().Format(time.RFC3339Nano))
	return 0
}
