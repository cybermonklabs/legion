package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/config"
)

const historicalMailFloorCommand = "serve-historical-mail-floor"

const historicalMailFloorReady = "historical mailbox floor ready"

func serveHistoricalMailFloor(ctx context.Context, cfg config.Service, edge *edgeGrant, client *bus.Client) (*nats.Subscription, error) {
	if edge != nil || cfg.HostListener || cfg.NoSessionConsumerGrant {
		return nil, nil
	}
	return client.ServeHistoricalMailFloor(ctx)
}

func runHistoricalMailFloor(args []string, stdout, stderr io.Writer) int {
	const usage = "usage: envoy-listener serve-historical-mail-floor\nRun with the cluster listener's NATS grant after every listener of this release has stopped and before the released listener starts.\nAt its start it reads, once, the floor of each mailbox that has a copy held in Dispatch's custody, prints how many it read, and then prints ready.\nIt answers Dispatch's historical mailbox floor requests from that snapshot and does nothing else:\nit relays nothing, changes no consumer and acknowledges nothing.\n"
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Fprint(stdout, usage)
		return 0
	}
	if len(args) != 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cfg, err := config.Load(9020)
	if err != nil {
		fmt.Fprintln(stderr, historicalMailFloorCommand, "could not load the listener settings:", err)
		return 1
	}
	client, err := bus.Connect(cfg.NATSURLs, bus.WithName("envoy-"+historicalMailFloorCommand),
		bus.WithConsumerNames(cfg.ConsumerNames), bus.WithStreamMessageReads())
	if err != nil {
		fmt.Fprintln(stderr, historicalMailFloorCommand, "could not connect to the listener's notification broker")
		return 1
	}
	defer client.Close()
	return serveHistoricalMailFloorOnly(ctx, client, stdout, stderr)
}

func serveHistoricalMailFloorOnly(ctx context.Context, client *bus.Client, stdout, stderr io.Writer) int {
	snapshot, err := takeHistoricalMailFloorSnapshot(ctx, client)
	if err != nil {
		fmt.Fprintln(stderr, historicalMailFloorCommand, "could not take the mailbox floor snapshot:", err)
		return 1
	}
	if _, err := fmt.Fprintln(stdout, snapshot.summary()); err != nil {
		return 1
	}
	sub, err := client.ServeHistoricalMailFloorSnapshot(ctx, snapshot.answer)
	if err != nil {
		fmt.Fprintln(stderr, historicalMailFloorCommand, "could not subscribe to the historical mailbox floor:", err)
		return 1
	}
	defer sub.Unsubscribe()
	if err := acceptedFloorSubscription(ctx, client.Connection()); err != nil {
		fmt.Fprintln(stderr, historicalMailFloorCommand, "the server did not accept the floor subscription:", err)
		return 1
	}
	if _, err := fmt.Fprintln(stdout, historicalMailFloorReady); err != nil {
		return 1
	}
	<-ctx.Done()
	return 0
}

func acceptedFloorSubscription(ctx context.Context, conn *nats.Conn) error {
	ready, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := conn.FlushWithContext(ready); err != nil {
		return err
	}
	if err := conn.LastError(); errors.Is(err, nats.ErrPermissionViolation) &&
		strings.Contains(err.Error(), `Subscription to "`+bus.HistoricalMailFloorSubject+`"`) {
		return err
	}
	return nil
}

type historicalMailFloorSnapshot struct {
	streamID string
	held     map[string]int
	floors   map[string]bus.HistoricalMailboxFloor
	failed   map[string]error
}

func takeHistoricalMailFloorSnapshot(ctx context.Context, client *bus.Client) (historicalMailFloorSnapshot, error) {
	boundary, err := client.HistoricalMailInventoryBoundary(ctx)
	if err != nil {
		return historicalMailFloorSnapshot{}, fmt.Errorf("read the notification stream: %w", err)
	}
	snapshot := historicalMailFloorSnapshot{
		streamID: boundary.StreamID, held: map[string]int{},
		floors: map[string]bus.HistoricalMailboxFloor{}, failed: map[string]error{},
	}
	request := bus.ControllerHistoricalMailListRequest{StreamID: boundary.StreamID, StreamEpoch: boundary.StreamEpoch}
	for {
		page, err := bus.ControllerDeliveryRequest[bus.ControllerHistoricalMailListAnswer](ctx, client, bus.ControllerHistoricalMailListOperation, request)
		if err != nil {
			return snapshot, fmt.Errorf("read Dispatch's mail custody: %w", err)
		}
		if page.Unknown {
			return snapshot, errors.New("Dispatch holds mail custody outside the notification stream generation")
		}
		for _, row := range page.Rows {
			if session, direct := bus.HistoricalDirectMailboxSession(row.Subject); direct && row.Quarantined {
				snapshot.held[session]++
			}
		}
		if page.NextSequence == 0 {
			break
		}
		if page.NextSequence <= request.AfterSequence {
			return snapshot, errors.New("Dispatch returned a custody page that does not advance")
		}
		request.AfterSequence = page.NextSequence
	}
	for session := range snapshot.held {
		read, cancel := context.WithTimeout(ctx, bus.PublishBound)
		floor, err := client.ReadHistoricalMailboxFloor(read, boundary.StreamID, session, boundary.LastSequence)
		cancel()
		if err != nil {
			snapshot.failed[session] = err
			continue
		}
		snapshot.floors[session] = floor
	}
	return snapshot, nil
}

func (s historicalMailFloorSnapshot) summary() string {
	var held, unread int
	unreadable := make([]string, 0, len(s.failed))
	for session, rows := range s.held {
		held += rows
		if _, failed := s.failed[session]; failed {
			unread += rows
			unreadable = append(unreadable, session)
		}
	}
	slices.Sort(unreadable)
	return fmt.Sprintf("historical mailbox floor snapshot: %d held copies in %d mailboxes; %d held copies in %d mailboxes could not be read and stay UNKNOWN: [%s]",
		held, len(s.held), unread, len(unreadable), strings.Join(unreadable, " "))
}

func (s historicalMailFloorSnapshot) answer(req bus.HistoricalMailFloorRequest) (bus.HistoricalMailboxFloor, error) {
	if req.StreamID != s.streamID {
		return bus.HistoricalMailboxFloor{}, errors.New("the request names another notification stream than the snapshot")
	}
	if err, failed := s.failed[req.SessionID]; failed {
		return bus.HistoricalMailboxFloor{}, fmt.Errorf("the floor-only process could not read mailbox %s for its snapshot: %w", req.SessionID, err)
	}
	if floor, held := s.floors[req.SessionID]; held {
		return floor, nil
	}
	return bus.HistoricalMailboxFloor{Source: "unsnapshotted"}, nil
}
