package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const historicalMailGateUsage = `usage: envoy-dispatch historical-mail-gate [--recreated-since RFC3339 | --after-stop]
Run with the Dispatch worker's database and broker access, while the listeners of this release serve.
It prints held_open and bound_open, then one line per row. For each bound row it first reads the
broker permit: a committed one gets its receipt written (L4 committed), and a canceled one is
L4 disposed, in no count: no replacement of it can commit and deliver-historical-mail refuses it.
A bound row whose permit is pending and whose original a listener of this release held is L4 held:
its stream copy proves no take. Any other bound row is L4 passed when its session consumer's ACK
floor or its kept cursor has passed the original; the line says which, and that the take is
unproven, since an ACK can follow a drop and a keep expiry settles the cursor with no take. Else it
is L4 present or L4 gone. Close each L4 held, passed, present or gone row by a rerun of
deliver-historical-mail with the authorization and destination that its line prints, or by
historical-mail-dispose with its permit when it must not be delivered again. Each delivered
original that its session or kept lane can still receive is an L5 line.
--recreated-since also lists each held or delivered direct row whose session consumer was created
after that time at or below the row and selects the row's subject (L5 recreated), with the creation
time in nanoseconds. Give the time of the last stop of a listener of this release. A session with no
live consumer is UNKNOWN, as a consumer made and deleted since cannot be read; the list is a lower
bound.
--after-stop reads the rows again after the last listener of this release stopped. In one database
transaction it waits for each quarantine mark in flight and holds off every other, proves that no
listener of this release answers the floor probe, reads the rows, and proves it again. Only a NATS
no-responders answer proves it; any other failed probe is UNKNOWN. It reads no floor and no kept
cursor, lists each held row as L3 late, and lists no bound row as passed; it lists L4 disposed rows.
Exit 0: held_open and bound_open are 0 and every read answered; with --after-stop, every held and
bound row is classified and every read answered. Exit 1: held_open or bound_open is above 0.
Exit 2: with --after-stop, a listener of this release still answers the floor probe; nothing was read.
Exit 3: a read is UNKNOWN. Exit 64: invalid arguments or no DATABASE_URL.
`

func historicalMailGate(ctx context.Context, args []string, env settingValues, out, errOut io.Writer) int {
	const name = "historical-mail-gate"
	var since string
	var afterStop bool
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&since, "recreated-since", "", "time of the last stop of a listener of this release, in RFC 3339")
	flags.BoolVar(&afterStop, "after-stop", false, "read again after the last listener of this release stopped")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(out, historicalMailGateUsage)
		return 0
	} else if err != nil || flags.NArg() != 0 || (afterStop && since != "") {
		fmt.Fprint(errOut, historicalMailGateUsage)
		return 64
	}
	var recreatedSince time.Time
	if since != "" {
		parsed, err := time.Parse(time.RFC3339, since)
		if err != nil || parsed.IsZero() {
			fmt.Fprint(errOut, historicalMailGateUsage)
			return 64
		}
		recreatedSince = parsed
	}

	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	database, client, status := openHistoricalMailServices(ctx, env, name, errOut)
	if status == 64 {
		return 64
	} else if status != 0 {
		fmt.Fprintln(out, "UNKNOWN: the historical mail gate could not open the Dispatch database or broker")
		return 3
	}
	defer database.Pool.Close()
	defer client.Close()

	gate := store.NewControllerDeliveryGate(database.Pool)
	var report store.HistoricalMailGateReport
	var err error
	if afterStop {
		report, err = gate.HistoricalMailGateAfterStop(ctx, client)
	} else {
		report, err = gate.HistoricalMailGate(ctx, client, recreatedSince)
	}
	if errors.Is(err, store.ErrHistoricalMailListenerServes) {
		fmt.Fprintf(out, "REFUSED: the historical mail gate read nothing after the stop: %v\n", err)
		return 2
	}
	if err != nil {
		fmt.Fprintf(out, "UNKNOWN: the historical mail gate could not read custody: %v\n", err)
		return 3
	}
	writeHistoricalMailGate(out, report, afterStop, since != "")
	switch {
	case !afterStop && len(report.HeldOpen)+historicalMailGateBoundOpen(report) > 0:
		return 1
	case len(report.Unknown) > 0:
		return 3
	}
	return 0
}

func writeHistoricalMailGate(out io.Writer, report store.HistoricalMailGateReport, afterStop, recreatedRead bool) {
	fmt.Fprintf(out, "held_open %d\n", len(report.HeldOpen))
	fmt.Fprintf(out, "bound_open %d\n", historicalMailGateBoundOpen(report))
	held := "L3"
	if afterStop {
		held = "L3 late"
	}
	for _, row := range report.HeldOpen {
		fmt.Fprintf(out, "%s %s/%d %s%s custody bytes kept\n", held, row.StreamID, row.Sequence, row.Subject, historicalMailGateAuthorization(row))
	}
	for _, row := range report.BoundCommitted {
		fmt.Fprintf(out, "L4 committed %s/%d at broker sequence %d receipt written%s\n", row.StreamID, row.Sequence, row.BrokerSequence, historicalMailGateAuthorization(row))
	}
	for _, row := range report.BoundHeld {
		fmt.Fprintf(out, "L4 held %s/%d permit %s nats-msg-id %s%s take unproven\n", row.StreamID, row.Sequence, row.Permit, historicalMailGateMsgID(row), historicalMailGateAuthorization(row))
	}
	for _, row := range report.BoundPassed {
		fmt.Fprintf(out, "L4 passed %s/%d permit %s nats-msg-id %s%s take unproven: %s\n", row.StreamID, row.Sequence, row.Permit, historicalMailGateMsgID(row), historicalMailGateAuthorization(row), row.Evidence)
	}
	for _, row := range report.BoundDisposed {
		fmt.Fprintf(out, "L4 disposed %s/%d permit %s canceled at broker sequence %d: never deliver again\n", row.StreamID, row.Sequence, row.Permit, row.BrokerSequence)
	}
	for _, bound := range []struct {
		state string
		rows  []store.HistoricalMailGateRow
	}{{"present", report.BoundPresent}, {"gone", report.BoundGone}} {
		for _, row := range bound.rows {
			fmt.Fprintf(out, "L4 %s %s/%d nats-msg-id %s%s\n", bound.state, row.StreamID, row.Sequence, historicalMailGateMsgID(row), historicalMailGateAuthorization(row))
		}
	}
	for _, row := range report.Pending {
		fmt.Fprintf(out, "L5 direct %s/%d session %s nats-msg-id %s\n", row.StreamID, row.Sequence, row.SessionID, historicalMailGateMsgID(row))
	}
	for _, row := range report.KeptPending {
		fmt.Fprintf(out, "L5 kept %s/%d role %s nats-msg-id %s\n", row.StreamID, row.Sequence, row.Role, historicalMailGateMsgID(row))
	}
	for _, row := range report.Recreated {
		fmt.Fprintf(out, "L5 recreated %s/%d session %s consumer %s created %s start %d\n",
			row.StreamID, row.Sequence, row.SessionID, row.Consumer, row.Created.UTC().Format(time.RFC3339Nano), row.Start)
	}
	if !afterStop {
		if !recreatedRead {
			fmt.Fprintln(out, "L5 recreated UNKNOWN: a consumer a released listener makes again cannot be read before the last stop")
		}
		fmt.Fprintln(out, "L5 operator-consumers UNKNOWN: natsgrant.go:1385 grants consumer creates on ENVOY_NOTIFICATIONS and no creator was found")
		fmt.Fprintln(out, "L5 clickhouse closed: not delivered mail; its bodies go to events.bus_in (clickhouse_durable.go:83; redpanda-connect.yaml:53, :55-56)")
	}
	for _, entry := range report.Unknown {
		fmt.Fprintln(out, "UNKNOWN "+entry)
	}
}

func historicalMailGateBoundOpen(report store.HistoricalMailGateReport) int {
	return len(report.BoundHeld) + len(report.BoundPassed) + len(report.BoundPresent) + len(report.BoundGone)
}

const historicalMailDisposeUsage = `usage: envoy-dispatch historical-mail-dispose --stream-id ID --sequence N --permit ID
Run with the Dispatch worker's database and broker access. It records the operator's disposition of
one bound row that historical-mail-gate lists as L4 held, passed, present or gone, when the row must
not be delivered again: it cancels the row's pending broker permit, so no replacement of the row can
commit and deliver-historical-mail refuses every rerun of it. The cancellation is bound to the
permit; record the decision and its reference in the Dispatch comment. historical-mail-gate then
lists the row as L4 disposed, also with --after-stop, in no open count.
Exit 0: disposed, or disposed before. Exit 1: the permit committed first; its receipt is written and
nothing is disposed. Exit 2: the named permit is not the one bound to the row. Exit 3: UNKNOWN.
Exit 4: the copy is absent from custody. Exit 64: invalid arguments or no DATABASE_URL.
`

func historicalMailDispose(ctx context.Context, args []string, env settingValues, out, errOut io.Writer) int {
	const name = "historical-mail-dispose"
	var streamID, permit string
	var sequence uint64
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&streamID, "stream-id", "", "original notification stream ID")
	flags.Uint64Var(&sequence, "sequence", 0, "original JetStream sequence")
	flags.StringVar(&permit, "permit", "", "the bound permit that historical-mail-gate prints for the row")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(out, historicalMailDisposeUsage)
		return 0
	} else if err != nil || flags.NArg() != 0 || streamID == "" || sequence == 0 || permit == "" {
		fmt.Fprint(errOut, historicalMailDisposeUsage)
		return 64
	}

	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	database, client, status := openHistoricalMailServices(ctx, env, name, errOut)
	if status != 0 {
		return status
	}
	defer database.Pool.Close()
	defer client.Close()

	result, err := store.NewControllerDeliveryGate(database.Pool).DisposeHistoricalDispatchMail(ctx, client, streamID, sequence, permit)
	switch {
	case errors.Is(err, store.ErrHistoricalDispatchMailAbsent):
		fmt.Fprintln(errOut, store.ErrHistoricalDispatchMailAbsent)
		return 4
	case errors.Is(err, store.ErrHistoricalMailDispositionPermit):
		fmt.Fprintf(out, "REFUSED %s/%d: %v\n", streamID, sequence, err)
		return 2
	case err != nil:
		fmt.Fprintf(out, "UNKNOWN %s/%d permit %s: %v\n", streamID, sequence, permit, err)
		return 3
	case result.Committed != 0:
		fmt.Fprintf(out, "COMMITTED %s/%d permit %s at broker sequence %d receipt written; nothing disposed\n", streamID, sequence, permit, result.Committed)
		return 1
	}
	fmt.Fprintf(out, "DISPOSED %s/%d permit %s canceled at broker sequence %d\n", streamID, sequence, permit, result.Canceled)
	return 0
}

func historicalMailGateAuthorization(row store.HistoricalMailGateRow) string {
	if row.AuthorizationKind == "" {
		return ""
	}
	return fmt.Sprintf(" authorization %s|%s destination %s", row.AuthorizationKind, row.AuthorizationRef, row.Destination)
}

func historicalMailGateMsgID(row store.HistoricalMailGateRow) string {
	if row.MsgID == "" {
		return "none"
	}
	return row.MsgID
}
