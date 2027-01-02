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
	"github.com/sjawhar/envoy/internal/envconf"
	"github.com/sjawhar/envoy/internal/roles"
)

const deliverHistoricalMailUsage = `usage: envoy-dispatch deliver-historical-mail --stream-id ID --sequence N --operator ID
       --authorization-kind verified-deliberate|owner-disposition --authorization-ref LINK
       [--destination-session SESSION] [--receipt-wait DURATION]
Run with the Dispatch worker's database and broker access. Check that the reference proves
this copy was deliberate or records the owner's decision to deliver it. For an inventory-only
copy, hold the old writers and original consumers at the cutover fence through this operation.
A new bind first needs a listener of this release to answer the historical mailbox floor probe.
Dispatch checks that the original is still pending before binding the permit and again before
publishing. Direct copies go to the original mailbox or its named current controller successor.
A kept role copy goes to the direct mailbox of the live session that holds its role, with that
session's take as its receipt; with no live holder it stays on the role's kept delivery route until
its own keep time ends. Omit --destination-session for kept role copies.
The receipt is the recipient session's take of the released copy, which its listener reports to
Dispatch once the session answered the copy; a consumer past the copy is no receipt, since a
listener acknowledges a copy it drops as well. The command waits up to --receipt-wait (30s) for it.
Repeat with the same parameters to reconcile the bound effect and read the receipt again.
Exit 2 means denied, or the row was disposed by historical-mail-dispose (its permit is canceled) and
is never delivered again.
Exit 3 means UNKNOWN. Exit 4 means the broker holds the released copy and no session has taken it.
`

const historicalMailReceiptPoll = 250 * time.Millisecond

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
	wait := flags.Duration("receipt-wait", 30*time.Second, "how long to wait for the recipient session's take of the copy")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(out, deliverHistoricalMailUsage)
		return 0
	} else if err != nil || flags.NArg() != 0 || in.Validate() != nil || *wait < 0 {
		fmt.Fprint(errOut, deliverHistoricalMailUsage)
		return 64
	}

	ctx, cancel := context.WithTimeout(ctx, 45*time.Second+*wait)
	defer cancel()
	database, client, status := openHistoricalMailServices(ctx, env, "deliver-historical-mail", errOut)
	if status != 0 {
		return status
	}
	defer database.Pool.Close()
	defer client.Close()

	live, horizon, err := envconf.SessionWindows(slog.Default(), env.lookup)
	if err != nil {
		fmt.Fprintln(errOut, "deliver-historical-mail:", err)
		return 2
	}
	holders := roles.NewBuckets(client, roles.Windows{Live: live, Horizon: horizon})
	in.RoleHolder = func(ctx context.Context, role string) (string, error) {
		resolution, err := roles.ResolveHolder(ctx, holders, holders, role)
		if err != nil || resolution.State != roles.Live {
			return "", err
		}
		return resolution.Holder, nil
	}
	gate := store.NewControllerDeliveryGate(database.Pool)
	result, err := gate.DeliverHistoricalDispatchMail(ctx, client, in)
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
	}
	receipt, err := historicalMailReceipt(ctx, gate, in, result.Sequence, *wait)
	if err != nil {
		fmt.Fprintln(errOut, "deliver-historical-mail could not read the recipient's receipt")
		return 1
	}
	released := fmt.Sprintf("copy %s/%d at broker sequence %d", in.StreamID, in.Sequence, result.Sequence)
	switch {
	case receipt.TakenBy == "" && receipt.Recipient == "":
		fmt.Fprintf(out, "published %s to its kept role, which no live session holds; it stays kept until its own keep time ends\n", released)
		return 4
	case receipt.TakenBy == "":
		fmt.Fprintf(out, "published %s; session %s has not taken it\n", released, receipt.Recipient)
		return 4
	case result.AlreadyDelivered:
		fmt.Fprintf(out, "already delivered %s to session %s\n", released, receipt.TakenBy)
	default:
		fmt.Fprintf(out, "delivered %s to session %s\n", released, receipt.TakenBy)
	}
	return 0
}

func historicalMailReceipt(ctx context.Context, gate *store.ControllerDeliveryGate, in store.HistoricalDispatchMailDelivery, sequence uint64, wait time.Duration) (store.HistoricalDispatchMailReceipt, error) {
	deadline := time.Now().Add(wait)
	for {
		receipt, err := gate.HistoricalDispatchMailReceipt(ctx, in.StreamID, in.Sequence)
		if err != nil {
			return receipt, err
		}
		if receipt.TakenSequence != sequence {
			receipt.TakenBy = ""
		}
		if receipt.TakenBy != "" || receipt.Recipient == "" || !time.Now().Before(deadline) {
			return receipt, nil
		}
		select {
		case <-ctx.Done():
			return receipt, ctx.Err()
		case <-time.After(min(historicalMailReceiptPoll, time.Until(deadline))):
		}
	}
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
		switch operation {
		case bus.ControllerHistoricalMailListOperation:
			return answerHistoricalMailCustodyList(ctx, client, gate, data)
		case bus.ControllerHistoricalMailTakenOperation:
			return answerHistoricalMailTaken(ctx, gate, data)
		}
		return answerHistoricalMailCustody(ctx, client, gate, data, false)
	}
	conn := client.Connection()
	for _, operation := range historicalMailOperations {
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
