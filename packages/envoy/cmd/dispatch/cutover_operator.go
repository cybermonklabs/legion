package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

const cutoverOperatorUsage = `usage: envoy-dispatch cutover-operator (install | verify | release) --expect-workers N --controller-project KEY [--find-window D] [--wait D]

It sends one step of the controller delivery cutover to every held Dispatch worker, as the
ControllerCutoverOperator NATS identity. It reads NATS_URLS and the NATS credential: NATS_NKEY_SEED,
NATS_NKEY_SEED_FILE or NATS_SERVICE_TOKEN_FILE.
It asks envoy.dispatch.controller-projection.held-workers for the process IDs of the held workers
for D (default 5s), and it needs exactly N distinct ones, where N is the replica count of the held
worker Deployment. Each answer also says whether that process's outbox is already released. Then it
sends the step to each process and waits D (default 30s) for each answer:

  install  install-projection-<process>
  verify   verify-projection-<process>: the census digest must equal the membership digest, with
           no pending claim change, and the controller role of project KEY must have a holder
  release  print "already released <process>" with the witness session and epoch of its release
           for each released process and send it nothing; verify each other process, then send it
           release-outbox-<process> with the state of the holder of the controller role of project
           KEY, which each of them must report the same

KEY is the Dispatch project key whose controller role's holder witnesses the release, such as INFRA.
Each receipt names KEY, the witness session and its epoch. A repeated release, after a restart of
the operator or of some workers, releases only the processes that are still held.
It exits 0 only when each of the N processes answered with a success that names it and KEY, or, at
release, was already released; 1 on a refusal, a failed verify, or a controller role of KEY with no
holder at verify or release; 2 when N is missing or 0, KEY is missing or not a project key, fewer or more than
N held workers answered, an answer is missing or names another process or project, or NATS fails.
`

const (
	cutoverSucceeded = 0
	cutoverRefused   = 1
	cutoverUnreached = 2
)

var cutoverSteps = []string{"install", "verify", "release"}

type cutoverOperator struct {
	conn           *nats.Conn
	wait           time.Duration
	project, role  string
	stdout, stderr io.Writer
}

func cutoverOperatorCommand(ctx context.Context, args []string, env settingValues, stdout, stderr io.Writer) int {
	if len(args) == 0 || !slices.Contains(cutoverSteps, args[0]) {
		fmt.Fprint(stderr, cutoverOperatorUsage)
		return cutoverUnreached
	}
	step := args[0]
	flags := flag.NewFlagSet("cutover-operator "+step, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	expect := flags.Int("expect-workers", 0, "the replica count of the held worker Deployment")
	window := flags.Duration("find-window", 5*time.Second, "how long to collect the held workers' answers")
	wait := flags.Duration("wait", 30*time.Second, "how long to wait for each answer")
	project := flags.String("controller-project", "", "the Dispatch project key whose controller role's holder witnesses the release")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 || *expect < 1 || *window <= 0 || *wait <= 0 {
		fmt.Fprint(stderr, cutoverOperatorUsage)
		return cutoverUnreached
	}
	role, err := bus.ControllerProjectionWitnessRole(*project)
	if err != nil {
		fmt.Fprint(stderr, cutoverOperatorUsage)
		fmt.Fprintf(stderr, "cutover-operator requires --controller-project: %v\n", err)
		return cutoverUnreached
	}
	var urls []string
	for url := range strings.SplitSeq(env.get("NATS_URLS"), ",") {
		if url = strings.TrimSpace(url); url != "" {
			urls = append(urls, url)
		}
	}
	if len(urls) == 0 {
		fmt.Fprintln(stderr, "cutover-operator requires NATS_URLS")
		return cutoverUnreached
	}
	credential, err := subcommandBusCredential(env)
	if err != nil {
		fmt.Fprintf(stderr, "cutover-operator could not load the NATS credential: %v\n", err)
		return cutoverUnreached
	}
	conn, err := bus.DialContext(ctx, "dispatch-cutover-operator", urls, env.lookup, credential)
	if err != nil {
		fmt.Fprintf(stderr, "cutover-operator could not connect to NATS: %v\n", err)
		return cutoverUnreached
	}
	defer conn.Close()
	operator := cutoverOperator{conn: conn, wait: *wait, project: *project, role: role, stdout: stdout, stderr: stderr}
	found, status := operator.findHeldWorkers(ctx, *window, *expect)
	if status != cutoverSucceeded {
		return status
	}
	workers := make([]string, 0, len(found))
	for _, worker := range found {
		workers = append(workers, worker.WorkerID)
	}
	switch step {
	case "install":
		return operator.install(ctx, workers)
	case "verify":
		_, status := operator.verify(ctx, workers)
		return status
	default:
		return operator.release(ctx, found)
	}
}

func cutoverWorkerID(id string) bool {
	return id != "" && bus.ConcreteSubject(id) && !strings.Contains(id, ".")
}

func decodeCutoverAnswer(data []byte) (bus.ControllerDeliveryAnswer, error) {
	var answer bus.ControllerDeliveryAnswer
	if err := json.Unmarshal(data, &answer); err != nil {
		return answer, err
	}
	if len(answer.Value) == 0 && answer.Error == "" {
		return answer, errors.New("the answer is empty")
	}
	return answer, nil
}

func (o cutoverOperator) send(operation string, data []byte) (*nats.Subscription, error) {
	reply := bus.ControllerProjectionReplyPrefix + rand.Text()
	answers, err := o.conn.SubscribeSync(reply)
	if err != nil {
		return nil, err
	}
	if err := o.conn.Flush(); err != nil {
		_ = answers.Unsubscribe()
		return nil, err
	}
	if err := o.conn.PublishRequest(bus.ControllerProjectionOperatorPrefix+operation, reply, data); err != nil {
		_ = answers.Unsubscribe()
		return nil, err
	}
	return answers, nil
}

func (o cutoverOperator) ask(ctx context.Context, operation string, input any) (bus.ControllerDeliveryAnswer, error) {
	data, err := json.Marshal(input)
	if err != nil {
		return bus.ControllerDeliveryAnswer{}, err
	}
	answers, err := o.send(operation, data)
	if err != nil {
		return bus.ControllerDeliveryAnswer{}, err
	}
	defer func() { _ = answers.Unsubscribe() }()
	ctx, cancel := context.WithTimeout(ctx, o.wait)
	defer cancel()
	message, err := answers.NextMsgWithContext(ctx)
	if err != nil {
		return bus.ControllerDeliveryAnswer{}, fmt.Errorf("no answer: %w", err)
	}
	return decodeCutoverAnswer(message.Data)
}

func (o cutoverOperator) findHeldWorkers(ctx context.Context, window time.Duration, expect int) ([]bus.ControllerProjectionHeldWorker, int) {
	answers, err := o.send(bus.ControllerProjectionHeldWorkersOperation, []byte("{}"))
	if err != nil {
		fmt.Fprintf(o.stderr, "cutover-operator: ask for the held workers: %v\n", err)
		return nil, cutoverUnreached
	}
	defer func() { _ = answers.Unsubscribe() }()
	ctx, cancel := context.WithTimeout(ctx, window)
	defer cancel()
	var found []bus.ControllerProjectionHeldWorker
	usable := true
	for {
		message, err := answers.NextMsgWithContext(ctx)
		if err != nil {
			break
		}
		var held bus.ControllerProjectionHeldWorker
		answer, err := decodeCutoverAnswer(message.Data)
		if err == nil && answer.Error != "" {
			err = errors.New(answer.Error)
		}
		if err == nil {
			err = json.Unmarshal(answer.Value, &held)
		}
		if err == nil && !cutoverWorkerID(held.WorkerID) {
			err = fmt.Errorf("the process ID %q is not one subject token", held.WorkerID)
		}
		if err != nil {
			fmt.Fprintf(o.stderr, "cutover-operator: a held worker's answer is unusable: %v\n", err)
			usable = false
			continue
		}
		if !slices.ContainsFunc(found, func(worker bus.ControllerProjectionHeldWorker) bool { return worker.WorkerID == held.WorkerID }) {
			found = append(found, held)
		}
	}
	slices.SortFunc(found, func(a, b bus.ControllerProjectionHeldWorker) int { return strings.Compare(a.WorkerID, b.WorkerID) })
	ids := make([]string, 0, len(found))
	for _, worker := range found {
		ids = append(ids, worker.WorkerID)
	}
	switch {
	case !usable:
		return nil, cutoverUnreached
	case len(found) == 0:
		fmt.Fprintf(o.stderr, "cutover-operator: no held worker answered within %s\n", window)
		return nil, cutoverUnreached
	case len(found) != expect:
		fmt.Fprintf(o.stderr, "cutover-operator: %d held workers answered (%s), but --expect-workers is %d\n", len(found), strings.Join(ids, ", "), expect)
		return nil, cutoverUnreached
	}
	fmt.Fprintf(o.stdout, "held workers: %s\n", strings.Join(ids, ", "))
	return found, cutoverSucceeded
}

func (o cutoverOperator) judge(id, step string, answer bus.ControllerDeliveryAnswer, err error, value any, current func() bool) int {
	switch {
	case err != nil:
		fmt.Fprintf(o.stderr, "cutover-operator: %s on %s: %v\n", step, id, err)
		return cutoverUnreached
	case answer.Error != "":
		fmt.Fprintf(o.stderr, "cutover-operator: %s on %s refused: %s\n", step, id, answer.Error)
		return cutoverRefused
	}
	if err := json.Unmarshal(answer.Value, value); err != nil {
		fmt.Fprintf(o.stderr, "cutover-operator: %s on %s: the answer is unusable: %v\n", step, id, err)
		return cutoverUnreached
	}
	if !current() {
		fmt.Fprintf(o.stderr, "cutover-operator: %s on %s: the answer does not name that process and its request\n", step, id)
		return cutoverUnreached
	}
	return cutoverSucceeded
}

func (o cutoverOperator) witness(witness *bus.WorkerOutboxReleaseRequest) string {
	if witness == nil {
		return fmt.Sprintf("controller project %s, no witness: %s has no holder", o.project, o.role)
	}
	return fmt.Sprintf("controller project %s, witness session %s, epoch %d", o.project, witness.SessionID, witness.Expected.Epoch)
}

func (o cutoverOperator) install(ctx context.Context, workers []string) int {
	status := cutoverSucceeded
	for _, id := range workers {
		answer, err := o.ask(ctx, bus.ControllerProjectionInstallOperationPrefix+id, bus.ControllerProjectionWitnessRequest{Project: o.project})
		var receipt bus.ControllerProjectionInstallReceipt
		judged := o.judge(id, "install", answer, err, &receipt, func() bool { return receipt.WorkerID == id && receipt.Project == o.project })
		if judged == cutoverSucceeded {
			fmt.Fprintf(o.stdout, "installed through %s: %d sessions changed, membership digest %s; %s\n",
				id, len(receipt.ChangedSessions), receipt.MembershipDigest, o.witness(receipt.Witness))
		}
		status = max(status, judged)
	}
	return status
}

func (o cutoverOperator) verify(ctx context.Context, workers []string) ([]bus.ControllerProjectionVerification, int) {
	status := cutoverSucceeded
	verifications := make([]bus.ControllerProjectionVerification, 0, len(workers))
	for _, id := range workers {
		answer, err := o.ask(ctx, bus.ControllerProjectionVerifyOperationPrefix+id, bus.ControllerProjectionWitnessRequest{Project: o.project})
		var verification bus.ControllerProjectionVerification
		judged := o.judge(id, "verify", answer, err, &verification, func() bool { return verification.WorkerID == id && verification.Project == o.project })
		if judged == cutoverSucceeded && (verification.CensusDigest != verification.MembershipDigest || verification.PendingClaimChanges != 0) {
			fmt.Fprintf(o.stderr, "cutover-operator: verify on %s failed: census digest %s, membership digest %s, %d pending claim changes\n",
				id, verification.CensusDigest, verification.MembershipDigest, verification.PendingClaimChanges)
			judged = cutoverRefused
		}
		if judged == cutoverSucceeded && verification.Witness == nil {
			fmt.Fprintf(o.stderr, "cutover-operator: verify on %s failed: the controller role %s of project %s has no holder\n", id, o.role, o.project)
			judged = cutoverRefused
		}
		if judged == cutoverSucceeded {
			fmt.Fprintf(o.stdout, "verified through %s: digest %s, no pending claim change; %s\n", id, verification.MembershipDigest, o.witness(verification.Witness))
		}
		status = max(status, judged)
		verifications = append(verifications, verification)
	}
	return verifications, status
}

func (o cutoverOperator) release(ctx context.Context, found []bus.ControllerProjectionHeldWorker) int {
	var workers []string
	for _, worker := range found {
		if worker.Released {
			line := "already released " + worker.WorkerID
			if worker.Witness != nil {
				line += fmt.Sprintf(": witness session %s, epoch %d", worker.Witness.SessionID, worker.Witness.Expected.Epoch)
			}
			fmt.Fprintln(o.stdout, line)
			continue
		}
		workers = append(workers, worker.WorkerID)
	}
	if len(workers) == 0 {
		fmt.Fprintln(o.stdout, "every held worker is already released; nothing was sent")
		return cutoverSucceeded
	}
	verifications, status := o.verify(ctx, workers)
	if status != cutoverSucceeded {
		return status
	}
	witness := verifications[0].Witness
	for i, verification := range verifications {
		if verification.Witness == nil || *verification.Witness != *witness {
			fmt.Fprintf(o.stderr, "cutover-operator: the held workers do not report one state of the holder of %s (%s reported %+v); nothing was released\n",
				o.role, workers[i], verification.Witness)
			return cutoverRefused
		}
	}
	runBetweenCutoverVerifyAndRelease()
	for _, id := range workers {
		answer, err := o.ask(ctx, bus.WorkerOutboxReleaseOperationPrefix+id, *witness)
		var receipt bus.WorkerOutboxReleaseReceipt
		judged := o.judge(id, "release", answer, err, &receipt, func() bool { return receipt.WorkerID == id && receipt.State == witness.Expected })
		if judged == cutoverSucceeded {
			fmt.Fprintf(o.stdout, "released %s: %s (already released: %t)\n",
				id, o.witness(&bus.WorkerOutboxReleaseRequest{SessionID: witness.SessionID, Expected: receipt.State}), receipt.AlreadyReleased)
		}
		status = max(status, judged)
	}
	return status
}
