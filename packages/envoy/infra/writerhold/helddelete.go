package writerhold

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/nats-io/nats.go"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/envoy/infra/internal/heldinputs"
	"github.com/sjawhar/envoy/infra/internal/heldpulumi"
	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/holdrecord"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

// CommandHeldDelete is `envoy-infra store held-delete`, by its name in the hold's table.
const CommandHeldDelete = "store held-delete"

// What the deployment's program and this command agree on: the topology Job, the key on its pod
// template, whose new value replaces the Job, and the run input with which alone an update of the
// program renders the committed key.
const (
	topologyJob         = "envoy-topology-apply"
	topologyJobType     = "kubernetes:batch/v1:Job"
	topologyJobKeyLabel = "envoy.theorem.dev/topology-job-key"
	heldDeleteRunInput  = "ENVOY_RUN_HELD_DELETE"
	heldDeleteKeyInput  = "held-delete-key"
)

const storeUsage = `usage: envoy-infra store held-delete --inputs F --program-dir D --stack S --applier-credentials C
       envoy-infra store held-delete --inputs F --apply-by-caller --stack S --commit C
                                     --preview F --preview-commit C
       envoy-infra store held-delete --list-inputs

Replaces ClickHouse's consumer clickhouse-notifications of ENVOY_NOTIFICATIONS where it differs from
its row in the topology table: only the topology Job makes that consumer, and it changes none in
place. The command deletes the consumer in a held-delete hold of its own and ends the hold. Then the
envoy-cluster/ apply that raises the key replaces the Job, which makes the consumer again.

It deletes only a consumer that differs from its row, and only where the Job will run again: the
run's key differs from the live Job's label ` + topologyJobKeyLabel + `, and a
preview with ` + heldDeleteRunInput + ` replaces or creates the Job. Otherwise it deletes nothing, says why
and goes on, with no hold where it needs none. Before the delete it sets a stream at interest
retention to limits, under which the delete removes no message, and prints the consumer's settings,
floors and pending counts.

Who makes the apply, exactly one of:
  --program-dir D     the command previews and applies the program itself, with the credentials file
                      of --applier-credentials for the program's census, then reads the consumer back
                      through the CronJob envoy-topology-check: a consumer that is missing or
                      differs from its row fails the run.
  --apply-by-caller   the command runs no Pulumi. It judges --preview, the output of the caller's
                      pulumi preview --json made at --preview-commit, which must be --commit, and
                      prints the apply it owes: OWED apply commit=C stack=S. The line ends with
                      ` + heldDeleteRunInput + `=1 where the consumer was deleted or was missing already; the
                      caller's apply must set it then, and must not where the line leaves it out.

--inputs names a file of the inputs, one name=value per line, among them ` + heldDeleteKeyInput + `, the run's
key, which only the file gives. --list-inputs prints their names.
--hold ID goes on in the hold that an interrupted run of this command left set, and ends it.
--reason R is what the hold records; the default names the command and its run.
The hold's flags, as envoy-infra hold takes them: --broker-url, --token-file, --verify-keys,
--signing-key-secret, --nats URL (repeatable), --probe-token-file, --kube-namespace, --statefulset
and --configmap.
Exit: 0 done, 1 a failure or a refusal, 2 UNKNOWN or a usage error.
`

// StoreCommand runs `envoy-infra store` with args, the words after "store", on d, and returns its
// exit code. Its one word is held-delete.
func StoreCommand(ctx context.Context, args []string, stdout, stderr io.Writer, d Deps) int {
	if len(args) == 0 || args[0] != "held-delete" {
		if len(args) > 0 && (args[0] == "-h" || args[0] == "-help" || args[0] == "--help") {
			fmt.Fprint(stderr, storeUsage)
			return 0
		}
		fmt.Fprintf(stderr, "envoy-infra store: the word is held-delete\n%s", storeUsage)
		return 2
	}
	const program = "envoy-infra " + CommandHeldDelete
	var o heldDeleteOptions
	inputs := o.register(flag.NewFlagSet(program, flag.ContinueOnError))
	if code := inputs.Parse(args[1:], args[0], storeUsage, stdout, stderr); code >= 0 {
		return code
	}
	if problems := o.problems(); len(problems) > 0 {
		fmt.Fprintf(stderr, "%s: %s\n%s", program, strings.Join(problems, "; "), storeUsage)
		return 2
	}
	if o.HubFlags.RefusedNATSURL(stderr, program) {
		return 1
	}
	return ExitCode(stderr, program, heldDelete(ctx, o, stdout, stderr, d))
}

type heldDeleteOptions struct {
	HubFlags
	form                   applyForm
	holdID, reason, key    string
	preview, previewCommit string
}

func (o *heldDeleteOptions) register(flags *flag.FlagSet) *heldinputs.Inputs {
	o.HubFlags.Register(flags)
	o.form.register(flags)
	flags.StringVar(&o.holdID, "hold", "", "the hold an interrupted run of this command left set")
	flags.StringVar(&o.reason, "reason", "", "why, as the hold records it")
	flags.StringVar(&o.preview, "preview", "", "with --apply-by-caller, the output of the caller's pulumi preview --json")
	flags.StringVar(&o.previewCommit, "preview-commit", "", "the full id of the commit that preview ran at")
	if mutant == "ANewFlag" {
		flags.String("stream-max-bytes", "", "")
	}
	inputs := heldinputs.New(flags)
	inputs.FileVar(&o.key, heldDeleteKeyInput)
	inputs.ArgvOnly(append(applyFormFlags(), "hold", "preview", "preview-commit")...)
	inputs.Required(heldDeleteKeyInput, "broker-url", "token-file", "verify-keys", "signing-key-secret", "probe-token-file")
	return inputs
}

var decimal = regexp.MustCompile(`^[0-9]+$`)

func (o *heldDeleteOptions) problems() []string {
	problems := append(o.form.problems(), o.HubFlags.Problems("")...)
	add := func(when bool, problem string) {
		if when {
			problems = append(problems, problem)
		}
	}
	add(!decimal.MatchString(o.key), heldDeleteKeyInput+" is not a decimal number (not echoed)")
	if o.form.byCaller {
		add(o.preview == "", "--preview is required with --"+applyByCallerFlag)
		add(o.previewCommit == "", "--preview-commit is required with --"+applyByCallerFlag+", since the preview names no commit")
		add(o.previewCommit != "" && o.previewCommit != o.form.commit, "--preview-commit is not --"+commitFlag+": the preview of another commit says nothing of this one's apply")
	} else {
		add(o.preview != "" || o.previewCommit != "", "--preview and --preview-commit are taken with --"+applyByCallerFlag+" alone")
	}
	slices.Sort(problems)
	return problems
}

// consumerState is how a run left ClickHouse's consumer.
type consumerState int

const (
	// consumerKept is on the hub as the run found it.
	consumerKept consumerState = iota
	consumerDeleted
	// consumerMissing was gone before the run, as after a run that was cut or a Job that failed.
	consumerMissing
)

type deleteRun struct {
	o       heldDeleteOptions
	records *holdrecord.Client
	op      *Operator
	readers CensusReaders
	// due says that the topology Job runs again after a delete, and why not where it is false.
	due            bool
	why            string
	state          consumerState
	stdout, stderr io.Writer
}

func heldDelete(ctx context.Context, o heldDeleteOptions, stdout, stderr io.Writer, d Deps) (err error) {
	if mutant == "DoesNothing" {
		return nil
	}
	if err := d.mayDelete(topology.Stream, topology.ClickHouseNotificationsDurable); err != nil {
		return err
	}
	o.reason = cmp.Or(o.reason, heldDeleteReason(o.key))
	raise := map[string]string{heldDeleteRunInput: "1"}
	runner, err := o.form.open(ctx, raise, stdout, stderr)
	if err != nil {
		return err
	}
	var preview interface {
		Change(typ, name string) (heldpulumi.Change, error)
	}
	var raising *heldpulumi.Plan
	if o.form.byCaller {
		file, err := heldpulumi.ReadPreview(o.preview)
		if err != nil {
			return fmt.Errorf("--preview: %w", err)
		}
		preview = file
	}
	r := &deleteRun{o: o, readers: d.Readers, stdout: stdout, stderr: stderr}
	if r.records, err = d.Records(ctx, o.HubFlags, true); err != nil {
		return err
	}
	if r.op, err = d.Operator(ctx, o.HubFlags); err != nil {
		return err
	}
	if r.op.Kube == nil {
		return unknownf(StepPreflight, nil, "%s has no Kubernetes client to read the topology Job with", CommandHeldDelete)
	}
	if err := r.holdStands(ctx); err != nil {
		return err
	}
	if !o.form.byCaller {
		if raising, err = runner.Preview(ctx); err != nil {
			return err
		}
		defer func() { err = errors.Join(err, raising.Close()) }()
		preview = raising
	}
	change, err := preview.Change(topologyJobType, topologyJob)
	if err != nil {
		return err
	}
	if err := r.decide(ctx, change); err != nil {
		return err
	}
	if mutant == "AppliesFirst" && !o.form.byCaller {
		if err := raising.Apply(ctx); err != nil {
			return err
		}
	}
	if err := r.delete(ctx); err != nil {
		return r.missing(err)
	}
	if o.form.byCaller {
		if r.state == consumerKept && mutant != "OwesTheRunInputAlways" {
			raise = nil
		}
		return o.form.printOwed(stdout, raise)
	}
	if err := r.apply(ctx, raising); err != nil {
		return r.missing(err)
	}
	if mutant == "SkipsTheReadBackWhereKept" && r.state == consumerKept {
		return nil
	}
	return r.op.readConsumerBack(ctx, o.Namespace, stdout)
}

func heldDeleteReason(key string) string {
	reason := "envoy-infra " + CommandHeldDelete + " to key " + key
	if run := os.Getenv("GITHUB_RUN_ID"); run != "" {
		reason += " in run " + run
	}
	return reason
}

// holdStands refuses a run with no --hold while any hold stands, since neither its delete nor the
// Job's connect after it is admitted then, and one with --hold unless the hold is this command's own
// and has not ended: the run ends the hold it is given.
func (r *deleteRun) holdStands(ctx context.Context) error {
	if r.o.holdID == "" {
		row, err := releasedRow(ctx, r.records)
		if err != nil && row.HoldID != "" && mutant != "NamesNoHold" {
			return fmt.Errorf("%w. Where an earlier run of this command left hold %s, run it again with --hold %s", err, row.HoldID, row.HoldID)
		}
		return err
	}
	d, _, err := r.records.Journal(ctx, r.o.holdID)
	switch {
	case err != nil:
		return err
	case d.Workflow != holdrecord.WorkflowHeldDelete:
		return refusef(StepPreflight, "hold %s is a %s hold, and %s goes on in a %s hold alone", r.o.holdID, d.Workflow, CommandHeldDelete, holdrecord.WorkflowHeldDelete)
	case holdEnded(d):
		return refusef(StepPreflight, "hold %s has ended: run this again with no --hold", r.o.holdID)
	}
	return nil
}

// decide sets whether a delete is due. The Job's run is the consumer's one maker, and only a change
// of its pod template starts one. A replace alone is no sign of a new key: the Job is replaced at each
// rollout of the auth service too, so a rerun that went by the preview would delete the consumer that
// the last run had made.
func (r *deleteRun) decide(ctx context.Context, change heldpulumi.Change) error {
	live, labelled := "", false
	job, err := r.op.Kube.BatchV1().Jobs(r.o.Namespace).Get(ctx, topologyJob, metav1.GetOptions{})
	switch {
	case err == nil:
		live, labelled = job.Spec.Template.Labels[topologyJobKeyLabel]
		if mutant == "ReadsThePodsLabel" {
			pods, _ := r.op.Kube.CoreV1().Pods(r.o.Namespace).List(ctx, metav1.ListOptions{LabelSelector: "job-name=" + topologyJob})
			for _, pod := range pods.Items {
				live, labelled = pod.Labels[topologyJobKeyLabel]
			}
		}
	case !apierrors.IsNotFound(err):
		return unknownf(StepPreflight, err, "get the topology Job %s/%s", r.o.Namespace, topologyJob)
	}
	switch {
	case mutant == "ReplaceAlone" && change == heldpulumi.Replaced, mutant == "KeyAlone" && live != r.o.key:
		r.due = true
	case labelled && live == r.o.key, mutant == "AbsentLabelIsAnyKey" && !labelled:
		r.why = "the live topology Job carries this run's key " + r.o.key + " already, so the key starts no run of it"
	case change != heldpulumi.Replaced && change != heldpulumi.Created:
		r.why = "the preview neither replaces nor creates the topology Job " + topologyJob + ", so nothing would make the consumer again"
	default:
		r.due = true
	}
	return nil
}

// delete deletes the consumer where that is due, in a hold that it ends whatever comes of it. With no
// --hold and nothing to delete it begins none.
func (r *deleteRun) delete(ctx context.Context) error {
	if r.o.holdID == "" {
		nc, err := r.op.Connect(ctx)
		if err != nil {
			return unknownf(StepPreflight, err, "connect to the hub as the operator")
		}
		reading, err := readClickHouseConsumer(ctx, nc)
		nc.Close()
		if err != nil {
			return unknownf(StepPreflight, err, "read the consumer")
		}
		if !r.deletes(reading) {
			return nil
		}
	}
	c := r.command()
	id, failed := r.o.holdID, error(nil)
	if done, err := r.doneIn(ctx, id); err != nil {
		return err
	} else if !done {
		if id, failed = RunHeld(ctx, r.records, r.op, c, r.stdout); id == "" {
			return failed
		}
	}
	w := &heldWord{o: streamsOptions{reason: r.o.reason}, records: r.records, op: r.op, stdout: r.stdout}
	return errors.Join(failed, w.endHold(ctx, r.readers.Stores, id, c, failed))
}

// doneIn reports whether the command is done in hold id, and takes its state from that entry.
func (r *deleteRun) doneIn(ctx context.Context, id string) (bool, error) {
	if id == "" || mutant == "ForgetsTheDoneEntry" {
		return false, nil
	}
	d, _, err := r.records.Journal(ctx, id)
	if err != nil {
		return false, err
	}
	done, ok := d.Latest(CommandHeldDelete, holdrecord.StateDone)
	if !ok {
		return false, nil
	}
	for state, name := range stateNames {
		if done.Outputs[stateOutput] == name {
			r.state = state
			return true, nil
		}
	}
	return false, unknownf(StepPreflight, nil, "hold %s's done %s records no state of the consumer", id, CommandHeldDelete)
}

const (
	stateOutput    = "consumer"
	consumerOutput = "consumer_info"
)

var stateNames = map[consumerState]string{consumerKept: "kept", consumerDeleted: "deleted", consumerMissing: "missing"}

// deletes takes the state of a consumer that is not to be deleted, prints why, and reports whether it
// is.
func (r *deleteRun) deletes(reading clickHouseReading) bool {
	consumer := topology.ClickHouseNotificationsDurable + " on " + topology.Stream
	switch {
	case reading.missing && mutant == "MissingIsKept":
		r.state = consumerKept
	case reading.missing && mutant == "MissingIsAnError":
		return true
	case reading.missing:
		r.state = consumerMissing
		fmt.Fprintf(r.stdout, "MISSING %s: owed to the topology Job, which makes it\n", consumer)
	case len(reading.differences) == 0 && mutant != "DeletesAMatchingConsumer":
		fmt.Fprintf(r.stdout, "KEPT %s: it matches its row\n", consumer)
	case !r.due:
		fmt.Fprintf(r.stdout, "KEPT %s, which differs from its row (%s): %s\n", consumer, strings.Join(reading.differences, "; "), r.why)
	default:
		return true
	}
	return false
}

func (r *deleteRun) command() HeldCommand {
	return HeldCommand{
		Workflow: holdrecord.WorkflowHeldDelete, Command: CommandHeldDelete,
		HoldID: r.o.holdID, Reason: r.o.reason,
		Inputs: map[string]string{heldDeleteKeyInput: r.o.key, "stream": topology.Stream, "consumer": topology.ClickHouseNotificationsDurable},
		Next:   func(string) string { return "the operation ends the hold" },
		Change: r.change,
	}
}

func consumerDeleteSubject(stream, consumer string) string {
	return "$JS.API.CONSUMER.DELETE." + stream + "." + consumer
}

// change reads the consumer again under the hold, where no other client can change it.
func (r *deleteRun) change(ctx context.Context, nc *nats.Conn, _ string) (map[string]Change, map[string]string, error) {
	var left []string
	stopped := func(err error) (map[string]Change, map[string]string, error) {
		if len(left) > 0 {
			err = &Left{What: strings.Join(left, "; "), Err: err}
		}
		return nil, nil, err
	}
	const stream, consumer = topology.Stream, topology.ClickHouseNotificationsDurable
	switched, err := false, error(nil)
	if mutant != "NoRetentionRead" {
		switched, err = streams.LimitsRetention(ctx, nc)
	}
	if switched {
		left = append(left, stream+" set from interest to limits retention")
		fmt.Fprintf(r.stderr, "%s was at interest retention, and is set to its row's limits: a session listener switches it where ENVOY_NOTIFICATIONS_RETENTION (notificationsRetention) says interest, so unset that\n", stream)
	}
	if err != nil {
		var refused *reconcile.APIError
		var unanswered *reconcile.UnansweredWrite
		if !switched {
			if errors.As(err, &refused) && !errors.As(err, &unanswered) {
				return stopped(refusef(StepPreflight, "%v: the delete of a consumer at interest retention deletes messages too, so %s is not deleted", err, consumer))
			}
			left = append(left, stream+"'s retention may have changed")
		}
		return stopped(unknownf(StepPreflight, err, "%s's retention, so %s is not deleted", stream, consumer))
	}
	reading, err := readClickHouseConsumer(ctx, nc)
	if err != nil {
		return stopped(unknownf(StepPreflight, err, "read the consumer"))
	}
	// A stated change of the stream keeps a stop after this one from recording that nothing changed.
	changes := map[string]Change{}
	if switched {
		changes[stream] = Change{Kind: ChangeKept}
	}
	if !r.deletes(reading) {
		return changes, map[string]string{stateOutput: stateNames[r.state]}, nil
	}
	if mutant == "ReportsAfterTheDelete" {
		_ = streams.Request(ctx, nc, consumerDeleteSubject(stream, consumer), nil, nil)
	}
	info, err := r.report(ctx, nc, reading)
	if err != nil {
		return stopped(err)
	}
	if err := streams.Request(ctx, nc, consumerDeleteSubject(stream, consumer), nil, nil); err != nil {
		if refused := nc.LastError(); refused != nil {
			err = fmt.Errorf("%w (%v)", err, refused)
		}
		left = append(left, consumer+"'s delete was sent, and may have landed")
		return stopped(unknownf(StepPostcheck, err, "delete %s of %s", consumer, stream))
	}
	r.state = consumerDeleted
	changes[stream] = Change{Kind: ChangeKept}
	fmt.Fprintf(r.stdout, "DELETED %s on %s\n", consumer, stream)
	return changes, map[string]string{stateOutput: stateNames[r.state], consumerOutput: info}, nil
}

// report prints what the consumer's reader loses with it, and answers that as the hold records it. A
// report that is not written stops the delete.
func (r *deleteRun) report(ctx context.Context, nc *nats.Conn, reading clickHouseReading) (string, error) {
	const stream, consumer = topology.Stream, topology.ClickHouseNotificationsDurable
	var info struct {
		Config         json.RawMessage   `json:"config"`
		Delivered      nats.SequenceInfo `json:"delivered"`
		AckFloor       nats.SequenceInfo `json:"ack_floor"`
		NumAckPending  int               `json:"num_ack_pending"`
		NumRedelivered int               `json:"num_redelivered"`
		NumPending     uint64            `json:"num_pending"`
	}
	if err := streams.Request(ctx, nc, "$JS.API.CONSUMER.INFO."+stream+"."+consumer, nil, &info); err != nil {
		return "", unknownf(StepPreflight, err, "read what %s has delivered", consumer)
	}
	text, err := json.Marshal(info)
	if err != nil {
		return "", err
	}
	if _, err := fmt.Fprintf(r.stdout, "BEFORE the delete, %s on %s, which differs from its row (%s): delivered to stream sequence %d, acknowledged to %d, %d waiting for an acknowledgement, %d not delivered yet; %s\n",
		consumer, stream, strings.Join(reading.differences, "; "), info.Delivered.Stream, info.AckFloor.Stream, info.NumAckPending, info.NumPending, text); err != nil {
		return "", fmt.Errorf("print the consumer before its delete: %w", err)
	}
	return string(text), nil
}

// apply applies the preview that raises the key where the consumer is to be made again. A raised key
// where it was kept would start a run that changes nothing, and leave no later run due, so then apply
// makes the program's update with the key it last rendered. The program reads an empty run input as
// none, so one in the command's own environment does not reach it.
func (r *deleteRun) apply(ctx context.Context, raising *heldpulumi.Plan) error {
	if r.state != consumerKept && mutant != "AppliesWithoutTheRunInput" {
		return raising.Apply(ctx)
	}
	runner, err := r.o.form.open(ctx, map[bool]map[string]string{false: {heldDeleteRunInput: ""}}[mutant == "InheritsTheRunInput"], r.stdout, r.stderr)
	if err != nil {
		return err
	}
	plan, err := runner.Preview(ctx)
	if err != nil {
		return err
	}
	return errors.Join(plan.Apply(ctx), plan.Close())
}

// missing is err, which ended the run, with what it leaves owed.
func (r *deleteRun) missing(err error) error {
	if r.state == consumerKept {
		return err
	}
	return fmt.Errorf("%s is missing from %s until the topology Job runs again, so run this command again: %w", topology.ClickHouseNotificationsDurable, topology.Stream, err)
}

// clickHouseReading is ClickHouse's consumer on the hub against its row.
type clickHouseReading struct {
	missing     bool
	differences []string
}

func readClickHouseConsumer(ctx context.Context, conn reconcile.Requester) (clickHouseReading, error) {
	rows := topology.Declared()
	at := slices.IndexFunc(rows, func(row topology.Store) bool { return row.Name() == topology.Stream })
	if at < 0 {
		return clickHouseReading{}, errors.New("the topology table declares no " + topology.Stream)
	}
	row := rows[at]
	row.Consumers = slices.DeleteFunc(slices.Clone(row.Consumers), func(c topology.Consumer) bool {
		return c.Config.Durable != topology.ClickHouseNotificationsDurable
	})
	if len(row.Consumers) != 1 {
		return clickHouseReading{}, errors.New("the topology table declares no " + topology.ClickHouseNotificationsDurable)
	}
	differences, err := reconcile.Check(ctx, conn, []topology.Store{row})
	if err != nil {
		return clickHouseReading{}, err
	}
	var reading clickHouseReading
	for _, difference := range differences {
		switch {
		case difference.Consumer == "" && difference.Field == "":
			return clickHouseReading{}, errors.New(difference.String())
		case difference.Consumer == "":
		case difference.Field == "":
			reading.missing = true
		default:
			reading.differences = append(reading.differences, difference.Field+" is "+difference.Deployed+", declared "+difference.Declared)
		}
	}
	return reading, nil
}
