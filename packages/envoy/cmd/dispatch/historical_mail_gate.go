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
broker permit: a committed one gets its receipt written (L4 committed). A bound row whose permit did
not commit and whose original a listener of this release held is L4 held: its stream copy proves no
take, so only L4 committed or an operator disposition closes it. Any other bound row is split by its
original: L4 taken when its session consumer's ACK floor or its kept cursor has passed the original
(a take; never rerun deliver-historical-mail for it, close it by an operator disposition), else
L4 present or L4 gone. Each delivered original that its session or kept lane can still receive is
an L5 line. Rerun deliver-historical-mail for an L3, L4 held, L4 present or L4 gone row with the
authorization and destination that its line prints.
--recreated-since also lists each held or delivered direct row whose session consumer was created
after that time at or below the row (L5 recreated). Give the time of the last stop of a listener of
this release.
--after-stop reads the rows again after the last listener of this release stopped. It first waits
for each quarantine mark in flight and proves that no listener of this release answers the floor
probe, so no mark can be written after the read. It reads no floor and no kept cursor, lists each
held row as L3 late, and splits no bound row as taken.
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
	for _, row := range report.BoundTaken {
		fmt.Fprintf(out, "L4 taken %s/%d permit %s nats-msg-id %s%s do not deliver again\n", row.StreamID, row.Sequence, row.Permit, historicalMailGateMsgID(row), historicalMailGateAuthorization(row))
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
			row.StreamID, row.Sequence, row.SessionID, row.Consumer, row.Created.UTC().Format(time.RFC3339), row.Start)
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
	return len(report.BoundHeld) + len(report.BoundTaken) + len(report.BoundPresent) + len(report.BoundGone)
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
