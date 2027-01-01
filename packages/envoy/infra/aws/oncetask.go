package aws

import (
	"fmt"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
)

const (
	iamPropagationMarker    = "unable to assume the role"
	runTaskTransportMarkers = "Failed to connect to proxy URL|Could not connect to the endpoint URL|Read timeout on endpoint URL|Connect timeout on endpoint URL"
	runTaskAttempts         = 12
	runTaskRetrySeconds     = 10
	waiterMinutes           = 10
	taskPollSeconds         = 6
)

type onceTask struct {
	cluster, taskDefinitionArn string
	subnets                    []string
	securityGroup              string
	logGroup, containerName    string
	region                     string
	exitContainer              string
	otherContainers            []string
	waitMinutes                int
}

func pyRepr(s string) string {
	for _, r := range s {
		if r == '\'' || r == '\\' || r < 0x20 || r == 0x7f {
			panic(fmt.Sprintf("pyRepr: %q holds a character Python's repr escapes", s))
		}
	}
	return "'" + s + "'"
}

func runOnceScript(t onceTask) string {
	// RunTask can accept a task before the client loses its reply. Retain one token for all retries.
	runTask := "aws ecs run-task --cluster " + pyRepr(t.cluster) + " --task-definition " + pyRepr(t.taskDefinitionArn) +
		` --client-token "$run_task_token"` +
		" --launch-type FARGATE --network-configuration 'awsvpcConfiguration={subnets=[" + strings.Join(t.subnets, ",") +
		"],securityGroups=[" + t.securityGroup + "],assignPublicIp=DISABLED}' --region " + pyRepr(t.region) +
		" --query 'tasks[0].taskArn' --output text"
	exitQuery := "containers[0].exitCode"
	if t.exitContainer != "" {
		exitQuery = "(containers[?name==`" + t.exitContainer + "`].exitCode | [0])"
	}
	describeTask := `aws ecs describe-tasks --cluster ` + pyRepr(t.cluster) + ` --tasks "$task_arn" --region ` +
		pyRepr(t.region) + " --query " + pyRepr("tasks[0].[lastStatus, "+exitQuery+"]") + " --output text"
	streams := make([]string, 0, 1+len(t.otherContainers))
	for _, name := range append([]string{t.containerName}, t.otherContainers...) {
		streams = append(streams, "'"+name+"/"+name+"/${task_arn##*/}'")
	}
	waitMinutes := t.waitMinutes
	if waitMinutes == 0 {
		waitMinutes = waiterMinutes
	}
	lines := []string{
		"set -euo pipefail",
		"run_task_stderr=$(mktemp)",
		`run_task_token="envoy-${run_task_stderr##*/}-$$"`,
		fmt.Sprintf("for attempt in $(seq 1 %d); do", runTaskAttempts),
		"  if task_arn=$(" + runTask + ` 2>"$run_task_stderr"); then`,
		"    break",
		"  fi",
		fmt.Sprintf(`  if [ "$attempt" -eq %d ] || ! grep -Eq %s "$run_task_stderr"; then`,
			runTaskAttempts, pyRepr(iamPropagationMarker+"|"+runTaskTransportMarkers)),
		`    cat "$run_task_stderr" >&2`,
		"    exit 1",
		"  fi",
		`  cat "$run_task_stderr" >&2`,
		fmt.Sprintf(`  echo "ecs run-task attempt $attempt did not return a task. Retrying in %ds." >&2`, runTaskRetrySeconds),
		fmt.Sprintf("  sleep %d", runTaskRetrySeconds),
		"done",
		`test -n "$task_arn" && test "$task_arn" != None`,
		`describe_stderr=$(mktemp)`,
		`trap 'rm -f "$run_task_stderr" "$describe_stderr"' EXIT`,
		`wait_started=$SECONDS`,
		fmt.Sprintf(`wait_deadline=$((wait_started + %d))`, waitMinutes*60),
		fmt.Sprintf(`wait_notice=$((wait_started + %d))`, waiterMinutes*60),
		`task_status=`,
		`while (( SECONDS < wait_deadline )); do`,
		`  if (( SECONDS >= wait_notice )); then`,
		`    echo "the task is still running after $(((SECONDS - wait_started) / 60)) minutes; waiting again" >&2`,
		fmt.Sprintf(`    wait_notice=$((SECONDS + %d))`, waiterMinutes*60),
		`  fi`,
		`  if task_state=$(` + describeTask + ` 2>"$describe_stderr"); then`,
		`    IFS=$'\t' read -r task_status exit_code <<< "$task_state"`,
		`    if [ "$task_status" = STOPPED ]; then`,
		`      break`,
		`    fi`,
		`  else`,
		`    describe_status=$?`,
		fmt.Sprintf(`    if ! grep -Eq %s "$describe_stderr"; then`, pyRepr(runTaskTransportMarkers)),
		`      cat "$describe_stderr" >&2`,
		`      exit "$describe_status"`,
		`    fi`,
		`    echo "ecs describe-tasks hit a transport error; waiting for the same task" >&2`,
		`  fi`,
		fmt.Sprintf("  sleep %d", taskPollSeconds),
		`done`,
		`if [ "$task_status" != STOPPED ]; then`,
		`  cat "$describe_stderr" >&2`,
		fmt.Sprintf(`  echo "ECS task $task_arn did not stop within %d minutes" >&2`, waitMinutes),
		`  exit 1`,
		`fi`,
		`if [ "$exit_code" != 0 ]; then`,
		`  echo "` + t.containerName + ` exited $exit_code; container output: aws logs tail ` + pyRepr(t.logGroup) + " --log-stream-names " + strings.Join(streams, " ") + " --region " + pyRepr(t.region) + `" >&2`,
		"  exit 1",
		"fi",
	}
	return strings.Join(lines, "\n")
}

func startIfStoppedScript(cluster, service, region string, heldBy []string) string {
	ecs := "--cluster " + core.ShellQuote(cluster) + " --region " + core.ShellQuote(region)
	svc := core.ShellQuote(service)
	families := make([]string, len(heldBy))
	for i, f := range heldBy {
		families[i] = core.ShellQuote(f)
	}
	return `set -euo pipefail
desired="$(aws ecs describe-services ` + ecs + ` --services ` + svc + ` --query 'services[0].desiredCount' --output text)"
case "$desired" in
  ''|*[!0-9]*) echo "cannot read the desired count of ` + svc + `: $desired" >&2; exit 1 ;;
esac
if [ "$desired" != 0 ]; then
  echo "Dispatch runs $desired task(s): nothing to start"
  exit 0
fi
for family in ` + strings.Join(families, " ") + `; do
  running="$(aws ecs list-tasks ` + ecs + ` --family "$family" --query 'length(taskArns)' --output text)"
  if [ "$running" != 0 ]; then
    echo "refusing to start Dispatch: $running $family task(s) still run; start it after they end" >&2
    exit 1
  fi
done
aws ecs update-service ` + ecs + ` --service ` + svc + ` --desired-count 1 --force-new-deployment \
  --query 'service.desiredCount' --output text
echo "Dispatch was stopped: started it with a new deployment of the applied task definition"
`
}

func rollOnNewLoginScript(cluster, service, region, version string) string {
	return `set -euo pipefail
# credentials version ` + version + `
aws ecs update-service --cluster ` + core.ShellQuote(cluster) + ` --region ` + core.ShellQuote(region) +
		` --service ` + core.ShellQuote(service) + ` --force-new-deployment --query 'service.desiredCount' --output text
echo "started a new deployment of Dispatch, whose tasks read the new login"
`
}
