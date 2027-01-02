package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const ciLaneUsage = `usage: envoy-dispatch ci-lane status
       envoy-dispatch ci-lane suspend --generation N --id ID [--wait 2m]
       envoy-dispatch ci-lane activate --generation N --id ID --evidence FILE [--wait 2m]
       envoy-dispatch ci-lane serve --generation N
       envoy-dispatch ci-lane legacy
Records the CI lane's activations and suspensions (docs/site/src/content/docs/dispatch/server/ci-lane.md).
status prints every recorded control, newest first, which evidence serves, and the lane's state.
suspend and activate check the control against the record, publish it for the CI intake, which
alone applies it, and read back what the intake did with it. N is the latest generation plus one.
activate's FILE (- for standard input) is the operator's evidence record, JSON: the operator's own
attestation, from their infrastructure and Kubernetes reads, of every GitHub webhook receiver path
and its replicas. The command checks only its shape; it cannot check that it is true or complete.
serve switches CI evidence and stops the legacy CI reconcile, once the full backfill of generation N
has read the head of every open pull request and the newest merged commit of each open issue, and
only once a lane gap under that activation can clear: it refuses an activation published within 5
minutes of the migration that stores receipts before copies, one under which a listener stored a
copy before its receipt, and a receipt ledger that cannot prove a gap's receipt coverage.
Before serve, verify every Dispatch replica runs a release whose changelog says that the CI verify
loop goes on after ci-lane serve, and every listener has the suite-completeness guard and a running
repair reader. Update every listener to a release that may have ENVOY_CI_VERIFY on beside this
Dispatch, as ci-lane.md says, then turn it on where it is off: the loop that answers it runs in both
modes. Before a roll back to an older release, run legacy.
legacy restores the legacy readers and the CI reconcile without suspending copying or intake.
Opens DATABASE_URL, and for suspend, activate and serve NATS as the server does.
Exit codes: 0 applied or already applied with checks satisfied, 1 a failure before anything was published, 2 refused
before anything was published, 3 published and not applied, or not known to be applied.
`

const ciLaneWait = 2 * time.Minute

const ciLanePoll = 200 * time.Millisecond

func ciLane(ctx context.Context, args []string, env settingValues, out, errOut io.Writer) int {
	return runCILane(ctx, args, env, os.Stdin, out, errOut, ciLaneHooks{}, slog.Default())
}

func runCILane(ctx context.Context, args []string, env settingValues, stdin io.Reader, out, errOut io.Writer, hooks ciLaneHooks, natsLog *slog.Logger) int {
	if len(args) == 0 {
		fmt.Fprint(errOut, ciLaneUsage)
		return 2
	}
	switch args[0] {
	case "status":
		return ciLaneStatus(ctx, args[1:], env, out, errOut)
	case contracts.LaneSuspend, contracts.LaneActivate:
		return ciLaneControl(ctx, args[0], args[1:], env, stdin, out, errOut, hooks, natsLog)
	case "serve", "legacy":
		return ciLaneServing(ctx, args[0], args[1:], env, out, errOut)
	}
	fmt.Fprintf(errOut, "ci-lane: unknown subcommand %q\n%s", args[0], ciLaneUsage)
	return 2
}

func ciLaneServing(ctx context.Context, op string, args []string, env settingValues, out, errOut io.Writer) int {
	flags := flag.NewFlagSet("ci-lane "+op, flag.ContinueOnError)
	flags.SetOutput(errOut)
	var generation int64
	event := op == "serve"
	if event {
		flags.Int64Var(&generation, "generation", 0, "the active lane generation covered by the full backfill")
	}
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 || (event && generation < 1) {
		fmt.Fprint(errOut, ciLaneUsage)
		return 2
	}
	if event {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, ciLaneWait)
		defer cancel()
	}
	database, code := openCILaneDatabase(ctx, env, errOut)
	if database == nil {
		return code
	}
	defer database.Pool.Close()
	var receipts cievents.ReceiptStreams
	if event {
		envoyConfig, err := loadEnvoyConfig(env, config.LoadOptions{})
		if err != nil {
			fmt.Fprintf(errOut, "ci-lane %s: load NATS configuration: %v\n", op, err)
			return 1
		}
		natsClient, err := bus.Connect(envoyConfig.Envoy.NatsURLs, bus.WithEnvironment(env.lookup), bus.WithName("dispatch-ci-lane"))
		if err != nil {
			fmt.Fprintf(errOut, "ci-lane %s: connect NATS: %v\n", op, err)
			return 1
		}
		defer natsClient.Close()
		receipts = natsClient
	}
	err := cievents.ReadingReceipts(receipts).SetServing(ctx, database.Pool, generation, event, delivery.MergeWindowRefreshChannel, mergewindow.MergeWindowChannel)
	if err != nil {
		fmt.Fprintf(errOut, "ci-lane %s: %v\n", op, err)
		if errors.Is(err, cievents.ErrServingRefused) {
			return 2
		}
		return 1
	}
	writeServing(out, event, generation)
	return 0
}

func writeServing(out io.Writer, stored bool, generation int64) {
	if stored {
		fmt.Fprintf(out, "ci-lane: serving stored CI evidence from activation %d\n", generation)
		return
	}
	fmt.Fprintln(out, "ci-lane: serving legacy CI evidence")
}

type laneControlRow struct {
	generation int64
	op, id     string
	digest     string
}

func (r laneControlRow) String() string {
	return fmt.Sprintf("generation %d (%s, id %q, digest %s)", r.generation, r.op, r.id, r.digest)
}

func openCILaneDatabase(ctx context.Context, env settingValues, errOut io.Writer) (*store.Store, int) {
	databaseURL := strings.TrimSpace(env.get("DATABASE_URL"))
	if databaseURL == "" {
		fmt.Fprintln(errOut, "ci-lane: DATABASE_URL is required")
		return nil, 2
	}
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		fmt.Fprintf(errOut, "ci-lane: open database: %v\n", err)
		return nil, 1
	}
	return database, 0
}

func ciLaneStatus(ctx context.Context, args []string, env settingValues, out, errOut io.Writer) int {
	flags := flag.NewFlagSet("ci-lane status", flag.ContinueOnError)
	flags.SetOutput(errOut)
	flags.Usage = func() { fmt.Fprint(errOut, ciLaneUsage) }
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintf(errOut, "ci-lane status: unexpected argument %q\n", flags.Arg(0))
		return 2
	}
	database, code := openCILaneDatabase(ctx, env, errOut)
	if database == nil {
		return code
	}
	defer database.Pool.Close()
	rows, err := database.Pool.Query(ctx, `select generation, op, id, digest, recorded_at, stream_epoch, stream_seq
		from ci_lane_controls order by generation desc`)
	if err != nil {
		fmt.Fprintf(errOut, "ci-lane status: read ci_lane_controls: %v\n", err)
		return 1
	}
	defer rows.Close()
	state, newest := "not active", int64(0)
	for first := true; rows.Next(); first = false {
		var row laneControlRow
		var recordedAt time.Time
		var epoch, seq int64
		if err := rows.Scan(&row.generation, &row.op, &row.id, &row.digest, &recordedAt, &epoch, &seq); err != nil {
			fmt.Fprintf(errOut, "ci-lane status: read ci_lane_controls: %v\n", err)
			return 1
		}
		fmt.Fprintf(out, "generation=%d op=%s id=%q digest=%s recorded_at=%s stream_epoch=%d stream_seq=%d\n",
			row.generation, row.op, row.id, row.digest, recordedAt.UTC().Format(time.RFC3339Nano), epoch, seq)
		if !first {
			continue
		}
		newest = row.generation
		if row.op == contracts.LaneActivate {
			state = fmt.Sprintf("active since generation %d", row.generation)
		} else {
			state = fmt.Sprintf("suspended at generation %d", row.generation)
		}
	}
	if err := rows.Err(); err != nil {
		fmt.Fprintf(errOut, "ci-lane status: read ci_lane_controls: %v\n", err)
		return 1
	}
	stored, err := cievents.Serving(ctx, database.Pool)
	if err != nil {
		fmt.Fprintf(errOut, "ci-lane status: read which evidence serves: %v\n", err)
		return 1
	}
	writeServing(out, stored, newest)
	fmt.Fprintf(out, "ci-lane: %s\n", state)
	return 0
}

type laneReport struct {
	out, errOut io.Writer
	control     contracts.CILaneControl
	digest      string
}

func (r laneReport) done(code int, format string, args ...any) int {
	w := r.out
	if code != 0 {
		w = r.errOut
	}
	fmt.Fprintf(w, "ci-lane: %s generation %d id %q digest %s: %s\n",
		r.control.Op, r.control.Generation, r.control.ID, r.digest, fmt.Sprintf(format, args...))
	return code
}

func ciLaneControl(ctx context.Context, op string, args []string, env settingValues, stdin io.Reader, out, errOut io.Writer, hooks ciLaneHooks, natsLog *slog.Logger) int {
	flags := flag.NewFlagSet("ci-lane "+op, flag.ContinueOnError)
	flags.SetOutput(errOut)
	flags.Usage = func() {
		fmt.Fprint(errOut, ciLaneUsage)
		flags.PrintDefaults()
	}
	generation := flags.Int64("generation", 0, "the control's generation: the latest recorded generation plus one, 1 for the first")
	id := flags.String("id", "", "a fresh id for this control, which no recorded control holds")
	wait := flags.Duration("wait", ciLaneWait, "how long to wait for the CI intake to apply or park the control")
	var evidencePath *string
	if op == contracts.LaneActivate {
		evidencePath = flags.String("evidence", "", "the operator's evidence record, a JSON file, - for standard input: their attestation of every GitHub webhook receiver path and its replicas, which the command checks for shape only")
	}
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintf(errOut, "ci-lane %s: unexpected argument %q\n", op, flags.Arg(0))
		return 2
	}
	if *wait <= 0 {
		fmt.Fprintf(errOut, "ci-lane %s: --wait must be positive\n", op)
		return 2
	}
	control := contracts.CILaneControl{Op: op, Generation: *generation, ID: *id}
	if op == contracts.LaneActivate {
		if *evidencePath == "" {
			fmt.Fprintln(errOut, "ci-lane activate: give --evidence FILE, the operator's evidence record")
			return 2
		}
		evidence, err := readLaneEvidence(*evidencePath, stdin)
		if err != nil {
			fmt.Fprintf(errOut, "ci-lane activate: %v\n", err)
			return 2
		}
		control.Evidence = &evidence
	}
	digest, err := control.Digest()
	if err != nil {
		fmt.Fprintf(errOut, "ci-lane %s: %v\n", op, err)
		return 1
	}
	report := laneReport{out: out, errOut: errOut, control: control, digest: digest}
	if err := control.Validate(); err != nil {
		return report.done(2, "refused, nothing published: %v", err)
	}

	database, code := openCILaneDatabase(ctx, env, errOut)
	if database == nil {
		return code
	}
	defer database.Pool.Close()
	applied, refusal, err := checkLaneControl(ctx, database.Pool, control, digest)
	switch {
	case err != nil:
		fmt.Fprintf(errOut, "ci-lane %s: read ci_lane_controls: %v\n", op, err)
		return 1
	case applied:
		return report.done(0, "already applied, nothing published")
	case refusal != "":
		return report.done(2, "refused, nothing published: %s", refusal)
	}

	envoyConfig, err := loadEnvoyConfig(env, config.LoadOptions{})
	if err != nil {
		fmt.Fprintf(errOut, "ci-lane %s: load NATS configuration: %v\n", op, err)
		return 1
	}
	credential, err := subcommandBusCredential(env)
	if err != nil {
		fmt.Fprintf(errOut, "ci-lane %s: %v\n", op, err)
		return 1
	}
	natsClient, err := bus.Connect(envoyConfig.Envoy.NatsURLs, bus.WithEnvironment(env.lookup), credential, bus.WithName("dispatch-ci-lane"), bus.WithLogger(natsLog))
	if err != nil {
		fmt.Fprintf(errOut, "ci-lane %s: connect NATS: %v\n", op, err)
		return 1
	}
	defer natsClient.Close()
	stream, err := natsClient.NotificationStreamInfo(ctx)
	if err != nil {
		fmt.Fprintf(errOut, "ci-lane %s: read the notification stream: %v\n", op, err)
		return 1
	}
	envelope, err := contracts.GithubLaneControlEnvelope(control)
	if err != nil {
		fmt.Fprintf(errOut, "ci-lane %s: %v\n", op, err)
		return 1
	}
	hooks.runBeforePublish()
	ack, err := natsClient.PublishStoredAck(ctx, envelope.Topic, envelope, control.MessageID())
	if err != nil {
		return report.done(3, "the stream did not acknowledge the publish, which it may still hold; run ci-lane status, then this command again: %v", err)
	}
	return readBackLaneControl(ctx, database.Pool, report, stream.Epoch, ack.Sequence, *wait)
}

func readLaneEvidence(path string, stdin io.Reader) (contracts.LaneEvidence, error) {
	source := stdin
	if path != "-" {
		file, err := os.Open(path)
		if err != nil {
			return contracts.LaneEvidence{}, fmt.Errorf("read the evidence record: %w", err)
		}
		defer file.Close()
		source = file
	}
	decoder := json.NewDecoder(source)
	decoder.DisallowUnknownFields()
	var evidence contracts.LaneEvidence
	if err := decoder.Decode(&evidence); err != nil {
		return contracts.LaneEvidence{}, fmt.Errorf("read the evidence record %s: %w", path, err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return contracts.LaneEvidence{}, fmt.Errorf("read the evidence record %s: more than one JSON value", path)
	}
	return evidence, nil
}

const laneControlRows = `select generation, op, id, digest from ci_lane_controls
	where generation = $1 or id = $2 or generation = (select max(generation) from ci_lane_controls)
	order by generation desc`

func checkLaneControl(ctx context.Context, q store.Queryer, c contracts.CILaneControl, digest string) (applied bool, refusal string, err error) {
	rows, err := q.Query(ctx, laneControlRows, c.Generation, c.ID)
	if err != nil {
		return false, "", err
	}
	defer rows.Close()
	var latest, same, holder *laneControlRow
	for rows.Next() {
		var row laneControlRow
		if err := rows.Scan(&row.generation, &row.op, &row.id, &row.digest); err != nil {
			return false, "", err
		}
		if latest == nil {
			latest = &row
		}
		if row.generation == c.Generation {
			same = &row
		}
		if row.id == c.ID {
			holder = &row
		}
	}
	if err := rows.Err(); err != nil {
		return false, "", err
	}
	if same != nil {
		if same.digest == digest {
			return true, "", nil
		}
		return false, fmt.Sprintf("%s holds another request", same), nil
	}
	described := "no control is recorded"
	if latest == nil {
		latest = &laneControlRow{}
	} else {
		described = "the latest control is " + latest.String()
	}
	switch {
	case c.Generation != latest.generation+1:
		return false, fmt.Sprintf("%s, so the next is generation %d, not %d", described, latest.generation+1, c.Generation), nil
	case c.Op == contracts.LaneActivate && latest.op == contracts.LaneActivate:
		return false, fmt.Sprintf("the lane is active since %s: suspend it first", latest), nil
	case c.Op == contracts.LaneSuspend && latest.op != contracts.LaneActivate:
		return false, "the lane is not active: " + described, nil
	case holder != nil:
		return false, fmt.Sprintf("the id %q is held by %s", c.ID, holder), nil
	}
	return false, "", nil
}

func readBackLaneControl(ctx context.Context, q store.Queryer, report laneReport, epoch int64, seq uint64, wait time.Duration) int {
	c := report.control
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	var other *laneControlRow
	var readErr error
	for {
		var reason, text string
		err := q.QueryRow(ctx, `select reason, coalesce(error, '') from ci_event_parked
			where delivery = $1 and stream_epoch = $2 and stream_seq = $3`, c.MessageID(), epoch, int64(seq)).Scan(&reason, &text)
		switch {
		case err == nil:
			return report.done(3, "the CI intake parked it (reason %s): %s", reason, text)
		case !errors.Is(err, pgx.ErrNoRows) && ctx.Err() == nil:
			readErr = fmt.Errorf("read ci_event_parked: %w", err)
		}
		var row laneControlRow
		err = q.QueryRow(ctx, `select generation, op, id, digest from ci_lane_controls where generation = $1`, c.Generation).
			Scan(&row.generation, &row.op, &row.id, &row.digest)
		switch {
		case err == nil && row.digest == report.digest:
			return report.done(0, "applied")
		case err == nil:
			other = &row
		case !errors.Is(err, pgx.ErrNoRows) && ctx.Err() == nil:
			readErr = fmt.Errorf("read ci_lane_controls: %w", err)
		}
		if clock.Real().Sleep(ctx, ciLanePoll) == nil {
			continue
		}
		if other != nil {
			return report.done(3, "not applied: %s holds another request, and the CI intake has not parked this one within %s", other, wait)
		}
		if readErr != nil {
			return report.done(3, "unknown: within %s the record did not show it applied or parked, and it may still apply (last read error: %v); run ci-lane status, then this command again", wait, readErr)
		}
		return report.done(3, "unknown: within %s the CI intake neither applied nor parked it, and it may still apply; run ci-lane status, then this command again", wait)
	}
}
