package aws

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/iam"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
)

// roleSettings are what every IAM role a component makes takes from its inputs: a permissions
// boundary (none when nil), an IAM path, and a prefix of its physical name (Pulumi's autoname from
// the logical name when empty).
type roleSettings struct {
	boundary   pulumi.StringInput
	path       string
	namePrefix string
}

// iamRoleNamePrefix is what IAM takes as a role name prefix: up to 38 characters, since the
// provider appends 26 to make the 64 a role name holds, from the characters a role name takes.
var iamRoleNamePrefix = regexp.MustCompile(`^[\w+=,.@-]{1,38}$`)

// iamRoleNameMax is the 64 characters IAM holds a role name to, and autonameSuffix what Pulumi
// adds to a logical name to make a physical one it was given none for: a hyphen and 7 characters.
// pulumi-aws refuses a longer name as it checks a role's inputs, so a component whose name is too
// long for the roles it makes fails in the middle of an apply unless the resolver refuses it first.
const (
	iamRoleNameMax = 64
	autonameSuffix = 8
)

// checkRoleSettings refuses permissionsBoundaryArn, iamPath and namePrefix given while the
// component makes no role, which would drop them silently, and an iamPath or namePrefix IAM
// refuses. makesRole is whether the component makes at least one role.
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

// checkRoleNames refuses a component name that makes a role name IAM refuses. made is the logical
// suffix of each role the component makes, and namePrefix, where the consumer gives one, names
// every role instead, under the 38 characters checkRoleSettings holds it to.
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

// madeRoles is the logical suffix of each role a component makes, for checkRoleNames: the
// execution role, the task role, or both, in the order newTaskRole registers them.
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

// ecsTasksTrustPolicy lets ECS tasks assume a role.
var ecsTasksTrustPolicy = core.PyJSON(core.Object{
	{Key: "Version", Value: "2012-10-17"},
	{Key: "Statement", Value: []core.Object{{
		{Key: "Effect", Value: "Allow"},
		{Key: "Principal", Value: core.Object{{Key: "Service", Value: "ecs-tasks.amazonaws.com"}}},
		{Key: "Action", Value: "sts:AssumeRole"},
	}}},
}, core.PyJSONOptions{})

// newTaskRole registers logicalName, a role ECS tasks assume, with s's boundary, path and name
// prefix, and attaches each of managed, an AWS managed policy's ARN, as <logicalName>-policy-<i>.
// It returns the role and every resource a task must wait for before it starts as it.
func newTaskRole(ctx *pulumi.Context, logicalName string, s roleSettings, managed []string, tags pulumi.StringMap,
	child []pulumi.ResourceOption,
) (*iam.Role, []pulumi.Resource, error) {
	args := &iam.RoleArgs{
		AssumeRolePolicy: pulumi.String(ecsTasksTrustPolicy),
		Path:             pulumi.String(s.path),
		Tags:             tags,
	}
	if s.path == "" {
		args.Path = pulumi.String("/")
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

// newInlinePolicy registers logicalName, the inline policy document on the role named role.
func newInlinePolicy(ctx *pulumi.Context, logicalName string, role, document pulumi.StringInput,
	child []pulumi.ResourceOption,
) (*iam.RolePolicy, error) {
	return iam.NewRolePolicy(ctx, logicalName, &iam.RolePolicyArgs{Role: role, Policy: document}, child...)
}

// efsWritePolicy lets a task mount, write and act as root on the file systems arns name, and on
// nothing else.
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

// ecsExecPolicy lets ECS Exec, which each component's service turns on, open its channels into the
// task.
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

// ecsTaskExecutionPolicy is AWS's managed policy that lets ECS pull a task's images and write its
// logs.
const ecsTaskExecutionPolicy = string(iam.ManagedPolicyAmazonECSTaskExecutionRolePolicy)
