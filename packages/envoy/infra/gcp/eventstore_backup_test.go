package gcp_test

import (
	"encoding/json"
	"strings"
	"testing"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/eventstore"
	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/internal/testnats"
)

const (
	bucketType           = "gcp:storage/bucket:Bucket"
	bucketMemberType     = "gcp:storage/bucketIAMMember:BucketIAMMember"
	accountMemberType    = "gcp:serviceaccount/iAMMember:IAMMember"
	cronJobType          = "kubernetes:batch/v1:CronJob"
	eventStoreBucketName = "event-store-backups-0a1b2c3"
	eventStoreAccount    = "event-store-backup@example-project.iam.gserviceaccount.com"
	eventStoreBackupURL  = "https://storage.googleapis.com/" + eventStoreBucketName + "/events/"
)

// eventStoreKeeperHosts are the Keeper members of the store eventStoreArgs names, at their stable
// names.
var eventStoreKeeperHosts = []string{
	"event-store-keeper-0.event-store-keeper.event-store.svc.cluster.local",
	"event-store-keeper-1.event-store-keeper.event-store.svc.cluster.local",
	"event-store-keeper-2.event-store-keeper.event-store.svc.cluster.local",
}

// newEventStoreMocks is newMocks with what the gcp provider computes for the backup's objects: an
// account's project and fully qualified name, and the name the provider gives a bucket of no name.
func newEventStoreMocks() *pulumitest.Mocks {
	m := newMocks()
	computed := m.Computed
	m.Computed = func(args pulumi.MockResourceArgs) (string, resource.PropertyMap) {
		id, out := computed(args)
		switch args.TypeToken {
		case accountType:
			out["project"] = resource.NewProperty("example-project")
			out["name"] = resource.NewProperty("projects/example-project/serviceAccounts/" + out["email"].StringValue())
		case bucketType:
			out["name"] = resource.NewProperty(args.Name + "-0a1b2c3")
		}
		return id, out
	}
	return m
}

// backedUpReplicatedArgs are eventStoreArgs with two replicas and a backup at 03:25 UTC into a
// bucket the component makes.
func backedUpReplicatedArgs() *gcp.EventStoreArgs {
	args := eventStoreArgs()
	args.Replicas = pulumi.IntRef(2)
	args.Backup = &gcp.EventStoreBackupArgs{Schedule: "25 3 * * *", Location: pulumi.StringRef("us-central1")}
	return args
}

// runBackedUpEventStore constructs a store named example-store from args under the mocks, with the
// gcp and random providers a consumer's program gives it.
func runBackedUpEventStore(t *testing.T, args *gcp.EventStoreArgs) *pulumitest.Mocks {
	t.Helper()
	m := newEventStoreMocks()
	require.NoError(t, m.Run(func(ctx *pulumi.Context) error {
		gcpProvider, err := newGCPProvider(ctx)
		if err != nil {
			return err
		}
		randomProvider, err := newRandomProvider(ctx)
		if err != nil {
			return err
		}
		_, err = gcp.NewEventStore(ctx, "example-store", args, pulumi.Providers(gcpProvider, randomProvider))
		return err
	}))
	return m
}

// replicaFiles are the files whose digests a replica's pod annotations hold.
func replicaFiles() []templateFile {
	return []templateFile{
		{"envoy-infra.sjawhar.dev/config", "eventstore.EnsembleConfigXML(keeper hosts)", eventstore.EnsembleConfigXML(eventStoreKeeperHosts)},
		{"envoy-infra.sjawhar.dev/backup-config", "eventstore.BackupEndpointXML(the bucket's prefix, gcp_oauth)", eventstore.BackupEndpointXML(eventStoreBackupURL, "<http_client>gcp_oauth</http_client>")},
		{"envoy-infra.sjawhar.dev/keeper-config", "eventstore.KeeperConfigXML(keeper hosts)", eventstore.KeeperConfigXML(eventStoreKeeperHosts)},
	}
}

// This golden is the declaration of a store of two replicas with a backup: every resource it
// registers, with the name and the parent each is given.
func TestEventStoreWithReplicasAndBackupRegistrationsMatchTheGolden(t *testing.T) {
	t.Parallel()
	require.Equal(t, readGolden(t, "event-store-replicas-backup-registrations.golden"), dispatchRegistrations(runBackedUpEventStore(t, backedUpReplicatedArgs())))
}

// A replica lists the Keeper ensemble, names itself by its pod's stable name, waits for the
// ensemble's quorum, spreads over the zones and, with backup, runs as the account whose Google token
// signs its backups.
func TestEventStoreReplicaPodMatchesGolden(t *testing.T) {
	t.Parallel()
	m := runBackedUpEventStore(t, backedUpReplicatedArgs())
	requireTemplateGolden(t, podTemplateOf(t, m, eventStoreStateful, "event-store"), "event-store-replica-pod.golden", replicaFiles()...)
}

// A Keeper member runs ClickHouse Keeper on the server's image with its Raft id from its ordinal,
// ready only in the quorum, spread over the zones, with its log on its own claim.
func TestEventStoreKeeperPodMatchesGolden(t *testing.T) {
	t.Parallel()
	m := runBackedUpEventStore(t, backedUpReplicatedArgs())
	requireTemplateGolden(t, podTemplateOf(t, m, eventStoreStateful, "event-store-keeper"), "event-store-keeper-pod.golden", replicaFiles()...)
}

// The backup job's pod runs the script on the server's image as the server's user, with the
// client file from its Secret, the backups' account's token and no Kubernetes token.
func TestEventStoreBackupPodMatchesGolden(t *testing.T) {
	t.Parallel()
	m := runBackedUpEventStore(t, backedUpReplicatedArgs())
	spec := normalizedProperty(m.Named(t, cronJobType, "event-store-backup").Inputs["spec"]).(map[string]any)
	template := spec["jobTemplate"].(map[string]any)["spec"].(map[string]any)["template"].(map[string]any)
	got, err := json.MarshalIndent(template, "", "  ")
	require.NoError(t, err)
	require.Equal(t, readGolden(t, "event-store-backup-pod.golden"), string(got)+"\n")
}

// A store of one server keeps its Keeper's log on its own claim, data, which a store of several
// does not run: the servers of several take the claim template replica, so a move between one and
// several changes the protected StatefulSet's claim template, which pulumi-kubernetes replaces and
// Pulumi's protect refuses at preview. Between two and three the template stays, and the change is
// the replica count alone.
func TestEventStoreMovingBetweenOneAndSeveralReplicasChangesTheProtectedClaimTemplate(t *testing.T) {
	t.Parallel()
	claimOf := func(replicas int) (string, float64) {
		args := eventStoreArgs()
		args.Replicas = pulumi.IntRef(replicas)
		m, err := runEventStore(t, args)
		require.NoError(t, err)
		set := m.Named(t, eventStoreStateful, "event-store")
		require.True(t, set.RPC.GetProtect(), "the servers' StatefulSet is protected at %d replicas", replicas)
		spec := normalizedProperty(set.Inputs["spec"]).(map[string]any)
		template := spec["volumeClaimTemplates"].([]any)[0].(map[string]any)["metadata"].(map[string]any)["name"].(string)
		mount := podContainer(t, spec["template"].(map[string]any), "clickhouse")["volumeMounts"].([]any)[0].(map[string]any)
		require.Equal(t, map[string]any{"name": template, "mountPath": eventstore.DataDir}, mount, "the server's data is on the claim")
		if replicas > 1 {
			require.True(t, m.Named(t, eventStoreStateful, "event-store-keeper").RPC.GetProtect(), "the Keeper ensemble is protected")
		} else {
			require.Empty(t, registrationsOf(m, podDisruptionBudgetType), "one server has no PodDisruptionBudget")
		}
		return template, spec["replicas"].(float64)
	}
	one, n1 := claimOf(1)
	two, n2 := claimOf(2)
	three, n3 := claimOf(3)
	require.Equal(t, "data", one)
	require.NotEqual(t, one, two, "a move from one to two changes the claim template")
	require.Equal(t, two, three, "a move from two to three keeps it")
	require.Equal(t, []float64{1, 2, 3}, []float64{n1, n2, n3})
}

// Each server of several lists the three Keeper members in its config.d and names itself to the
// others by its pod's name under the headless Service; the Keeper members read one file naming the
// three; and the servers' and members' disruption budgets keep all but one up.
func TestEventStoreReplicasRunAKeeperEnsemble(t *testing.T) {
	t.Parallel()
	args := eventStoreArgs()
	args.Replicas = pulumi.IntRef(3)
	m, err := runEventStore(t, args)
	require.NoError(t, err)
	data := func(typ, name, key string) map[string]any {
		return normalizedProperty(m.Named(t, typ, name).Inputs[resource.PropertyKey(key)]).(map[string]any)
	}
	require.Equal(t, map[string]any{"legion.xml": eventstore.EnsembleConfigXML(eventStoreKeeperHosts)}, data(configMapType, "event-store-config", "data"))
	require.Equal(t, map[string]any{"keeper.xml": eventstore.KeeperConfigXML(eventStoreKeeperHosts)}, data(configMapType, "event-store-keeper", "data"))
	env := podContainer(t, podTemplateOf(t, m, eventStoreStateful, "event-store"), "clickhouse")["env"].([]any)
	require.Contains(t, env, map[string]any{"name": eventstore.InterserverHostEnv, "value": "$(CLICKHOUSE_REPLICA).event-store.event-store.svc.cluster.local"})

	keeper := data(serviceType, "event-store-keeper", "spec")
	require.Equal(t, "None", keeper["clusterIP"])
	require.Equal(t, true, keeper["publishNotReadyAddresses"], "members resolve before any is ready, so a quorum can form")
	set := normalizedProperty(m.Named(t, eventStoreStateful, "event-store-keeper").Inputs["spec"]).(map[string]any)
	require.EqualValues(t, 3, set["replicas"])
	require.Equal(t, "Parallel", set["podManagementPolicy"])
	require.Equal(t, "event-store-keeper", set["serviceName"])
	for _, name := range []string{"event-store", "event-store-keeper"} {
		pdb := data(podDisruptionBudgetType, name, "spec")
		require.EqualValues(t, 1, pdb["maxUnavailable"], name)
	}
}

// Above one replica the servers admit the interserver port from each other and the members admit
// Keeper's client port from the servers and its Raft port from each other alone; with backup the
// servers admit the native port from the backup job, whose own pods admit nothing.
func TestEventStoreReplicasAndBackupNetworkPolicies(t *testing.T) {
	t.Parallel()
	m := runBackedUpEventStore(t, backedUpReplicatedArgs())
	peer := func(labels map[string]any) []any {
		return []any{map[string]any{"podSelector": map[string]any{"matchLabels": labels}}}
	}
	port := func(n int) []any { return []any{map[string]any{"port": float64(n)}} }
	server := map[string]any{"app.kubernetes.io/name": "clickhouse", "app.kubernetes.io/instance": "event-store", "app.kubernetes.io/component": "event-store"}
	keeper := map[string]any{"app.kubernetes.io/name": "clickhouse-keeper", "app.kubernetes.io/instance": "event-store", "app.kubernetes.io/component": "event-store-keeper"}
	backup := map[string]any{"app.kubernetes.io/name": "clickhouse-backup", "app.kubernetes.io/instance": "event-store", "app.kubernetes.io/component": "event-store-backup"}
	policy := func(name string) map[string]any {
		return normalizedProperty(m.Named(t, networkPolicyType, name).Inputs["spec"]).(map[string]any)
	}
	ingress := policy("event-store")["ingress"].([]any)
	require.Len(t, ingress, 5)
	require.Equal(t, []any{
		map[string]any{"from": peer(backup), "ports": port(9000)},
		map[string]any{"from": peer(server), "ports": port(9009)},
	}, ingress[3:])
	require.Equal(t, map[string]any{"matchLabels": keeper}, policy("event-store-keeper")["podSelector"])
	require.Equal(t, []any{
		map[string]any{"from": peer(server), "ports": port(9181)},
		map[string]any{"from": peer(keeper), "ports": port(9234)},
	}, policy("event-store-keeper")["ingress"])
	require.Equal(t, map[string]any{"matchLabels": backup}, policy("event-store-backup")["podSelector"])
	require.Nil(t, policy("event-store-backup")["ingress"], "the backup job admits nothing")
	template := podTemplateOf(t, m, eventStoreStateful, "event-store-keeper")
	require.Equal(t, keeper, template["metadata"].(map[string]any)["labels"])
}

// With backup, the server's config.d holds the backups' endpoint, signed with the pod's Google
// token, and users.d legion_backup, by its generated password and the bucket's prefix; the job's
// Secret holds its client file for that password and its ConfigMap the script; the CronJob runs on
// backup.schedule in UTC, one run at a time, keeping backup.keep; and every Kubernetes object of it
// waits on the Google grants its pods' tokens need.
func TestEventStoreBackupObjectsHoldWhatEventstoreRenders(t *testing.T) {
	t.Parallel()
	args := backedUpReplicatedArgs()
	args.Backup.Keep = pulumi.IntRef(14)
	m := runBackedUpEventStore(t, args)
	data := func(typ, name, key string) map[string]any {
		return normalizedProperty(m.Named(t, typ, name).Inputs[resource.PropertyKey(key)]).(map[string]any)
	}
	secretValue := func(name, key string) string {
		data, secret := pulumitest.Plain(m.Named(t, kubeSecretType, name).Inputs["stringData"])
		require.True(t, secret, "%s's data is a secret", name)
		value, _ := pulumitest.Plain(data.ObjectValue()[resource.PropertyKey(key)])
		return value.StringValue()
	}
	// The mocks give each RandomPassword the result <name>-result.
	generated := "event-store-backup-" + "password-result"
	require.Equal(t, eventstore.BackupEndpointXML(eventStoreBackupURL, "<http_client>gcp_oauth</http_client>"), data(configMapType, "event-store-config", "data")["backup.xml"])
	require.Equal(t, eventstore.BackupUsersXML(generated, eventStoreBackupURL), secretValue("event-store-users", "backup.xml"))
	require.Equal(t, eventstore.BackupClientXML(generated), secretValue("event-store-backup", "client.xml"))
	require.Equal(t, map[string]any{"backup.sh": eventstore.BackupScript()}, data(configMapType, "event-store-backup", "data"))

	cron := data(cronJobType, "event-store-backup", "spec")
	require.Equal(t, "25 3 * * *", cron["schedule"])
	require.Equal(t, "Etc/UTC", cron["timeZone"])
	require.Equal(t, "Forbid", cron["concurrencyPolicy"])
	env := podContainer(t, cron["jobTemplate"].(map[string]any)["spec"].(map[string]any)["template"].(map[string]any), "backup")["env"].([]any)
	require.Equal(t, []any{
		map[string]any{"name": "CLICKHOUSE_HOST", "value": "event-store.event-store.svc.cluster.local"},
		map[string]any{"name": "CLICKHOUSE_PORT", "value": "9000"},
		map[string]any{"name": "CLICKHOUSE_CONFIG", "value": "/etc/legion/backup-client/client.xml"},
		map[string]any{"name": "BACKUP_URL", "value": eventStoreBackupURL},
		map[string]any{"name": "STORAGE_API", "value": "https://storage.googleapis.com/storage/v1"},
		map[string]any{"name": "TOKEN_URL", "value": "http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token"},
		map[string]any{"name": "BACKUP_BUCKET", "value": eventStoreBucketName},
		map[string]any{"name": "BACKUP_PREFIX", "value": "events/"},
		map[string]any{"name": "BACKUP_KEEP", "value": "14"},
	}, env)

	grants := []string{
		"gcp:storage/bucketIAMMember:BucketIAMMember::event-store-backups-object-user",
		"gcp:serviceaccount/iAMMember:IAMMember::event-store-workload-identity",
		"gcp:serviceaccount/iAMMember:IAMMember::event-store-backup-workload-identity",
	}
	for _, typ := range []struct{ typ, name string }{{cronJobType, "event-store-backup"}, {eventStoreStateful, "event-store"}} {
		deps := m.Named(t, typ.typ, typ.name).RPC.GetDependencies()
		for _, grant := range grants {
			require.True(t, containsSuffix(deps, "$"+grant), "%s waits on %s: %v", typ.name, grant, deps)
		}
	}
}

// containsSuffix says whether any of urns ends in suffix.
func containsSuffix(urns []string, suffix string) bool {
	for _, urn := range urns {
		if strings.HasSuffix(urn, suffix) {
			return true
		}
	}
	return false
}

// The backups' account signs the servers' writes and the job's deletes through Workload Identity:
// both Kubernetes ServiceAccounts name it, it may act for exactly those two, and it holds
// roles/storage.objectUser on the bucket. A bucket the component makes is protected and closed to
// the public; with backup.bucket the component makes none and grants on that one.
func TestEventStoreBackupGrantsTheBucketToItsOwnAccountAlone(t *testing.T) {
	t.Parallel()
	m := runBackedUpEventStore(t, backedUpReplicatedArgs())
	account := inputsOf(m.Named(t, accountType, "event-store-backup"))
	require.Equal(t, "event-store-backup", account["accountId"])
	for _, name := range []string{"event-store", "event-store-backup"} {
		meta := inputsOf(m.Named(t, serviceAccountType, name))["metadata"].(map[string]any)
		require.Equal(t, map[string]any{"iam.gke.io/gcp-service-account": eventStoreAccount}, meta["annotations"], name)
		member := inputsOf(m.Named(t, accountMemberType, name+"-workload-identity"))
		require.Equal(t, map[string]any{
			"serviceAccountId": "projects/example-project/serviceAccounts/" + eventStoreAccount,
			"role":             "roles/iam.workloadIdentityUser",
			"member":           "serviceAccount:example-project.svc.id.goog[event-store/" + name + "]",
		}, member, name)
	}
	require.Len(t, registrationsOf(m, accountMemberType), 2)
	require.Equal(t, "event-store", podTemplateOf(t, m, eventStoreStateful, "event-store")["spec"].(map[string]any)["serviceAccountName"])

	bucket := m.Named(t, bucketType, "event-store-backups")
	require.True(t, bucket.RPC.GetProtect(), "the bucket holds the only copy of what the store held")
	require.Equal(t, map[string]any{"location": "us-central1", "uniformBucketLevelAccess": true, "publicAccessPrevention": "enforced"}, inputsOf(bucket))
	require.Equal(t, map[string]any{
		"bucket": eventStoreBucketName, "role": "roles/storage.objectUser", "member": "serviceAccount:" + eventStoreAccount,
	}, inputsOf(m.Named(t, bucketMemberType, "event-store-backups-object-user")))

	args := backedUpReplicatedArgs()
	args.Backup.Location, args.Backup.Bucket = nil, pulumi.String("example-backups")
	m = runBackedUpEventStore(t, args)
	require.Empty(t, registrationsOf(m, bucketType))
	require.Equal(t, "example-backups", inputsOf(m.Named(t, bucketMemberType, "event-store-backups-object-user"))["bucket"])
}

// The backup's bucket and Google account are the gcp provider's, so a store with backup requires
// it, and refuses before it registers anything when none is given; a store without backup needs
// none.
func TestEventStoreWithBackupRequiresTheGCPProviderBeforeRegistering(t *testing.T) {
	t.Parallel()
	args := eventStoreArgs()
	args.Backup = &gcp.EventStoreBackupArgs{Schedule: "@daily", Bucket: pulumi.String("example-backups")}
	m, err := runEventStore(t, args)
	require.ErrorContains(t, err, `envoy-infra:gcp:EventStore needs a "gcp" provider in its providers option`)
	require.Equal(t, []string{randomProviderType}, m.Types(), "nothing registered but the program's own provider")
	require.NotContains(t, runDefaultEventStore(t).Types(), accountType)
}

// constructBackedUpEventStore serves the plugin in process and constructs a store named
// example-store from inputs, with the random and gcp providers a consumer's program gives it.
func constructBackedUpEventStore(t *testing.T, inputs map[string]property.Value, dryRun bool) (*pulumitest.Mocks, p.ConstructResponse, error) {
	t.Helper()
	m := newEventStoreMocks()
	resp, err := pulumitest.Construct(t, m, eventStoreType, "example-store", inputs, dryRun,
		map[tokens.Package]p.ProviderReference{"random": dispatchConstructRandom, "gcp": dispatchConstructGCP})
	return m, resp, err
}

// backupInput is backup as a consumer sends it.
func backupInput() property.Value {
	return property.New(property.NewMap(map[string]property.Value{
		"schedule": property.New("25 3 * * *"),
		"location": property.New("us-central1"),
	}))
}

// The plugin's Construct copies replicas and backup into EventStoreArgs, and the outputs name the
// bucket the component made and the prefix; at preview the made bucket's name is unknown, and the
// store still registers.
func TestConstructTakesEventStoreReplicasAndBackup(t *testing.T) {
	t.Parallel()
	for _, dryRun := range []bool{false, true} {
		inputs := eventStoreConstructInputs()
		inputs["kubeconfig"] = property.New(kubeconfig).WithSecret(true).WithDependencies([]resource.URN{upstream})
		inputs["natsUrls"] = stringArray(eventStoreServerURL)
		inputs["replicas"] = property.New(2.0)
		inputs["backup"] = backupInput()
		m, resp, err := constructBackedUpEventStore(t, inputs, dryRun)
		require.NoError(t, err)
		requireEventStoreOutputs(t, resp)
		prefix, _ := resp.State.GetOk("backupPrefix")
		require.Equal(t, "events/", prefix.AsString())
		bucket, _ := resp.State.GetOk("backupBucket")
		if !dryRun {
			require.Equal(t, eventStoreBucketName, bucket.AsString())
		}
		require.Len(t, registrationsOf(m, cronJobType), 1)
		require.EqualValues(t, 2, normalizedProperty(m.Named(t, eventStoreStateful, "event-store").Inputs["spec"]).(map[string]any)["replicas"])
	}
}

// replicas and backup's plain fields are for literals: Construct refuses one from another resource,
// naming the top-level input, before the store registers anything.
func TestConstructRefusesEventStoreReplicasOrABackupPlainFieldFromAnotherResource(t *testing.T) {
	t.Parallel()
	deps := []resource.URN{upstream}
	for name, edit := range map[string]func(map[string]property.Value){
		"replicas": func(in map[string]property.Value) { in["replicas"] = property.New(2.0).WithDependencies(deps) },
		"backup.schedule": func(in map[string]property.Value) {
			in["backup"] = property.New(property.NewMap(map[string]property.Value{
				"schedule": property.New("25 3 * * *").WithDependencies(deps),
				"location": property.New("us-central1"),
			}))
		},
	} {
		t.Run(name, func(t *testing.T) {
			inputs := eventStoreConstructInputs()
			inputs["kubeconfig"] = property.New(kubeconfig).WithSecret(true)
			inputs["natsUrls"] = stringArray(eventStoreServerURL)
			edit(inputs)
			m, _, err := constructBackedUpEventStore(t, inputs, false)
			input, _, _ := strings.Cut(name, ".")
			require.ErrorContains(t, err, `input "`+input+`"`)
			require.Empty(t, m.Types())
		})
	}
}

// existingBucketInput is backup naming bucket, an output of another resource.
func existingBucketInput(bucket property.Value) property.Value {
	return property.New(property.NewMap(map[string]property.Value{
		"schedule": property.New("25 3 * * *"),
		"bucket":   bucket.WithDependencies([]resource.URN{upstream}),
	}))
}

// backup.bucket may be a bucket another resource of the consumer's makes: Construct takes its name
// from that resource's output, the grant, the job's environment, the server's endpoint file and the
// output name it and wait for that resource, and the component makes no bucket of its own. At
// preview the name may be unknown, and the store still registers.
func TestConstructTakesTheEventStoreBackupBucketFromAnotherResource(t *testing.T) {
	t.Parallel()
	inputs := eventStoreConstructInputs()
	inputs["kubeconfig"] = property.New(kubeconfig).WithSecret(true)
	inputs["natsUrls"] = stringArray(eventStoreServerURL)
	inputs["backup"] = existingBucketInput(property.New("example-backups"))
	m, resp, err := constructBackedUpEventStore(t, inputs, false)
	require.NoError(t, err)
	require.Empty(t, registrationsOf(m, bucketType))
	grant := m.Named(t, bucketMemberType, "event-store-backups-object-user")
	require.Equal(t, "example-backups", inputsOf(grant)["bucket"])
	require.Contains(t, grant.RPC.GetDependencies(), string(upstream), "the grant waits for the resource that made the bucket")
	cron := m.Named(t, cronJobType, "event-store-backup")
	require.Contains(t, cron.RPC.GetDependencies(), string(upstream), "the CronJob waits for the resource that made the bucket")
	env := podContainer(t, normalizedProperty(cron.Inputs["spec"]).(map[string]any)["jobTemplate"].(map[string]any)["spec"].(map[string]any)["template"].(map[string]any), "backup")["env"].([]any)
	require.Contains(t, env, map[string]any{"name": "BACKUP_BUCKET", "value": "example-backups"})
	require.Equal(t, eventstore.BackupEndpointXML("https://storage.googleapis.com/example-backups/events/", "<http_client>gcp_oauth</http_client>"),
		normalizedProperty(m.Named(t, configMapType, "event-store-config").Inputs["data"]).(map[string]any)["backup.xml"])
	bucket, _ := resp.State.GetOk("backupBucket")
	require.Equal(t, "example-backups", bucket.AsString())

	inputs["backup"] = existingBucketInput(property.New(property.Computed))
	m, _, err = constructBackedUpEventStore(t, inputs, true)
	require.NoError(t, err)
	require.Len(t, registrationsOf(m, cronJobType), 1)
	require.Empty(t, registrationsOf(m, bucketType))
}

// backup.bucket is read only once it resolves: a name that is no bucket's, or that holds an nkey
// seed, fails the update naming backup.bucket, never quoting a seed, and the grant is given no
// bucket; a bucket's name passes.
func TestEventStoreRefusesAnInvalidBackupBucketOnceItResolves(t *testing.T) {
	t.Parallel()
	seed, _ := testnats.User(t)
	for _, row := range []struct{ name, bucket, want string }{
		{"an uppercase letter", "Example-Backups", `backup.bucket "Example-Backups" must be a Cloud Storage bucket's name`},
		{"two characters", "ab", `backup.bucket "ab"`},
		{"a seed", strings.ToLower(seed), "backup.bucket holds an nkey seed (not echoed)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := backedUpReplicatedArgs()
			args.Backup.Location, args.Backup.Bucket = nil, pulumi.String(row.bucket)
			m := newEventStoreMocks()
			err := m.Run(func(ctx *pulumi.Context) error {
				gcpProvider, err := newGCPProvider(ctx)
				if err != nil {
					return err
				}
				randomProvider, err := newRandomProvider(ctx)
				if err != nil {
					return err
				}
				_, err = gcp.NewEventStore(ctx, "example-store", args, pulumi.Providers(gcpProvider, randomProvider))
				return err
			})
			require.ErrorContains(t, err, "envoy-infra:gcp:EventStore example-store: "+row.want)
			require.NotContains(t, strings.ToUpper(err.Error()), strings.ToUpper(seed))
			for _, grant := range registrationsOf(m, bucketMemberType) {
				require.Nil(t, inputsOf(grant)["bucket"], "no grant names the refused bucket")
			}
		})
	}
}

// Setting backup on a running store of one server changes none of the StatefulSet's fields a change
// of which replaces it, so the update rolls the server and is no replacement, which the protection
// would refuse.
func TestEventStoreBackupLeavesTheStatefulSetsReplacingFieldsAsTheyAre(t *testing.T) {
	t.Parallel()
	replacing := func(m *pulumitest.Mocks) map[string]any {
		spec := normalizedProperty(m.Named(t, eventStoreStateful, "event-store").Inputs["spec"]).(map[string]any)
		return map[string]any{
			"volumeClaimTemplates": spec["volumeClaimTemplates"], "selector": spec["selector"],
			"serviceName": spec["serviceName"], "podManagementPolicy": spec["podManagementPolicy"],
		}
	}
	args := eventStoreArgs()
	args.Backup = &gcp.EventStoreBackupArgs{Schedule: "@daily", Location: pulumi.StringRef("us-central1")}
	require.Equal(t, replacing(runDefaultEventStore(t)), replacing(runBackedUpEventStore(t, args)))
}
