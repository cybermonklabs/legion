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

	"github.com/nats-io/nats.go"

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
Dispatch checks that the original is still pending before binding the permit and again before
publishing. Direct copies go to the original mailbox or its named current controller successor.
Kept role copies stay on their original role's kept delivery route. Omit --destination-session for them.
Repeat with the same parameters to reconcile the bound effect. Exit 3 means UNKNOWN.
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
		return 2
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

const checkHistoricalMailFloorUsage = `usage: envoy-dispatch check-historical-mail-floor
Run with the Dispatch worker's broker access. It sends one historical mailbox floor request, about a
session that has no mailbox, to the listeners that serve the floor. Exit 0: a listener answered with
a floor. Exit 3: no listener answered, and the line says whether the broker had no responder or no
answer came within the bound. Exit 1: a listener refused the request, or the check could not run.
`

const historicalMailFloorProbeSession = "ses_historical_mail_floor_probe"

func checkHistoricalMailFloor(ctx context.Context, args []string, env settingValues, out, errOut io.Writer) int {
	const name = "check-historical-mail-floor"
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Fprint(out, checkHistoricalMailFloorUsage)
		return 0
	}
	if len(args) != 0 {
		fmt.Fprint(errOut, checkHistoricalMailFloorUsage)
		return 2
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	client, status := openHistoricalMailBroker(env, name, errOut)
	if status != 0 {
		return status
	}
	defer client.Close()
	boundary, err := client.HistoricalMailInventoryBoundary(ctx)
	if err != nil {
		fmt.Fprintln(errOut, name, "could not read the notification stream:", err)
		return 1
	}
	asked, stop := context.WithTimeout(ctx, bus.PublishBound)
	defer stop()
	floor, err := client.RequestHistoricalMailboxFloor(asked, bus.HistoricalMailFloorRequest{
		StreamID: boundary.StreamID, SessionID: historicalMailFloorProbeSession, Last: max(boundary.LastSequence, 1),
	})
	switch {
	case errors.Is(err, nats.ErrNoResponders):
		fmt.Fprintln(errOut, name, "no responders: no listener serves", bus.HistoricalMailFloorSubject)
		return 3
	case errors.Is(err, bus.ErrHistoricalMailFloorUnanswered):
		fmt.Fprintln(errOut, name, "no answer within", bus.PublishBound, "on", bus.HistoricalMailFloorSubject+":", err)
		return 3
	case err != nil:
		fmt.Fprintln(errOut, name, "the floor request failed:", err)
		return 1
	}
	responder := floor.Responder
	if responder == "" {
		responder = "cluster-listener"
	}
	fmt.Fprintf(out, "historical mailbox floor answered, source %s, responder %s\n", floor.Source, responder)
	return 0
}

func openHistoricalMailServices(ctx context.Context, env settingValues, name string, errOut io.Writer) (*store.Store, *bus.Client, int) {
	databaseURL := strings.TrimSpace(env.get(store.DSNSetting))
	if databaseURL == "" {
		fmt.Fprintln(errOut, name, "requires DATABASE_URL")
		return nil, nil, 2
	}
	client, status := openHistoricalMailBroker(env, name, errOut)
	if status != 0 {
		return nil, nil, status
	}
	database, err := store.Open(ctx, databaseURL, store.WithPoolSizes(store.PoolSizes{Shared: new(3 + store.IndexBuildConnections)}))
	if err != nil {
		client.Close()
		fmt.Fprintln(errOut, name, "could not open the Dispatch database")
		return nil, nil, 1
	}
	return database, client, 0
}

func openHistoricalMailBroker(env settingValues, name string, errOut io.Writer) (*bus.Client, int) {
	cfg, err := config.Load(env.lookup, config.LoadOptions{})
	if err != nil {
		fmt.Fprintln(errOut, name, "could not load the Dispatch worker's broker configuration")
		return nil, 1
	}
	credential, err := subcommandBusCredential(env)
	if err != nil {
		fmt.Fprintln(errOut, name, "could not load the Dispatch worker's broker credential")
		return nil, 1
	}
	client, err := bus.Connect(cfg.Envoy.NatsURLs, bus.WithEnvironment(env.lookup), credential,
		bus.WithName(name), bus.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if err != nil {
		fmt.Fprintln(errOut, name, "could not connect to the Dispatch broker")
		return nil, 1
	}
	return client, 0
}
