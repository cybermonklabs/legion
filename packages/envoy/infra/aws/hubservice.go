package aws

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/cloudwatch"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ecs"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/iam"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/internal/providers"
)

const (
	hubServiceTokenDir  = "/var/run/secrets/envoy-nats"
	programRecordsDir   = "/var/run/envoy-program-records"
	programRecordsFile  = programRecordsDir + "/records.json"
	writeProgramRecords = `umask 022; printf '%s' "$PROGRAM_RECORDS" > ` + programRecordsFile
	hubServiceTaskRole  = "-task-role"
	hubServiceExecution = "-execution-role"
)

type hubService struct {
	what, container, program     string
	image, audience, cpu, memory string
	tasks, healthPort            int
	settleSeconds, stopSeconds   int
	natsUrls                     pulumi.StringArrayInput
	programRecords               string
	environment                  func(natsURLs []string, tokenFile string) ([]core.Object, error)

	clusterArn, securityGroupId, alarmTopicArn, boundary pulumi.StringInput
	subnetIds                                            pulumi.StringArrayInput
	region, iamPath, namePrefix                          string
	baseTags                                             map[string]string
	logRetentionDays                                     *int
}

type hubServiceMade struct {
	serviceArn, serviceName, taskDefinitionArn, taskRoleArn, logGroupName, alarmTopicArn pulumi.StringOutput
}

func (s hubService) validate(name string) error {
	if !dispatchImageShape.MatchString(s.image) {
		return core.InputErrorf("image", "image must be pinned by digest, in the form <repository>@sha256:<64 hex>")
	}
	if err := checkListenerAudience("natsAudience", s.audience); err != nil {
		return err
	}
	for _, input := range []struct {
		name string
		set  bool
	}{
		{"natsUrls", s.natsUrls != nil}, {"clusterArn", s.clusterArn != nil},
		{"subnetIds", s.subnetIds != nil}, {"securityGroupId", s.securityGroupId != nil},
	} {
		if !input.set {
			return core.InputErrorf(input.name, "%s is required", input.name)
		}
	}
	if err := checkRoleSettings(true, s.boundary, s.iamPath, s.namePrefix); err != nil {
		return err
	}
	if longest := s.namePrefix + name + hubServiceExecution; len(longest) > iamRoleNameMax {
		return core.InputErrorf("namePrefix", "the role name %q is longer than the %d characters that IAM takes: shorten namePrefix or the component's name", longest, iamRoleNameMax)
	}
	if family := s.namePrefix + name; !ecsFamily.MatchString(family) {
		return core.InputErrorf("namePrefix", "namePrefix and the component's name give %q, which ECS does not take as the name of a task: use letters, digits, - and _ alone", family)
	}
	return refuseServiceTag(s.baseTags)
}

func newHubService[A any](ctx *pulumi.Context, typ, name string, comp pulumi.ComponentResource, args *A,
	serviceOf func(A) (hubService, error), opts []pulumi.ResourceOption,
) (hubServiceMade, error) {
	var none hubServiceMade
	if err := refuseSeededName(typ, name); err != nil {
		return none, err
	}
	refused := func(err error) (hubServiceMade, error) { return none, fmt.Errorf("%s %s: %w", typ, name, err) }
	checked := *args
	if err := seededPlainInput(checked); err != nil {
		return refused(err)
	}
	refuseSeedInputs(&checked, typ+" "+name)
	s, err := serviceOf(checked)
	if err != nil {
		return refused(err)
	}
	if err := s.validate(name); err != nil {
		return refused(err)
	}
	if err := providers.Require(ctx.Context(), typ, "aws", opts...); err != nil {
		return none, err
	}
	if err := ctx.RegisterComponentResource(typ, name, comp, opts...); err != nil {
		return none, err
	}
	return s.run(ctx, typ, name, comp)
}

func (s hubService) run(ctx *pulumi.Context, typ, name string, comp pulumi.Resource) (hubServiceMade, error) {
	var none hubServiceMade
	child := childOptions(comp, false)
	tags, physical := serviceTags(s.baseTags, name), s.namePrefix+name

	role := func(suffix string) (*iam.Role, error) {
		return newNamedRole(ctx, name+suffix, namedRole{
			physical: physical + suffix, path: s.iamPath, service: "ecs-tasks.amazonaws.com", tags: tags, boundary: s.boundary,
		}, child)
	}
	execution, err := role(hubServiceExecution)
	if err != nil {
		return none, err
	}
	attachment, err := attachTaskExecutionPolicy(ctx, name+"-execution-policy", execution, child)
	if err != nil {
		return none, err
	}
	taskRole, err := role(hubServiceTaskRole)
	if err != nil {
		return none, err
	}
	mint, err := newInlinePolicy(ctx, name+"-task-mint-role-tokens", taskRole.Name, pulumi.String(awsRoleTokenPolicy(s.audience)), child)
	if err != nil {
		return none, err
	}
	logs, err := newLogGroup(ctx, name+"-log-group", "/ecs/"+physical, orInt(s.logRetentionDays, defaultLogRetentionDays), tags, child)
	if err != nil {
		return none, err
	}

	taskArgs := fargateTask{
		family: physical, cpu: s.cpu, memory: s.memory, executionRoleArn: execution.Arn, taskRoleArn: taskRole.Arn, tags: tags,
		containerDefinitions: pulumi.All(s.natsUrls.ToStringArrayOutput(), logs.Name, resolveRegion(ctx, s.region, pulumi.Parent(comp))).
			ApplyT(func(v []any) (string, error) {
				containers, err := s.containers(v[0].([]string), v[1].(string), v[2].(string))
				if err != nil {
					return "", fmt.Errorf("%s %s: %w", typ, name, err)
				}
				return containers, nil
			}).(pulumi.StringOutput),
	}.args()
	taskArgs.Volumes = scratchVolumes(s.tokenContainer())
	if s.programRecords != "" {
		taskArgs.Volumes = scratchVolumes(s.tokenContainer(), s.recordsContainer())
	}
	task, err := ecs.NewTaskDefinition(ctx, name+"-task", taskArgs, withOpts(child, pulumi.DependsOn([]pulumi.Resource{attachment, mint}))...)
	if err != nil {
		return none, err
	}
	service, err := ecs.NewService(ctx, name+"-service", &ecs.ServiceArgs{
		Cluster: s.clusterArn, TaskDefinition: task.Arn, DesiredCount: pulumi.Int(s.tasks), LaunchType: pulumi.String("FARGATE"),
		AvailabilityZoneRebalancing: pulumi.String("DISABLED"),
		DeploymentMaximumPercent:    pulumi.Int(oneMoreTask(s.tasks)), DeploymentMinimumHealthyPercent: pulumi.Int(100),
		DeploymentCircuitBreaker: ecs.ServiceDeploymentCircuitBreakerArgs{Enable: pulumi.Bool(true), Rollback: pulumi.Bool(true)},
		WaitForSteadyState:       pulumi.Bool(true),
		NetworkConfiguration: ecs.ServiceNetworkConfigurationArgs{
			Subnets: s.subnetIds, SecurityGroups: pulumi.StringArray{s.securityGroupId}, AssignPublicIp: pulumi.Bool(false),
		},
		Tags: tags,
	}, withOpts(child, pulumi.Timeouts(&pulumi.CustomTimeouts{Create: s.deployTime(), Update: s.deployTime()}))...)
	if err != nil {
		return none, err
	}

	topic, err := resolveAlarmTopic(ctx, s.alarmTopicArn, alarmTopicSettings{name: name, tags: tags}, child)
	if err != nil {
		return none, err
	}
	alarm := noRunningTaskAlarm(physical+"-no-running-task", logs.Name.ApplyT(func(group string) *string {
		description := runningTaskAlarmDescription(s.what, group, false)
		return &description
	}).(pulumi.StringPtrOutput), s.clusterArn.ToStringOutput(), service.Name)
	alarm.AlarmActions, alarm.OkActions, alarm.Tags = pulumi.Array{topic}, pulumi.Array{topic}, tags
	if _, err := cloudwatch.NewMetricAlarm(ctx, name+"-no-running-task", alarm, child...); err != nil {
		return none, err
	}
	return hubServiceMade{
		serviceArn: service.ID().ToStringOutput(), serviceName: service.Name, taskDefinitionArn: task.Arn,
		taskRoleArn: taskRole.Arn, logGroupName: logs.Name, alarmTopicArn: topic,
	}, nil
}

func (s hubService) deployTime() string { return fmt.Sprintf("%dm", max(15, 5*s.tasks)) }

func oneMoreTask(tasks int) int { return 100 + (100+tasks-1)/tasks }

func (s hubService) tokenContainer() string { return s.container + "-nats-token" }

func (s hubService) recordsContainer() string { return s.container + "-program-records" }

func checkProgramRecords(text string) error {
	var records map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text), &records); err != nil || records == nil {
		return core.InputErrorf("programRecords", "programRecords must be the JSON object of the stack's program records")
	}
	return nil
}

func (s hubService) containers(natsURLs []string, logGroup, region string) (string, error) {
	if len(natsURLs) == 0 {
		return "", core.InputErrorf("natsUrls", "natsUrls needs at least one URL")
	}
	if err := core.CheckTokenURLs("natsUrls", natsURLs); err != nil {
		return "", err
	}
	tokenFile := roleTokenFile(hubServiceTokenDir)
	env, err := s.environment(natsURLs, tokenFile)
	if err != nil {
		return "", err
	}
	mounts := []core.Object{mountAt(s.tokenContainer(), hubServiceTokenDir, true)}
	needs := []core.Object{{{Key: "containerName", Value: s.tokenContainer()}, {Key: "condition", Value: "HEALTHY"}}}
	if s.programRecords != "" {
		mounts = append(mounts, mountAt(s.recordsContainer(), programRecordsDir, true))
		needs = append(needs, core.Object{{Key: "containerName", Value: s.recordsContainer()}, {Key: "condition", Value: "SUCCESS"}})
	}
	service := core.Object{
		{Key: "name", Value: s.container},
		{Key: "image", Value: s.image},
		{Key: "essential", Value: true},
		{Key: "entryPoint", Value: []string{"/usr/local/bin/" + s.program}},
		{Key: "environment", Value: env},
		{Key: "mountPoints", Value: mounts},
		{Key: "dependsOn", Value: needs},
		{Key: "healthCheck", Value: core.Object{
			{Key: "command", Value: []string{"CMD-SHELL", s.health()}},
			{Key: "interval", Value: 30}, {Key: "timeout", Value: 5}, {Key: "retries", Value: 3}, {Key: "startPeriod", Value: 300},
		}},
		{Key: "logConfiguration", Value: awslogs(logGroup, region, s.container)},
	}
	if s.stopSeconds != 0 {
		service = append(service, core.Field{Key: "stopTimeout", Value: s.stopSeconds})
	}
	writer := append(awsRoleTokenWriter(s.image, region, logGroup, s.tokenContainer(), hubServiceTokenDir, s.audience, true),
		core.Field{Key: "healthCheck", Value: core.Object{
			{Key: "command", Value: []string{"CMD-SHELL", "test -s " + tokenFile}},
			{Key: "interval", Value: 5}, {Key: "timeout", Value: 5}, {Key: "retries", Value: 10}, {Key: "startPeriod", Value: 60},
		}})
	containers := []core.Object{service, writer}
	if s.programRecords != "" {
		containers = append(containers, core.Object{
			{Key: "name", Value: s.recordsContainer()},
			{Key: "image", Value: s.image},
			{Key: "essential", Value: false},
			{Key: "user", Value: "0"},
			{Key: "entryPoint", Value: []string{"/bin/sh", "-ec"}},
			{Key: "command", Value: []string{writeProgramRecords}},
			{Key: "environment", Value: []core.Object{environment("PROGRAM_RECORDS", s.programRecords)}},
			{Key: "mountPoints", Value: []core.Object{mountAt(s.recordsContainer(), programRecordsDir, false)}},
			{Key: "logConfiguration", Value: awslogs(logGroup, region, s.recordsContainer())},
		})
	}
	return core.PyJSON(containers, core.PyJSONOptions{EnsureASCII: true}), nil
}

func (s hubService) health() string {
	return fmt.Sprintf(`u=http://127.0.0.1:%d; `+
		`if [ -e /tmp/has-served ]; then curl -sf "$u/healthz" || exit 1; exit 0; fi; `+
		`curl -sf "$u/readyz" || { rm -f /tmp/ready-since; exit 1; }; `+
		`[ -e /tmp/ready-since ] || date +%%s > /tmp/ready-since; `+
		`[ $(($(date +%%s) - $(cat /tmp/ready-since))) -ge %d ] || exit 1; `+
		`touch /tmp/has-served`, s.healthPort, s.settleSeconds)
}

func environmentOf(settings []string) []core.Object {
	env := make([]core.Object, len(settings))
	for i, setting := range settings {
		name, value, _ := strings.Cut(setting, "=")
		env[i] = environment(name, value)
	}
	return env
}
