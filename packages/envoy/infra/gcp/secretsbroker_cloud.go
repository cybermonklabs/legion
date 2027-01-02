package gcp

import (
	"cmp"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/kms"
	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/projects"
	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/secretmanager"
	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/sql"
	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	"github.com/pulumi/pulumi-random/sdk/v4/go/random"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/core/brokersettings"
)

var brokerVersionResourcePattern = regexp.MustCompile(`^projects/([a-z0-9-]+)/secrets/([A-Za-z0-9_-]{1,255})/versions/([1-9][0-9]*|latest)$`)

type googleBrokerSecretManagerMount struct {
	class, volume, dir string
	files              []googleBrokerSecretManagerFile
}

type googleBrokerSecretManagerFile struct {
	field, grant, filename string
	setting                string
	version                pulumi.StringInput
	allowLatest            bool
}

func (s googleBrokerSettings) resolveSecretManagerMounts() ([]googleBrokerSecretManagerMount, error) {
	var mounts []googleBrokerSecretManagerMount
	if s.SignIn != nil {
		mounts = append(mounts, googleBrokerSignInMount("signIn.secretVersion", brokersettings.SignInClientSecretFilename, s.SignIn.SecretVersion))
	}
	if s.ExchangeAccountsSecretVersion != nil {
		mounts = append(mounts, googleBrokerSecretManagerMount{
			class: "exchangeAccountsClass", volume: "exchange-accounts", dir: googleBrokerExchangeDir,
			files: []googleBrokerSecretManagerFile{{field: "exchangeAccountsSecretVersion", grant: "exchangeAccountsGrant", filename: googleBrokerExchangeFile, version: s.ExchangeAccountsSecretVersion}},
		})
	}
	if n := s.NATS; n != nil {
		mounts = append(mounts, googleBrokerSecretManagerMount{class: "natsClass", volume: "nats-auth-seeds", dir: googleBrokerNATSPath,
			files: []googleBrokerSecretManagerFile{
				{field: "nats.seedVersion", grant: "natsSeedGrant", filename: "seed", version: n.SeedVersion, allowLatest: true},
				{field: "nats.issuerSeedVersion", grant: "natsIssuerSeedGrant", filename: "issuer-seed", version: n.IssuerSeedVersion, allowLatest: true},
				{field: "nats.xkeySeedVersion", grant: "natsXkeySeedGrant", filename: "xkey-seed", version: n.XkeySeedVersion, allowLatest: true},
			},
		})
	}
	if a := s.PolicyActivation; a != nil {
		var files []googleBrokerSecretManagerFile
		for _, mounted := range a.files().Files() {
			if mounted.Role == brokersettings.ActivationSignIn {
				mounts = append(mounts, googleBrokerSignInMount("policyActivation."+string(mounted.Role), mounted.Filename, *mounted.Ref))
				continue
			}
			file := googleBrokerSecretManagerFile{
				field: "policyActivation." + string(mounted.Role), setting: mounted.Setting, filename: mounted.Filename, version: *mounted.Ref,
			}
			switch mounted.Role {
			case brokersettings.ActivationProfiles:
				file.field, file.grant = "policyActivation.candidateProfilesSecretVersion", "candidateProfilesGrant"
			case brokersettings.ActivationSettings:
				file.field, file.grant = "policyActivation.candidateSettingsSecretVersion", "candidateSettingsGrant"
			case brokersettings.ActivationRequest:
				file.field, file.grant, file.filename = "policyActivation.requestSecretVersion", "policyActivationRequestGrant", "request.json"
			case brokersettings.ActivationAirlockCertificate:
				file.grant = "candidateAirlockCertificateGrant"
			case brokersettings.ActivationAirlockKey:
				file.grant = "candidateAirlockKeyGrant"
			default:
				return nil, core.InputErrorf("policyActivation", "no Google Secret Manager mount is defined for %q", mounted.Role)
			}
			files = append(files, file)
		}
		mounts = append(mounts, googleBrokerSecretManagerMount{
			class: "policyActivationClass", volume: "policy-activation", dir: "/var/run/secrets/broker-policy-activation", files: files,
		})
	}
	return mounts, nil
}

func googleBrokerSignInMount(field, filename string, version pulumi.StringInput) googleBrokerSecretManagerMount {
	return googleBrokerSecretManagerMount{
		class: "signInClass", volume: "signin", dir: googleBrokerSignInPath,
		files: []googleBrokerSecretManagerFile{{field: field, grant: "signInGrant", filename: filename, version: version}},
	}
}

func (f googleBrokerSecretManagerFile) secretResourceName(version string) (string, error) {
	parts := brokerVersionResourcePattern.FindStringSubmatch(version)
	if parts == nil || (!brokerProjectPattern.MatchString(parts[1]) && !brokerProjectNumberPattern.MatchString(parts[1])) || (!f.allowLatest && parts[3] == "latest") {
		return "", core.InputErrorf(f.field, "%s must identify a Secret Manager secret and a supported version", f.field)
	}
	return "projects/" + parts[1] + "/secrets/" + parts[2], nil
}

func (f googleBrokerSecretManagerFile) secretResource() pulumi.StringOutput {
	return f.version.ToStringOutput().ApplyT(f.secretResourceName).(pulumi.StringOutput)
}

func (s googleBrokerSettings) principal(sa *corev1.ServiceAccount) pulumi.StringOutput {
	return s.principalFor(sa, "serviceAccount")
}

func (s googleBrokerSettings) principalFor(sa *corev1.ServiceAccount, serviceAccountKey string) pulumi.StringOutput {
	pool := fmt.Sprintf("principal://iam.googleapis.com/projects/%s/locations/global/workloadIdentityPools/%s.svc.id.goog", s.ProjectNumber, s.Project)
	if s.WorkloadPrincipalByUID {
		return pulumi.Sprintf("%s/kubernetes.serviceaccount.uid/%s", pool, sa.Metadata.Uid().Elem())
	}
	return pulumi.String(pool + "/subject/ns/" + s.Namespace + "/sa/" + s.physical(serviceAccountKey)).ToStringOutput()
}

func registerGoogleBrokerKey(ctx *pulumi.Context, comp *SecretsBroker, s googleBrokerSettings) (pulumi.StringOutput, []pulumi.Resource, error) {
	if s.ExistingKMSKey != "" {
		return pulumi.String(s.ExistingKMSKey).ToStringOutput(), nil, nil
	}
	ringName, keyName := cmp.Or(s.KMSKeyRingName, s.logical("store")), cmp.Or(s.KMSKeyName, s.logical("store"))
	ring, err := kms.NewKeyRing(ctx, s.logical("keyRing"), &kms.KeyRingArgs{
		Project: pulumi.String(s.SecretProject), Location: pulumi.String("global"), Name: pulumi.String(ringName),
	}, s.options(comp, "keyRing", pulumi.Protect(true), pulumi.RetainOnDelete(true))...)
	if err != nil {
		return pulumi.StringOutput{}, nil, err
	}
	key, err := kms.NewCryptoKey(ctx, s.logical("key"), &kms.CryptoKeyArgs{
		KeyRing: ring.ID(), Name: pulumi.String(keyName), Purpose: pulumi.String("ENCRYPT_DECRYPT"),
	}, s.options(comp, "key", pulumi.Protect(true), pulumi.RetainOnDelete(true))...)
	if err != nil {
		return pulumi.StringOutput{}, nil, err
	}
	agent, err := projects.NewServiceIdentity(ctx, s.logical("secretManagerAgent"), &projects.ServiceIdentityArgs{
		Project: pulumi.String(s.SecretProject), Service: pulumi.String("secretmanager.googleapis.com"),
	}, s.options(comp, "secretManagerAgent")...)
	if err != nil {
		return pulumi.StringOutput{}, nil, err
	}
	grant, err := kms.NewCryptoKeyIAMMember(ctx, s.logical("secretManagerKeyGrant"), &kms.CryptoKeyIAMMemberArgs{
		CryptoKeyId: key.ID(), Role: pulumi.String("roles/cloudkms.cryptoKeyEncrypterDecrypter"), Member: agent.Member,
	}, s.options(comp, "secretManagerKeyGrant", pulumi.Protect(true), pulumi.RetainOnDelete(true))...)
	if err != nil {
		return pulumi.StringOutput{}, nil, err
	}
	return key.ID().ToStringOutput(), []pulumi.Resource{grant}, nil
}

func registerGoogleBrokerGrants(ctx *pulumi.Context, comp *SecretsBroker, s googleBrokerSettings, principal pulumi.StringInput) ([]pulumi.Resource, error) {
	if s.ExistingWorkloadGrants {
		return nil, nil
	}
	expression := fmt.Sprintf(`resource.name.startsWith(%q)`, s.prefix)
	for _, id := range s.SecretAccessExclusions {
		name := "projects/" + s.SecretProjectNumber + "/secrets/" + id
		expression += fmt.Sprintf(` && resource.name != %[1]q && !resource.name.startsWith(%[2]q)`, name, name+"/")
	}
	sqlResource := fmt.Sprintf("projects/%s/instances/%s", s.database.Project, s.database.InstanceName)
	rows := []struct {
		key, project, role string
		condition          *projects.IAMMemberConditionArgs
	}{
		{"secretViewer", s.SecretProject, "roles/secretmanager.viewer", nil},
		{"secretAccessor", s.SecretProject, "roles/secretmanager.secretAccessor", &projects.IAMMemberConditionArgs{
			Title: pulumi.String(cmp.Or(s.SecretAccessCondition, "broker-secret-prefix")), Expression: pulumi.String(expression),
		}},
		{"sqlClient", s.database.Project, "roles/cloudsql.client", &projects.IAMMemberConditionArgs{
			Title:      pulumi.String("broker-sql-instance"),
			Expression: pulumi.String(fmt.Sprintf(`resource.name == %q && resource.service == "sqladmin.googleapis.com"`, sqlResource)),
		}},
	}
	var grants []pulumi.Resource
	for _, row := range rows {
		grant, err := projects.NewIAMMember(ctx, s.logical(row.key), &projects.IAMMemberArgs{
			Project: pulumi.String(row.project), Role: pulumi.String(row.role), Member: principal, Condition: row.condition,
		}, s.options(comp, row.key)...)
		if err != nil {
			return nil, err
		}
		grants = append(grants, grant)
	}
	for _, mount := range s.secretMounts {
		for _, file := range mount.files {
			grant, err := secretmanager.NewSecretIamMember(ctx, s.logical(file.grant), &secretmanager.SecretIamMemberArgs{
				SecretId: file.secretResource(), Role: pulumi.String("roles/secretmanager.secretAccessor"), Member: principal,
			}, s.options(comp, file.grant)...)
			if err != nil {
				return nil, err
			}
			grants = append(grants, grant)
		}
	}
	return grants, nil
}

type googleBrokerDatabase struct {
	instance, connection, privateCIDR pulumi.StringOutput
	urlSecret                         string
	urlDigest                         pulumi.StringInput
	waits                             []pulumi.Resource
}

func registerGoogleBrokerDatabase(ctx *pulumi.Context, comp *SecretsBroker, s googleBrokerSettings, ns []pulumi.Resource) (googleBrokerDatabase, error) {
	d := s.database
	result := googleBrokerDatabase{
		instance:   pulumi.String(d.InstanceName).ToStringOutput(),
		connection: pulumi.String(strings.Join([]string{d.Project, d.Region, d.InstanceName}, ":")).ToStringOutput(),
		urlSecret:  cmp.Or(d.ExistingURLSecret, s.physical("databaseSecret")),
	}
	address := d.PrivateAddress
	if !d.ExistingInstance {
		instance, err := registerGoogleBrokerInstance(ctx, comp, s)
		if err != nil {
			return result, err
		}
		result.instance, result.connection = instance.Name, instance.ConnectionName
		address = instance.PrivateIpAddress
	}
	result.privateCIDR = address.ToStringOutput().ApplyT(googleBrokerPrivateCIDR).(pulumi.StringOutput)
	if d.ExistingURLSecret != "" {
		return result, nil
	}
	password, err := random.NewRandomPassword(ctx, s.logical("databasePassword"), &random.RandomPasswordArgs{
		Length: pulumi.Int(32), Special: pulumi.Bool(false),
	}, s.options(comp, "databasePassword", pulumi.Protect(true))...)
	if err != nil {
		return result, err
	}
	login, err := sql.NewUser(ctx, s.logical("databaseUser"), &sql.UserArgs{
		Project: pulumi.String(d.Project), Name: pulumi.String(d.UserName), Instance: result.instance,
		Password: password.Result,
	}, s.options(comp, "databaseUser", pulumi.Protect(true))...)
	if err != nil {
		return result, err
	}
	database, err := sql.NewDatabase(ctx, s.logical("database"), &sql.DatabaseArgs{
		Project: pulumi.String(d.Project), Name: pulumi.String(d.DatabaseName), Instance: result.instance,
		DeletionPolicy: pulumi.String(cmp.Or(d.DeletionPolicy, "PREVENT")),
	}, s.options(comp, "database", pulumi.Protect(true), pulumi.DependsOn([]pulumi.Resource{login}))...)
	if err != nil {
		return result, err
	}
	connections := 10
	if d.PoolMaxConns != nil {
		connections = *d.PoolMaxConns
	}
	databaseURL := pulumi.ToSecret(password.Result).ApplyT(func(value string) string {
		u := url.URL{Scheme: "postgres", User: url.UserPassword(d.UserName, value), Host: "127.0.0.1:5432", Path: "/" + d.DatabaseName}
		u.RawQuery = "sslmode=disable&pool_max_conns=" + strconv.Itoa(connections)
		return u.String()
	}).(pulumi.StringOutput)
	secret, err := corev1.NewSecret(ctx, s.logical("databaseSecret"), &corev1.SecretArgs{
		Metadata:   objectMeta(result.urlSecret, s.Namespace),
		StringData: pulumi.StringMap{googleBrokerDatabaseEnv: databaseURL},
	}, s.options(comp, "databaseSecret", pulumi.DependsOn(append(ns, database)))...)
	if err != nil {
		return result, err
	}
	result.urlDigest = googleBrokerDigest(databaseURL)
	result.waits = []pulumi.Resource{secret}
	return result, nil
}

func googleBrokerPrivateCIDR(raw string) (string, error) {
	ip, err := netip.ParseAddr(raw)
	if err != nil || !ip.Is4() || ip.IsUnspecified() {
		return "", core.InputErrorf("database.privateAddress", "must be the Cloud SQL instance's private IPv4 address")
	}
	return netip.PrefixFrom(ip, 32).String(), nil
}

func registerGoogleBrokerInstance(ctx *pulumi.Context, comp *SecretsBroker, s googleBrokerSettings) (*sql.DatabaseInstance, error) {
	d := s.database
	disk, backups := 10, 14
	if d.DiskSizeGB != nil {
		disk = *d.DiskSizeGB
	}
	if d.RetainedBackups != nil {
		backups = *d.RetainedBackups
	}
	deletionProtection := d.DeletionProtection == nil || *d.DeletionProtection
	network := &sql.DatabaseInstanceSettingsIpConfigurationArgs{
		Ipv4Enabled: pulumi.Bool(false), PrivateNetwork: d.Network.ToStringOutput(), SslMode: pulumi.String("ENCRYPTED_ONLY"),
	}
	if d.AllocatedIPRange != nil {
		network.AllocatedIpRange = d.AllocatedIPRange.ToStringOutput()
	}
	instance := &sql.DatabaseInstanceArgs{
		Project: pulumi.String(d.Project), Name: pulumi.String(d.InstanceName), Region: pulumi.String(d.Region),
		DatabaseVersion: pulumi.String(cmp.Or(d.Version, "POSTGRES_18")), DeletionProtection: pulumi.Bool(deletionProtection),
		Settings: &sql.DatabaseInstanceSettingsArgs{
			Edition: pulumi.String(cmp.Or(d.Edition, "ENTERPRISE")), Tier: pulumi.String(cmp.Or(d.Tier, "db-custom-2-7680")),
			AvailabilityType: pulumi.String(cmp.Or(d.AvailabilityType, "REGIONAL")),
			DiskType:         pulumi.String("PD_SSD"), DiskSize: pulumi.Int(disk), DiskAutoresize: pulumi.Bool(true),
			DeletionProtectionEnabled: pulumi.Bool(deletionProtection),
			BackupConfiguration: &sql.DatabaseInstanceSettingsBackupConfigurationArgs{
				Enabled: pulumi.Bool(true), PointInTimeRecoveryEnabled: pulumi.Bool(true), TransactionLogRetentionDays: pulumi.Int(7),
				StartTime: pulumi.String(d.BackupStartTime),
				BackupRetentionSettings: &sql.DatabaseInstanceSettingsBackupConfigurationBackupRetentionSettingsArgs{
					RetainedBackups: pulumi.Int(backups), RetentionUnit: pulumi.String("COUNT"),
				},
			},
			IpConfiguration: network,
		},
	}
	if d.EncryptionKeyName != nil {
		instance.EncryptionKeyName = d.EncryptionKeyName.ToStringOutput()
	}
	return sql.NewDatabaseInstance(ctx, s.logical("databaseInstance"), instance,
		s.options(comp, "databaseInstance", pulumi.Protect(true), pulumi.IgnoreChanges([]string{"settings.diskSize"}))...)
}
