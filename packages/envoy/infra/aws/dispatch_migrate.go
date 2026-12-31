package aws

import (
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ecs"
	"github.com/pulumi/pulumi-command/sdk/go/command/local"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

func (b *dispatchBuild) newMigration(volumes ecs.TaskDefinitionVolumeArray, waits []pulumi.Resource) (*local.Command, error) {
	s := b.s
	logs, err := b.logGroup("migrate-log-group", s.physical("migrate"), 14, "-migrate")
	if err != nil {
		return nil, err
	}
	task, err := b.fargateDefinition("migrate-task", fargateTask{
		family: s.physical("migrate"), cpu: "1024", memory: "4096",
		executionRoleArn: b.roles.execution.Arn, taskRoleArn: b.roles.task.Arn,
		containerDefinitions: b.containerDefinitions(logs, s.serviceRoles.MigrationEnvironment, false, true), tags: b.tags("-migrate"),
	}, volumes, waits, b.keptPolicies())
	if err != nil {
		return nil, err
	}
	// The bootstrap command gets a new ID on replacement. Its inputs remain valid in a saved plan.
	return b.runOnce("migrate", task, logs,
		onceTask{containerName: s.name, exitContainer: s.name, waitMinutes: 40}, "45m",
		pulumi.Array{task.Arn, b.bootstrapTriggers},
		pulumi.DependsOn([]pulumi.Resource{b.bootstrap}), b.keptPolicies())
}
