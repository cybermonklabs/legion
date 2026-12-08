package aws

import (
	"fmt"
	"maps"
	"strings"

	awssdk "github.com/pulumi/pulumi-aws/sdk/v7/go/aws"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/cloudwatch"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/cognito"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ec2"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ecs"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/iam"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/kms"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/s3"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/secretsmanager"
	"github.com/pulumi/pulumi-command/sdk/go/command/local"
	"github.com/pulumi/pulumi-random/sdk/v4/go/random"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

// dispatchPort is the port Dispatch serves on in its task.
const dispatchPort = 8766

// dispatchBuild is one NewDispatch in progress: its settings and inputs, and each piece built so
// far that a later one reads.
type dispatchBuild struct {
	ctx    *pulumi.Context
	s      dispatchSettings
	args   *DispatchArgs
	child  []pulumi.ResourceOption
	invoke pulumi.InvokeOption

	region, account, cluster, taskGroup, alarmTopic pulumi.StringOutput
	network                                         taskNetwork       // the network the component made, when it made one
	groupRules                                      []pulumi.Resource // the rules of the task's group, which the service and each task wait for
	vpcId                                           pulumi.StringOutput
	subnetIds                                       pulumi.StringArrayOutput
	db                                              databaseServer
	roles                                           struct{ execution, task, bootstrap, backup, restore, backfill *iam.Role }
	credentials                                     *secretsmanager.Secret
	secretPolicies                                  []pulumi.Resource // the component's own secrets' policies
	secrets                                         dispatchSecretArns
	signInClient                                    *cognito.UserPoolClient
	files, assets, migration, backupBucket          *s3.Bucket
	backupKey                                       *kms.Key
	bootstrap, census, assetCopy                    *local.Command
	targetGroup                                     *dispatchTargetGroup
	service                                         *ecs.Service
	backfillTask, restoreTask, backupTask           *ecs.TaskDefinition
	backfillLogs, restoreLogs, backupLogs           *cloudwatch.LogGroup
	backupAlarm                                     *cloudwatch.MetricAlarm
}

// dispatchSecretArns are the ARNs of the secrets Dispatch's task reads, "" where it reads none.
type dispatchSecretArns struct {
	agentToken, signingKey, signInClientSecret, appPem pulumi.StringOutput
	signIn, app                                        bool
}

// tags are a child's tags: baseTags and service, <name><suffix>.
func (b *dispatchBuild) tags(suffix string) pulumi.StringMap {
	t := map[string]string{"service": b.s.name + suffix}
	maps.Copy(t, b.args.BaseTags)
	return pulumi.ToStringMap(t)
}

// subnets are the task's subnets as one output.
func (b *dispatchBuild) subnets() pulumi.StringArrayOutput {
	return b.subnetIds
}

// keptPolicies orders a child after the operator's secretPolicies.
func (b *dispatchBuild) keptPolicies() pulumi.ResourceOption {
	if b.args.SecretPolicies == nil {
		return pulumi.DependsOn(nil)
	}
	return pulumi.DependsOnInputs(b.args.SecretPolicies.ToStringArrayOutput().ApplyT(func([]string) []pulumi.Resource { return nil }).(pulumi.ResourceArrayOutput))
}

// build registers every child, in the order each needs the ones before it.
func (b *dispatchBuild) build() error {
	b.region = providerRegion(b.ctx, b.invoke)
	b.account = awssdk.GetCallerIdentityOutput(b.ctx, awssdk.GetCallerIdentityOutputArgs{}, b.invoke).AccountId()
	var err error
	if b.args.SubnetIds != nil {
		b.vpcId, b.subnetIds = b.args.VpcId.ToStringOutput(), b.args.SubnetIds.ToStringArrayOutput()
	} else {
		if b.network, err = resolveTaskNetwork(b.ctx, b.s.name, nil, nil, b.tags(""), b.child, b.invoke); err != nil {
			return err
		}
		b.vpcId, b.subnetIds = b.network.vpcId, pulumi.StringArray(b.network.subnets).ToStringArrayOutput()
	}
	if err := b.newTaskGroup(); err != nil {
		return err
	}
	if b.args.ClusterArn != nil {
		b.cluster = b.args.ClusterArn.ToStringOutput()
	} else if b.cluster, err = newCluster(b.ctx, b.s.name, b.tags(""), b.child); err != nil {
		return err
	}
	if b.args.AlarmTopicArn != nil {
		b.alarmTopic = b.args.AlarmTopicArn.ToStringOutput()
	} else if b.alarmTopic, err = newAlarmTopic(b.ctx, b.s.name, b.tags(""), b.child); err != nil {
		return err
	}
	if err := b.newRoles(); err != nil {
		return err
	}
	if err := b.newCredentials(); err != nil {
		return err
	}
	if err := b.newSecrets(); err != nil {
		return err
	}
	if err := b.newBuckets(); err != nil {
		return err
	}
	if b.db, err = b.resolveDatabaseServer(); err != nil {
		return err
	}
	if err := b.peerRules("database", b.db.securityGroup, 5432, ""); err != nil {
		return err
	}
	if err := b.newBootstrap(); err != nil {
		return err
	}
	if err := b.newRestore(); err != nil {
		return err
	}
	if err := b.newBackfill(); err != nil {
		return err
	}
	if err := b.newAssetCopy(); err != nil {
		return err
	}
	if err := b.newService(); err != nil {
		return err
	}
	if !b.s.startService {
		return nil
	}
	return b.newBackup()
}

// newTaskGroup registers <name>-task-sg, the task's group. In the component's own VPC it may reach
// any address (<name>-task-sg-egress). In the operator's VPC its egress is HTTPS anywhere
// (<name>-task-egress-https), which the image pulls, the secrets and the AWS APIs need, plus the
// rules each peer needs and, behind a listener, the rules between the task and the load balancer.
func (b *dispatchBuild) newTaskGroup() error {
	if b.network.made != nil {
		// The component's own VPC holds nothing but Dispatch, and Envoy is reached across the
		// internet or the tailnet on whatever ports its URLs name: the task may reach any address,
		// as every task group the components make may (newTaskSecurityGroup), and nothing reaches it.
		var err error
		b.taskGroup, b.groupRules, err = newTaskSecurityGroup(b.ctx, b.s.logical("task"), b.s.taskGroupDescription,
			b.vpcId, b.network.cidrOf(b.ctx, b.invoke), nil, b.tags(""), b.child)
		return err
	}
	group, err := ec2.NewSecurityGroup(b.ctx, b.s.logical("task-sg"), &ec2.SecurityGroupArgs{
		VpcId: b.vpcId, Description: pulumi.String(b.s.taskGroupDescription), Tags: b.tags(""),
	}, b.child...)
	if err != nil {
		return err
	}
	b.taskGroup = group.ID().ToStringOutput()
	// The provider takes the group's own allow-all egress away as it creates the group, so a task
	// that starts before this rule exists reaches no registry, no secret and no AWS API.
	egress, err := ec2.NewSecurityGroupRule(b.ctx, b.s.logical("task-egress-https"), &ec2.SecurityGroupRuleArgs{
		Type: pulumi.String("egress"), SecurityGroupId: b.taskGroup, FromPort: pulumi.Int(443), ToPort: pulumi.Int(443),
		Protocol: pulumi.String("tcp"), CidrBlocks: pulumi.StringArray{pulumi.String("0.0.0.0/0")},
	}, b.child...)
	if err != nil {
		return err
	}
	b.groupRules = append(b.groupRules, egress)
	for _, p := range b.args.Peers {
		if err := b.peerRules(p.Key, p.SecurityGroupId.ToStringOutput(), p.Port, p.IngressLogicalName); err != nil {
			return err
		}
	}
	if l := b.args.Listener; l != nil {
		for _, r := range []struct {
			part, direction string
			group, source   pulumi.StringInput
		}{
			{"task-ingress-shared-alb", "ingress", b.taskGroup, l.LoadBalancerSecurityGroupId},
			{"shared-alb-egress-task", "egress", l.LoadBalancerSecurityGroupId, b.taskGroup},
		} {
			if err := b.groupRule(r.part, r.direction, r.group, r.source, dispatchPort); err != nil {
				return err
			}
		}
	}
	return nil
}

// peerRules registers ingressName (unset: <name>-<key>-ingress-task) on peer from the task's group,
// and <name>-task-egress-<key> to peer, except on 443, which the task's own egress already allows.
// Each rule joins groupRules, so a task that reaches the peer, as the bootstrap reaches the
// database on 5432, starts only once both directions are open.
func (b *dispatchBuild) peerRules(key string, peer pulumi.StringInput, port int, ingressName string) error {
	if ingressName == "" {
		ingressName = b.s.logical(key + "-ingress-task")
	}
	ingress, err := ec2.NewSecurityGroupRule(b.ctx, ingressName, b.ruleArgs("ingress", peer, b.taskGroup, port), b.child...)
	if err != nil {
		return err
	}
	b.groupRules = append(b.groupRules, ingress)
	if port == 443 {
		return nil
	}
	return b.groupRule("task-egress-"+key, "egress", b.taskGroup, peer, port)
}

// groupRule registers <name>-<part>, a TCP rule of direction on group for port, to or from source,
// and adds it to groupRules.
func (b *dispatchBuild) groupRule(part, direction string, group, source pulumi.StringInput, port int) error {
	rule, err := ec2.NewSecurityGroupRule(b.ctx, b.s.logical(part), b.ruleArgs(direction, group, source, port), b.child...)
	if err != nil {
		return err
	}
	b.groupRules = append(b.groupRules, rule)
	return nil
}

func (b *dispatchBuild) ruleArgs(direction string, group, source pulumi.StringInput, port int) *ec2.SecurityGroupRuleArgs {
	return &ec2.SecurityGroupRuleArgs{
		Type: pulumi.String(direction), SecurityGroupId: group, SourceSecurityGroupId: source,
		FromPort: pulumi.Int(port), ToPort: pulumi.Int(port), Protocol: pulumi.String("tcp"),
	}
}

// newRoles registers the execution roles whose secrets' policies name them before anything that
// waits on those policies. Dispatch's task role is the service's (newService).
func (b *dispatchBuild) newRoles() error {
	var err error
	for _, r := range []struct {
		role    **iam.Role
		name, s string
	}{
		{&b.roles.bootstrap, dispatchBootstrapExecutionRole, "-db"},
		{&b.roles.execution, dispatchExecutionRole, ""},
		{&b.roles.backup, dispatchBackupExecutionRole, "-backup"},
		{&b.roles.restore, dispatchRestoreExecutionRole, "-restore"},
		{&b.roles.backfill, dispatchBackfillExecutionRole, "-files"},
	} {
		if *r.role, err = b.newTaskRole(r.name, r.s); err != nil {
			return err
		}
	}
	return nil
}

// newSecrets resolves the secrets Dispatch's task reads: each the operator names, or for the agent
// token and the signing key a random value in a secret the component makes; the sign-in client the
// component makes with signIn, and its secret's container unless the operator names one. Then the
// database credentials' resource policy.
func (b *dispatchBuild) newSecrets() error {
	s, args := b.s, b.args
	generated := func(part string, length int, description string) (pulumi.StringOutput, error) {
		value, err := random.NewRandomPassword(b.ctx, s.logical(part+"-value"), &random.RandomPasswordArgs{
			Length: pulumi.Int(length), Special: pulumi.Bool(false),
		}, b.child...)
		if err != nil {
			return pulumi.StringOutput{}, err
		}
		secret, err := b.newSecret(part, description)
		if err != nil {
			return pulumi.StringOutput{}, err
		}
		if _, err := secretsmanager.NewSecretVersion(b.ctx, s.logical(part+"-version"), &secretsmanager.SecretVersionArgs{
			SecretId: secret.ID(), SecretString: pulumi.ToSecret(value.Result).(pulumi.StringOutput),
		}, b.child...); err != nil {
			return pulumi.StringOutput{}, err
		}
		policy, err := b.restrictSecret(part, secret, true, b.roles.execution)
		if err != nil {
			return pulumi.StringOutput{}, err
		}
		if policy != nil {
			b.secretPolicies = append(b.secretPolicies, policy)
		}
		return secret.Arn, nil
	}
	var err error
	if args.AgentTokenSecretArn != nil {
		b.secrets.agentToken = args.AgentTokenSecretArn.ToStringOutput()
	} else if b.secrets.agentToken, err = generated("agent-token", 48, "The bearer agents present to Dispatch "+s.base); err != nil {
		return err
	}
	if args.SigningKeySecretArn != nil {
		b.secrets.signingKey = args.SigningKeySecretArn.ToStringOutput()
	} else if b.secrets.signingKey, err = generated("signing-key", 64, "The key Dispatch "+s.base+" signs its cookies with"); err != nil {
		return err
	}
	if args.GithubAppPemSecretArn != nil {
		b.secrets.app, b.secrets.appPem = true, args.GithubAppPemSecretArn.ToStringOutput()
	}
	if si := args.SignIn; si != nil {
		b.secrets.signIn = true
		if err := b.newSignIn(si); err != nil {
			return err
		}
	}
	policy, err := b.restrictSecret("database-credentials", b.credentials, true,
		b.roles.execution, b.roles.bootstrap, b.roles.backup, b.roles.restore, b.roles.backfill)
	if err != nil {
		return err
	}
	if policy != nil {
		b.secretPolicies = append(b.secretPolicies, policy)
	}
	return nil
}

// newSecret registers <name>-<part>, a secret the component holds, named <secretNamePrefix><part>.
func (b *dispatchBuild) newSecret(part, description string) (*secretsmanager.Secret, error) {
	args := &secretsmanager.SecretArgs{
		Name: pulumi.String(b.s.secretPrefix + part), Description: pulumi.String(description), Tags: b.tags(""),
	}
	if b.s.disposable {
		args.RecoveryWindowInDays = pulumi.Int(0)
	}
	return secretsmanager.NewSecret(b.ctx, b.s.logical(part), args, b.child...)
}

// newSignIn registers <name>-signin-client, the Cognito app client people sign in through with the
// code flow and no password flow, and with managedLoginBranding its branding; and, unless the
// operator names the client secret's container, <name>-signin-client-secret holding it.
func (b *dispatchBuild) newSignIn(si *DispatchSignInArgs) error {
	s := b.s
	var err error
	b.signInClient, err = cognito.NewUserPoolClient(b.ctx, s.logical("signin-client"), &cognito.UserPoolClientArgs{
		Name:                            pulumi.String(s.signInClientName),
		UserPoolId:                      si.UserPoolId,
		GenerateSecret:                  pulumi.Bool(true),
		AllowedOauthFlows:               pulumi.ToStringArray([]string{"code"}),
		AllowedOauthFlowsUserPoolClient: pulumi.Bool(true),
		AllowedOauthScopes:              pulumi.ToStringArray([]string{"openid", "profile", "email"}),
		ExplicitAuthFlows:               pulumi.ToStringArray([]string{"ALLOW_REFRESH_TOKEN_AUTH"}),
		PreventUserExistenceErrors:      pulumi.String("ENABLED"),
		EnableTokenRevocation:           pulumi.Bool(true),
		CallbackUrls:                    pulumi.ToStringArray([]string{s.publicURL + "/auth/callback"}),
		SupportedIdentityProviders:      pulumi.StringArray{si.IdentityProviderName},
		AccessTokenValidity:             pulumi.Int(1),
		IdTokenValidity:                 pulumi.Int(1),
		RefreshTokenValidity:            pulumi.Int(30),
		TokenValidityUnits: cognito.UserPoolClientTokenValidityUnitsArgs{
			AccessToken: pulumi.String("hours"), IdToken: pulumi.String("hours"), RefreshToken: pulumi.String("days"),
		},
	}, b.child...)
	if err != nil {
		return err
	}
	if si.ManagedLoginBranding {
		if _, err := cognito.NewManagedLoginBranding(b.ctx, s.logical("signin-managed-login-branding"), &cognito.ManagedLoginBrandingArgs{
			UserPoolId: si.UserPoolId, ClientId: b.signInClient.ID(), UseCognitoProvidedValues: pulumi.Bool(true),
		}, b.child...); err != nil {
			return err
		}
	}
	if b.args.SignInClientSecretArn != nil {
		b.secrets.signInClientSecret = b.args.SignInClientSecretArn.ToStringOutput()
		return nil
	}
	secret, err := b.newSecret("signin-client-secret", "The sign-in client secret of Dispatch "+s.base)
	if err != nil {
		return err
	}
	if _, err := secretsmanager.NewSecretVersion(b.ctx, s.logical("signin-client-secret-version"), &secretsmanager.SecretVersionArgs{
		SecretId: secret.ID(), SecretString: pulumi.ToSecret(b.signInClient.ClientSecret).(pulumi.StringOutput),
	}, b.child...); err != nil {
		return err
	}
	policy, err := b.restrictSecret("signin-client-secret", secret, true, b.roles.execution)
	if err != nil {
		return err
	}
	if policy != nil {
		b.secretPolicies = append(b.secretPolicies, policy)
	}
	b.secrets.signInClientSecret = secret.Arn
	return nil
}

// firstLabel is hostname's first DNS label.
func firstLabel(hostname string) string { return strings.SplitN(hostname, ".", 2)[0] }

// errorf prefixes an error with the component.
func (b *dispatchBuild) errorf(format string, a ...any) error {
	return fmt.Errorf("%s %s: "+format, append([]any{dispatchType, b.s.name}, a...)...)
}
