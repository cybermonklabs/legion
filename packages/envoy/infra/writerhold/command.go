package writerhold

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nuid"

	"github.com/sjawhar/envoy/infra/internal/flagerr"
	"github.com/sjawhar/envoy/infra/seed"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/natsgrant"
)

// SigningKeySecret is the Secret Manager secret that holds the private half of the operator's hold
// signing key, which the operator's Google service account alone can read.
const SigningKeySecret = "operator-only-envoy-hold-signing"

// The words of `envoy-infra hold`.
const (
	actionStatus      = "status"
	actionPrepare     = "prepare"
	actionSet         = "set"
	actionAbort       = "abort"
	actionRelease     = "release"
	actionRestore     = "restore"
	actionProve       = "prove"
	actionKeygen      = "keygen"
	actionBrokerCheck = "broker-check"
)

const usage = `usage: envoy-infra hold status|prepare|set|abort|release|restore|prove|keygen|broker-check [options]

  status   --broker-url U --token-file F --verify-keys K [--hold ID]
  prepare  --workflow W --reason R   (and the writer's options below)
  set      (--hold ID | --workflow W) --reason R (and the serving broker below)
           [--restored T=D]... [--snapshot T=S]...
  abort    --hold ID --reason R --nats URL... [--missing-store S]...
  release  --hold ID --reason R --nats URL...
  restore  [--bootstrap | --hold ID] --reason R
  prove    --hold ID --restored T=D...
  keygen   --signing-key-secret projects/P/secrets/` + SigningKeySecret + `
  broker-check  (the serving broker below): its read alone, which writes nothing and sends the
                secrets broker no request

  keygen records the key's public half as the secret's annotation envoy-hold-public-key, then adds
  the key as version 1. Where version 1 is already the recorded half's key it writes nothing and
  exits 0; where it is another key, or no half is recorded, it writes nothing and exits 1. It asks
  again every 15 seconds, for at most 10 minutes, while the store does not admit its identity.

  Every command but keygen and broker-check: --broker-url U (the secrets broker), --token-file F
  (the operator's ServiceAccount token for the broker's NATS audience), --verify-keys K
  (BROKER_NATS_HOLD_SIGNING_KEYS).
  Every command that writes the hold: --signing-key-secret projects/P/secrets/` + SigningKeySecret + `.
  Every command that reaches the hub: --nats URL..., and the hub's Kubernetes objects through
  --kube-namespace (envoy), --statefulset (envoy-nats) and --configmap (envoy-nats-config), with
  the in-cluster or KUBECONFIG configuration.
  prepare's stdout is the hold id alone.
  release first compares the hub's stores with the table, and refuses while one is missing that was
  there when the hold was set. After that refusal, abort ends the hold without the missing stores
  when --missing-store names exactly those, one flag for each.
  set and broker-check: the serving broker, --broker-cluster C --broker-namespace N
  --broker-deployment D, and --broker-digest sha256:H, the digest its build was checked at: a
  release whose auth service admits CONNECT user hold-probe with the operator's token. Every
  running pod of that Deployment (each whose ReplicaSet it owns) must run H in every container,
  read through the operator's in-cluster client alone, and only when C is the cluster the
  operator's Job runs in (the GKE metadata server's cluster-name); set reads it last before its
  intent.

Exit codes: 0 done; 1 refused, naming what; 2 a usage error, or UNKNOWN: a reading that is not
whole, which is never a pass.
`

// options are a run's flags.
type options struct {
	HubFlags
	action                   string
	holdID, workflow, reason string
	bootstrap                bool
	restored, snapshots      flagerr.StringList
	missingStores            flagerr.StringList
	broker                   BrokerSelection
}

// KeyStore is the Secret Manager store of the operator's hold signing key: keygen writes its first
// version and records the public half beside it, and every command that writes the hold reads the
// version it serves. seed.AnnotatedStore is one, and says what each method answers.
type KeyStore interface {
	Put(ctx context.Context, name string, value []byte) (version string, err error)
	Current(ctx context.Context, name string) (version string, value []byte, err error)
	First(ctx context.Context, name string) (value []byte, err error)
	Annotations(ctx context.Context, name string) (seed.Annotations, error)
	SetAnnotations(ctx context.Context, name string, a seed.Annotations) error
}

// Command runs `envoy-infra hold` with args, the words after "hold", on d, and returns its exit
// code. A real run's d is RealDeps(); d.Readers are the census's alone.
func Command(ctx context.Context, args []string, stdout, stderr io.Writer, d Deps) int {
	actions := []string{actionStatus, actionPrepare, actionSet, actionAbort, actionRelease, actionRestore, actionProve, actionKeygen, actionBrokerCheck}
	if len(args) == 0 || !slices.Contains(actions, args[0]) {
		fmt.Fprint(stderr, usage)
		if len(args) > 0 && (args[0] == "-h" || args[0] == "-help" || args[0] == "--help") {
			return 0
		}
		return 2
	}
	o, code := parse(args, stderr)
	if code >= 0 {
		return code
	}
	if o.HubFlags.RefusedNATSURL(stderr, "envoy-infra hold "+o.action) {
		return 1
	}
	err := dispatch(ctx, o, stdout, stderr, d)
	return ExitCode(stderr, "envoy-infra hold "+o.action, err)
}

// parse reads args into options, or answers the exit code of a usage error (or of --help).
func parse(args []string, stderr io.Writer) (options, int) {
	o := options{action: args[0]}
	flags := flag.NewFlagSet("envoy-infra hold "+o.action, flag.ContinueOnError)
	o.HubFlags.Register(flags)
	flags.StringVar(&o.holdID, "hold", "", "the hold's id")
	flags.StringVar(&o.workflow, "workflow", "", "the hold's workflow")
	flags.StringVar(&o.reason, "reason", "", "why, as the hold row records it")
	flags.BoolVar(&o.bootstrap, "bootstrap", false, "write the first row, released at gen 1")
	flags.Var(&o.restored, "restored", "a restored target and its disk or volume, <target>=<disk>")
	flags.Var(&o.snapshots, "snapshot", "a restored target and its snapshot, <target>=<snapshot>")
	flags.Var(&o.missingStores, missingStoreFlag, "for abort: a store of the table that the hub lacks and the hold ends without; repeat")
	o.broker.register(flags)
	if code := flagerr.Parse(flags, args[1:], "hold", usage, stderr); code >= 0 {
		return o, code
	}
	if problem := o.usageProblem(); problem != "" {
		fmt.Fprintf(stderr, "envoy-infra hold %s: %s\n%s", o.action, problem, usage)
		return o, 2
	}
	return o, -1
}

// usageProblem is what the flags of a run lack or misuse for its action, or "".
func (o options) usageProblem() string {
	need := func(flagName, value string) string {
		if value == "" {
			return "--" + flagName + " is required"
		}
		return ""
	}
	var problems []string
	add := func(p string) {
		if p != "" {
			problems = append(problems, p)
		}
	}
	if o.action != actionAbort && len(o.missingStores) > 0 {
		add("--" + missingStoreFlag + " is not taken: only abort ends a hold without a store")
	}
	if o.action == actionKeygen {
		add(need("signing-key-secret", o.KeySecret))
		return strings.Join(problems, "; ")
	}
	if o.action == actionBrokerCheck {
		problems = append(problems, o.broker.problems()...)
		if o.holdID != "" {
			add("--hold is not taken: broker-check reads the serving broker outside any hold, and writes nothing")
		}
		return strings.Join(problems, "; ")
	}
	add(need("broker-url", o.BrokerURL))
	add(need("token-file", o.TokenFile))
	add(need("verify-keys", o.VerifyKeys))
	writes := o.action != actionStatus
	if writes {
		add(need("signing-key-secret", o.KeySecret))
		add(need("reason", reasonFor(o)))
	}
	switch o.action {
	case actionPrepare:
		add(need("workflow", o.workflow))
		if o.holdID != "" {
			add("--hold is not taken: prepare makes the hold's id")
		}
	case actionSet:
		if o.holdID == "" && o.workflow == "" {
			add("--hold, for a prepared hold, or --workflow, for a hold with no prepare step, is required")
		}
		if o.holdID != "" && o.workflow != "" {
			add("--hold and --workflow are not taken together: a prepared hold's workflow is in its record")
		}
		problems = append(problems, o.HubFlags.Problems()...)
		problems = append(problems, o.broker.problems()...)
	case actionAbort, actionRelease:
		add(need("hold", o.holdID))
		// Each removes the barrier key on an operator connection before its row move
		// (removeBarriers); with no URL nats.go would dial its own default with the operator's token.
		if len(o.NATS) == 0 {
			add("--nats is required: the hub's client URLs")
		}
	case actionRestore:
		if o.bootstrap && o.holdID != "" {
			add("--bootstrap and --hold are exclusive: --bootstrap writes the first row into an empty log")
		}
	case actionProve:
		add(need("hold", o.holdID))
		if len(o.restored) == 0 {
			add("--restored is required: a prove names each target it proves")
		}
		problems = append(problems, o.HubFlags.Problems()...)
	}
	slices.Sort(problems)
	problems = slices.Compact(problems)
	if o.workflow != "" && !slices.Contains(workflows(), o.workflow) {
		add(fmt.Sprintf("--workflow %q is not one of %s", o.workflow, strings.Join(workflows(), ", ")))
	}
	for _, store := range o.missingStores {
		if !slices.Contains(tableStores(), store) {
			add(fmt.Sprintf("--%s %q is no store of the table", missingStoreFlag, store))
		}
	}
	for _, pair := range append(append([]string{}, o.restored...), o.snapshots...) {
		if target, value, ok := strings.Cut(pair, "="); !ok || target == "" || value == "" {
			add(fmt.Sprintf("%q is not <target>=<value>", pair))
		}
	}
	return strings.Join(problems, "; ")
}

// reasonFor is the run's reason; prove takes none of its own, since its entry carries its disks.
func reasonFor(o options) string {
	if o.action == actionProve {
		return "prove"
	}
	return o.reason
}

// workflows are the hold's workflows, as holdrecord's table names them.
func workflows() []string {
	return []string{
		string(holdrecord.WorkflowCutover), string(holdrecord.WorkflowRollback), string(holdrecord.WorkflowSelectionRecovery),
		string(holdrecord.WorkflowBucketsRecreate), string(holdrecord.WorkflowBucketsRestore), string(holdrecord.WorkflowStreamsUpdate),
		string(holdrecord.WorkflowHubRestore), string(holdrecord.WorkflowStreamsCensus),
	}
}

func dispatch(ctx context.Context, o options, stdout, stderr io.Writer, d Deps) error {
	if o.action == actionKeygen {
		store, err := d.keyStore(ctx)
		if err != nil {
			return err
		}
		return keygen(ctx, store, o.KeySecret, stdout, stderr)
	}
	// broker-check opens neither the broker's hold routes nor the hub: it is the serving broker's
	// read alone, the same one set's preflight makes.
	if o.action == actionBrokerCheck {
		reading, err := d.servingBroker(ctx, o.broker)
		if err != nil {
			return err
		}
		printBrokerReading(stdout, reading)
		return nil
	}
	records, err := d.Records(ctx, o.HubFlags, o.action != actionStatus)
	if err != nil {
		return err
	}
	// Every word but status and restore reaches the hub too.
	var op *Operator
	if o.action != actionStatus && o.action != actionRestore {
		if op, err = d.Operator(ctx, o.HubFlags); err != nil {
			return err
		}
	}
	switch o.action {
	case actionStatus:
		return status(ctx, records, o.holdID, stdout)
	case actionRestore:
		return restore(ctx, records, o, stdout)
	case actionPrepare:
		return prepare(ctx, records, op, o, stdout)
	case actionAbort:
		return abort(ctx, records, op, o, stdout)
	case actionRelease:
		return release(ctx, records, op, o, stdout)
	case actionSet:
		return set(ctx, records, op, o, d.servingBroker, stdout)
	case actionProve:
		return prove(ctx, records, op, o, stdout)
	}
	return fmt.Errorf("no action %q", o.action)
}

// status prints the verified row and optional journal without writing.
// A typed no_row read is UNKNOWN and preserves the route error as its cause.
func status(ctx context.Context, records *holdrecord.Client, holdID string, stdout io.Writer) error {
	row, err := records.Row(ctx)
	if err != nil {
		var refused *holdrecord.RouteError
		if errors.As(err, &refused) && refused.Code == "no_row" {
			return unknownf("row read", err, "the broker returned no authoritative hold row")
		}
		return err
	}
	fmt.Fprintf(stdout, "row: gen %d, phase %s, hold %q, signed at %s\n", row.Gen, row.Phase, row.HoldID, row.SignedAt.Format(time.RFC3339Nano))
	if holdID == "" {
		holdID = row.HoldID
	}
	if holdID == "" {
		return nil
	}
	d, gen, err := records.Journal(ctx, holdID)
	if err != nil {
		return err
	}
	printJournal(stdout, holdID, d, gen)
	return nil
}

// printJournal prints a hold's journal: its workflow, completion and each entry.
func printJournal(stdout io.Writer, holdID string, d holdrecord.Done, gen uint64) {
	fmt.Fprintf(stdout, "hold %s: workflow %s, record gen %d, complete %t, hold_gen %d\n", holdID, d.Workflow, gen, d.Complete, d.HoldGen)
	for i, op := range d.Ops {
		fmt.Fprintf(stdout, "  %d. %s %s%s%s\n", i+1, op.Command, op.State, mapLine(" inputs", op.Inputs), mapLine(" outputs", op.Outputs))
	}
}

func mapLine(label string, m map[string]string) string {
	if len(m) == 0 {
		return ""
	}
	keys := sortedKeys(m)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = k + "=" + m[k]
	}
	return label + " " + strings.Join(parts, " ")
}

// restore writes a lost hold row back through POST /v1/nats-hold/restore, at the log's next gen,
// which the route names (restoreAt). --bootstrap writes the first row, gen 1 released
// (holdrecord.Client.Bootstrap), and only into an empty log; a log with entries is refused, naming
// its next gen and `hold restore`. Otherwise it sends released first, and held only when the route
// refuses released with 400 bad_transition: the route's signed row log decides, not the journal.
// The route refuses released after a held entry of a hold that has not ended, a row lost mid-hold,
// so the row comes back held with its hold id and the hold goes on closed. After any other entry
// (released, or prepare: a row lost in prepare, before hold set's move or after an abort from
// prepare) the route stores released, with the hold's id when --hold names a hold that has not
// ended (a hold with no journal, lost in prepare before its journal was written, has not), so
// `hold abort` can end it (the table admits abort on a released row whose journal shows prepare,
// or which has no journal), and with none for an ended hold or no --hold. After a prepare entry the
// route stores released only with that entry's hold id (409 hold_mismatch for another or none). An
// id with neither a journal nor a cohort record is a hold whose journal was never written or a
// mistyped id, and only the route's log tells them apart: released goes with no hold id first, and
// again with the id only when the route's hold_mismatch names it, so a mistyped id never lands on
// the row, where it would send the operator to end a hold that is not there. A
// released row refused after a held entry with no --hold names `hold restore --hold`, and nothing
// is written, so no row reads released and every writer stays refused. The command bounds no gen of
// its own: holdrecord.RestoreRow and Bootstrap restore at one above the highest row gen their
// client has verified, and a new process has verified none, so after a row loss the route's
// per-replica floor of the row and its signature check are the guards.
func restore(ctx context.Context, records *holdrecord.Client, o options, stdout io.Writer) error {
	var lost *holdrecord.RestoreGenError
	var refused *holdrecord.RouteError
	if o.bootstrap {
		err := records.Bootstrap(ctx)
		switch {
		case errors.As(err, &lost):
			return refusef(StepPreflight, "--bootstrap writes the first row only into an empty log, and the log's next gen is %d%s: restore the row with `hold restore`, naming an open hold with --hold <its hold id>", lost.RestoreGen, brokerSays(err))
		case errors.As(err, &refused) && refused.Code == "row_exists":
			return refusef(StepPreflight, "--bootstrap writes the first row only into an empty log, and a row is there (row_exists%s)", brokerSays(err))
		case err != nil:
			return restoreUnknown(err)
		}
		fmt.Fprintln(stdout, "wrote the first row: gen 1, phase released")
		return nil
	}
	holdID, journaled, cohortLeft := "", false, false
	if o.holdID != "" {
		var err error
		if journaled, err = hasJournal(ctx, records, o.holdID); err != nil {
			return err
		}
		holdID = o.holdID
		if journaled {
			d, _, err := records.Journal(ctx, o.holdID)
			if err != nil {
				return err
			}
			if holdEnded(d) {
				holdID = ""
			}
		}
		if holdID != "" {
			cohort, err := records.Records(ctx, o.holdID, holdrecord.CohortKind)
			if err != nil {
				return err
			}
			cohortLeft = len(cohort) > 0
			if !journaled && !cohortLeft {
				holdID = ""
			}
		}
	}
	unrecorded := o.holdID != "" && !journaled && !cohortLeft
	row, gen, err := restoreAt(ctx, records, natsgrant.OperatorPhaseReleased, holdID, o.reason)
	if unrecorded && errors.As(err, &refused) && refused.Code == "hold_mismatch" && refused.HoldID == o.holdID {
		holdID = o.holdID
		row, err = records.RestoreRow(ctx, gen, natsgrant.OperatorPhaseReleased, holdID, o.reason)
	}
	if errors.As(err, &refused) && refused.Code == "bad_transition" {
		if holdID == "" {
			// The route's 400 names no hold id for this code, and no route lists the log, so the
			// line names where the held hold's id was printed: the prepare and set that began it.
			// `hold status` reads the row first, so it shows nothing while the row is lost.
			return refusef(StepPreflight, "the broker refused a released restore while a hold is held (%v%s): the log's latest entry is a held row of a hold that has not ended, so the row was lost mid-hold; the hold's id is the one `hold prepare` and `hold set` printed when they began it; restore the row with `hold restore --hold <that id>`, which brings it back held", err, brokerSays(err))
		}
		// The route's log holds a held row of this hold, which has not ended: the row was lost
		// mid-hold, and comes back held at the gen the route named for the released one.
		row, err = records.RestoreRow(ctx, gen, natsgrant.OperatorPhaseHeld, holdID, o.reason)
	}
	if errors.As(err, &refused) && refused.Code == "hold_mismatch" {
		// After a prepare entry the broker restores released only with that entry's hold id, which
		// its 409 names (RouteError.HoldID), since no route lists the log.
		if refused.HoldID != "" {
			return refusef(StepPreflight, "the log's latest entry is a prepare row of hold %s, and the broker restores released after it only with that hold's id (%v%s): restore it with `hold restore --hold %s`", refused.HoldID, err, brokerSays(err), refused.HoldID)
		}
		other := ""
		if holdID != "" {
			other = " of a hold other than " + holdID
		}
		return refusef(StepPreflight, "the log's latest entry is a prepare row%s, and the broker restores released after it only with that hold's id, which its answer does not name (%v%s): restore it with `hold restore --hold <its hold id>`", other, err, brokerSays(err))
	}
	if err != nil {
		return restoreUnknown(err)
	}
	fmt.Fprintf(stdout, "restored the row: gen %d, phase %s, hold %q\n", row.Gen, row.Phase, row.HoldID)
	if unrecorded && holdID == "" {
		fmt.Fprintf(stdout, "hold %s has no journal and no cohort record, and the log's latest entry is no prepare row of it: the row came back with no hold id, and no hold of that id is left to end\n", o.holdID)
	}
	if row.Phase == natsgrant.OperatorPhaseReleased && holdID != "" {
		if unrecorded {
			fmt.Fprintf(stdout, "hold %s has not ended: its row was lost in prepare, and it has no journal and no cohort record; end it with `hold abort --hold %s`\n", o.holdID, o.holdID)
		} else if cohortLeft {
			fmt.Fprintf(stdout, "hold %s has not ended: its cohort record is still in the broker's database; end it with `hold abort --hold %s`, or begin again with a new `hold prepare`\n", o.holdID, o.holdID)
		} else {
			fmt.Fprintf(stdout, "hold %s has not ended: it has no cohort record, and its journal is still open; end it with `hold abort --hold %s`\n", o.holdID, o.holdID)
		}
	}
	return nil
}

// restoreAt sends the restore of a row of phase and holdID at gen 1, and again at the gen the
// route names when it refuses gen 1 (a log with entries), and returns the row, the gen it sent last
// and its error. It is the command's one place for the restore's gen.
func restoreAt(ctx context.Context, records *holdrecord.Client, phase natsgrant.OperatorPhase, holdID, reason string) (holdrecord.Row, uint64, error) {
	gen := uint64(1)
	row, err := records.RestoreRow(ctx, gen, phase, holdID, reason)
	var lost *holdrecord.RestoreGenError
	if errors.As(err, &lost) {
		gen = lost.RestoreGen
		row, err = records.RestoreRow(ctx, gen, phase, holdID, reason)
	}
	return row, gen, err
}

// restoreUnknown is err, a restore the broker did not take, as the command answers it, with the
// broker's message beside the code (brokerSays). A 409 clock_skew (the row's signed_at outside the
// five-minute allowance of the broker's clock, or before the latest row the broker accepted) and a
// 409 below_floor (a record it judges the restore by reads as unknown: a log entry or a journal
// that does not verify, one signed by a key the broker no longer lists, or one below its floor)
// each store nothing and are UNKNOWN naming the code, since neither says anything of the log's
// latest entry, so neither is a reason to send held. Every other refusal is returned as it is,
// with the message.
func restoreUnknown(err error) error {
	var refused *holdrecord.RouteError
	switch {
	case !errors.As(err, &refused):
		return err
	case refused.Code == "clock_skew":
		return unknownf(StepPreflight, err, "the broker refused the restore 409 clock_skew and stored nothing%s: this machine's clock and the broker's differ by more than the allowance, or the row would be signed before the latest row the broker accepted; correct the clock and run it again", brokerSays(err))
	case refused.Code == "below_floor":
		return unknownf(StepPreflight, err, "the broker refused the restore 409 below_floor and stored nothing: a record it judges the restore by reads as unknown%s", brokerSays(err))
	case refused.Message == "":
		return err
	}
	return fmt.Errorf("%w%s", err, brokerSays(err))
}

// brokerSays is the message of err's route refusal (RouteError.Message), which
// names what the broker refused: a hold and whether a held restore is admitted, the rows a database
// admin repairs by hand, a key id, the times compared. It is printed beside the code, quoted as
// data, since part of it (a record's hold id) is a database writer's choice. "" for none.
func brokerSays(err error) string {
	var refused *holdrecord.RouteError
	if !errors.As(err, &refused) || refused.Message == "" {
		return ""
	}
	return fmt.Sprintf("; the broker says %q", refused.Message)
}

// newHoldID is a fresh hold id: a nuid, one subject token with no '.', for the meta barrier's
// subject and the bucket barrier's value.
func newHoldID() string { return nuid.Next() }
