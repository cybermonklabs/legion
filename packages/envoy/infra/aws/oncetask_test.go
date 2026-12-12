package aws

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

// oracleInput is one string input of one child in the oracle.
func oracleInput(t *testing.T, child, input string) string {
	t.Helper()
	data, err := os.ReadFile("testdata/oracle/dispatch.registrations.json")
	require.NoError(t, err)
	var all map[string]struct {
		Inputs map[string]any `json:"inputs"`
	}
	require.NoError(t, json.Unmarshal(data, &all))
	return all[child].Inputs[input].(string)
}

// The run-once script and the start script are byte for byte the deployment's own, in each shape
// it builds them: a plain run, a two-container run with a long wait, a run that prints its log and
// passes a refusal while Dispatch is stopped, and the start.
func TestRunOnceScriptsMatchTheDeployment(t *testing.T) {
	const cluster, region = "arn:aws:ecs:us-west-2:000000000000:cluster/example", "us-west-2"
	subnets := []string{"subnet-private-a", "subnet-private-b"}
	task := func(name string) string {
		return "arn:aws:ecs:us-west-2:000000000000:task-definition/" + name + ":7"
	}
	base := onceTask{cluster: cluster, subnets: subnets, securityGroup: "dispatch-task-sg_id", region: region}
	bootstrap := base
	bootstrap.taskDefinitionArn, bootstrap.logGroup, bootstrap.containerName = task("dispatch-bootstrap-task"), "/ecs/example-dispatch-bootstrap", "dispatch-database-bootstrap"
	require.Equal(t, oracleInput(t, "dispatch-database-bootstrap", "create"), runOnceScript(bootstrap))

	backup := base
	backup.taskDefinitionArn, backup.logGroup = task("dispatch-backup-task"), "/ecs/example-dispatch-backup"
	backup.containerName, backup.exitContainer, backup.otherContainers, backup.waitMinutes = "dispatch-backup", "dispatch-backup", []string{"dispatch-backup-dump"}, 30
	require.Equal(t, oracleInput(t, "dispatch-backup-first-run", "create"), runOnceScript(backup))

	census := base
	census.taskDefinitionArn, census.logGroup, census.containerName, census.printLog = task("dispatch-census-task"), "/ecs/example-dispatch-census", "dispatch-census", true
	census.passing = whileNoTaskRuns(cluster, "example-dispatch", region)
	require.Equal(t, oracleInput(t, "dispatch-census", "create"), runOnceScript(census))

	require.Equal(t, oracleInput(t, "dispatch-start-if-stopped", "create"),
		startIfStoppedScript(cluster, "dispatch-service", region, []string{"example-dispatch-restore", "example-dispatch-backup"}))
}

// A name Python's repr would spell otherwise is the caller's error.
func TestPyReprRefusesWhatReprEscapes(t *testing.T) {
	require.Equal(t, "'a/b'", pyRepr("a/b"))
	require.Panics(t, func() { pyRepr("it's") })
}
