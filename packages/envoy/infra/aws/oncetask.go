package aws

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/infra/core"
)

const (
	iamPropagationMarker    = "unable to assume the role"
	runTaskAttempts         = 12
	runTaskRetrySeconds     = 10
	waiterMaxAttemptsMarker = "Max attempts exceeded"
	waiterMinutes           = 10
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
	runTask := "aws ecs run-task --cluster " + pyRepr(t.cluster) + " --task-definition " + pyRepr(t.taskDefinitionArn) +
		" --launch-type FARGATE --network-configuration 'awsvpcConfiguration={subnets=[" + strings.Join(t.subnets, ",") +
		"],securityGroups=[" + t.securityGroup + "],assignPublicIp=DISABLED}' --region " + pyRepr(t.region) +
		" --query 'tasks[0].taskArn' --output text"
	exitQuery := "tasks[0].containers[0].exitCode"
	if t.exitContainer != "" {
		exitQuery = "tasks[0].containers[?name==`" + t.exitContainer + "`].exitCode | [0]"
	}
	streams := make([]string, 0, 1+len(t.otherContainers))
	for _, name := range append([]string{t.containerName}, t.otherContainers...) {
		streams = append(streams, "'"+name+"/"+name+"/${task_arn##*/}'")
	}
	wait := "aws ecs wait tasks-stopped --cluster " + pyRepr(t.cluster) + ` --tasks "$task_arn" --region ` + pyRepr(t.region)
	waitLines := []string{wait}
	if t.waitMinutes > 0 {
		rounds := (t.waitMinutes + waiterMinutes - 1) / waiterMinutes
		waitLines = []string{
			"wait_stderr=$(mktemp)",
			fmt.Sprintf("for wait_round in $(seq 1 %d); do", rounds),
			"  if " + wait + ` 2>"$wait_stderr"; then`,
			"    break",
			"  fi",
			fmt.Sprintf(`  if [ "$wait_round" -eq %d ] || ! grep -q %s "$wait_stderr"; then`, rounds, pyRepr(waiterMaxAttemptsMarker)),
			`    cat "$wait_stderr" >&2`,
			"    exit 1",
			"  fi",
			fmt.Sprintf(`  echo "the task is still running after $((wait_round * %d)) minutes; waiting again" >&2`, waiterMinutes),
			"done",
		}
	}
	lines := []string{
		"set -euo pipefail",
		"run_task_stderr=$(mktemp)",
		fmt.Sprintf("for attempt in $(seq 1 %d); do", runTaskAttempts),
		"  if task_arn=$(" + runTask + ` 2>"$run_task_stderr"); then`,
		"    break",
		"  fi",
		fmt.Sprintf(`  if [ "$attempt" -eq %d ] || ! grep -q %s "$run_task_stderr"; then`, runTaskAttempts, pyRepr(iamPropagationMarker)),
		`    cat "$run_task_stderr" >&2`,
		"    exit 1",
		"  fi",
		fmt.Sprintf(`  echo "ecs run-task attempt $attempt: ECS cannot assume the task role yet (IAM propagation); retrying in %ds" >&2`, runTaskRetrySeconds),
		fmt.Sprintf("  sleep %d", runTaskRetrySeconds),
		"done",
		`test -n "$task_arn" && test "$task_arn" != None`,
	}
	lines = append(lines, waitLines...)
	lines = append(lines,
		`exit_code="$(aws ecs describe-tasks --cluster `+pyRepr(t.cluster)+` --tasks "$task_arn" --region `+pyRepr(t.region)+" --query "+pyRepr(exitQuery)+` --output text)"`,
		`if [ "$exit_code" != 0 ]; then`,
		`  echo "`+t.containerName+` exited $exit_code; container output: aws logs tail `+pyRepr(t.logGroup)+" --log-stream-names "+strings.Join(streams, " ")+" --region "+pyRepr(t.region)+`" >&2`,
		"  exit 1",
		"fi",
	)
	return strings.Join(lines, "\n")
}

func startIfStoppedScript(cluster, service, region string, heldBy []string, replicas int) string {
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
aws ecs update-service ` + ecs + ` --service ` + svc + ` --desired-count ` + fmt.Sprint(replicas) + ` --force-new-deployment \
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
