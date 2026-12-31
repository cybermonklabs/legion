package aws

import (
	"cmp"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/url"
	"path"
	"slices"
	"strings"
	"unicode"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ecs"
	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/awsoidc"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	identityaws "github.com/sjawhar/envoy/internal/cipher/identity/aws"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	brokerFilesVolume  = "broker-files"
	brokerFilesDir     = "/run/broker-files"
	brokerFilesGroup   = "10000"
	brokerMetricsPort  = 13382
	brokerProxyPort    = 13381
	brokerDrainSeconds = 5
	brokerStopSeconds  = 90
)

//go:embed secretsbroker_files.sh
var brokerFilesScript string

// SecretsBrokerMachineRoleArgs gives one AWS IAM role the broker's named machine service.
type SecretsBrokerMachineRoleArgs struct {
	Service string `pulumi:"service"`
	RoleArn string `pulumi:"roleArn"`
}

func (*SecretsBrokerMachineRoleArgs) Annotate(a infer.Annotator) {
	a.SetToken("aws", "SecretsBrokerMachineRole")
}

// SecretsBrokerAirlockArgs configures a private TLS entrance and the Airlock's signing material.
type SecretsBrokerAirlockArgs struct {
	Hostname               string               `pulumi:"hostname"`
	PrivateZoneId          pulumi.StringInput   `pulumi:"privateZoneId"`
	CertificateArn         pulumi.StringInput   `pulumi:"certificateArn"`
	CaCertificateSecretArn pulumi.StringInput   `pulumi:"caCertificateSecretArn"`
	CaKeySecretArn         pulumi.StringInput   `pulumi:"caKeySecretArn"`
	ClientSecurityGroupIds []pulumi.StringInput `pulumi:"clientSecurityGroupIds"`
}

func (*SecretsBrokerAirlockArgs) Annotate(a infer.Annotator) {
	a.SetToken("aws", "SecretsBrokerAirlock")
}

// SecretsBrokerNatsArgs configures cipherd's NATS authorization callout.
type SecretsBrokerNatsArgs struct {
	Urls                []pulumi.StringInput `pulumi:"urls"`
	SeedSecretArn       pulumi.StringInput   `pulumi:"seedSecretArn"`
	IssuerSeedSecretArn pulumi.StringInput   `pulumi:"issuerSeedSecretArn"`
	XkeySeedSecretArn   pulumi.StringInput   `pulumi:"xkeySeedSecretArn"`
	LegionProjects      []string             `pulumi:"legionProjects"`
	ListenerMachineIds  []string             `pulumi:"listenerMachineIds"`
	Services            []string             `pulumi:"services,optional"`
	K8sAudience         string               `pulumi:"k8sAudience,optional"`
	GoogleAudience      string               `pulumi:"googleAudience,optional"`
	AwsAudience         string               `pulumi:"awsAudience,optional"`
	Account             string               `pulumi:"account,optional"`
	ClickHouseIssuer    string               `pulumi:"clickHouseIssuer,optional"`
	StreamsOperatorMade bool                 `pulumi:"streamsOperatorMade,optional"`
}

func (*SecretsBrokerNatsArgs) Annotate(a infer.Annotator) { a.SetToken("aws", "SecretsBrokerNats") }

func (a *SecretsBrokerArgs) sharedSettings() core.BrokerSettings {
	return core.BrokerSettings{
		ApiAccounts: a.ApiAccounts, ApiAccountBindings: a.ApiAccountBindings,
		Services: a.Services, ServiceLogins: a.ServiceLogins, Exchange: a.Exchange,
		PodRegistrars: a.PodRegistrars, PodRegistrationAudience: a.PodRegistrationAudience,
		ServiceEnrollers: a.ServiceEnrollers, DispatchSignIn: a.DispatchSignIn,
	}
}

func checkBrokerRuntimeArgs(a *SecretsBrokerArgs) error {
	if err := a.sharedSettings().CheckAccounts(a.EksOidcIssuerUrl != nil, a.GoogleOidcAudience != "", a.AwsOidcIssuer != nil && a.AwsOidcAudience != ""); err != nil {
		return err
	}
	for _, pair := range []struct {
		url, audience string
		present       bool
		value         string
	}{
		{"awsOidcIssuer", "awsOidcAudience", a.AwsOidcIssuer != nil, a.AwsOidcAudience},
		{"projectAccessUrl", "projectAccessAudience", a.ProjectAccessUrl != nil, a.ProjectAccessAudience},
		{"envoyUrl", "envoyAudience", a.EnvoyUrl != nil, a.EnvoyAudience},
	} {
		if pair.present && pair.value == "" {
			return core.InputErrorf(pair.audience, "%s is required with %s", pair.audience, pair.url)
		}
		if !pair.present && pair.value != "" {
			return core.InputErrorf(pair.url, "%s is required with %s", pair.url, pair.audience)
		}
		if strings.ContainsFunc(pair.value, unicode.IsSpace) || strings.ContainsFunc(pair.value, unicode.IsControl) {
			return core.InputErrorf(pair.audience, "%s must name one audience", pair.audience)
		}
	}
	if a.PodTokenAudience != "" && a.EksOidcIssuerUrl == nil {
		return core.InputErrorf("podTokenAudience", "podTokenAudience needs eksOidcIssuerUrl")
	}
	if a.GoogleOidcIssuer != nil && a.GoogleOidcAudience == "" {
		return core.InputErrorf("googleOidcAudience", "googleOidcAudience is required with googleOidcIssuer")
	}
	if a.DispatchSignIn && a.MachineLoginUrl == "" {
		return core.InputErrorf("machineLoginUrl", "dispatchSignIn needs machineLoginUrl")
	}
	if len(a.AwsMachineRoles) > 0 && a.AwsOidcIssuer == nil {
		return core.InputErrorf("awsMachineRoles", "awsMachineRoles needs awsOidcIssuer and awsOidcAudience")
	}
	if a.ProjectAccessAudience != "" && a.ProjectAccessAudience == a.EnvoyAudience {
		return core.InputErrorf("envoyAudience", "envoyAudience must differ from projectAccessAudience")
	}
	if proxy := a.Airlock; proxy != nil {
		if a.CertificateArn == nil || a.ProfilesSecretArn == nil {
			return core.InputErrorf("airlock", "airlock requires the broker's load-balanced mode and profilesSecretArn")
		}
		for _, field := range []struct {
			name    string
			missing bool
		}{
			{"hostname", !strings.Contains(proxy.Hostname, ".")},
			{"privateZoneId", proxy.PrivateZoneId == nil}, {"certificateArn", proxy.CertificateArn == nil},
			{"caCertificateSecretArn", proxy.CaCertificateSecretArn == nil}, {"caKeySecretArn", proxy.CaKeySecretArn == nil},
			{"clientSecurityGroupIds", len(proxy.ClientSecurityGroupIds) == 0},
		} {
			if field.missing {
				return core.InputErrorf("airlock."+field.name, "airlock requires %s", field.name)
			}
		}
		if err := core.CheckAllowedHosts("airlock.hostname", []string{proxy.Hostname}); err != nil {
			return err
		}
	}
	if n := a.Nats; n != nil {
		for _, field := range []struct {
			name    string
			missing bool
		}{
			{"urls", len(n.Urls) == 0}, {"seedSecretArn", n.SeedSecretArn == nil}, {"issuerSeedSecretArn", n.IssuerSeedSecretArn == nil},
			{"xkeySeedSecretArn", n.XkeySeedSecretArn == nil}, {"legionProjects", len(n.LegionProjects) == 0}, {"listenerMachineIds", len(n.ListenerMachineIds) == 0},
		} {
			if field.missing {
				return core.InputErrorf("nats."+field.name, "nats requires %s", field.name)
			}
		}
		if _, err := natsgrant.NewProtectedConsumers(n.LegionProjects, n.ListenerMachineIds); err != nil {
			return core.InputErrorf("nats", "%v", err)
		}
		if n.AwsAudience != "" && (a.AwsOidcIssuer == nil || n.AwsAudience == a.AwsOidcAudience) {
			return core.InputErrorf("nats.awsAudience", "nats.awsAudience needs the AWS issuer and must differ from awsOidcAudience")
		}
		for _, entry := range n.Services {
			if len(strings.Fields(entry)) != 1 || strings.TrimSpace(entry) != entry {
				return core.InputErrorf("nats.services", "each nats.services entry must hold one service grant")
			}
		}
	}
	return nil
}

type brokerTaskFile struct {
	setting, name string
	secret        pulumi.StringInput
}

func (a *SecretsBrokerArgs) runtimeFiles() []brokerTaskFile {
	var files []brokerTaskFile
	if a.ProfilesSecretArn != nil {
		files = append(files, brokerTaskFile{"BROKER_PROFILES_FILE", "profiles.json", a.ProfilesSecretArn})
	}
	if p := a.Airlock; p != nil {
		files = append(files, brokerTaskFile{"BROKER_AIRLOCK_CA_CERT_FILE", "ca.pem", p.CaCertificateSecretArn},
			brokerTaskFile{"BROKER_AIRLOCK_CA_KEY_FILE", "ca.key", p.CaKeySecretArn})
	}
	if n := a.Nats; n != nil {
		files = append(files, brokerTaskFile{"BROKER_NATS_SEED_FILE", "nats-user.seed", n.SeedSecretArn},
			brokerTaskFile{"BROKER_NATS_ISSUER_SEED_FILE", "nats-issuer.seed", n.IssuerSeedSecretArn},
			brokerTaskFile{"BROKER_NATS_XKEY_SEED_FILE", "nats-curve.seed", n.XkeySeedSecretArn})
	}
	return files
}

type brokerOutgoingToken struct{ name, dir, audience string }

func (a *SecretsBrokerArgs) roleTokens() []brokerOutgoingToken {
	var out []brokerOutgoingToken
	if a.ProjectAccessUrl != nil {
		out = append(out, brokerOutgoingToken{"project-access-token", "/run/broker-project-access", a.ProjectAccessAudience})
	}
	if a.EnvoyUrl != nil {
		out = append(out, brokerOutgoingToken{"envoy-token", "/run/broker-envoy", a.EnvoyAudience})
	}
	return out
}

func (b *brokerBuild) runtimeVolumes() ecs.TaskDefinitionVolumeArray {
	var volumes ecs.TaskDefinitionVolumeArray
	if len(b.args.runtimeFiles()) != 0 {
		volumes = append(volumes, ecs.TaskDefinitionVolumeArgs{Name: pulumi.String(brokerFilesVolume)})
	}
	for _, token := range b.args.roleTokens() {
		volumes = append(volumes, ecs.TaskDefinitionVolumeArgs{Name: pulumi.String(b.s.logical(token.name))})
	}
	return volumes
}

func (b *brokerBuild) runtimeInputs(inputs pulumi.StringMap, files []brokerTaskFile) {
	for k, value := range map[string]pulumi.StringInput{
		"google-issuer": b.args.GoogleOidcIssuer, "aws-issuer": b.args.AwsOidcIssuer,
		"project-access": b.args.ProjectAccessUrl, "envoy-url": b.args.EnvoyUrl,
	} {
		if value != nil {
			inputs[k] = value
		}
	}
	if b.args.Airlock != nil {
		inputs["airlock-url"] = b.airlockURL
	}
	for _, file := range files {
		inputs[file.setting] = file.secret
	}
	if n := b.args.Nats; n != nil {
		inputs["nats-urls"] = pulumi.StringArray(n.Urls).ToStringArrayOutput().ApplyT(func(urls []string) (string, error) {
			for i, raw := range urls {
				u, err := url.Parse(raw)
				if err != nil || u.Hostname() == "" || u.User != nil || strings.Contains(raw, ",") || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "nats" && u.Scheme != "tls") {
					return "", core.InputErrorf(fmt.Sprintf("nats.urls[%d]", i), "a NATS URL must use nats:// or tls:// and contain no credential or list")
				}
			}
			return strings.Join(urls, ","), nil
		}).(pulumi.StringOutput)
	}
}

func (b *brokerBuild) runtimeEnvironment(v map[string]string, files []brokerTaskFile) (map[string]string, error) {
	a := b.args
	r := core.BrokerRuntime{
		KubernetesIssuer: v["oidc"], GoogleIssuer: v["google-issuer"], GoogleAudience: a.GoogleOidcAudience,
		AWSIssuer: v["aws-issuer"], AWSAudience: a.AwsOidcAudience,
		ProjectAccessURL: v["project-access"], EnvoyURL: v["envoy-url"], MachineLoginURL: a.MachineLoginUrl,
	}
	if a.EksOidcIssuerUrl != nil {
		if r.KubernetesIssuer == "" {
			return nil, core.InputErrorf("eksOidcIssuerUrl", "eksOidcIssuerUrl must resolve to the cluster's issuer")
		}
		if !strings.Contains(r.KubernetesIssuer, "://") && !strings.Contains(r.KubernetesIssuer, "=") {
			r.KubernetesIssuer = "https://" + r.KubernetesIssuer
		}
		r.KubernetesAudience = cmp.Or(a.PodTokenAudience, "agent-secrets")
	}
	for _, field := range []struct {
		name, key string
		present   bool
	}{
		{"projectAccessUrl", "project-access", a.ProjectAccessUrl != nil}, {"envoyUrl", "envoy-url", a.EnvoyUrl != nil},
	} {
		if field.present && !strings.HasPrefix(v[field.key], "https://") {
			return nil, core.InputErrorf(field.name, "%s must use HTTPS because the broker presents a role token", field.name)
		}
	}
	for _, token := range a.roleTokens() {
		if token.name == "project-access-token" {
			r.ProjectAccessTokenFile = path.Join(token.dir, "token")
		} else {
			r.EnvoyTokenFile = path.Join(token.dir, "token")
		}
	}
	if a.ProfilesSecretArn != nil {
		r.ProfilesFile = path.Join(brokerFilesDir, "profiles.json")
	}
	if a.Airlock != nil {
		r.AirlockProxyURL, r.AirlockListenAddr = v["airlock-url"], "0.0.0.0:13381"
		r.AirlockCACertFile, r.AirlockCAKeyFile = path.Join(brokerFilesDir, "ca.pem"), path.Join(brokerFilesDir, "ca.key")
		if v["BROKER_AIRLOCK_CA_CERT_FILE"] == v["BROKER_AIRLOCK_CA_KEY_FILE"] {
			return nil, core.InputErrorf("airlock.caKeySecretArn", "airlock must use separate secrets for its certificate and private key")
		}
	}
	env, err := a.sharedSettings().Environment(r)
	if err != nil {
		return nil, err
	}
	for _, file := range files {
		if !brokerSecretARN(v[file.setting]) {
			return nil, core.InputErrorf(file.setting, "%s requires the full Secrets Manager ARN of its file", file.setting)
		}
		env[file.setting] = path.Join(brokerFilesDir, file.name)
	}
	if len(a.AwsMachineRoles) != 0 {
		var roles []string
		for _, role := range a.AwsMachineRoles {
			if !peerKeyRe.MatchString(role.Service) || !awsoidc.ValidRoleARN(role.RoleArn) {
				return nil, core.InputErrorf("awsMachineRoles", "awsMachineRoles lists service names and exact IAM role ARNs")
			}
			roles = append(roles, role.Service+"="+role.RoleArn)
		}
		env[identityaws.MachineRolesVariable] = strings.Join(roles, " ")
		if _, err := identityaws.ParseServiceBindings(func(key string) string { return env[key] }); err != nil {
			return nil, err
		}
	}
	if n := a.Nats; n != nil {
		ids, err := json.Marshal(n.ListenerMachineIds)
		if err != nil {
			return nil, err
		}
		for key, value := range map[string]string{
			"BROKER_NATS_URLS": v["nats-urls"], "BROKER_NATS_LEGION_PROJECTS": strings.Join(n.LegionProjects, " "),
			"BROKER_NATS_LISTENER_MACHINE_IDS": "json=" + string(ids), "BROKER_NATS_SERVICES": strings.Join(n.Services, " "),
			"BROKER_NATS_K8S_AUDIENCE": n.K8sAudience, "BROKER_NATS_GOOGLE_AUDIENCE": n.GoogleAudience, identityaws.NATSAudienceVariable: n.AwsAudience,
			"BROKER_NATS_ACCOUNT": n.Account, "BROKER_NATS_CLICKHOUSE_ISSUER": n.ClickHouseIssuer,
		} {
			if value != "" {
				env[key] = value
			}
		}
		if n.StreamsOperatorMade {
			env["BROKER_NATS_STREAMS_OPERATOR_MADE"] = "true"
		}
		if _, err := config.ParseNATSAccount(n.Account); err != nil {
			return nil, err
		}
		if _, err := config.ParseNATSClickHouseIssuer(n.ClickHouseIssuer); err != nil {
			return nil, err
		}
		identities, err := boot.Load(func(key string) string { return env[key] })
		if err != nil {
			return nil, err
		}
		grants, err := config.ParseNATSServices(env["BROKER_NATS_SERVICES"], identities)
		if err != nil {
			return nil, err
		}
		for _, grant := range grants {
			if grant.MachineID != "" && !slices.Contains(n.ListenerMachineIds, grant.MachineID) {
				return nil, core.InputErrorf("nats.listenerMachineIds", "nats.listenerMachineIds omits machine %q of a service grant", grant.MachineID)
			}
			if err := identities.Serves(grant.Account.Kind, identity.UseNATS, identity.Site{Setting: config.NATSServicesVariable, Entry: grant.Text}); err != nil {
				return nil, err
			}
		}
	}
	return env, nil
}

func (b *brokerBuild) runtimeContainers(group, region string, v map[string]string, files []brokerTaskFile) ([]core.Object, []core.Object, []core.Object) {
	var containers, mounts, waits []core.Object
	if len(files) != 0 {
		name := b.s.logical("broker-files")
		env := []core.Object{environment("AWS_REGION", region), environment("BROKER_FILES_DIR", brokerFilesDir), environment("BROKER_FILES_GID", brokerFilesGroup)}
		script := brokerFilesScript
		for i, file := range files {
			variable := fmt.Sprintf("BROKER_FILE_ARN_%d", i)
			env = append(env, environment(variable, v[file.setting]))
			script += fmt.Sprintf("\nwrite_file \"$%s\" %s\n", variable, file.name)
		}
		containers = append(containers, core.Object{
			{Key: "name", Value: name}, {Key: "image", Value: awsCliImage}, {Key: "essential", Value: false},
			{Key: "entryPoint", Value: []string{"/bin/sh", "-ec"}}, {Key: "command", Value: []string{script}},
			{Key: "environment", Value: env},
			{Key: "mountPoints", Value: []core.Object{mountAt(brokerFilesVolume, brokerFilesDir, false)}},
			{Key: "logConfiguration", Value: awslogs(group, region, name)},
		})
		mounts = append(mounts, mountAt(brokerFilesVolume, brokerFilesDir, true))
		waits = append(waits, core.Object{{Key: "containerName", Value: name}, {Key: "condition", Value: "SUCCESS"}})
	}
	for _, token := range b.args.roleTokens() {
		name := b.s.logical(token.name)
		containers = append(containers, awsRoleTokenSidecar(b.args.Image, region, group, name, token.dir, token.audience))
		mounts = append(mounts, mountAt(name, token.dir, true))
		waits = append(waits, core.Object{{Key: "containerName", Value: name}, {Key: "condition", Value: "HEALTHY"}})
	}
	return containers, mounts, waits
}

func brokerSecretARN(s string) bool {
	parts := strings.SplitN(s, ":", 7)
	return len(parts) == 7 && parts[0] == "arn" && strings.HasPrefix(parts[1], "aws") && parts[2] == "secretsmanager" &&
		parts[3] != "" && parts[4] != "" && parts[5] == "secret" && parts[6] != "" && !strings.ContainsAny(parts[6], "*?: ")
}
