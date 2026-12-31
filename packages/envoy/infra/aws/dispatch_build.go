package aws

import (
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

	"github.com/sjawhar/envoy/infra/core"
)

const dispatchPort = 8766

type dispatchBuild struct {
	ctx    *pulumi.Context
	s      dispatchSettings
	args   *DispatchArgs
	child  []pulumi.ResourceOption
	invoke pulumi.InvokeOption

	region, account, cluster, taskGroup, alarmTopic pulumi.StringOutput
	ids                                             pulumi.AnyOutput
	network                                         taskNetwork
	groupRules                                      []pulumi.Resource
	vpcId                                           pulumi.StringOutput
	subnetIds                                       pulumi.StringArrayOutput
	db                                              databaseServer
	roles                                           struct{ execution, task, bootstrap, backup, restore, backfill *iam.Role }
	credentials                                     *secretsmanager.Secret
	credentialsVersion                              *secretsmanager.SecretVersion
	secretPolicies                                  []pulumi.Resource
	secretVersions                                  []pulumi.Resource
	secrets                                         dispatchSecretArns
	signInClient                                    *cognito.UserPoolClient
	files, migration, backupBucket                  *s3.Bucket
	backupKey                                       *kms.Key
	bootstrap                                       *local.Command
	bootstrapTriggers                               pulumi.Array
	targetGroup                                     *dispatchTargetGroup
	mergeWindow                                     *dispatchMergeWindow
	service                                         *ecs.Service
	backfillTask, restoreTask, backupTask           *ecs.TaskDefinition
	backfillLogs, restoreLogs, backupLogs           *cloudwatch.LogGroup
	backupAlarm                                     *cloudwatch.MetricAlarm
}

type dispatchSecretArns struct {
	agentToken, signingKey, pushKey, signInClientSecret, appPem pulumi.StringOutput
}

func (b *dispatchBuild) tags(suffix string) pulumi.StringMap {
	return serviceTags(b.args.BaseTags, b.s.name+suffix)
}

func (b *dispatchBuild) keptPolicies() pulumi.ResourceOption {
	return afterPolicies(b.args.SecretPolicies)
}

func (b *dispatchBuild) build() error {
	b.region = resolveRegion(b.ctx, "", b.invoke)
	caller := awssdk.GetCallerIdentityOutput(b.ctx, awssdk.GetCallerIdentityOutputArgs{}, b.invoke)
	b.account = caller.AccountId()
	b.ids = callerIDs(caller, b.region, b.secretAdministrators())
	var err error
	if b.network, err = resolveDispatchNetwork(b.ctx, b.s.name, b.args.VpcId, b.args.SubnetIds, b.tags(""), b.child, b.invoke); err != nil {
		return err
	}
	b.vpcId, b.subnetIds = b.network.vpcId, pulumi.StringArray(b.network.subnets).ToStringArrayOutput()
	if err := b.newTaskGroup(); err != nil {
		return err
	}
	if b.cluster, err = resolveCluster(b.ctx, b.s.name, b.args.ClusterArn, b.tags(""), b.child); err != nil {
		return err
	}
	topic := alarmTopicSettings{name: b.s.name, tags: b.tags("")}
	if b.s.encryptAlarmTopic {
		topic.key = &alarmTopicKey{ids: b.ids, protect: b.s.protect, disposable: b.s.disposable}
	}
	if b.alarmTopic, err = resolveAlarmTopic(b.ctx, b.args.AlarmTopicArn, topic, b.child); err != nil {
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
	if err := b.newService(); err != nil {
		return err
	}
	if !b.s.startService {
		return nil
	}
	return b.newBackup()
}

func (b *dispatchBuild) newTaskGroup() error {
	if b.network.made != nil {
		var err error
		b.taskGroup, b.groupRules, err = newTaskSecurityGroup(b.ctx, b.s.logical("task"), b.s.taskGroupDescription,
			b.vpcId, taskIngress{}, b.tags(""), b.child)
		return err
	}
	group, err := ec2.NewSecurityGroup(b.ctx, b.s.logical("task-sg"), &ec2.SecurityGroupArgs{
		VpcId: b.vpcId, Description: pulumi.String(b.s.taskGroupDescription), Tags: b.tags(""),
	}, b.child...)
	if err != nil {
		return err
	}
	b.taskGroup = group.ID().ToStringOutput()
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

func (b *dispatchBuild) peerRules(key string, peer pulumi.StringInput, port int, ingressName string) error {
	rules, err := newPeerRules(b.ctx, b.s.name, b.taskGroup, key, peer, port, ingressName, b.child)
	b.groupRules = append(b.groupRules, rules...)
	return err
}

func (b *dispatchBuild) groupRule(part, direction string, group, source pulumi.StringInput, port int) error {
	rule, err := newGroupRule(b.ctx, b.s.logical(part), direction, group, source, port, b.child)
	if err != nil {
		return err
	}
	b.groupRules = append(b.groupRules, rule)
	return nil
}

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

func (b *dispatchBuild) newSecrets() error {
	s, args := b.s, b.args
	generated := func(part string, length int, description string) (pulumi.StringOutput, error) {
		value, err := random.NewRandomPassword(b.ctx, s.logical(part+"-value"), &random.RandomPasswordArgs{
			Length: pulumi.Int(length), Special: pulumi.Bool(false),
		}, b.child...)
		if err != nil {
			return pulumi.StringOutput{}, err
		}
		return b.newSecret(part, description, value.Result)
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
	if args.PushKeySecretArn != nil {
		b.secrets.pushKey = args.PushKeySecretArn.ToStringOutput()
	} else {
		key, err := random.NewRandomBytes(b.ctx, s.logical("push-vapid-key-bytes"), &random.RandomBytesArgs{
			Length: pulumi.Int(32),
		}, withOpts(b.child, pulumi.Protect(s.protect))...)
		if err != nil {
			return err
		}
		if b.secrets.pushKey, err = b.newSecret("push-vapid-key", "The stable browser push key for Dispatch "+s.base,
			key.Base64.ApplyT(core.DispatchVAPIDKey).(pulumi.StringOutput), pulumi.Protect(s.protect)); err != nil {
			return err
		}
	}
	if args.GithubAppPemSecretArn != nil {
		b.secrets.appPem = args.GithubAppPemSecretArn.ToStringOutput()
	}
	if si := args.SignIn; si != nil {
		if err := b.newSignIn(si); err != nil {
			return err
		}
	}
	return b.restrictSecret("database-credentials", b.credentials,
		b.roles.execution, b.roles.bootstrap, b.roles.backup, b.roles.restore, b.roles.backfill)
}

func (b *dispatchBuild) newSecret(part, description string, value pulumi.StringOutput, opts ...pulumi.ResourceOption) (pulumi.StringOutput, error) {
	args := &secretsmanager.SecretArgs{
		Name: pulumi.String(b.s.secretPrefix + part), Description: pulumi.String(description), Tags: b.tags(""),
	}
	if b.s.disposable {
		args.RecoveryWindowInDays = pulumi.Int(0)
	}
	secret, err := secretsmanager.NewSecret(b.ctx, b.s.logical(part), args, withOpts(b.child, opts...)...)
	if err != nil {
		return pulumi.StringOutput{}, err
	}
	version, err := secretsmanager.NewSecretVersion(b.ctx, b.s.logical(part+"-version"), &secretsmanager.SecretVersionArgs{
		SecretId: secret.ID(), SecretString: pulumi.ToSecret(value).(pulumi.StringOutput),
	}, b.child...)
	if err != nil {
		return pulumi.StringOutput{}, err
	}
	b.secretVersions = append(b.secretVersions, version)
	if err := b.restrictSecret(part, secret, b.roles.execution); err != nil {
		return pulumi.StringOutput{}, err
	}
	return secret.Arn, nil
}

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
	b.secrets.signInClientSecret, err = b.newSecret("signin-client-secret", "The sign-in client secret of Dispatch "+s.base, b.signInClient.ClientSecret)
	return err
}

func firstLabel(hostname string) string { return strings.SplitN(hostname, ".", 2)[0] }
