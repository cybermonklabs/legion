package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/listenerwire"
)

const wakeRetireStream = "ENVOY_NOTIFICATIONS"

const wakeRetireUsage = `usage: envoy-infra wake-retire --servers <urls> --seed-file <operator-seed> --project <KEY> --record <superseding-wake-trust.json> --before <old-consumer-info.json> --receipt <new-retirement.jsonl>
  Retires only the fixed project wake consumer after a stream rollback. Restart the daemon with
  its replacement record, wait for 'awaiting retire', then run this command without stopping it.
  --servers takes comma-separated URLs for one hub. --seed-file takes an existing NATS admin seed file.
  --before takes the archived JetStream ConsumerInfo. --receipt must name a new file.
  Exit codes: 0 verified deletion; 1 refusal or failed operation; 2 usage.
`

type wakeRetireOptions struct {
	servers, seedFile, project, record, before, receipt string
}

func wakeRetireCommand(ctx context.Context, args []string, stderr io.Writer) int {
	const program = "envoy-infra wake-retire"
	var opts wakeRetireOptions
	flags := flag.NewFlagSet(program, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&opts.servers, "servers", "", "the hub's NATS URLs")
	flags.StringVar(&opts.seedFile, "seed-file", "", "the existing NATS admin seed file")
	flags.StringVar(&opts.project, "project", "", "the fixed consumer's project key")
	flags.StringVar(&opts.record, "record", "", "the superseding wake trust record")
	flags.StringVar(&opts.before, "before", "", "the archived ConsumerInfo")
	flags.StringVar(&opts.receipt, "receipt", "", "a new file for the receipt")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		stderrf(stderr, "%s", wakeRetireUsage)
		return 0
	} else if err != nil || flags.NArg() != 0 || opts.servers == "" || opts.seedFile == "" ||
		opts.project == "" || opts.record == "" || opts.before == "" || opts.receipt == "" {
		// flag's error can quote a credential pasted on the command line.
		stderrf(stderr, "%s", wakeRetireUsage)
		return 2
	}
	if err := retireProjectWake(ctx, opts); err != nil {
		stderrf(stderr, "%s: %v\n", program, err)
		return 1
	}
	return 0
}

type wakeRetireReceipt struct {
	Event            string                  `json:"event"`
	At               time.Time               `json:"at"`
	Project          string                  `json:"project"`
	Stream           string                  `json:"stream"`
	StreamID         string                  `json:"envoy_stream_id"`
	Consumer         string                  `json:"consumer"`
	RecordGeneration int64                   `json:"record_generation"`
	Boundary         uint64                  `json:"boundary_seq"`
	PreviousBoundary uint64                  `json:"previous_boundary_seq"`
	Before           *jetstream.ConsumerInfo `json:"before,omitempty"`
	Replacement      *jetstream.ConsumerInfo `json:"replacement,omitempty"`
}

func retireProjectWake(ctx context.Context, opts wakeRetireOptions) (result error) {
	recordFile, err := os.Open(opts.record)
	if err != nil {
		return fmt.Errorf("open --record: %w", redact.File(err))
	}
	record, err := listenerwire.ReadWakeTrustRecord(recordFile)
	_ = recordFile.Close()
	if err != nil {
		return errors.New("--record is not a valid wake trust record")
	}
	if record.Project != opts.project || record.Stream != wakeRetireStream {
		return errors.New("--record names another project or stream")
	}
	if record.Supersedes == nil {
		return errors.New("--record does not supersede a wake boundary after rollback")
	}
	if record.RecordGeneration != 2 {
		return errors.New("--record may authorize only one supersession, from generation 1 to generation 2")
	}
	filter, err := listenerwire.ProjectWakeSubject(record.Project, record.Private)
	if err != nil {
		return errors.New("--record has an invalid project wake subject")
	}
	name := "legion-go-" + record.Project + "-wake-project"
	if err := consumernames.CheckKey(name); err != nil {
		return errors.New("--project produces an invalid consumer name")
	}

	data, err := os.ReadFile(opts.before)
	if err != nil {
		return fmt.Errorf("read --before: %w", redact.File(err))
	}
	var archive jetstream.ConsumerInfo
	if err := json.Unmarshal(data, &archive); err != nil {
		return errors.New("--before must be a JetStream ConsumerInfo JSON object")
	}
	config := archive.Config
	if archive.Stream != wakeRetireStream || archive.Name != name || config.Durable != name || archive.Created.IsZero() ||
		config.FilterSubject != filter || len(config.FilterSubjects) != 0 {
		return errors.New("--before does not identify the exact fixed project wake consumer and filter")
	}
	// A fixed consumer may have started later than its old boundary if it resumed from a floor.
	// It cannot be at the replacement's lower start and still belong to the old boundary.
	if config.DeliverPolicy != jetstream.DeliverByStartSequencePolicy || config.OptStartSeq <= record.Supersedes.BoundarySeq ||
		config.DeliverSubject != "" || config.AckPolicy != jetstream.AckExplicitPolicy {
		return errors.New("--before does not show the old start of a project wake consumer")
	}
	// Generation 1 was created before the daemon sets this metadata.
	if _, hasMarker := config.Metadata[listenerwire.WakeRecordGenerationMetadata]; hasMarker {
		return errors.New("--before does not match the superseded wake generation")
	}

	credential, err := nats.NkeyOptionFromSeed(opts.seedFile)
	if err != nil {
		var pathErr *os.PathError
		if errors.As(err, &pathErr) {
			return fmt.Errorf("read --seed-file: %w", redact.File(err))
		}
		return errors.New("--seed-file does not contain a valid NATS user seed")
	}
	work, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	conn, err := nats.Connect(opts.servers, credential, nats.Name("envoy-infra-wake-retire"), nats.NoReconnect(),
		nats.Timeout(10*time.Second), nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
			if errors.Is(err, nats.ErrPermissionViolation) {
				cancel(err)
			}
		}))
	if err != nil {
		return wakeRetireRequestError(work, "connect to NATS", err)
	}
	defer conn.Close()
	js, err := jetstream.New(conn)
	if err != nil {
		return wakeRetireRequestError(work, "open JetStream", err)
	}
	stream, err := js.Stream(work, wakeRetireStream)
	if err != nil {
		return wakeRetireRequestError(work, "read ENVOY_NOTIFICATIONS", err)
	}
	if err := checkWakeRetireStream(stream.CachedInfo(), record); err != nil {
		return err
	}
	readOld := func() (*jetstream.ConsumerInfo, error) {
		consumer, err := stream.Consumer(work, name)
		if err != nil {
			return nil, wakeRetireRequestError(work, "read the fixed project wake consumer", err)
		}
		live := consumer.CachedInfo()
		if live.Stream != archive.Stream || live.Name != archive.Name || !live.Created.Equal(archive.Created) ||
			!reflect.DeepEqual(live.Config, archive.Config) {
			return nil, errors.New("the live consumer does not match --before: creation time or configuration differs")
		}
		return live, nil
	}
	live, err := readOld()
	if err != nil {
		return err
	}

	receipt, err := os.OpenFile(opts.receipt, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return errors.New("--receipt already exists")
	}
	if err != nil {
		return fmt.Errorf("create --receipt: %w", redact.File(err))
	}
	defer func() {
		if err := receipt.Close(); err != nil {
			result = errors.Join(result, fmt.Errorf("close --receipt: %w", redact.File(err)))
		}
	}()
	entry := wakeRetireReceipt{
		Project: record.Project, Stream: wakeRetireStream, StreamID: record.StreamID, Consumer: name,
		RecordGeneration: record.RecordGeneration, Boundary: record.Sequence, PreviousBoundary: record.Supersedes.BoundarySeq,
		Before: live,
	}
	appendReceipt := func(event string) error {
		entry.Event, entry.At = event, time.Now().UTC()
		if err := json.NewEncoder(receipt).Encode(entry); err != nil {
			return fmt.Errorf("write %s to --receipt: %w", event, redact.File(err))
		}
		if err := receipt.Sync(); err != nil {
			return fmt.Errorf("sync %s in --receipt: %w", event, redact.File(err))
		}
		return nil
	}
	if err := appendReceipt("prepared"); err != nil {
		return err
	}
	// Sync the new file's directory entry as well as its contents before deleting anything.
	dir, err := os.Open(filepath.Dir(opts.receipt))
	if err != nil {
		return fmt.Errorf("open the --receipt directory: %w", redact.File(err))
	}
	if err := errors.Join(dir.Sync(), dir.Close()); err != nil {
		return fmt.Errorf("sync the --receipt directory: %w", redact.File(err))
	}
	entry.Before = nil
	finish := func(event string, cause error) error {
		return errors.Join(cause, appendReceipt(event))
	}
	checkStream := func() error {
		info, err := stream.Info(work)
		if err != nil {
			return wakeRetireRequestError(work, "recheck ENVOY_NOTIFICATIONS", err)
		}
		return checkWakeRetireStream(info, record)
	}

	// JetStream deletes by name, not by creation time. Recheck the old consumer before sending
	// the one delete; do not run another retirement or restore while this command is active.
	if err := checkStream(); err != nil {
		return finish("not_deleted", err)
	}
	if _, err := readOld(); err != nil {
		return finish("not_deleted", err)
	}
	if err := work.Err(); err != nil {
		return finish("not_deleted", wakeRetireRequestError(work, "retirement canceled before delete", err))
	}
	if err := stream.DeleteConsumer(work, name); err != nil {
		return finish("delete_unconfirmed", wakeRetireRequestError(work, "delete the fixed project wake consumer", err))
	}
	event, replacement, err := verifyWakeRetirement(work, stream, &archive, record.RecordGeneration, record.Sequence+1)
	if err != nil {
		return finish(event, err)
	}
	if err := checkStream(); err != nil {
		return finish("deleted_stream_unverified", fmt.Errorf("retirement confirmed but the stream recheck failed: %w", err))
	}
	entry.Replacement = replacement
	return finish(event, nil)
}

func verifyWakeRetirement(ctx context.Context, stream jetstream.Stream, before *jetstream.ConsumerInfo,
	generation int64, start uint64) (string, *jetstream.ConsumerInfo, error) {
	after, err := stream.Consumer(ctx, before.Name)
	if errors.Is(err, jetstream.ErrConsumerNotFound) {
		return "deleted", nil, nil
	}
	if err != nil {
		return "delete_unconfirmed", nil, wakeRetireRequestError(ctx, "verify the fixed project wake consumer was retired", err)
	}
	info := after.CachedInfo()
	if info.Created.Equal(before.Created) {
		return "consumer_present", nil, errors.New("the old consumer is still present; no further delete was sent")
	}
	config := info.Config
	if info.Stream == before.Stream && info.Name == before.Name && config.Durable == before.Name &&
		config.FilterSubject == before.Config.FilterSubject && len(config.FilterSubjects) == 0 &&
		config.DeliverSubject == "" && config.AckPolicy == jetstream.AckExplicitPolicy &&
		config.DeliverPolicy == jetstream.DeliverByStartSequencePolicy && config.OptStartSeq == start &&
		config.Metadata[listenerwire.WakeRecordGenerationMetadata] == strconv.FormatInt(generation, 10) {
		return "deleted", info, nil
	}
	return "consumer_recreated", nil, errors.New("the fixed name belongs to an unverified replacement; no further delete was sent")
}

func checkWakeRetireStream(info *jetstream.StreamInfo, record listenerwire.WakeTrustRecord) error {
	if info.Config.Name != wakeRetireStream || record.StreamID == "" || consumernames.StreamIdentity(info) != record.StreamID {
		return errors.New("--record does not name the current stream identity")
	}
	if info.State.LastSeq < record.Supersedes.ObservedLastSeq {
		return errors.New("the current stream tail is below the rollback observation")
	}
	return nil
}

// Neither user-supplied URLs nor a server's error text are safe to print beside an admin credential.
func wakeRetireRequestError(ctx context.Context, action string, err error) error {
	if cause := context.Cause(ctx); cause != nil && errors.Is(err, context.Canceled) {
		err = cause
	}
	switch {
	case errors.Is(err, nats.ErrAuthorization), errors.Is(err, nats.ErrPermissionViolation):
		return fmt.Errorf("%s: NATS refused authorization", action)
	case errors.Is(err, nats.ErrNoServers):
		return fmt.Errorf("%s: no servers available", action)
	case errors.Is(err, jetstream.ErrConsumerNotFound):
		return fmt.Errorf("%s: consumer not found", action)
	case errors.Is(err, jetstream.ErrStreamNotFound):
		return fmt.Errorf("%s: stream not found", action)
	case errors.Is(err, context.Canceled):
		return fmt.Errorf("%s: canceled", action)
	default:
		return fmt.Errorf("%s: %w", action, redact.Class(err))
	}
}
