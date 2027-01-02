package aws

import (
	"cmp"
	_ "embed"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ecs"
	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/core/brokersettings"
	"github.com/sjawhar/envoy/internal/awsoidc"
	identityaws "github.com/sjawhar/envoy/internal/cipher/identity/aws"
	"github.com/sjawhar/envoy/internal/oidc"
)

const (
	brokerFilesVolume   = "broker-files"
	brokerFilesDir      = "/run/broker-files"
	brokerFilesGroup    = "10000"
	brokerProcessVolume = "broker-process"
	brokerMetricsPort   = 13382
	brokerProxyPort     = 13381
)

//go:embed secretsbroker_files.sh
var brokerFilesScript string

type SecretsBrokerSecretVersionArgs struct {
	SecretArn pulumi.StringInput `pulumi:"secretArn"`
	VersionId pulumi.StringInput `pulumi:"versionId"`
}

func (*SecretsBrokerSecretVersionArgs) Annotate(a infer.Annotator) {
	a.SetToken("aws", "SecretsBrokerSecretVersion")
}

type SecretsBrokerPolicyActivationArgs struct {
	CandidateProfiles  SecretsBrokerSecretVersionArgs       `pulumi:"candidateProfiles"`
	CandidateSettings  *SecretsBrokerSecretVersionArgs      `pulumi:"candidateSettings,optional"`
	Request            *SecretsBrokerSecretVersionArgs      `pulumi:"request,optional"`
	CandidateSignIn    *SecretsBrokerCandidateSignInArgs    `pulumi:"candidateSignIn,optional"`
	CandidateAirlockCA *SecretsBrokerCandidateAirlockCAArgs `pulumi:"candidateAirlockCa,optional"`
}

func (*SecretsBrokerPolicyActivationArgs) Annotate(a infer.Annotator) {
	a.SetToken("aws", "SecretsBrokerPolicyActivation")
}

// SecretsBrokerCandidateSignInArgs stages browser sign-in for a candidate generation with a pinned secret.
type SecretsBrokerCandidateSignInArgs brokersettings.BrokerSignInArgs[SecretsBrokerSecretVersionArgs]

func (*SecretsBrokerCandidateSignInArgs) Annotate(a infer.Annotator) {
	a.SetToken("aws", "SecretsBrokerCandidateSignIn")
}

// SecretsBrokerCandidateAirlockCAArgs pins the candidate generation's mounted Airlock authority.
type SecretsBrokerCandidateAirlockCAArgs struct {
	CertificateSecretVersion SecretsBrokerSecretVersionArgs `pulumi:"certificateSecretVersion"`
	KeySecretVersion         SecretsBrokerSecretVersionArgs `pulumi:"keySecretVersion"`
}

func (*SecretsBrokerCandidateAirlockCAArgs) Annotate(a infer.Annotator) {
	a.SetToken("aws", "SecretsBrokerCandidateAirlockCA")
}

func (a *SecretsBrokerPolicyActivationArgs) files() brokersettings.PolicyActivationInputs[SecretsBrokerSecretVersionArgs] {
	files := brokersettings.PolicyActivationInputs[SecretsBrokerSecretVersionArgs]{
		Profiles: &a.CandidateProfiles, Settings: a.CandidateSettings, Request: a.Request,
	}
	if a.CandidateSignIn != nil {
		files.SignIn = &a.CandidateSignIn.SecretVersion
	}
	if ca := a.CandidateAirlockCA; ca != nil {
		files.AirlockCertificate, files.AirlockKey = &ca.CertificateSecretVersion, &ca.KeySecretVersion
	}
	return files
}

func (a *SecretsBrokerCandidateSignInArgs) settings() *brokersettings.BrokerSignIn {
	return brokersettings.BrokerSignInArgs[SecretsBrokerSecretVersionArgs](*a).Runtime(
		path.Join(brokerFilesDir, brokersettings.SignInClientSecretFilename), nil)
}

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
	ReleaseRootsSecretArn  pulumi.StringInput   `pulumi:"releaseRootsSecretArn,optional"`
	ClientSecurityGroupIds []pulumi.StringInput `pulumi:"clientSecurityGroupIds,optional"`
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
	ProgramRecords      string               `pulumi:"programRecords,optional"`
}

func (*SecretsBrokerNatsArgs) Annotate(a infer.Annotator) { a.SetToken("aws", "SecretsBrokerNats") }

func (a *SecretsBrokerArgs) sharedSettings() brokersettings.BrokerSettings {
	s := brokersettings.BrokerSettings{
		ApiAccounts: a.ApiAccounts, ApiAccountBindings: a.ApiAccountBindings,
		Services: a.Services, ServiceBindings: a.ServiceBindings, ServiceLogins: a.ServiceLogins, Exchange: a.Exchange,
		PodRegistrars: a.PodRegistrars, PodRegistrationAudience: a.PodRegistrationAudience,
		ServiceEnrollers: a.ServiceEnrollers, DispatchSignIn: a.DispatchSignIn,
		GoogleVMServices: a.GoogleVMServices,
	}
	if n := a.Nats; n != nil {
		s.NATS = &brokersettings.BrokerNATSArgs{
			LegionProjects: n.LegionProjects, ListenerMachineIDs: n.ListenerMachineIds, Services: n.Services,
			KubernetesAudience: n.K8sAudience, GoogleAudience: n.GoogleAudience, AWSAudience: n.AwsAudience,
			Account: n.Account, ClickHouseIssuer: n.ClickHouseIssuer, StreamsOperatorMade: n.StreamsOperatorMade,
		}
	}
	return s
}

func (a *SecretsBrokerArgs) browserSignIn() *brokersettings.BrokerSignIn {
	if a.SignInClientSecretArn == nil {
		return nil
	}
	secretFile := brokerSignInSecretFile
	if a.SignInClientSecretVersionId != nil {
		secretFile = path.Join(brokerFilesDir, brokersettings.SignInClientSecretFilename)
	}
	return &brokersettings.BrokerSignIn{
		Issuer: cmp.Or(a.SignInIssuer, googleIssuer), ClientID: a.SignInClientId,
		Domain: a.SignInDomain, SecretFile: secretFile,
		DeviceAudience: a.SignInDeviceAudience, WorkspaceDomains: a.SignInWorkspaceDomains, SessionSeconds: a.SignInSessionSeconds,
	}
}

func (a *SecretsBrokerArgs) injectsSignInSecret() bool {
	return a.SignInClientSecretArn != nil && a.SignInClientSecretVersionId == nil
}

func checkPlainString(input pulumi.StringInput, check func(string) error) error {
	if literal, ok := input.(pulumi.String); ok {
		return check(string(literal))
	}
	return nil
}

func checkedString(input pulumi.StringInput, check func(string) error) pulumi.StringOutput {
	return input.ToStringOutput().ApplyT(func(value string) (string, error) {
		return value, check(value)
	}).(pulumi.StringOutput)
}

func kubernetesIssuerURL(value string) string {
	if value != "" && !strings.Contains(value, "://") && !strings.Contains(value, "=") {
		return "https://" + value
	}
	return value
}

func (a *SecretsBrokerArgs) checkKubernetesIssuer(value string) error {
	const field = "eksOidcIssuerUrl"
	if value == "" {
		return core.InputErrorf(field, "%s must resolve to the cluster's issuer", field)
	}
	return a.sharedSettings().CheckKubernetesIssuer(kubernetesIssuerURL(value))
}

func checkBrokerAWSIssuer(value string) error {
	const field = "awsOidcIssuer"
	if value == "" {
		return core.InputErrorf(field, "%s must resolve to the account's role issuer", field)
	}
	if err := awsoidc.IssuerRefusal(field, value); err != nil {
		return core.InputErrorf(field, "%v", err)
	}
	return nil
}

func checkBrokerGoogleIssuer(value string) error {
	const field = "googleOidcIssuer"
	if err := oidc.IssuerRefusal(field, value); err != nil {
		return core.InputErrorf(field, "%v", err)
	}
	return nil
}

func checkBrokerOutboundURL(field, value string) error {
	if !strings.HasPrefix(value, "https://") {
		return core.InputErrorf(field, "%s must use HTTPS because the broker presents a role token", field)
	}
	return brokersettings.CheckBrokerURL(field, value)
}

func (a *SecretsBrokerArgs) machineRoleBindings() (string, error) {
	roles := make([]string, 0, len(a.AwsMachineRoles))
	for _, role := range a.AwsMachineRoles {
		if !peerKeyRe.MatchString(role.Service) || !awsoidc.ValidRoleARN(role.RoleArn) {
			return "", core.InputErrorf("awsMachineRoles", "awsMachineRoles lists service names and exact IAM role ARNs")
		}
		roles = append(roles, role.Service+"="+role.RoleArn)
	}
	bindings := strings.Join(roles, " ")
	_, err := identityaws.ParseServiceBindings(func(key string) string {
		if key == identityaws.MachineRolesVariable {
			return bindings
		}
		return ""
	})
	return bindings, err
}

type brokerRuntimeInput struct {
	key   string
	input pulumi.StringInput
	check func(string) error
}

func (a *SecretsBrokerArgs) runtimeStringChecks() []brokerRuntimeInput {
	return []brokerRuntimeInput{
		{"oidc", a.EksOidcIssuerUrl, a.checkKubernetesIssuer},
		{"google-issuer", a.GoogleOidcIssuer, checkBrokerGoogleIssuer},
		{"aws-issuer", a.AwsOidcIssuer, checkBrokerAWSIssuer},
		{"project-access", a.ProjectAccessUrl, func(v string) error { return checkBrokerOutboundURL("projectAccessUrl", v) }},
		{"envoy-url", a.EnvoyUrl, func(v string) error { return checkBrokerOutboundURL("envoyUrl", v) }},
	}
}

func checkAirlockSecretPair(field, certificate, key string) error {
	if certificate == key {
		return core.InputErrorf(field, "%s must identify a different secret from airlock.caKeySecretArn", field)
	}
	return nil
}

func (a *SecretsBrokerArgs) checkPlainRuntimeValues() error {
	if err := brokersettings.CheckBrokerURL("machineLoginUrl", a.MachineLoginUrl); err != nil {
		return err
	}
	for _, input := range a.runtimeStringChecks() {
		if err := checkPlainString(input.input, input.check); err != nil {
			return err
		}
	}
	if _, err := a.machineRoleBindings(); err != nil {
		return err
	}
	for _, file := range a.runtimeFiles() {
		if file.secret == nil {
			return core.InputErrorf(file.input, "%s is required", file.input)
		}
		if err := checkPlainString(file.secret, checkBrokerSecretARN(file.input)); err != nil {
			return err
		}
		if file.versionInput != "" {
			if file.version == nil {
				return core.InputErrorf(file.versionInput, "%s is required", file.versionInput)
			}
			if err := checkPlainString(file.version, checkBrokerSecretVersionID(file.versionInput)); err != nil {
				return err
			}
		}
	}
	checkRollbackARN := checkBrokerSecretARN("rollbackPolicySecretArns")
	for _, secret := range a.RollbackPolicySecretArns {
		if secret == nil {
			return core.InputErrorf("rollbackPolicySecretArns", "each rollback policy secret must have an ARN")
		}
		if err := checkPlainString(secret, checkRollbackARN); err != nil {
			return err
		}
	}
	for _, key := range a.FileKmsKeyArns {
		if err := checkPlainString(key, checkBrokerFileKeyARN); err != nil {
			return err
		}
	}
	if p := a.Airlock; p != nil {
		if key, known := p.CaKeySecretArn.(pulumi.String); known {
			for field, cert := range map[string]pulumi.StringInput{
				"airlock.caCertificateSecretArn": p.CaCertificateSecretArn,
				"airlock.releaseRootsSecretArn":  p.ReleaseRootsSecretArn,
			} {
				if err := checkPlainString(cert, func(cert string) error { return checkAirlockSecretPair(field, cert, string(key)) }); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func checkBrokerRuntimeArgs(a *SecretsBrokerArgs) error {
	shared := a.sharedSettings()
	if err := shared.CheckAccounts(a.EksOidcIssuerUrl != nil, a.GoogleOidcAudience != "", a.AwsOidcIssuer != nil && a.AwsOidcAudience != ""); err != nil {
		return err
	}
	if a.EksOidcIssuerUrl != nil {
		if err := shared.CheckKubernetesAudiences(cmp.Or(a.PodTokenAudience, "agent-secrets")); err != nil {
			return err
		}
	}
	for _, pair := range []struct {
		url, audience     string
		present, outbound bool
		value             string
	}{
		{"awsOidcIssuer", "awsOidcAudience", a.AwsOidcIssuer != nil, false, a.AwsOidcAudience},
		{"projectAccessUrl", "projectAccessAudience", a.ProjectAccessUrl != nil, true, a.ProjectAccessAudience},
		{"envoyUrl", "envoyAudience", a.EnvoyUrl != nil, true, a.EnvoyAudience},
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
		if pair.outbound && pair.present {
			if err := core.CheckAWSRoleTokenAudience(pair.audience, pair.value); err != nil {
				return err
			}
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
	deviceAudience := a.SignInDeviceAudience
	if activation := a.PolicyActivation; activation != nil {
		if a.ProfilesSecretVersionId == nil {
			return core.InputErrorf("profilesSecretVersionId", "policyActivation requires profilesSecretVersionId")
		}
		if err := activation.files().Check(a.SignInClientSecretArn != nil, a.Airlock != nil, "candidateSettings"); err != nil {
			return err
		}
		if signIn := activation.CandidateSignIn; signIn != nil {
			if err := signIn.settings().Check(); err != nil {
				return core.InputErrorf("policyActivation.candidateSignIn", "%v", err)
			}
			deviceAudience = signIn.DeviceAudience
		}
	}
	if err := shared.CheckGoogleVMServices(a.GoogleOidcAudience, deviceAudience); err != nil {
		return err
	}
	if a.ProfilesSecretVersionId != nil && a.ProfilesSecretArn == nil {
		return core.InputErrorf("profilesSecretArn", "profilesSecretVersionId requires profilesSecretArn")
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
			{"xkeySeedSecretArn", n.XkeySeedSecretArn == nil},
		} {
			if field.missing {
				return core.InputErrorf("nats."+field.name, "nats requires %s", field.name)
			}
		}
		if err := shared.NATS.Check(a.AwsOidcIssuer != nil, a.AwsOidcAudience); err != nil {
			return err
		}
		for _, address := range n.Urls {
			if err := checkPlainString(address, brokersettings.CheckBrokerNATSURL); err != nil {
				return err
			}
		}
		if n.ProgramRecords != "" {
			if err := checkProgramRecords("nats.programRecords", n.ProgramRecords); err != nil {
				return err
			}
		}
	}
	return a.checkPlainRuntimeValues()
}

type brokerTaskFile struct {
	input, setting, name string
	secret               pulumi.StringInput
	versionInput         string
	version              pulumi.StringInput
}

const (
	brokerNATSSeedFilename       = "nats-user.seed"
	brokerNATSIssuerSeedFilename = "nats-issuer.seed"
	brokerNATSXkeySeedFilename   = "nats-curve.seed"
	brokerProgramRecordsFilename = "program-records.json"
	brokerProgramRecordsSetting  = "BROKER_NATS_PROGRAM_RECORDS_FILE"
	writeBrokerProgramRecords    = `
records="$BROKER_FILES_DIR/` + brokerProgramRecordsFilename + `"
printf '%s' "$BROKER_PROGRAM_RECORDS" > "$records"
chgrp "$BROKER_FILES_GID" "$records"
chmod 0440 "$records"
`
)

func (a *SecretsBrokerArgs) runtimeFiles() []brokerTaskFile {
	var files []brokerTaskFile
	if a.ProfilesSecretArn != nil {
		file := brokerTaskFile{input: "profilesSecretArn", setting: "BROKER_PROFILES_FILE", name: "profiles.json", secret: a.ProfilesSecretArn}
		if a.ProfilesSecretVersionId != nil {
			file.versionInput, file.version = "profilesSecretVersionId", a.ProfilesSecretVersionId
		}
		files = append(files, file)
	}
	if a.SignInClientSecretVersionId != nil {
		files = append(files, brokerTaskFile{
			input: "signInClientSecretArn", setting: "BROKER_SIGNIN_CLIENT_SECRET_FILE",
			name: brokersettings.SignInClientSecretFilename, secret: a.SignInClientSecretArn,
			versionInput: "signInClientSecretVersionId", version: a.SignInClientSecretVersionId,
		})
	}
	if activation := a.PolicyActivation; activation != nil {
		for _, file := range activation.files().Files() {
			field := "policyActivation." + string(file.Role)
			files = append(files, brokerTaskFile{
				input: field + ".secretArn", setting: file.Setting, name: file.Filename, secret: file.Ref.SecretArn,
				versionInput: field + ".versionId", version: file.Ref.VersionId,
			})
		}
	}
	if p := a.Airlock; p != nil {
		files = append(files,
			brokerTaskFile{input: "airlock.caCertificateSecretArn", setting: "BROKER_AIRLOCK_CA_CERT_FILE", name: "ca.pem", secret: p.CaCertificateSecretArn},
			brokerTaskFile{input: "airlock.caKeySecretArn", setting: "BROKER_AIRLOCK_CA_KEY_FILE", name: "ca.key", secret: p.CaKeySecretArn})
		if p.ReleaseRootsSecretArn != nil {
			files = append(files, brokerTaskFile{input: "airlock.releaseRootsSecretArn", setting: "BROKER_PROXY_RELEASE_ROOTS_FILE", name: "release-roots.pem", secret: p.ReleaseRootsSecretArn})
		}
	}
	if n := a.Nats; n != nil {
		files = append(files,
			brokerTaskFile{input: "nats.seedSecretArn", setting: "BROKER_NATS_SEED_FILE", name: brokerNATSSeedFilename, secret: n.SeedSecretArn},
			brokerTaskFile{input: "nats.issuerSeedSecretArn", setting: "BROKER_NATS_ISSUER_SEED_FILE", name: brokerNATSIssuerSeedFilename, secret: n.IssuerSeedSecretArn},
			brokerTaskFile{input: "nats.xkeySeedSecretArn", setting: "BROKER_NATS_XKEY_SEED_FILE", name: brokerNATSXkeySeedFilename, secret: n.XkeySeedSecretArn})
	}
	return files
}

func (a *SecretsBrokerArgs) checkedRuntimeFiles() []brokerTaskFile {
	files := a.runtimeFiles()
	for i, file := range files {
		resolved := checkedString(file.secret, checkBrokerSecretARN(file.input))
		switch file.input {
		case "airlock.caCertificateSecretArn", "airlock.releaseRootsSecretArn":
			resolved = pulumi.All(resolved, a.Airlock.CaKeySecretArn).ApplyT(func(v []any) (string, error) {
				return v[0].(string), checkAirlockSecretPair(file.input, v[0].(string), v[1].(string))
			}).(pulumi.StringOutput)
		}
		if file.version != nil {
			version := checkedString(file.version, checkBrokerSecretVersionID(file.versionInput))
			files[i].version = version
			// The task role grant must wait until both parts of a pinned reference are valid.
			resolved = pulumi.All(resolved, version).ApplyT(func(v []any) string {
				return v[0].(string)
			}).(pulumi.StringOutput)
		}
		files[i].secret = resolved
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
	volumes = append(volumes, ecs.TaskDefinitionVolumeArgs{Name: pulumi.String(brokerProcessVolume)})
	for _, token := range b.args.roleTokens() {
		volumes = append(volumes, ecs.TaskDefinitionVolumeArgs{Name: pulumi.String(b.s.logical(token.name))})
	}
	return volumes
}

func (b *brokerBuild) runtimeInputs(inputs pulumi.StringMap, files []brokerTaskFile) {
	for _, field := range b.args.runtimeStringChecks() {
		if field.input != nil {
			inputs[field.key] = checkedString(field.input, field.check)
		}
	}
	if b.args.Airlock != nil {
		inputs["airlock-url"] = b.airlockURL
	}
	for _, file := range files {
		inputs[file.setting] = file.secret
		if file.version != nil {
			inputs[file.versionInput] = file.version
		}
	}
	if n := b.args.Nats; n != nil {
		urls := make(pulumi.StringArray, 0, len(n.Urls))
		for _, address := range n.Urls {
			urls = append(urls, checkedString(address, brokersettings.CheckBrokerNATSURL))
		}
		inputs["nats-urls"] = urls.ToStringArrayOutput().ApplyT(func(urls []string) string {
			return strings.Join(urls, ",")
		}).(pulumi.StringOutput)
	}
}

func (b *brokerBuild) runtimeEnvironment(v map[string]string, files []brokerTaskFile) (map[string]string, error) {
	a := b.args
	r := brokersettings.BrokerRuntime{
		KubernetesIssuer: kubernetesIssuerURL(v["oidc"]), GoogleIssuer: v["google-issuer"], GoogleAudience: a.GoogleOidcAudience,
		AWSIssuer: v["aws-issuer"], AWSAudience: a.AwsOidcAudience,
		ProjectAccessURL: v["project-access"], EnvoyURL: v["envoy-url"], MachineLoginURL: a.MachineLoginUrl,
		ListenAddr: "0.0.0.0:" + strconv.Itoa(brokerPort), MetricsListenAddr: "127.0.0.1:" + strconv.Itoa(brokerMetricsPort),
		PublicURL: b.s.publicURL, DrainSeconds: brokersettings.DeploymentDrainSeconds, SignIn: a.browserSignIn(),
		ProviderEnvironment: map[string]string{brokersettings.ProcessLockSetting: brokersettings.ProcessLockDir},
	}
	if activation := a.PolicyActivation; activation != nil && activation.CandidateSignIn != nil {
		r.SignIn = activation.CandidateSignIn.settings()
		r.ProviderEnvironment[brokersettings.SignInSwitchSetting] = "off"
	}
	if a.EksOidcIssuerUrl != nil {
		r.KubernetesAudience = cmp.Or(a.PodTokenAudience, "agent-secrets")
	}
	if a.Nats != nil {
		r.NATSURLs = v["nats-urls"]
		r.NATSSeedFile = path.Join(brokerFilesDir, brokerNATSSeedFilename)
		r.NATSIssuerSeedFile = path.Join(brokerFilesDir, brokerNATSIssuerSeedFilename)
		r.NATSXkeySeedFile = path.Join(brokerFilesDir, brokerNATSXkeySeedFilename)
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
		r.AirlockProxyURL, r.AirlockListenAddr = v["airlock-url"], "0.0.0.0:"+strconv.Itoa(brokerProxyPort)
		r.AirlockCACertFile, r.AirlockCAKeyFile = path.Join(brokerFilesDir, "ca.pem"), path.Join(brokerFilesDir, "ca.key")
	}
	env, err := a.sharedSettings().Environment(r)
	if err != nil {
		return nil, err
	}
	for _, file := range files {
		if file.input == "airlock.releaseRootsSecretArn" || strings.HasPrefix(file.input, "policyActivation.") {
			env[file.setting] = path.Join(brokerFilesDir, file.name)
		}
	}
	if len(a.AwsMachineRoles) != 0 {
		roles, err := a.machineRoleBindings()
		if err != nil {
			return nil, err
		}
		env[identityaws.MachineRolesVariable] = roles
	}
	if a.Nats != nil && a.Nats.ProgramRecords != "" {
		env[brokerProgramRecordsSetting] = path.Join(brokerFilesDir, brokerProgramRecordsFilename)
	}
	return env, nil
}

func (b *brokerBuild) runtimeContainers(group, region string, v map[string]string, files []brokerTaskFile) ([]core.Object, []core.Object, []core.Object) {
	name := b.s.logical("broker-files")
	env := []core.Object{environment("AWS_REGION", region)}
	var mounts, initMounts []core.Object
	if len(files) != 0 {
		env = append(env, environment("BROKER_FILES_DIR", brokerFilesDir))
		initMounts = append(initMounts, mountAt(brokerFilesVolume, brokerFilesDir, false))
		mounts = append(mounts, mountAt(brokerFilesVolume, brokerFilesDir, true))
	}
	env = append(env, environment("BROKER_FILES_GID", brokerFilesGroup), environment(brokersettings.ProcessLockSetting, brokersettings.ProcessLockDir))
	processMount := mountAt(brokerProcessVolume, brokersettings.ProcessLockDir, false)
	initMounts = append(initMounts, processMount)
	mounts = append(mounts, processMount)
	script := brokerFilesScript
	for i, file := range files {
		variable := fmt.Sprintf("BROKER_FILE_ARN_%d", i)
		env = append(env, environment(variable, v[file.setting]))
		script += fmt.Sprintf("\nwrite_file \"$%s\" %s", variable, file.name)
		if file.version != nil {
			version := fmt.Sprintf("BROKER_FILE_VERSION_ID_%d", i)
			env = append(env, environment(version, v[file.versionInput]))
			script += fmt.Sprintf(" \"$%s\"", version)
		}
		script += "\n"
	}
	if n := b.args.Nats; n != nil && n.ProgramRecords != "" {
		env = append(env, environment("BROKER_PROGRAM_RECORDS", n.ProgramRecords))
		script += writeBrokerProgramRecords
	}
	containers := []core.Object{{
		{Key: "name", Value: name}, {Key: "image", Value: awsCliImage}, {Key: "essential", Value: false},
		{Key: "entryPoint", Value: []string{"/bin/sh", "-ec"}}, {Key: "command", Value: []string{script}},
		{Key: "environment", Value: env},
		{Key: "mountPoints", Value: initMounts},
		{Key: "logConfiguration", Value: awslogs(group, region, name)},
	}}
	waits := []core.Object{{{Key: "containerName", Value: name}, {Key: "condition", Value: "SUCCESS"}}}
	var tokenMounts []roleTokenMount
	for _, token := range b.args.roleTokens() {
		name := b.s.logical(token.name)
		containers = append(containers, awsRoleTokenSidecar(b.args.Image, region, group, name, token.dir, token.audience))
		mounts = append(mounts, mountAt(name, token.dir, true))
		tokenMounts = append(tokenMounts, roleTokenMount{name, token.dir})
	}
	if len(tokenMounts) != 0 {
		containers = append(containers, awsRoleTokenMonitor(b.args.Image, region, group, b.s.logical("role-token-monitor"),
			b.s.metricNamespace, b.s.environment, tokenMounts))
	}
	return containers, mounts, waits
}

var (
	awsAccountID     = regexp.MustCompile(`^[0-9]{12}$`)
	secretResource   = regexp.MustCompile(`^secret:(?:[a-z0-9-]+!)?[A-Za-z0-9/_+=.@-]+-[A-Za-z0-9]{6}$`)
	regionalARNShape = regexp.MustCompile(`^(?:us-(?:gov-|iso-|isob-|isof-)?|eu-(?:isoe-)?|(?:ap|sa|ca|me|af|il|mx|cn)-|eusc-de-)[a-z]+-[0-9]+$`)
)

func awsRegionPartition(region string) string {
	if !regionalARNShape.MatchString(region) {
		return ""
	}
	for _, pair := range []struct{ prefix, partition string }{
		{"cn-", "aws-cn"}, {"us-gov-", "aws-us-gov"}, {"eusc-de-", "aws-eusc"}, {"us-iso-", "aws-iso"},
		{"us-isob-", "aws-iso-b"}, {"eu-isoe-", "aws-iso-e"}, {"us-isof-", "aws-iso-f"},
	} {
		if strings.HasPrefix(region, pair.prefix) {
			return pair.partition
		}
	}
	return "aws"
}

func checkProgramRecords(field, text string) error {
	var records map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text), &records); err != nil || records == nil {
		return core.InputErrorf(field, "%s must be the JSON object of the stack's program records", field)
	}
	return nil
}

func checkBrokerSecretARN(field string) func(string) error {
	return func(value string) error {
		if !brokerSecretARN(value) {
			return core.InputErrorf(field, "%s requires a full Secrets Manager ARN", field)
		}
		return nil
	}
}

func checkBrokerSecretVersionID(field string) func(string) error {
	return func(value string) error {
		n := utf8.RuneCountInString(value)
		if n < 32 || n > 64 || !utf8.ValidString(value) || strings.TrimSpace(value) == "" || strings.ContainsFunc(value, unicode.IsControl) {
			return core.InputErrorf(field, "%s requires a Secrets Manager version ID of 32 to 64 characters", field)
		}
		// The AWS CLI loads file:// and fileb:// arguments from disk.
		if strings.HasPrefix(value, "file://") || strings.HasPrefix(value, "fileb://") {
			return core.InputErrorf(field, "%s requires a literal Secrets Manager version ID", field)
		}
		return nil
	}
}

func brokerSecretARN(value string) bool {
	parts := strings.SplitN(value, ":", 6)
	return len(parts) == 6 && parts[0] == "arn" && parts[2] == "secretsmanager" &&
		parts[1] != "" && parts[1] == awsRegionPartition(parts[3]) &&
		awsAccountID.MatchString(parts[4]) && secretResource.MatchString(parts[5])
}

func checkBrokerFileKeyARN(value string) error {
	if dispatchAirlockKeyArn.MatchString(value) {
		parts := strings.SplitN(value, ":", 6)
		if parts[1] == awsRegionPartition(parts[3]) {
			return nil
		}
	}
	return core.InputErrorf("fileKmsKeyArns", "fileKmsKeyArns requires full KMS key ARNs")
}
