package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const deliverHistoricalMailUsage = `usage: envoy-dispatch deliver-historical-mail --stream-id ID --sequence N --operator ID
       --authorization-kind verified-deliberate|owner-disposition --authorization-ref LINK
       [--destination-session SESSION]
Run with the Dispatch worker's database and broker access. Check that the reference proves
this copy was deliberate or records the owner's decision to deliver it. For an inventory-only
copy, hold the old writers and original consumers at the cutover fence through this operation.
A new bind first needs a listener of this release to answer the historical mailbox floor probe.
Dispatch checks that the original is still pending before binding the permit.
Direct copies go to the original mailbox or its named current controller successor.
Kept role copies stay on their original role's kept delivery route. Omit --destination-session for them.
Repeat with the same parameters to reconcile the bound effect.
Exit 0: delivered, or already delivered. Exit 1: the copy could not be read or the authorization
could not be bound. Exit 2: denied, or the row was disposed by historical-mail-dispose (its permit
is canceled) and is never delivered again. Exit 3: UNKNOWN; the line says what is not known, and a
repeat with the same parameters reconciles it. Exit 4: the copy is absent from custody.
Exit 64: invalid arguments or no DATABASE_URL.
`

func deliverHistoricalMail(ctx context.Context, args []string, env settingValues, out, errOut io.Writer) int {
	var in store.HistoricalDispatchMailDelivery
	flags := flag.NewFlagSet("deliver-historical-mail", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&in.StreamID, "stream-id", "", "original notification stream ID")
	flags.Uint64Var(&in.Sequence, "sequence", 0, "original JetStream sequence")
	flags.StringVar(&in.Operator, "operator", "", "name of the operator attesting to the authorization")
	flags.StringVar(&in.AuthorizationKind, "authorization-kind", "", "verified-deliberate or owner-disposition")
	flags.StringVar(&in.AuthorizationRef, "authorization-ref", "", "link to the verified evidence or owner decision")
	flags.StringVar(&in.DestinationSessionID, "destination-session", "", "recorded controller successor for a direct mailbox copy")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(out, deliverHistoricalMailUsage)
		return 0
	} else if err != nil || flags.NArg() != 0 || in.Validate() != nil {
		fmt.Fprint(errOut, deliverHistoricalMailUsage)
		return 64
	}

	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	database, client, status := openHistoricalMailServices(ctx, env, "deliver-historical-mail", errOut)
	if status != 0 {
		return status
	}
	defer database.Pool.Close()
	defer client.Close()

	result, err := store.NewControllerDeliveryGate(database.Pool).DeliverHistoricalDispatchMail(ctx, client, in)
	switch {
	case errors.Is(err, store.ErrHistoricalDispatchMailAbsent):
		fmt.Fprintln(errOut, store.ErrHistoricalDispatchMailAbsent)
		return 4
	case errors.Is(err, store.ErrHistoricalDispatchMailDisposed):
		fmt.Fprintf(out, "REFUSED: %v\n", err)
		return 2
	case errors.Is(err, store.ErrHistoricalDispatchMailDenied):
		fmt.Fprintln(errOut, store.ErrHistoricalDispatchMailDenied)
		return 2
	case errors.Is(err, store.ErrHistoricalDispatchMailUnknown):
		fmt.Fprintln(errOut, err)
		return 3
	case err != nil:
		fmt.Fprintln(errOut, "deliver-historical-mail could not read the copy or bind the authorization")
		return 1
	case result.AlreadyDelivered:
		fmt.Fprintf(out, "already delivered at broker sequence %d\n", result.Sequence)
	default:
		fmt.Fprintf(out, "delivered at broker sequence %d\n", result.Sequence)
	}
	return 0
}

func serveHistoricalMailCustody(ctx context.Context, args []string, env settingValues, out, errOut io.Writer) int {
	const name = "serve-historical-mail-custody"
	const usage = "usage: envoy-dispatch serve-historical-mail-custody\nRun with the Dispatch worker's database and broker access after the custody migrations.\n"
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Fprint(out, usage)
		return 0
	}
	if len(args) != 0 {
		fmt.Fprint(errOut, usage)
		return 2
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	ready, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	database, client, status := openHistoricalMailServices(ready, env, name, errOut)
	if status != 0 {
		return status
	}
	defer database.Pool.Close()
	defer client.Close()
	var present bool
	if err := database.Pool.QueryRow(ready, `
		select exists (select from public.historical_dispatch_mail
			where quarantined_at is null and operator_quarantined_at is null and false)`).Scan(&present); err != nil {
		fmt.Fprintln(errOut, name, "could not read the migrated custody table")
		return 1
	}
	if _, err := client.HistoricalMailStreamFromLeader(ready); err != nil {
		fmt.Fprintln(errOut, name, "could not read the notification stream's leader")
		return 1
	}
	gate := store.NewControllerDeliveryGate(database.Pool)
	handle := func(ctx context.Context, operation string, data []byte) bus.ControllerDeliveryAnswer {
		if operation == bus.ControllerHistoricalMailListOperation {
			return answerHistoricalMailCustodyList(ctx, client, gate, data)
		}
		return answerHistoricalMailCustody(ctx, client, gate, data, false)
	}
	conn := client.Connection()
	for _, operation := range []string{bus.ControllerHistoricalMailOperation, bus.ControllerHistoricalMailListOperation} {
		sub, err := bus.SubscribeControllerDeliveryOperation(ctx, conn, operation, handle)
		if err != nil {
			fmt.Fprintln(errOut, name, "could not subscribe to historical mail custody")
			return 1
		}
		defer sub.Unsubscribe()
	}
	if err := conn.FlushWithContext(ready); err != nil || conn.LastError() != nil {
		fmt.Fprintln(errOut, name, "could not confirm the historical mail custody subscription")
		return 1
	}
	cancel()
	if _, err := fmt.Fprintln(out, "historical Dispatch mail custody ready"); err != nil {
		return 1
	}
	<-ctx.Done()
	return 0
}

func openHistoricalMailServices(ctx context.Context, env settingValues, name string, errOut io.Writer) (*store.Store, *bus.Client, int) {
	databaseURL := strings.TrimSpace(env.get(store.DSNSetting))
	if databaseURL == "" {
		fmt.Fprintln(errOut, name, "requires DATABASE_URL")
		return nil, nil, 64
	}
	cfg, err := config.Load(env.lookup, config.LoadOptions{})
	if err != nil {
		fmt.Fprintln(errOut, name, "could not load the Dispatch worker's broker configuration")
		return nil, nil, 1
	}
	credential, err := subcommandBusCredential(env)
	if err != nil {
		fmt.Fprintln(errOut, name, "could not load the Dispatch worker's broker credential")
		return nil, nil, 1
	}
	database, err := store.Open(ctx, databaseURL, store.WithPoolSizes(store.PoolSizes{Shared: new(3 + store.IndexBuildConnections)}))
	if err != nil {
		fmt.Fprintln(errOut, name, "could not open the Dispatch database")
		return nil, nil, 1
	}
	client, err := bus.Connect(cfg.Envoy.NatsURLs, bus.WithEnvironment(env.lookup), credential,
		bus.WithName(name), bus.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if err != nil {
		database.Pool.Close()
		fmt.Fprintln(errOut, name, "could not connect to the Dispatch broker")
		return nil, nil, 1
	}
	return database, client, 0
}
