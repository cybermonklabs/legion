package aws

import (
	"cmp"
	"regexp"
	"strconv"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws/arn"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/iam"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
)

type roleSettings struct {
	boundary   pulumi.StringInput
	path       string
	namePrefix string
}

var iamRoleNamePrefix = regexp.MustCompile(`^[\w+=,.@-]{1,38}$`)

const (
	iamRoleNameMax = 64
	autonameSuffix = 8
)

func checkRoleSettings(makesRole bool, boundary pulumi.StringInput, path, namePrefix string) error {
	if !makesRole {
		for _, given := range []struct {
			input string
			set   bool
		}{{"permissionsBoundaryArn", boundary != nil}, {"iamPath", path != ""}, {"namePrefix", namePrefix != ""}} {
			if given.set {
				return core.InputErrorf(given.input, "%s is given, but executionRoleArn and taskRoleArn name both roles, so the component makes no role to apply it to", given.input)
			}
		}
		return nil
	}
	if path != "" && (!strings.HasPrefix(path, "/") || !strings.HasSuffix(path, "/") || len(path) > 512) {
		return core.InputErrorf("iamPath", "iamPath %q is not an IAM path: it starts and ends with /, as /envoy/ does, and is at most 512 characters", path)
	}
	if namePrefix != "" && !iamRoleNamePrefix.MatchString(namePrefix) {
		return core.InputErrorf("namePrefix", "namePrefix %q is not a role name prefix IAM takes: at most 38 letters, digits and the characters +=,.@_-", namePrefix)
	}
	return nil
}

func checkRoleNames(name string, made []string, namePrefix string) error {
	if namePrefix != "" {
		return nil
	}
	for _, suffix := range made {
		if len(name)+len(suffix)+autonameSuffix > iamRoleNameMax {
			return core.InputErrorf("namePrefix", "the role %q with the hyphen and 7 characters Pulumi names it by is longer than the %d characters a role name takes: shorten the component's name to %d characters, or set namePrefix", name+suffix, iamRoleNameMax, iamRoleNameMax-autonameSuffix-len(suffix))
		}
	}
	return nil
}

func madeRoles(execution, task bool) []string {
	made := []string{}
	if execution {
		made = append(made, "-execution-role")
	}
	if task {
		made = append(made, "-task-role")
	}
	return made
}

var ecsTasksTrustPolicy = core.PyJSON(core.Object{
	{Key: "Version", Value: "2012-10-17"},
	{Key: "Statement", Value: []core.Object{{
		{Key: "Effect", Value: "Allow"},
		{Key: "Principal", Value: core.Object{{Key: "Service", Value: "ecs-tasks.amazonaws.com"}}},
		{Key: "Action", Value: "sts:AssumeRole"},
	}}},
}, core.PyJSONOptions{})

func newTaskRole(ctx *pulumi.Context, logicalName string, s roleSettings, managed []string, tags pulumi.StringMap,
	child []pulumi.ResourceOption,
) (*iam.Role, []pulumi.Resource, error) {
	args := &iam.RoleArgs{
		AssumeRolePolicy: pulumi.String(ecsTasksTrustPolicy),
		Path:             pulumi.String(cmp.Or(s.path, "/")),
		Tags:             tags,
	}
	if s.boundary != nil {
		args.PermissionsBoundary = s.boundary
	}
	if s.namePrefix != "" {
		args.NamePrefix = pulumi.String(s.namePrefix)
	}
	role, err := iam.NewRole(ctx, logicalName, args, child...)
	if err != nil {
		return nil, nil, err
	}
	waits := []pulumi.Resource{role}
	for i, arn := range managed {
		attachment, err := iam.NewRolePolicyAttachment(ctx, logicalName+"-policy-"+strconv.Itoa(i), &iam.RolePolicyAttachmentArgs{
			Role: role.Name, PolicyArn: pulumi.String(arn),
		}, child...)
		if err != nil {
			return nil, nil, err
		}
		waits = append(waits, attachment)
	}
	return role, waits, nil
}

func roleNameFromArn(input, value string) (string, error) {
	parsed, err := arn.Parse(value)
	name := parsed.Resource[strings.LastIndex(parsed.Resource, "/")+1:]
	if err != nil || parsed.Service != "iam" || parsed.AccountID == "" || !strings.HasPrefix(parsed.Resource, "role/") || name == "" {
		return "", core.InputErrorf(input, "%s must be the ARN of an IAM role, arn:<partition>:iam::<account>:role/<path><name>", input)
	}
	return name, nil
}

func sameRole(first, second string) bool {
	firstName, firstErr := roleNameFromArn("", first)
	secondName, secondErr := roleNameFromArn("", second)
	if firstErr != nil || secondErr != nil {
		return first == second
	}
	a, _ := arn.Parse(first)
	b, _ := arn.Parse(second)
	return a.Partition == b.Partition && a.AccountID == b.AccountID && strings.EqualFold(firstName, secondName)
}

func newInlinePolicy(ctx *pulumi.Context, logicalName string, role, document pulumi.StringInput,
	child []pulumi.ResourceOption,
) (*iam.RolePolicy, error) {
	return iam.NewRolePolicy(ctx, logicalName, &iam.RolePolicyArgs{Role: role, Policy: document}, child...)
}

func efsWritePolicy(arns []string) string {
	return core.PyJSON(core.Object{
		{Key: "Version", Value: "2012-10-17"},
		{Key: "Statement", Value: []core.Object{{
			{Key: "Effect", Value: "Allow"},
			{Key: "Action", Value: []string{"elasticfilesystem:ClientMount", "elasticfilesystem:ClientWrite", "elasticfilesystem:ClientRootAccess"}},
			{Key: "Resource", Value: arns},
		}}},
	}, core.PyJSONOptions{EnsureASCII: true})
}

var ecsExecPolicy = core.PyJSON(core.Object{
	{Key: "Version", Value: "2012-10-17"},
	{Key: "Statement", Value: []core.Object{{
		{Key: "Effect", Value: "Allow"},
		{Key: "Action", Value: []string{
			"ssmmessages:CreateControlChannel", "ssmmessages:CreateDataChannel",
			"ssmmessages:OpenControlChannel", "ssmmessages:OpenDataChannel",
		}},
		{Key: "Resource", Value: "*"},
	}}},
}, core.PyJSONOptions{EnsureASCII: true})

const ecsTaskExecutionPolicy = string(iam.ManagedPolicyAmazonECSTaskExecutionRolePolicy)
