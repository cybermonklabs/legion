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
)

var brokerVersionResourcePattern = regexp.MustCompile(`^projects/([a-z0-9-]+)/secrets/([A-Za-z0-9_-]{1,255})/versions/([1-9][0-9]*)$`)

type googleBrokerSecretManagerMount struct {
	field, class, grant, volume, dir, filename string
	version                                    pulumi.StringInput
}

func (s googleBrokerSettings) secretManagerMounts() []googleBrokerSecretManagerMount {
	var mounts []googleBrokerSecretManagerMount
	if s.SignIn != nil {
		mounts = append(mounts, googleBrokerSecretManagerMount{
			field: "signIn.secretVersion", class: "signInClass", grant: "signInGrant", volume: "signin",
			dir: googleBrokerSignInPath, filename: "client-secret", version: s.SignIn.SecretVersion,
		})
	}
	if s.ExchangeAccountsSecretVersion != nil {
		mounts = append(mounts, googleBrokerSecretManagerMount{
			field: "exchangeAccountsSecretVersion", class: "exchangeAccountsClass", grant: "exchangeAccountsGrant",
			volume: "exchange-accounts", dir: googleBrokerExchangeDir, filename: googleBrokerExchangeFile, version: s.ExchangeAccountsSecretVersion,
		})
	}
	return mounts
}

func (m googleBrokerSecretManagerMount) secretResource() pulumi.StringOutput {
	return m.version.ToStringOutput().ApplyT(func(version string) (string, error) {
		if !brokerVersionResourcePattern.MatchString(version) {
			return "", core.InputErrorf(m.field, "must identify a numbered Secret Manager version")
		}
		secret, _, _ := strings.Cut(version, "/versions/")
		return secret, nil
	}).(pulumi.StringOutput)
}

func (s googleBrokerSettings) principal(sa *corev1.ServiceAccount) pulumi.StringOutput {
	pool := fmt.Sprintf("principal://iam.googleapis.com/projects/%s/locations/global/workloadIdentityPools/%s.svc.id.goog", s.ProjectNumber, s.Project)
	if s.WorkloadPrincipalByUID {
		return pulumi.Sprintf("%s/kubernetes.serviceaccount.uid/%s", pool, sa.Metadata.Uid().Elem())
	}
	return pulumi.String(pool + "/subject/ns/" + s.Namespace + "/sa/" + s.physical("serviceAccount")).ToStringOutput()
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
	}, s.options(comp, "secretManagerKeyGrant")...)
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
	for _, mount := range s.secretManagerMounts() {
		grant, err := secretmanager.NewSecretIamMember(ctx, s.logical(mount.grant), &secretmanager.SecretIamMemberArgs{
			SecretId: mount.secretResource(), Role: pulumi.String("roles/secretmanager.secretAccessor"), Member: principal,
		}, s.options(comp, mount.grant)...)
		if err != nil {
			return nil, err
		}
		grants = append(grants, grant)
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
	result.privateCIDR = address.ToStringOutput().ApplyT(func(raw string) (string, error) {
		ip, err := netip.ParseAddr(raw)
		if err != nil || !ip.Is4() || ip.IsUnspecified() {
			return "", core.InputErrorf("database.privateAddress", "must be the Cloud SQL instance's private IPv4 address")
		}
		return netip.PrefixFrom(ip, 32).String(), nil
	}).(pulumi.StringOutput)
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
		u.RawQuery = url.Values{"sslmode": {"disable"}, "pool_max_conns": {strconv.Itoa(connections)}}.Encode()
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
