package aws

import (
	"cmp"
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
	hubServiceTokenFile = hubServiceTokenDir + "/token"
	programRecordsDir   = "/var/run/envoy-program-records"
	programRecordsFile  = programRecordsDir + "/records.json"
	writeProgramRecords = `umask 022; printf '%s' "$PROGRAM_RECORDS" > ` + programRecordsFile
	hubServiceTaskRole  = "-task-role"
	hubServiceExecution = "-execution-role"

	hubServiceStartSeconds = 300
)

type hubService struct {
	what, container, program     string
	image, audience, cpu, memory string
	tasks, healthPort            int
	routesPort                   int
	settleSeconds, stopSeconds   int
	natsUrls                     pulumi.StringArrayInput
	programRecords               string
	environment                  func(natsURLs []string, tokenFile string) ([]core.Object, error)

	user, livePath string
	maximumPercent int
	moreTokens     []hubServiceToken
	volumes        []string
	parts          func(physical string, region, taskRoleArn pulumi.StringOutput) pulumi.Output
	warning        string
	policies       func(ctx *pulumi.Context, region pulumi.StringOutput, invoke pulumi.InvokeOption) []hubServicePolicy
	alarms         func(physical string, logGroup pulumi.StringOutput) []hubServiceAlarm

	clusterArn, securityGroupId, alarmTopicArn, boundary pulumi.StringInput
	routesTargetGroupArn                                 pulumi.StringInput
	subnetIds                                            pulumi.StringArrayInput
	region, iamPath, namePrefix                          string
	baseTags                                             map[string]string
	logRetentionDays                                     *int
}

type hubServiceToken struct{ input, container, dir, audience string }

func (t hubServiceToken) file() string { return t.dir + "/token" }

type hubServicePolicy struct {
	suffix   string
	document pulumi.StringInput
}

type hubServiceAlarm struct {
	suffix string
	args   *cloudwatch.MetricAlarmArgs
}

type hubServiceParts struct {
	environment, mounts []core.Object
	first, beside       []hubServiceContainer
}

type hubServiceContainer struct {
	name, image string
	more        core.Object
}

type hubServiceMade struct {
	serviceArn, serviceName, taskDefinitionArn, taskRoleArn, logGroupName, alarmTopicArn pulumi.StringOutput
	routesPort                                                                           int
}

func (s hubService) validate(name string) error {
	if !dispatchImageShape.MatchString(s.image) {
		return core.InputErrorf("image", "image must be pinned by digest, in the form <repository>@sha256:<64 hex>")
	}
	for _, token := range s.tokens() {
		if err := checkListenerAudience(token.input, token.audience); err != nil {
			return err
		}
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
	if s.warning != "" {
		if err := ctx.Log.Warn(s.warning, &pulumi.LogArgs{Resource: comp}); err != nil {
			return none, err
		}
	}
	return s.run(ctx, name, comp)
}

func (s hubService) run(ctx *pulumi.Context, name string, comp pulumi.Resource) (hubServiceMade, error) {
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
	var audiences, volumes []string
	for _, token := range s.tokens() {
		audiences, volumes = append(audiences, token.audience), append(volumes, token.container)
	}
	if s.programRecords != "" {
		volumes = append(volumes, s.recordsContainer())
	}
	region := resolveRegion(ctx, s.region, pulumi.Parent(comp))
	policies := []hubServicePolicy{{suffix: "-task-mint-role-tokens", document: pulumi.String(awsRoleTokenPolicy(audiences...))}}
	if s.policies != nil {
		policies = append(policies, s.policies(ctx, region, pulumi.Parent(comp))...)
	}
	waits := []pulumi.Resource{attachment}
	for _, policy := range policies {
		made, err := newInlinePolicy(ctx, name+policy.suffix, taskRole.Name, policy.document, child)
		if err != nil {
			return none, err
		}
		waits = append(waits, made)
	}
	logs, err := newLogGroup(ctx, name+"-log-group", "/ecs/"+physical, orInt(s.logRetentionDays, defaultLogRetentionDays), tags, child)
	if err != nil {
		return none, err
	}

	taskArgs := fargateTask{
		family: physical, cpu: s.cpu, memory: s.memory, executionRoleArn: execution.Arn, taskRoleArn: taskRole.Arn, tags: tags,
		containerDefinitions: pulumi.All(s.partsOf(physical, region, taskRole.Arn), logs.Name, region).ApplyT(func(v []any) string {
			return s.containers(v[0].(hubServiceParts), v[1].(string), v[2].(string))
		}).(pulumi.StringOutput),
	}.args()
	taskArgs.Volumes = scratchVolumes(append(volumes, s.volumes...)...)
	task, err := ecs.NewTaskDefinition(ctx, name+"-task", taskArgs, withOpts(child, pulumi.DependsOn(waits))...)
	if err != nil {
		return none, err
	}
	serviceArgs := &ecs.ServiceArgs{
		Cluster: s.clusterArn, TaskDefinition: task.Arn, DesiredCount: pulumi.Int(s.tasks), LaunchType: pulumi.String("FARGATE"),
		AvailabilityZoneRebalancing: pulumi.String("DISABLED"),
		DeploymentMaximumPercent:    pulumi.Int(cmp.Or(s.maximumPercent, oneMoreTask(s.tasks))), DeploymentMinimumHealthyPercent: pulumi.Int(100),
		DeploymentCircuitBreaker: ecs.ServiceDeploymentCircuitBreakerArgs{Enable: pulumi.Bool(true), Rollback: pulumi.Bool(true)},
		WaitForSteadyState:       pulumi.Bool(true),
		NetworkConfiguration: ecs.ServiceNetworkConfigurationArgs{
			Subnets: s.subnetIds, SecurityGroups: pulumi.StringArray{s.securityGroupId}, AssignPublicIp: pulumi.Bool(false),
		},
		Tags: tags,
	}
	if s.routesTargetGroupArn != nil {
		serviceArgs.LoadBalancers = ecs.ServiceLoadBalancerArray{ecs.ServiceLoadBalancerArgs{
			TargetGroupArn: s.routesTargetGroupArn, ContainerName: pulumi.String(s.container), ContainerPort: pulumi.Int(s.routesPort),
		}}
		serviceArgs.HealthCheckGracePeriodSeconds = pulumi.Int(hubServiceStartSeconds)
	}
	service, err := ecs.NewService(ctx, name+"-service", serviceArgs, withOpts(child, pulumi.Timeouts(&pulumi.CustomTimeouts{Create: "15m", Update: "15m"}))...)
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
	if s.alarms != nil {
		for _, alarm := range s.alarms(physical, logs.Name) {
			alarm.args.AlarmActions, alarm.args.OkActions, alarm.args.Tags = pulumi.Array{topic}, pulumi.Array{topic}, tags
			if _, err := cloudwatch.NewMetricAlarm(ctx, name+alarm.suffix, alarm.args, withOpts(child, pulumi.DependsOn([]pulumi.Resource{service}))...); err != nil {
				return none, err
			}
		}
	}
	return hubServiceMade{
		serviceArn: service.ID().ToStringOutput(), serviceName: service.Name, taskDefinitionArn: task.Arn,
		taskRoleArn: taskRole.Arn, logGroupName: logs.Name, alarmTopicArn: topic, routesPort: s.routesPort,
	}, nil
}

func oneMoreTask(tasks int) int { return 100 + (100+tasks-1)/tasks }

func (s hubService) tokens() []hubServiceToken {
	return append([]hubServiceToken{{"natsAudience", s.container + "-nats-token", hubServiceTokenDir, s.audience}}, s.moreTokens...)
}

func (s hubService) recordsContainer() string { return s.container + "-program-records" }

func checkProgramRecords(text string) error {
	var records map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text), &records); err != nil || records == nil {
		return core.InputErrorf("programRecords", "programRecords must be the JSON object of the stack's program records")
	}
	return nil
}

func (s hubService) partsOf(physical string, region, taskRoleArn pulumi.StringOutput) pulumi.Output {
	if s.parts != nil {
		return s.parts(physical, region, taskRoleArn)
	}
	return s.natsUrls.ToStringArrayOutput().ApplyT(func(natsURLs []string) (hubServiceParts, error) {
		if len(natsURLs) == 0 {
			return hubServiceParts{}, core.InputErrorf("natsUrls", "natsUrls needs at least one URL")
		}
		if err := core.CheckTokenURLs("natsUrls", natsURLs); err != nil {
			return hubServiceParts{}, err
		}
		env, err := s.environment(natsURLs, hubServiceTokenFile)
		return hubServiceParts{environment: env}, err
	})
}

func (s hubService) containers(parts hubServiceParts, logGroup, region string) string {
	var mounts, needs, others []core.Object
	need := func(container, condition string) {
		needs = append(needs, core.Object{{Key: "containerName", Value: container}, {Key: "condition", Value: condition}})
	}
	for _, token := range s.tokens() {
		mounts = append(mounts, mountAt(token.container, token.dir, true))
		need(token.container, "HEALTHY")
		others = append(others, append(awsRoleTokenWriter(s.image, region, logGroup, token.container, token.dir, token.audience, true),
			core.Field{Key: "healthCheck", Value: core.Object{
				{Key: "command", Value: []string{"CMD-SHELL", "test -s " + token.file()}},
				{Key: "interval", Value: 5}, {Key: "timeout", Value: 5}, {Key: "retries", Value: 10}, {Key: "startPeriod", Value: 60},
			}}))
	}
	first := parts.first
	if s.programRecords != "" {
		mounts = append(mounts, mountAt(s.recordsContainer(), programRecordsDir, true))
		first = append([]hubServiceContainer{{s.recordsContainer(), s.image, core.Object{
			{Key: "user", Value: "0"},
			{Key: "entryPoint", Value: []string{"/bin/sh", "-ec"}},
			{Key: "command", Value: []string{writeProgramRecords}},
			{Key: "environment", Value: []core.Object{environment("PROGRAM_RECORDS", s.programRecords)}},
			{Key: "mountPoints", Value: []core.Object{mountAt(s.recordsContainer(), programRecordsDir, false)}},
		}}}, first...)
	}
	for _, container := range first {
		need(container.name, "SUCCESS")
	}
	for _, container := range append(first, parts.beside...) {
		others = append(others, append(append(core.Object{
			{Key: "name", Value: container.name},
			{Key: "image", Value: container.image},
			{Key: "essential", Value: false},
		}, container.more...), core.Field{Key: "logConfiguration", Value: awslogs(logGroup, region, container.name)}))
	}
	service := core.Object{
		{Key: "name", Value: s.container},
		{Key: "image", Value: s.image},
		{Key: "essential", Value: true},
		{Key: "entryPoint", Value: []string{"/usr/local/bin/" + s.program}},
		{Key: "environment", Value: parts.environment},
		{Key: "mountPoints", Value: append(mounts, parts.mounts...)},
		{Key: "dependsOn", Value: needs},
		{Key: "healthCheck", Value: core.Object{
			{Key: "command", Value: []string{"CMD-SHELL", s.health()}},
			{Key: "interval", Value: 30}, {Key: "timeout", Value: 5}, {Key: "retries", Value: 3}, {Key: "startPeriod", Value: hubServiceStartSeconds},
		}},
		{Key: "logConfiguration", Value: awslogs(logGroup, region, s.container)},
	}
	if s.stopSeconds != 0 {
		service = append(service, core.Field{Key: "stopTimeout", Value: s.stopSeconds})
	}
	if s.routesTargetGroupArn != nil {
		service = append(service, core.Field{Key: "portMappings", Value: []core.Object{{{Key: "containerPort", Value: s.routesPort}, {Key: "protocol", Value: "tcp"}}}})
	}
	if s.user != "" {
		service = append(service, core.Field{Key: "user", Value: s.user})
	}
	return core.PyJSON(append([]core.Object{service}, others...), core.PyJSONOptions{EnsureASCII: true})
}

func (s hubService) health() string {
	return fmt.Sprintf(`u=http://127.0.0.1:%d; `+
		`if [ -e /tmp/has-served ]; then curl -sf "$u%s" || exit 1; exit 0; fi; `+
		`curl -sf "$u/readyz" || { rm -f /tmp/ready-since; exit 1; }; `+
		`[ -e /tmp/ready-since ] || date +%%s > /tmp/ready-since; `+
		`[ $(($(date +%%s) - $(cat /tmp/ready-since))) -ge %d ] || exit 1; `+
		`touch /tmp/has-served`, s.healthPort, cmp.Or(s.livePath, "/healthz"), s.settleSeconds)
}

func environmentOf(settings []string) []core.Object {
	env := make([]core.Object, len(settings))
	for i, setting := range settings {
		name, value, _ := strings.Cut(setting, "=")
		env[i] = environment(name, value)
	}
	return env
}
