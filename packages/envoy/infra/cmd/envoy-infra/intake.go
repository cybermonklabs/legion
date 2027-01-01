package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/backlog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/queue"
)

const (
	resendFailedSetting = "ENVOY_INTAKE_FAILED"
	resendCISetting     = "ENVOY_INTAKE_QUEUE_CI"
	resendOtherSetting  = "ENVOY_INTAKE_QUEUE_OTHER"
	resendMaxBatch      = 10
	resendRetryDelay    = 10 * time.Minute
	resendCallTimeout   = 5 * time.Second
	resendDuplicateAge  = 72 * time.Hour
)

const resendUsage = `usage: envoy-infra intake resend [--limit N]

Take one batch of up to N failed deliveries (1 to 10, default 10). Run again for another batch.
Set ENVOY_INTAKE_FAILED to the failed Pub/Sub subscription or SQS queue URL.
Set ENVOY_INTAKE_QUEUE_CI and ENVOY_INTAKE_QUEUE_OTHER to the work topics or queue URLs.
Unreadable deliveries and failed resends stay in the failed queue and become visible again
in 10 minutes when the queue accepts the delay. The command continues through the batch
and exits 1 if any delivery could not be moved.
`

func runIntake(ctx context.Context, args []string, stdout, stderr io.Writer, open func(context.Context, string) (queue.Queue, error)) (code int) {
	usage := func(problem string) int {
		stderrf(stderr, "envoy-infra intake: %s\n%s", problem, resendUsage)
		return 2
	}
	if len(args) == 0 {
		return usage("the command is resend")
	}
	switch args[0] {
	case "-h", "-help", "--help":
		stderrf(stderr, "%s", resendUsage)
		return 0
	case "resend":
	default:
		return usage("the command is resend")
	}

	flags := flag.NewFlagSet("envoy-infra intake resend", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	limit := flags.Int("limit", resendMaxBatch, "maximum number of failed deliveries to take")
	switch err := flags.Parse(args[1:]); {
	case errors.Is(err, flag.ErrHelp):
		stderrf(stderr, "%s", resendUsage)
		return 0
	case err != nil || flags.NArg() != 0 || *limit < 1 || *limit > resendMaxBatch:
		return usage("resend takes only --limit with a value from 1 to 10")
	}

	type queueSetting struct {
		name, address string
		queue.Queue
	}
	failed := queueSetting{name: resendFailedSetting}
	ci := queueSetting{name: resendCISetting}
	other := queueSetting{name: resendOtherSetting}
	settings := []*queueSetting{&failed, &ci, &other}
	for _, setting := range settings {
		setting.address = strings.TrimSpace(os.Getenv(setting.name))
		if setting.address == "" {
			return usage(setting.name + " is required")
		}
		if queue.ValidateAddress(setting.address) != nil {
			return usage(setting.name + " must be a Pub/Sub address or an SQS queue URL")
		}
	}
	for _, setting := range settings {
		q, err := open(ctx, setting.address)
		if err != nil {
			stderrf(stderr, "envoy-infra intake resend: could not open the queue from %s\n", setting.name)
			return 1
		}
		setting.Queue = q
		if closer, ok := q.(io.Closer); ok {
			defer func() {
				if closer.Close() != nil {
					stderrf(stderr, "envoy-infra intake resend: could not close the queue from %s\n", setting.name)
					code = 1
				}
			}()
		}
	}
	counts := backlog.ForQueues(stdout, backlog.Resend, ci.address, other.address)
	return resendBatch(ctx, failed.Queue, map[delivery.Lane]queue.Queue{delivery.LaneCI: ci.Queue, delivery.LaneOther: other.Queue}, *limit, stdout, stderr, counts)
}

func resendBatch(ctx context.Context, failed queue.Queue, work map[delivery.Lane]queue.Queue, limit int, stdout, stderr io.Writer, counts backlog.Report) int {
	batchCtx, cancel := context.WithTimeout(ctx, queue.LeaseDuration)
	defer cancel()
	batch, err := failed.Take(batchCtx, limit)
	if err == nil {
		err = batchCtx.Err()
	}
	if err != nil {
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			stderrf(stderr, "envoy-infra intake resend: timed out reading the failed queue\n")
		case errors.Is(err, context.Canceled):
			stderrf(stderr, "envoy-infra intake resend: canceled while reading the failed queue\n")
		default:
			stderrf(stderr, "envoy-infra intake resend: could not read the failed queue\n")
		}
		for _, item := range batch {
			postponeResend(ctx, item, stderr)
		}
		return 1
	}
	resent := 0
	for _, item := range batch {
		if err := resendDelivery(batchCtx, item, work, stdout, stderr, counts); err != nil {
			stderrf(stderr, "envoy-infra intake resend: %s\n", err)
			postponeResend(ctx, item, stderr)
			continue
		}
		resent++
	}
	if _, err := fmt.Fprintf(stdout, "Resent %d of %d failed deliveries.\n", resent, len(batch)); err != nil {
		stderrf(stderr, "envoy-infra intake resend: could not write the summary\n")
		return 1
	}
	if resent != len(batch) {
		return 1
	}
	return 0
}

func resendDelivery(ctx context.Context, item queue.Taken, work map[delivery.Lane]queue.Queue, stdout, stderr io.Writer, counts backlog.Report) error {
	message := item.Message()
	stored, err := delivery.Read(message)
	if err != nil {
		return errors.New("unreadable delivery")
	}
	id := delivery.LogID(stored.ID())
	reason := message.Attributes[delivery.AttrFailure]
	if !delivery.IsFailureReason(reason) {
		reason = "unknown"
	}
	if _, err := fmt.Fprintf(stdout, "Resending delivery %q (failure %s).\n", id, reason); err != nil {
		return fmt.Errorf("delivery %q: could not print the delivery ID and reason", id)
	}
	if time.Since(stored.Received) > resendDuplicateAge {
		if _, err := fmt.Fprintf(stderr, "warning: delivery %q is older than 72 hours and an agent may receive it again\n", id); err != nil {
			return fmt.Errorf("delivery %q: could not print the age warning", id)
		}
	}
	lane := delivery.LaneOf(stored.Route, stored.Event())
	publish, cancelPublish := context.WithTimeout(ctx, resendCallTimeout)
	err = queue.PutWork(publish, work[lane], message.ForResend(), lane, counts)
	cancelPublish()
	if err != nil {
		return fmt.Errorf("delivery %q: could not verify a write to the %s queue", id, lane)
	}
	confirm, cancelConfirm := context.WithTimeout(ctx, resendCallTimeout)
	defer cancelConfirm()
	if item.Confirm(confirm) != nil {
		return fmt.Errorf("delivery %q: written to the %s queue but could not confirm it in the failed queue", id, lane)
	}
	return nil
}

func postponeResend(ctx context.Context, item queue.Taken, stderr io.Writer) {
	call, cancel := context.WithTimeout(context.WithoutCancel(ctx), resendCallTimeout)
	defer cancel()
	if item.GiveBack(call, resendRetryDelay) != nil {
		stderrf(stderr, "envoy-infra intake resend: could not delay a failed delivery\n")
	}
}
