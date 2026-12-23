//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ciLaneUsage is what `envoy-dispatch ci-lane` prints on a usage error.
const ciLaneUsage = `usage: envoy-dispatch ci-lane status
       envoy-dispatch ci-lane suspend --generation N --id ID [--wait 2m]
       envoy-dispatch ci-lane activate --generation N --id ID --evidence FILE [--wait 2m]
       envoy-dispatch ci-lane serve --generation N
       envoy-dispatch ci-lane legacy
Records the CI lane's activations and suspensions (docs/site/src/content/docs/dispatch/server/ci-lane.md).
status prints every recorded control, newest first, and the lane's state.
suspend and activate check the control against the record, publish it for the CI intake, which
alone applies it, and read back what the intake did with it. N is the latest generation plus one.
activate's FILE (- for standard input) is the operator's evidence record, JSON: the operator's own
attestation, from their infrastructure and Kubernetes reads, of every GitHub webhook receiver path
and its replicas. The command checks only its shape; it cannot check that it is true or complete.
serve switches CI evidence and disables legacy CI polling after the full backfill of generation N.
Before serve, verify every Dispatch replica supports this command, and every listener has the
suite-completeness guard, a running repair reader, and ENVOY_CI_VERIFY off.
legacy restores the legacy readers and polling without suspending copying or intake.
Opens DATABASE_URL, and for suspend and activate NATS as the server does.
Exit codes: 0 applied (or already applied), 1 a failure before anything was published, 2 refused
before anything was published, 3 published and not applied, or not known to be applied.
`

// ciLaneWait is how long suspend and activate wait, by default, for the CI intake to apply or park
// the control they published.
const ciLaneWait = 2 * time.Minute

// ciLanePoll is how often the read-back reads the record while it waits.
const ciLanePoll = 200 * time.Millisecond

// ciLane is `envoy-dispatch ci-lane`, an operator's command the server never runs: it records the
// CI lane's activations and suspensions (INFRA-7179 spec v25). It publishes a control
// (contracts.CILaneControl) on the lane control subject; the CI intake alone applies it
// (cievents.LaneControlHandler), and the command reads ci_lane_controls and ci_event_parked to tell
// what the intake did. It calls neither GitHub nor Kubernetes.
func ciLane(ctx context.Context, args []string, env settingValues, out, errOut io.Writer) int {
	return runCILane(ctx, args, env, os.Stdin, out, errOut, nil)
}

// runCILane is ciLane reading activate's `--evidence -` from stdin. beforePublish, where it is set,
// runs after the check and before the publish: a test's hook, nil in every deployed run.
func runCILane(ctx context.Context, args []string, env settingValues, stdin io.Reader, out, errOut io.Writer, beforePublish func()) int {
	if len(args) == 0 {
		fmt.Fprint(errOut, ciLaneUsage)
		return 2
	}
	switch args[0] {
	case "status":
		return ciLaneStatus(ctx, args[1:], env, out, errOut)
	case contracts.LaneSuspend, contracts.LaneActivate:
		return ciLaneControl(ctx, args[0], args[1:], env, stdin, out, errOut, beforePublish)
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
	database, code := openCILaneDatabase(ctx, env, errOut)
	if database == nil {
		return code
	}
	defer database.Pool.Close()
	err := cievents.SetServing(ctx, database.Pool, generation, event, delivery.MergeWindowRefreshChannel, mergewindow.MergeWindowChannel)
	if err != nil {
		fmt.Fprintf(errOut, "ci-lane %s: %v\n", op, err)
		if errors.Is(err, cievents.ErrServingRefused) {
			return 2
		}
		return 1
	}
	if event {
		fmt.Fprintf(out, "ci-lane: serving stored CI evidence from activation %d\n", generation)
	} else {
		fmt.Fprintln(out, "ci-lane: serving legacy CI evidence")
	}
	return 0
}

// laneControlRow is one ci_lane_controls row as the command reads it.
type laneControlRow struct {
	generation int64
	op, id     string
	digest     string
}

func (r laneControlRow) String() string {
	return fmt.Sprintf("generation %d (%s, id %q, digest %s)", r.generation, r.op, r.id, r.digest)
}

// openCILaneDatabase opens DATABASE_URL, and answers the exit code of a failure: 2 where it is not
// set, 1 where it does not open. The caller closes the pool.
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

// ciLaneStatus is `ci-lane status`: one line for each ci_lane_controls row, newest first, then the
// lane's state, `ci-lane: not active` where no control is recorded, `ci-lane: active since
// generation N` where the latest is an activation, and `ci-lane: suspended at generation N` where
// it is a suspension.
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
	state := "not active"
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
	fmt.Fprintf(out, "ci-lane: %s\n", state)
	return 0
}

// laneReport writes the one line of a suspend or activate run: the op, the generation, the id, the
// digest and the outcome, on out for exit 0 and on errOut otherwise.
type laneReport struct {
	out, errOut io.Writer
	control     contracts.CILaneControl
	digest      string
}

// done writes the line with the outcome format names and answers code.
func (r laneReport) done(code int, format string, args ...any) int {
	w := r.out
	if code != 0 {
		w = r.errOut
	}
	fmt.Fprintf(w, "ci-lane: %s generation %d id %q digest %s: %s\n",
		r.control.Op, r.control.Generation, r.control.ID, r.digest, fmt.Sprintf(format, args...))
	return code
}

// ciLaneControl is `ci-lane suspend` and `ci-lane activate` (op). In order, it builds the control
// and refuses one the contract refuses (contracts.CILaneControl.Validate); checks it against
// ci_lane_controls (checkLaneControl), succeeding at once where the same request is applied and
// refusing one the lane does not take next; publishes it on contracts.CILaneControlSubject under its
// message id; and reads back what the CI intake did with it (readBackLaneControl). It exits 2 on
// every refusal before the publish, and 3 on a publish the stream did not acknowledge or a control
// the read-back does not find applied.
func ciLaneControl(ctx context.Context, op string, args []string, env settingValues, stdin io.Reader, out, errOut io.Writer, beforePublish func()) int {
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
	natsClient, err := bus.Connect(envoyConfig.Envoy.NatsURLs, bus.WithEnvironment(env.lookup), bus.WithName("dispatch-ci-lane"))
	if err != nil {
		fmt.Fprintf(errOut, "ci-lane %s: connect NATS: %v\n", op, err)
		return 1
	}
	defer natsClient.Close()
	// The stream's epoch, read before the publish, with the acknowledgement's sequence names the
	// stored copy whose parked row the read-back looks for.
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
	if beforePublish != nil {
		beforePublish()
	}
	ack, err := natsClient.PublishStoredAck(ctx, envelope.Topic, envelope, control.MessageID())
	if err != nil {
		return report.done(3, "the stream did not acknowledge the publish, which it may still hold; run ci-lane status, then this command again: %v", err)
	}
	return readBackLaneControl(ctx, database.Pool, report, stream.Epoch, ack.Sequence, *wait)
}

// readLaneEvidence reads the evidence record at path, standard input for "-": one JSON object of
// contracts.LaneEvidence, with no field it does not name and nothing after it.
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

// laneControlRows reads, in one statement, the rows the check weighs: the row of generation $1, the
// row holding id $2, and the latest row.
const laneControlRows = `select generation, op, id, digest from ci_lane_controls
	where generation = $1 or id = $2 or generation = (select max(generation) from ci_lane_controls)
	order by generation desc`

// checkLaneControl checks c, of digest, against ci_lane_controls before it is published, as the CI
// intake will apply it (cievents.LaneControlHandler). It answers applied where a row of c's
// generation holds c's digest: the same request is applied, and nothing is to be published. It
// answers a refusal where a row of c's generation holds another digest; where the latest row is not
// c's generation less one (no row for generation 1); where c's op does not follow the latest (an
// activation after no row or a suspension, a suspension after an activation); and where another row
// holds c's id.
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

// readBackLaneControl waits, up to wait, for the CI intake's verdict on the control report names,
// published as the copy at seq of the stream's epoch. It reads only the record: the CI cursor
// passing the copy is no verdict.
//
//   - A ci_event_parked row of that copy (its delivery the control's message id) exits 3, with its
//     reason and error text: the intake refused it.
//   - A row of the control's generation holding its digest exits 0: it is applied.
//   - A row of the generation holding another digest means the control can never apply; the
//     read-back still waits for the parked row, which says why, and exits 3 naming the row where
//     the wait ends first.
//   - The wait ending with neither exits 3: the outcome is unknown, and the control may still apply.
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
		timer := time.NewTimer(ciLanePoll)
		select {
		case <-timer.C:
			continue
		case <-ctx.Done():
			timer.Stop()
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
