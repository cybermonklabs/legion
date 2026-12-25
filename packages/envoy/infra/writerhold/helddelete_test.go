package writerhold

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/sjawhar/envoy/infra/internal/heldpulumi"
	"github.com/sjawhar/envoy/infra/writerhold/holdtest"
	"github.com/sjawhar/envoy/internal/holdrecord"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/envoy/topology"
)

const (
	jobURN       = "urn:pulumi:prod::envoy-cluster::kubernetes:batch/v1:Job::envoy-topology-apply"
	jobKeyLabel  = "envoy.theorem.dev/topology-job-key"
	deleteCommit = "0123456789abcdef0123456789abcdef01234567"
	unlikeRow    = "max_ack_pending is 20000, declared 10000"
)

// fakeProgram answers `pulumi version` and `pulumi preview`, and asks the test what an `up` does.
const fakeProgram = `#!/bin/sh
set -eu
home=$(dirname "$0")
command=$1
if [ "$command" = version ]; then
  cat "$home/version"
  exit
fi
echo "$command ${ENVOY_RUN_HELD_DELETE:-unset}" >> "$home/runs"
while [ $# -gt 0 ]; do
  if [ "$1" = --save-plan ]; then cp "$home/plan.json" "$2"; fi
  shift
done
if [ "$command" = up ]; then
  echo "${ENVOY_RUN_HELD_DELETE:-unset}" > "$home/asked"
  read -r code < "$home/answered"
  exit "$code"
fi
`

// deleteProgram is envoy-cluster/ and the CLI that runs it: a checkout that git reports clean, and
// updates that up makes, given the run input of the held delete, "unset" where a run has none or an empty
// one.
type deleteProgram struct {
	t           *testing.T
	home        string
	dir, census string
	up          func(input string) error
}

func newDeleteProgram(t *testing.T) *deleteProgram {
	t.Helper()
	for _, entry := range os.Environ() {
		if name, _, _ := strings.Cut(entry, "="); strings.HasPrefix(name, "GIT_") {
			t.Setenv(name, "")
			require.NoError(t, os.Unsetenv(name))
		}
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	p := &deleteProgram{t: t, home: t.TempDir(), dir: filepath.Join(t.TempDir(), "envoy-cluster"), up: func(string) error { return nil }}
	require.NoError(t, os.Mkdir(p.dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(p.dir, "Pulumi.yaml"), []byte("name: envoy-cluster\nruntime: yaml\n"), 0o600))
	p.git("init", "-q")
	p.git("add", "-A")
	p.git("commit", "-q", "-m", "a reviewed change")
	p.census = filepath.Join(p.home, "census.json")
	require.NoError(t, os.WriteFile(p.census, []byte("{}"), 0o600))
	require.NoError(t, testexec.WriteFile(filepath.Join(p.home, "pulumi"), []byte(fakeProgram), 0o700))
	t.Setenv("PATH", p.home+string(os.PathListSeparator)+os.Getenv("PATH"))
	p.write("version", "v"+heldpulumi.CLIVersion+"\n")
	p.plans("create-replacement", "replace", "delete-replaced")
	pipe := func(name string) *os.File {
		path := filepath.Join(p.home, name)
		require.NoError(t, syscall.Mkfifo(path, 0o600))
		// Opened for both, a FIFO waits for no other end and never reads its end.
		file, err := os.OpenFile(path, os.O_RDWR, 0)
		require.NoError(t, err)
		return file
	}
	asked, answered := pipe("asked"), pipe("answered")
	served := make(chan struct{})
	go func() {
		defer close(served)
		for lines := bufio.NewScanner(asked); lines.Scan(); {
			code := 0
			if err := p.up(lines.Text()); err != nil {
				t.Logf("the program's update: %v", err)
				code = 255
			}
			fmt.Fprintln(answered, code)
		}
	}()
	t.Cleanup(func() {
		_ = asked.Close()
		<-served
		_ = answered.Close()
	})
	return p
}

func (p *deleteProgram) write(name, text string) {
	p.t.Helper()
	require.NoError(p.t, os.WriteFile(filepath.Join(p.home, name), []byte(text), 0o600))
}

func (p *deleteProgram) git(args ...string) string {
	p.t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=ACME CI", "-c", "user.email=ci@example.com"}, args...)...)
	cmd.Dir = p.dir
	text, err := cmd.CombinedOutput()
	require.NoError(p.t, err, "git %s: %s", strings.Join(args, " "), text)
	return strings.TrimSpace(string(text))
}

// plans has each preview plan steps for the topology Job, none where the stack renders no Job.
func (p *deleteProgram) plans(steps ...string) {
	p.t.Helper()
	resources := map[string]any{}
	if len(steps) > 0 {
		resources[jobURN] = map[string]any{"steps": steps}
	}
	text, err := json.Marshal(map[string]any{"manifest": map[string]string{"version": "v" + heldpulumi.CLIVersion}, "resourcePlans": resources})
	require.NoError(p.t, err)
	p.write("plan.json", string(text))
}

// runs takes the CLI's runs since the last call, each "<command> <the run input, or unset>".
func (p *deleteProgram) runs() []string {
	p.t.Helper()
	path := filepath.Join(p.home, "runs")
	text, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	require.NoError(p.t, err)
	require.NoError(p.t, os.Remove(path))
	return strings.Split(strings.TrimSuffix(string(text), "\n"), "\n")
}

func (p *deleteProgram) args() []string {
	return []string{"--program-dir", p.dir, "--stack", "prod", "--applier-credentials", p.census}
}

// callerArgs are the flags of a caller that makes the apply, whose own preview has op for the
// topology Job, or no step of it where op is empty.
func callerArgs(t *testing.T, op string) []string {
	t.Helper()
	steps, summary := []map[string]string{}, map[string]int{"same": 40}
	if op != "" {
		steps, summary = append(steps, map[string]string{"op": op, "urn": jobURN}), map[string]int{op: 1}
	}
	text, err := json.Marshal(map[string]any{"steps": steps, "changeSummary": summary})
	require.NoError(t, err)
	file := filepath.Join(t.TempDir(), "preview.json")
	require.NoError(t, os.WriteFile(file, text, 0o600))
	return []string{"--apply-by-caller", "--stack", "staging", "--commit", deleteCommit, "--preview", file, "--preview-commit", deleteCommit}
}

func deleteInputs(t *testing.T, key string) []string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "inputs")
	require.NoError(t, os.WriteFile(file, []byte("held-delete-key="+key+"\n"), 0o600))
	return []string{"--inputs", file}
}

// heldGrant is the operator's under a hold once the auth service's inventory of protected consumers
// joins it, which denies the held operator deleted alone.
func heldGrant(denied ...string) func() (natsgrant.Permissions, error) {
	return func() (natsgrant.Permissions, error) {
		grant := natsgrant.Operator(natsgrant.OperatorPhaseHeld)
		grant.Publish = append(grant.Publish, "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.clickhouse-notifications")
		grant.PublishDeny = append(grant.PublishDeny, denied...)
		return grant, nil
	}
}

// deleteStack is a stack with what the held delete reaches beside it: the program, whose update runs
// the topology Job, and the check's CronJob, whose Job reads the hub.
type deleteStack struct {
	*heldStack
	program *deleteProgram
	check   *checkRun
	// atUp is what the hub held as the last update began.
	atUp string
	// jobFails has the topology Job make no consumer.
	jobFails bool
}

func newDeleteStack(t *testing.T) *deleteStack {
	t.Helper()
	d := &deleteStack{heldStack: newHeldStack(t), program: newDeleteProgram(t)}
	d.seedProtectedStreams()
	d.d.HeldGrant = heldGrant()
	d.program.up = d.update
	d.check = &checkRun{read: d.readHub}
	client := d.s.Kube.Client
	require.NoError(t, client.Tracker().Add(checkCronJob("--owed-report", "envoy-topology-report")))
	d.op.Kube = d.check.attach(client)
	return d
}

func (d *deleteStack) client() *fake.Clientset { return d.s.Kube.Client }

// update is an update of the program: it runs the topology Job where the plan replaces or creates
// it, and labels the Job with the run's key where the run input says that the update raises it.
func (d *deleteStack) update(input string) error {
	row, err := d.s.Records.Row(context.Background())
	if err != nil {
		return err
	}
	consumer, err := d.consumer()
	if err != nil {
		return err
	}
	d.atUp = fmt.Sprintf("row %s, consumer present %t", row.Phase, consumer != nil)
	plan, err := os.ReadFile(filepath.Join(d.program.home, "plan.json"))
	if err != nil || !strings.Contains(string(plan), "create") {
		return err
	}
	if input == "1" {
		d.live("7")
	}
	if d.jobFails {
		return errors.New("the topology Job failed")
	}
	if consumer != nil {
		return nil
	}
	return d.reader(func(js nats.JetStreamContext) error {
		_, err := js.AddConsumer(topology.Stream, declaredConsumer())
		return err
	})
}

// live has the live topology Job carry key on its pod template, with a pod whose label is another
// key's.
func (d *deleteStack) live(key string) {
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Namespace: DefaultNamespace, Name: "envoy-topology-apply"}}
	if key != "" {
		job.Spec.Template.Labels = map[string]string{jobKeyLabel: key}
	}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: DefaultNamespace, Name: "envoy-topology-apply-pod",
		Labels: map[string]string{"job-name": job.Name, jobKeyLabel: "7"}}}
	tracker := d.client().Tracker()
	jobs, pods := batchv1.SchemeGroupVersion.WithResource("jobs"), corev1.SchemeGroupVersion.WithResource("pods")
	for _, err := range []error{
		tracker.Delete(jobs, job.Namespace, job.Name), tracker.Delete(pods, pod.Namespace, pod.Name),
	} {
		if err != nil && !apierrors.IsNotFound(err) {
			d.t.Errorf("replace the live Job: %v", err)
		}
	}
	if err := errors.Join(tracker.Add(job), tracker.Add(pod)); err != nil {
		d.t.Errorf("add the live Job: %v", err)
	}
}

func (d *deleteStack) noLiveJob() {
	d.t.Helper()
	d.live("")
	require.NoError(d.t, d.client().Tracker().Delete(batchv1.SchemeGroupVersion.WithResource("jobs"), DefaultNamespace, "envoy-topology-apply"))
}

func (d *deleteStack) liveKey() string {
	d.t.Helper()
	job, err := d.client().BatchV1().Jobs(DefaultNamespace).Get(context.Background(), "envoy-topology-apply", metav1.GetOptions{})
	require.NoError(d.t, err)
	return job.Spec.Template.Labels[jobKeyLabel]
}

func declaredConsumer() *nats.ConsumerConfig {
	for _, row := range topology.Declared() {
		for _, consumer := range row.Consumers {
			if row.Name() == topology.Stream && consumer.Config.Durable == topology.ClickHouseNotificationsDurable {
				return &consumer.Config
			}
		}
	}
	return nil
}

// reader calls with a listener's connection of its own, whose grant holds every call of a consumer
// of the stream: the topology Job's and ClickHouse's in the stack, which lists neither.
func (d *deleteStack) reader(call func(js nats.JetStreamContext) error) error {
	nc, err := nats.Connect(d.s.Cluster.URL(), d.s.ListenerCredential(holdtest.ListenerMachines[0]), nats.Timeout(10*time.Second))
	if err != nil {
		return err
	}
	defer nc.Close()
	js, err := nc.JetStream(nats.MaxWait(10 * time.Second))
	if err != nil {
		return err
	}
	return call(js)
}

// consumer is ClickHouse's consumer on the hub, nil where it is missing.
func (d *deleteStack) consumer() (info *nats.ConsumerInfo, err error) {
	err = d.reader(func(js nats.JetStreamContext) error {
		info, err = js.ConsumerInfo(topology.Stream, topology.ClickHouseNotificationsDurable)
		if errors.Is(err, nats.ErrConsumerNotFound) {
			return nil
		}
		return err
	})
	return info, err
}

func (d *deleteStack) requireConsumer() *nats.ConsumerInfo {
	d.t.Helper()
	info, err := d.consumer()
	require.NoError(d.t, err)
	require.NotNil(d.t, info, "the consumer is missing")
	return info
}

func (d *deleteStack) requireMissing() {
	d.t.Helper()
	info, err := d.consumer()
	require.NoError(d.t, err)
	require.Nil(d.t, info, "the consumer is on the hub")
}

func (d *deleteStack) removeConsumer() {
	d.t.Helper()
	require.NoError(d.t, d.reader(func(js nats.JetStreamContext) error {
		err := js.DeleteConsumer(topology.Stream, topology.ClickHouseNotificationsDurable)
		if errors.Is(err, nats.ErrConsumerNotFound) {
			return nil
		}
		return err
	}))
}

// makeConsumer makes the consumer again, as its row declares it but for what change sets.
func (d *deleteStack) makeConsumer(change func(*nats.ConsumerConfig)) {
	d.t.Helper()
	d.removeConsumer()
	require.NoError(d.t, d.reader(func(js nats.JetStreamContext) error {
		config := *declaredConsumer()
		change(&config)
		_, err := js.AddConsumer(topology.Stream, &config)
		return err
	}))
}

func unlike(config *nats.ConsumerConfig) { config.MaxAckPending = 20_000 }

func asDeclared(*nats.ConsumerConfig) {}

// readHub is `topology check` of ENVOY_NOTIFICATIONS' row, with a line of another row it refuses.
func (d *deleteStack) readHub() (string, int32) {
	nc, err := d.s.ConnectOperator(context.Background())
	if err != nil {
		return "envoy-infra topology check: connect: " + err.Error() + "\n", 1
	}
	defer nc.Close()
	rows := slices.DeleteFunc(topology.Declared(), func(row topology.Store) bool { return row.Name() != topology.Stream })
	differences, err := reconcile.Check(context.Background(), nc, rows)
	if err != nil {
		return "envoy-infra topology check: " + err.Error() + "\n", 1
	}
	log := otherRow + "\n"
	for _, difference := range differences {
		log += difference.String() + "\n"
	}
	return log, 1
}

func (d *deleteStack) args(args ...string) []string {
	full := append([]string{"held-delete"}, append(deleteInputs(d.t, "7"), args...)...)
	return append(append(full, commonArgs...), "--nats", d.s.Cluster.URL(), "--probe-token-file", "/dev/null")
}

func (d *deleteStack) run(args ...string) (int, string, string) {
	d.t.Helper()
	var stdout, stderr bytes.Buffer
	code := StoreCommand(context.Background(), d.args(args...), &stdout, &stderr, d.d)
	d.t.Logf("envoy-infra store held-delete %s: exit %d\n%s%s", strings.Join(args, " "), code, stdout.String(), stderr.String())
	require.Empty(d.t, d.program.git("status", "--porcelain", "--ignored"), "the held operation left a file in the program's checkout")
	return code, stdout.String(), stderr.String()
}

// set sets a held-delete hold without the steps of `hold set`, as an interrupted run leaves it.
func (d *deleteStack) set() string {
	d.t.Helper()
	d.awaitStreamLeaders()
	id := d.s.Prepare(d.t, holdrecord.WorkflowHeldDelete)
	d.s.HoldWithoutTheSteps(d.t, id)
	return id
}

func requireOrder(t *testing.T, text string, parts ...string) {
	t.Helper()
	at := 0
	for _, part := range parts {
		next := strings.Index(text[at:], part)
		require.GreaterOrEqual(t, next, 0, "%q is not in its place in:\n%s", part, text)
		at += next + len(part)
	}
}

// The production route: a consumer unlike its row, a live Job whose pod template carries no key and
// whose pod carries the run's, and a preview that replaces the Job. One run sets a held-delete hold,
// prints what the consumer had read, deletes it by its literal name, ends the hold, applies the
// program with the run input, which makes the consumer again, and reads it back through the check,
// whose exit code 1 is another row's. No message and no other consumer goes.
//
// A rerun after it finds the consumer as declared, sets no hold, applies the program with the key it
// last rendered, whatever its own environment says of the run input, and reads the consumer back
// again.
//
// Controls: an apply before the delete; one without the run input; a read of the pod's label; a
// report after the delete; a read-back judged on the exit code.
func TestHeldDeleteReplacesAConsumerUnlikeItsRow(t *testing.T) {
	d := newDeleteStack(t)
	d.live("")
	d.makeConsumer(unlike)
	require.NoError(t, d.reader(func(js nats.JetStreamContext) error {
		for range 3 {
			if _, err := js.Publish("notifications.legion.acme.state", []byte("an event")); err != nil {
				return err
			}
		}
		if _, err := js.AddConsumer(topology.Stream, &nats.ConsumerConfig{Durable: "beside", AckPolicy: nats.AckExplicitPolicy, FilterSubject: "notifications.team.>"}); err != nil {
			return err
		}
		sub, err := js.PullSubscribe("", "", nats.Bind(topology.Stream, topology.ClickHouseNotificationsDurable))
		if err != nil {
			return err
		}
		read, err := sub.Fetch(2)
		if err != nil {
			return err
		}
		return read[0].AckSync()
	}))
	before := d.streamInfo(topology.Stream)

	code, stdout, _ := d.run(d.program.args()...)
	require.Zero(t, code)
	requireOrder(t, stdout, "BEFORE the delete, clickhouse-notifications on ENVOY_NOTIFICATIONS", unlikeRow,
		fmt.Sprintf("delivered to stream sequence %d, acknowledged to %d, 1 waiting for an acknowledgement, 1 not delivered yet", before.State.LastSeq-1, before.State.LastSeq-2),
		`"max_ack_pending":20000`, "DELETED clickhouse-notifications on ENVOY_NOTIFICATIONS", "released hold", "read back: clickhouse-notifications")
	require.Equal(t, []string{"preview 1", "up 1"}, d.program.runs())
	require.Equal(t, "row released, consumer present false", d.atUp)
	require.Len(t, d.check.created, 1)
	held := d.row()
	require.Equal(t, natsgrant.OperatorPhaseReleased, held.Phase)
	require.Equal(t, holdrecord.WorkflowHeldDelete, d.journal(held.HoldID).Workflow)
	require.Equal(t, []string{"hold set intent", "hold set done", "store held-delete intent", "store held-delete done", "hold release intent", "hold release done"},
		d.journalCommands(held.HoldID))
	made := d.requireConsumer()
	require.Equal(t, 10_000, made.Config.MaxAckPending)
	require.EqualValues(t, 3, made.NumPending, "the remade consumer reads from its declared start")
	require.Equal(t, before.State.Msgs, d.streamInfo(topology.Stream).State.Msgs)
	require.Contains(t, d.consumerNames(topology.Stream), "beside")
	require.Equal(t, "7", d.liveKey())
	done, ok := d.journal(held.HoldID).Latest(CommandHeldDelete, holdrecord.StateDone)
	require.True(t, ok)
	var reported struct {
		Config struct {
			MaxAckPending int `json:"max_ack_pending"`
		} `json:"config"`
		Delivered     nats.SequenceInfo `json:"delivered"`
		AckFloor      nats.SequenceInfo `json:"ack_floor"`
		NumAckPending int               `json:"num_ack_pending"`
		NumPending    uint64            `json:"num_pending"`
	}
	require.NoError(t, json.Unmarshal([]byte(done.Outputs[consumerOutput]), &reported))
	require.Equal(t, 20_000, reported.Config.MaxAckPending)
	require.Equal(t, before.State.LastSeq-1, reported.Delivered.Stream)
	require.Equal(t, before.State.LastSeq-2, reported.AckFloor.Stream)
	require.Equal(t, 1, reported.NumAckPending)
	require.EqualValues(t, 1, reported.NumPending)

	t.Setenv("ENVOY_RUN_HELD_DELETE", "1")
	code, stdout, _ = d.run(d.program.args()...)
	require.Zero(t, code)
	requireOrder(t, stdout, "KEPT clickhouse-notifications on ENVOY_NOTIFICATIONS: it matches its row", "read back: clickhouse-notifications")
	require.Equal(t, []string{"preview 1", "preview unset", "up unset"}, d.program.runs())
	require.Equal(t, held, d.row(), "a run with nothing to delete set a hold")
	require.Equal(t, made.Created, d.requireConsumer().Created)
	require.Len(t, d.check.created, 2)
}

// Nothing is deleted, and no hold set, where the live Job carries the run's key, the preview neither
// replaces nor creates the Job, or the consumer matches its row. The run says why, still applies the
// program, without the run input, and still reads the consumer back, so one that stays unlike its row
// fails the run. A missing consumer is owed to the Job and is no error: the apply that carries the
// run input makes it, and a Job that fails, or makes none, fails the run and names the consumer.
//
// Controls: a delete on the key's difference alone; one on the replace alone; a run that skips the
// read-back where it deletes nothing.
func TestHeldDeleteDeletesOnlyWhereTheJobRunsAgain(t *testing.T) {
	d := newDeleteStack(t)
	replaced := []string{"create-replacement", "replace", "delete-replaced"}
	for _, c := range []struct {
		name string
		// consumer is unlike or as declared, and nil for a missing one.
		consumer func(*nats.ConsumerConfig)
		key      string
		noJob    bool
		steps    []string
		jobFails bool
		code     int
		stdout   []string
		stderr   string
		runs     []string
	}{
		{name: "the live Job carries the key, and a rollout replaces it", consumer: unlike, key: "7", steps: replaced,
			code: 1, stdout: []string{"KEPT", unlikeRow, "carries this run's key 7 already"}, stderr: unlikeRow, runs: []string{"preview 1", "preview unset", "up unset"}},
		{name: "the preview keeps the Job", consumer: unlike, key: "6", steps: []string{"update"},
			code: 1, stdout: []string{"KEPT", unlikeRow, "neither replaces nor creates the topology Job"}, stderr: unlikeRow, runs: []string{"preview 1", "preview unset", "up unset"}},
		{name: "the stack renders no Job", consumer: unlike, noJob: true,
			code: 1, stdout: []string{"KEPT", unlikeRow, "neither replaces nor creates the topology Job"}, stderr: unlikeRow, runs: []string{"preview 1", "preview unset", "up unset"}},
		{name: "a consumer as its row declares it", consumer: asDeclared, key: "6", steps: replaced,
			stdout: []string{"KEPT", "it matches its row", "read back"}, runs: []string{"preview 1", "preview unset", "up unset"}},
		{name: "a missing consumer", key: "7", steps: replaced,
			stdout: []string{"MISSING", "owed to the topology Job", "read back"}, runs: []string{"preview 1", "up 1"}},
		{name: "a missing consumer whose Job fails", key: "6", steps: replaced, jobFails: true,
			code: 1, stdout: []string{"MISSING"}, stderr: "clickhouse-notifications is missing from ENVOY_NOTIFICATIONS until the topology Job runs again", runs: []string{"preview 1", "up 1"}},
		{name: "a missing consumer that no Job makes", key: "6", steps: []string{"same"},
			code: 1, stdout: []string{"MISSING"}, stderr: "consumer clickhouse-notifications on stream ENVOY_NOTIFICATIONS is missing", runs: []string{"preview 1", "up 1"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			d.removeConsumer()
			if c.consumer != nil {
				d.makeConsumer(c.consumer)
			}
			d.live(c.key)
			if c.noJob {
				d.noLiveJob()
			}
			d.program.plans(c.steps...)
			d.jobFails = c.jobFails
			row, before := d.row(), (*nats.ConsumerInfo)(nil)
			if c.consumer != nil {
				before = d.requireConsumer()
			}
			code, stdout, stderr := d.run(d.program.args()...)
			require.Equal(t, c.code, code)
			requireOrder(t, stdout, c.stdout...)
			require.Contains(t, stderr, c.stderr)
			require.Equal(t, c.runs, d.program.runs())
			require.Equal(t, row, d.row(), "the run set a hold")
			if before != nil {
				require.Equal(t, before.Created, d.requireConsumer().Created, "the run deleted the consumer")
			}
		})
	}
}

// With --apply-by-caller the command runs no Pulumi and no read-back. It judges the caller's preview,
// ends its hold, and prints the apply it owes, with the run input only where the consumer is to be
// made again.
//
// Control: an owed line that always carries the run input.
func TestHeldDeleteLeavesTheApplyToItsCaller(t *testing.T) {
	const owed = "OWED apply commit=" + deleteCommit + " stack=staging"
	d := newDeleteStack(t)
	d.live("6")
	d.makeConsumer(unlike)
	id := d.set()
	code, stdout, _ := d.run(append(callerArgs(t, "replace"), "--hold", id)...)
	require.Zero(t, code)
	requireOrder(t, stdout, "DELETED", "released hold", owed+" ENVOY_RUN_HELD_DELETE=1\n")
	require.Equal(t, natsgrant.OperatorPhaseReleased, d.row().Phase)
	d.requireMissing()

	row := d.row()
	code, stdout, _ = d.run(callerArgs(t, "replace")...)
	require.Zero(t, code)
	requireOrder(t, stdout, "MISSING", owed+" ENVOY_RUN_HELD_DELETE=1\n")

	d.makeConsumer(unlike)
	code, stdout, _ = d.run(callerArgs(t, "")...)
	require.Zero(t, code)
	requireOrder(t, stdout, "KEPT", "neither replaces nor creates the topology Job", owed+"\n")
	require.Equal(t, 20_000, d.requireConsumer().Config.MaxAckPending)
	require.Equal(t, row, d.row())
	require.Empty(t, d.program.runs())
	require.Empty(t, d.check.created)
}

// At interest retention a delete of the consumer deletes the messages that it alone still wants. So
// the run first sets the stream to its row's limits, and every message outlives the delete. Where the
// hub refuses that change, as it does of a work queue, the run deletes nothing, fails, records that
// nothing changed, and ends its hold.
//
// Control: a delete that does not read the retention.
func TestHeldDeleteDeletesAtLimitsRetentionAlone(t *testing.T) {
	d := newDeleteStack(t)
	d.live("6")
	retain := func(retention nats.RetentionPolicy, change func(js nats.JetStreamContext, config *nats.StreamConfig) error) {
		t.Helper()
		d.changeNotifications(func(js nats.JetStreamContext) error {
			info, err := js.StreamInfo(topology.Stream)
			if err != nil {
				return err
			}
			info.Config.Retention = retention
			return change(js, &info.Config)
		})
		d.awaitStreamLeaders()
	}
	publish := func() uint64 {
		t.Helper()
		require.NoError(t, d.reader(func(js nats.JetStreamContext) error {
			_, err := js.Publish("notifications.legion.acme.state", []byte("an event"))
			return err
		}))
		return d.streamInfo(topology.Stream).State.Msgs
	}

	d.makeConsumer(unlike)
	retain(nats.InterestPolicy, func(js nats.JetStreamContext, config *nats.StreamConfig) error {
		_, err := js.UpdateStream(config)
		return err
	})
	stored := publish()
	require.NotZero(t, stored)
	code, stdout, stderr := d.run(append(callerArgs(t, "replace"), "--hold", d.set())...)
	require.Zero(t, code)
	require.Contains(t, stdout, "DELETED")
	require.Contains(t, stderr, "ENVOY_NOTIFICATIONS_RETENTION")
	after := d.streamInfo(topology.Stream)
	require.Equal(t, nats.LimitsPolicy, after.Config.Retention)
	require.Equal(t, stored, after.State.Msgs)
	d.requireMissing()

	retain(nats.WorkQueuePolicy, func(js nats.JetStreamContext, config *nats.StreamConfig) error {
		if err := js.DeleteStream(topology.Stream); err != nil {
			return err
		}
		_, err := js.AddStream(config)
		return err
	})
	d.makeConsumer(unlike)
	stored = publish()
	before := d.requireConsumer()
	id := d.set()
	code, stdout, stderr = d.run(append(callerArgs(t, "replace"), "--hold", id)...)
	require.Equal(t, 1, code)
	require.NotContains(t, stdout, "OWED")
	require.Contains(t, stderr, "clickhouse-notifications is not deleted")
	require.Equal(t, before.Created, d.requireConsumer().Created)
	require.Equal(t, stored, d.streamInfo(topology.Stream).State.Msgs)
	require.Equal(t, natsgrant.OperatorPhaseReleased, d.row().Phase)
	stopped, ok := d.journal(id).Latest(CommandHeldDelete, holdrecord.StateStop)
	require.True(t, ok)
	left, recorded := stopped.Left()
	require.True(t, recorded)
	require.Len(t, left, 1)
	require.Equal(t, holdrecord.LeftUnchanged, left[0].Left)
}

// killAt ends the run that writes to the broker where at picks a write: before the broker has the
// write, or once it has answered it.
type killAt struct {
	at    func(path string, body []byte) bool
	after bool
}

func (k killAt) RoundTrip(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		var err error
		if body, err = io.ReadAll(req.Body); err != nil {
			return nil, err
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
	}
	picked := req.Method == http.MethodPut && k.at(req.URL.Path, body)
	if picked && !k.after {
		runtime.Goexit()
	}
	resp, err := http.DefaultTransport.RoundTrip(req)
	if picked {
		if err == nil {
			_ = resp.Body.Close()
		}
		runtime.Goexit()
	}
	return resp, err
}

// killed runs the command with args until kill ends it. As after a kill, nothing of the run answers,
// writes or prints after that.
func (d *deleteStack) killed(kill http.RoundTripper, args ...string) {
	d.t.Helper()
	deps := d.d
	if kill != nil {
		deps.Records = func(context.Context, HubFlags, bool) (*holdrecord.Client, error) {
			config := d.s.Broker.Config()
			config.HTTP = &http.Client{Transport: kill}
			return holdrecord.New(config)
		}
	}
	ended := make(chan int, 1)
	var stdout, stderr bytes.Buffer
	go func() {
		defer close(ended)
		ended <- StoreCommand(context.Background(), d.args(args...), &stdout, &stderr, deps)
	}()
	code, answered := <-ended
	require.False(d.t, answered, "the run answered %d before its kill: %s%s", code, stdout.String(), stderr.String())
}

func (d *deleteStack) requireRemade() {
	d.t.Helper()
	require.Equal(d.t, 10_000, d.requireConsumer().Config.MaxAckPending)
	require.Equal(d.t, natsgrant.OperatorPhaseReleased, d.row().Phase)
	require.Equal(d.t, "7", d.liveKey())
}

func rowMovesTo(phase natsgrant.OperatorPhase) func(string, []byte) bool {
	return func(path string, body []byte) bool {
		var move struct {
			Phase natsgrant.OperatorPhase `json:"phase"`
		}
		return path == "/v1/nats-hold" && json.Unmarshal(body, &move) == nil && move.Phase == phase
	}
}

// A run killed after any step is finished by its rerun: the consumer is as its row declares it, the
// hold has ended and the Job carries the key. While the killed run's hold stands, a run without
// --hold is refused, naming the hold to go on in.
//
// Controls: a rerun that takes a missing consumer for one to keep, which then never raises the key;
// one that deletes on a replace alone, which deletes the consumer that the killed run had made.
func TestHeldDeleteARerunFinishesAKilledRun(t *testing.T) {
	d := newDeleteStack(t)
	for _, c := range []struct {
		name string
		kill killAt
		// inHold says that the rerun goes on in the killed run's hold.
		inHold bool
		stdout string
		runs   []string
	}{
		{"after its intent", killAt{lastEntryIs(CommandHeldDelete, holdrecord.StateIntent), true}, true, "DELETED", []string{"preview 1", "up 1"}},
		{"after its delete", killAt{lastEntryIs(CommandHeldDelete, holdrecord.StateDone), false}, true, "MISSING", []string{"preview 1", "up 1"}},
		{"after its done entry", killAt{lastEntryIs(CommandHeldDelete, holdrecord.StateDone), true}, true, "released hold", []string{"preview 1", "up 1"}},
		{"after its hold's last move, in the hold", killAt{rowMovesTo(natsgrant.OperatorPhaseReleased), true}, true, "read back", []string{"preview 1", "up 1"}},
		{"after its hold's last move", killAt{rowMovesTo(natsgrant.OperatorPhaseReleased), true}, false, "MISSING", []string{"preview 1", "up 1"}},
		{"after its hold ended", killAt{lastEntryIs(holdrecord.CommandRelease, holdrecord.StateDone), true}, false, "MISSING", []string{"preview 1", "up 1"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			d.live("6")
			d.makeConsumer(unlike)
			id := d.set()
			d.killed(c.kill, append(d.program.args(), "--hold", id)...)
			require.Equal(t, []string{"preview 1"}, d.program.runs())
			args := d.program.args()
			if c.inHold {
				if d.row().Phase != natsgrant.OperatorPhaseReleased {
					code, _, stderr := d.run(args...)
					require.Equal(t, 1, code)
					require.Contains(t, stderr, "--hold "+id)
					require.Empty(t, d.program.runs())
				}
				args = append(args, "--hold", id)
			}
			code, stdout, _ := d.run(args...)
			require.Zero(t, code)
			require.Contains(t, stdout, c.stdout)
			require.Equal(t, c.runs, d.program.runs())
			d.requireRemade()
		})
	}

	t.Run("after its apply", func(t *testing.T) {
		d.live("6")
		d.makeConsumer(unlike)
		id := d.set()
		d.check.killed = true
		d.killed(nil, append(d.program.args(), "--hold", id)...)
		d.check.killed = false
		require.Equal(t, []string{"preview 1", "up 1"}, d.program.runs())
		made := d.requireConsumer()
		code, stdout, _ := d.run(d.program.args()...)
		require.Zero(t, code)
		requireOrder(t, stdout, "KEPT", "it matches its row", "read back")
		require.Equal(t, []string{"preview 1", "preview unset", "up unset"}, d.program.runs())
		require.Equal(t, made.Created, d.requireConsumer().Created)
		d.requireRemade()
	})
}

// A run killed as it began its hold leaves the hold prepared, and its rerun with --hold sets that
// hold, whole, before it deletes.
func TestHeldDeleteARerunSetsAHoldThatItsKilledRunPrepared(t *testing.T) {
	d := newDeleteStack(t)
	d.live("6")
	d.makeConsumer(unlike)
	d.killed(killAt{func(path string, body []byte) bool {
		var write struct {
			Kind string `json:"kind"`
		}
		return path == "/v1/nats-hold/records" && json.Unmarshal(body, &write) == nil && write.Kind == holdrecord.JournalKind
	}, true}, d.program.args()...)
	row := d.row()
	require.Equal(t, natsgrant.OperatorPhasePrepare, row.Phase)
	code, _, stderr := d.run(d.program.args()...)
	require.Equal(t, 1, code)
	require.Contains(t, stderr, "--hold "+row.HoldID)
	require.Equal(t, 20_000, d.requireConsumer().Config.MaxAckPending)

	code, _, _ = d.run(append(d.program.args(), "--hold", row.HoldID)...)
	require.Zero(t, code)
	require.Equal(t, []string{"hold set intent", "hold set done", "store held-delete intent", "store held-delete done", "hold release intent", "hold release done"},
		d.journalCommands(row.HoldID))
	d.requireRemade()
}

// refusedRun runs the command with args on deps that open nothing, and requires that it opens
// nothing: neither the broker, the hub nor Kubernetes.
func refusedRun(t *testing.T, grant func() (natsgrant.Permissions, error), args ...string) (int, string) {
	t.Helper()
	opened := func(what string) error {
		t.Errorf("the refused run opened %s", what)
		return errors.New("opened " + what)
	}
	deps := Deps{
		Records:   func(context.Context, HubFlags, bool) (*holdrecord.Client, error) { return nil, opened("the broker") },
		Operator:  func(context.Context, HubFlags) (*Operator, error) { return nil, opened("the hub") },
		HeldGrant: grant,
	}
	full := append(append([]string{"held-delete"}, args...), commonArgs...)
	full = append(full, "--nats", "nats://hub.example:4222", "--probe-token-file", "/dev/null")
	var stdout, stderr bytes.Buffer
	code := StoreCommand(t.Context(), full, &stdout, &stderr, deps)
	require.Empty(t, stdout.String())
	return code, stderr.String()
}

func TestHeldDeleteWorkflowCanBePrepared(t *testing.T) {
	var output bytes.Buffer
	code := Command(t.Context(), append([]string{
		"prepare", "--workflow", "held-delete", "--reason", "replace the consumer",
		"--nats", "nats://hub.example:4222",
	}, commonArgs...), io.Discard, &output, Deps{
		Records: func(context.Context, HubFlags, bool) (*holdrecord.Client, error) {
			return nil, errors.New("the broker was opened")
		},
	})
	require.Equal(t, 1, code)
	require.Contains(t, output.String(), "the broker was opened")
	require.NotContains(t, output.String(), "--workflow")
}

// The command refuses, before it opens anything and runs a preview, a run that says neither who makes
// the apply nor both, a caller's preview of another commit than its apply's, a key that is no decimal
// number, and a hub that would refuse its delete: in a build with no inventory of the protected
// consumers, under a grant that denies the consumer's delete by name, and under one that allows it by
// a wildcard alone, which is what the operator holds with no inventory.
//
// Controls: a default form; a run that takes the broad right for the consumer's own.
func TestHeldDeleteRefusesBeforeItsHold(t *testing.T) {
	p := newDeleteProgram(t)
	const literal = "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.clickhouse-notifications"
	inputs := deleteInputs(t, "7")
	caller := callerArgs(t, "replace")
	for _, c := range []struct {
		name  string
		grant func() (natsgrant.Permissions, error)
		args  []string
		code  int
		want  string
	}{
		{"neither form", heldGrant(), inputs, 2, "exactly one of --program-dir and --apply-by-caller"},
		{"both forms", heldGrant(), slices.Concat(inputs, p.args(), []string{"--apply-by-caller"}), 2, "exactly one of --program-dir and --apply-by-caller"},
		{"no preview of the caller's", heldGrant(), slices.Concat(inputs, caller[:5]), 2, "--preview is required"},
		{"a preview of another commit", heldGrant(), slices.Concat(inputs, caller[:len(caller)-1], []string{strings.Repeat("f", 40)}), 2, "--preview-commit is not --commit"},
		{"a preview with --program-dir", heldGrant(), slices.Concat(inputs, p.args(), []string{"--preview", "/dev/null"}), 2, "--preview and --preview-commit are taken with --apply-by-caller alone"},
		{"no key", heldGrant(), p.args(), 2, "held-delete-key is required"},
		{"a key that is no number", heldGrant(), slices.Concat(deleteInputs(t, "seven"), p.args()), 2, "held-delete-key is not a decimal number"},
		{"no inventory of the protected consumers", nil, slices.Concat(inputs, p.args()), 1, "no inventory of the protected consumers"},
		{"a grant that denies the delete", heldGrant(literal), slices.Concat(inputs, p.args()), 1, literal},
		{"a file that is no preview", heldGrant(), slices.Concat(inputs, []string{"--apply-by-caller", "--stack", "staging", "--commit", deleteCommit, "--preview", "/dev/null", "--preview-commit", deleteCommit}), 1, "--preview: "},
	} {
		t.Run(c.name, func(t *testing.T) {
			code, stderr := refusedRun(t, c.grant, c.args...)
			require.Equal(t, c.code, code, stderr)
			require.Contains(t, stderr, c.want)
			require.NotContains(t, stderr, "seven")
			require.Empty(t, p.runs())
		})
	}
	t.Run("another release of the Pulumi CLI", func(t *testing.T) {
		p.write("version", "v3.1.0\n")
		code, stderr := refusedRun(t, heldGrant(), slices.Concat(inputs, p.args())...)
		require.Equal(t, 1, code)
		require.Contains(t, stderr, "v3.1.0")
		require.Empty(t, p.runs())
	})
	deny, err := heldGrant("$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.dispatch-ci")()
	const deleteCall = "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.clickhouse-notifications"
	broad := Deps{HeldGrant: func() (natsgrant.Permissions, error) {
		return natsgrant.Operator(natsgrant.OperatorPhaseHeld), nil
	}}
	require.ErrorContains(t, broad.mayDelete(topology.Stream, topology.ClickHouseNotificationsDurable), deleteCall,
		"a wildcard is not the protected consumer's held literal row")
	require.NoError(t, err)
	require.NoError(t, Deps{HeldGrant: func() (natsgrant.Permissions, error) { return deny, nil }}.mayDelete(topology.Stream, topology.ClickHouseNotificationsDurable),
		"a deny of another consumer's delete refuses this one's")
}

// `--list-inputs` prints the command's inputs, which are its flags but the ones of the command line
// alone, and the key, and reads no file, opens nothing and checks no other flag. --inputs takes each
// name it prints and no other.
//
// Control: a list written by hand, which a new flag does not join.
func TestHeldDeletesInputsAreItsFlags(t *testing.T) {
	const listed = "broker-url required\nconfigmap optional\nkube-namespace optional\nnats repeated\nprobe-token-file required\n" +
		"reason optional\nsigning-key-secret required\nstatefulset optional\ntoken-file required\nverify-keys required\nheld-delete-key required\n"
	var stdout, stderr bytes.Buffer
	code := StoreCommand(t.Context(), []string{"held-delete", "--inputs", filepath.Join(t.TempDir(), "absent"), "--list-inputs"}, &stdout, &stderr, Deps{})
	require.Zero(t, code)
	require.Equal(t, listed, stdout.String())
	require.Empty(t, stderr.String())

	take := func(text string) string {
		t.Helper()
		file := filepath.Join(t.TempDir(), "inputs")
		require.NoError(t, os.WriteFile(file, []byte(text), 0o600))
		var stderr bytes.Buffer
		StoreCommand(t.Context(), append([]string{"held-delete", "--inputs", file}, callerArgs(t, "replace")...), io.Discard, &stderr, Deps{})
		return stderr.String()
	}
	every := ""
	for line := range strings.Lines(listed) {
		name, _, _ := strings.Cut(line, " ")
		value := map[string]string{"held-delete-key": "7", "nats": "nats://hub.example:4222"}[name]
		if value == "" {
			value = "a-value"
		}
		every += name + "=" + value + "\n"
	}
	require.Contains(t, take(every), ErrNoConsumerInventory.Error(), "the file with every input was refused before the command ran")
	for _, name := range []string{"hold", "program-dir", "stack", "applier-credentials", "apply-by-caller", "commit", "preview", "preview-commit", "inputs", "list-inputs", "stream-max-bytes"} {
		require.NotContains(t, take(every+name+"=1\n"), ErrNoConsumerInventory.Error(), "the file took %s", name)
	}
}
