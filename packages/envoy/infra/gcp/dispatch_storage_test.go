package gcp_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	pulumirpc "github.com/pulumi/pulumi/sdk/v3/proto/go"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/proto"

	envoygcp "github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/internal/testnats"
)

const (
	dispatchStorageBucketType = "gcp:storage/bucket:Bucket"
	dispatchStorageMemberType = "gcp:storage/bucketIAMMember:BucketIAMMember"
	dispatchStorageRoleType   = "gcp:projects/iAMCustomRole:IAMCustomRole"
	dispatchStorageCronType   = "kubernetes:batch/v1:CronJob"
	dispatchStorageMetricType = "gcp:logging/metric:Metric"
	dispatchStorageAlarmType  = "gcp:monitoring/alertPolicy:AlertPolicy"
	dispatchStorageEnv        = "DISPATCH_FILE_STORE_BUCKET"
)

func newDispatchStorageMocks(sqlProject, sqlInstance string) *pulumitest.Mocks {
	m := newMocks()
	computed, invoke := m.Computed, m.CallResult
	m.Computed = func(args pulumi.MockResourceArgs) (string, resource.PropertyMap) {
		id, out := computed(args)
		switch args.TypeToken {
		case dispatchStorageBucketType:
			out["name"] = resource.NewProperty("fixture-" + args.Name)
		case dispatchStorageRoleType:
			out["name"] = resource.NewProperty("projects/" + args.Inputs["project"].StringValue() + "/roles/" + args.Inputs["roleId"].StringValue())
		}
		return id, out
	}
	m.CallResult = func(args pulumi.MockCallArgs) (resource.PropertyMap, error) {
		if args.Token == "gcp:sql/getDatabaseInstance:getDatabaseInstance" {
			if args.Args["project"].StringValue() != sqlProject || args.Args["name"].StringValue() != sqlInstance {
				return nil, fmt.Errorf("the lookup named another Cloud SQL instance: %v", args.Args)
			}
			out := args.Args.Copy()
			out["serviceAccountEmailAddress"] = resource.NewProperty("sql-instance@" + sqlProject + ".iam.gserviceaccount.com")
			return out, nil
		}
		return invoke(args)
	}
	return m
}

func constructDispatchStorage(t *testing.T, m *pulumitest.Mocks, inputs map[string]property.Value) {
	t.Helper()
	_, err := constructWithRenderMonitor(t, m, prodRenderShape{
		typ: dispatchType, name: "example-dispatch", inputs: inputs, providers: dispatchConstructProviders(),
	})
	require.NoError(t, err)
}

func TestDispatchStorageRetriesOnlyTheGrantCreateBeforeItsRoleIsVisible(t *testing.T) {
	t.Parallel()
	const role = "projects/example-project/roles/dispatch_dump_writer"
	const unavailable = "googleapi: Error 400: Role " + role + " does not exist in the resource's hierarchy., invalid"
	for _, row := range []struct {
		name, operation, message string
		attempts                 int
		want                     time.Duration
	}{
		{"first create", "create", unavailable, 1, 2 * time.Second},
		{"observed Storage response", "create", "googleapi: Error 400: Role (" + role + ") does not exist in the resource's hierarchy., invalid", 1, 2 * time.Second},
		{"capped delay", "create", unavailable, 6, 30 * time.Second},
		{"last retry", "create", unavailable, 12, 30 * time.Second},
		{"exhausted", "create", unavailable, 13, 0},
		{"no error", "create", unavailable, 0, 0},
		{"delete", "delete", unavailable, 1, 0},
		{"other role", "create", "googleapi: Error 400: Role (projects/example-project/roles/unrelated) does not exist in the resource's hierarchy., invalid", 1, 0},
		{"permission denied", "create", "googleapi: Error 403: The caller does not have permission", 1, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			failures := make([]string, row.attempts)
			for i := range failures {
				failures[i] = row.message
			}
			args := &pulumi.ErrorHookArgs{
				FailedOperation: row.operation, Errors: failures,
				NewInputs: resource.PropertyMap{"role": resource.NewProperty(role)},
			}
			require.Equal(t, row.want, envoygcp.DispatchBucketRoleRetryDelay(args))
		})
	}
}

func TestDispatchStorageRegistersDistinctHooksUnderDifferentParents(t *testing.T) {
	t.Parallel()
	m := newDispatchStorageMocks("example-project", "example-dispatch")
	construct := newProdRenderConstructor(t, m, nil)
	inputs := dispatchConstructBaseInputs()
	inputs["enableFileStore"] = property.New(true)
	shape := prodRenderShape{typ: dispatchType, name: "example-dispatch", inputs: inputs, providers: dispatchConstructProviders()}

	shape.parent = "urn:pulumi:stack::project::test:index:First::first"
	first, err := construct(shape)
	require.NoError(t, err)
	shape.parent = "urn:pulumi:stack::project::test:index:Second::second"
	second, err := construct(shape)
	require.NoError(t, err)
	require.NotEqual(t, first.Urn, second.Urn)

	bindings := map[string]string{}
	for _, reg := range m.Registrations() {
		if reg.Type == dispatchStorageMemberType {
			names := reg.RPC.GetHooks().GetOnError()
			require.Len(t, names, 1)
			bindings[reg.RPC.GetParent()] = names[0]
		}
	}
	require.Contains(t, bindings, string(first.Urn))
	require.Contains(t, bindings, string(second.Urn))
	require.NotEqual(t, bindings[string(first.Urn)], bindings[string(second.Urn)])
}

func TestDispatchStorageRunsItsRegisteredGrantRetry(t *testing.T) {
	t.Parallel()
	m := newDispatchStorageMocks("example-project", "example-dispatch")
	inputs := dispatchConstructBaseInputs()
	inputs["enableFileStore"] = property.New(true)
	construct := newProdRenderConstructor(t, m, checkDispatchGrantRetry)
	_, err := construct(prodRenderShape{
		typ: dispatchType, name: "example-dispatch", inputs: inputs, providers: dispatchConstructProviders(),
	})
	require.NoError(t, err)
	require.Len(t, m.One(t, dispatchStorageMemberType).RPC.GetHooks().GetOnError(), 1)
}

func checkDispatchGrantRetry(ctx context.Context, callback *pulumirpc.Callback, req *pulumirpc.RegisterResourceRequest) error {
	role := req.GetObject().GetFields()["role"].GetStringValue()
	if role == "" {
		return fmt.Errorf("%s did not send its grant role to the engine", req.GetName())
	}
	conn, err := grpc.NewClient(callback.GetTarget(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return err
	}
	defer conn.Close()
	client := pulumirpc.NewCallbacksClient(conn)
	for _, test := range []struct {
		message string
		retry   bool
		delay   time.Duration
	}{
		{"googleapi: Error 403: The caller does not have permission", false, 0},
		{"googleapi: Error 400: Role (" + role + ") does not exist in the resource's hierarchy., invalid", true, 2 * time.Second},
	} {
		request, err := proto.Marshal(&pulumirpc.ErrorHookRequest{
			Urn:  prodRenderURN("stack", "project", req.GetParent(), req.GetType(), req.GetName()),
			Name: req.GetName(), Type: req.GetType(), FailedOperation: "create",
			NewInputs: req.GetObject(), Errors: []string{test.message},
		})
		if err != nil {
			return err
		}
		start := time.Now()
		rpc, err := client.Invoke(ctx, &pulumirpc.CallbackInvokeRequest{Token: callback.GetToken(), Request: request})
		if err != nil {
			return err
		}
		var response pulumirpc.ErrorHookResponse
		if err := proto.Unmarshal(rpc.GetResponse(), &response); err != nil {
			return err
		}
		if response.GetRetry() != test.retry || time.Since(start) < test.delay {
			return fmt.Errorf("hook for %s returned retry=%t after %s, want retry=%t after at least %s",
				test.message, response.GetRetry(), time.Since(start), test.retry, test.delay)
		}
	}
	return nil
}

func TestDispatchStorageLeavesExistingStackAloneByDefault(t *testing.T) {
	t.Parallel()
	m, _, err := constructDispatch(t, dispatchConstructBaseInputs(), false)
	require.NoError(t, err)
	require.NotContains(t, appEnv(t, m), dispatchStorageEnv)
	for _, typ := range []string{dispatchStorageBucketType, dispatchStorageMemberType, dispatchStorageCronType, dispatchStorageMetricType, dispatchStorageAlarmType} {
		require.NotContains(t, m.Types(), typ)
	}
	require.Contains(t, m.Types(), "gcp:sql/databaseInstance:DatabaseInstance")
}

func TestDispatchStorageRendersAnExternalBucketWithoutTakingOwnership(t *testing.T) {
	t.Parallel()
	inputs := dispatchConstructBaseInputs()
	inputs["fileStoreBucket"] = property.New("existing-example-files").WithDependencies([]resource.URN{upstream})
	m, _, err := constructDispatch(t, inputs, false)
	require.NoError(t, err)
	require.Equal(t, "gs://existing-example-files", appEnv(t, m)[dispatchStorageEnv])
	require.NotContains(t, listenerEnv(t, m), dispatchStorageEnv)
	require.NotContains(t, m.Types(), dispatchStorageBucketType)
	require.NotContains(t, m.Types(), dispatchStorageMemberType)
	require.Contains(t, m.Named(t, "kubernetes:apps/v1:Deployment", "example-dispatch").RPC.GetDependencies(), string(upstream))
}

func TestDispatchStorageGrantsOnlyTheAppUIDAccessToItsUploads(t *testing.T) {
	t.Parallel()
	inputs := dispatchConstructBaseInputs()
	inputs["enableFileStore"] = property.New(true)
	m := newDispatchStorageMocks("example-project", "example-dispatch")
	constructDispatchStorage(t, m, inputs)
	bucket := m.One(t, dispatchStorageBucketType)
	require.True(t, bucket.RPC.GetProtect())
	require.True(t, bucket.RPC.GetRetainOnDelete())
	require.Equal(t, true, bucket.Inputs.Mappable()["uniformBucketLevelAccess"])
	require.Equal(t, "enforced", bucket.Inputs.Mappable()["publicAccessPrevention"])
	require.Equal(t, "gs://fixture-example-dispatch-files", appEnv(t, m)[dispatchStorageEnv])
	require.NotContains(t, listenerEnv(t, m), dispatchStorageEnv)
	grant := m.One(t, dispatchStorageMemberType)
	require.Len(t, grant.RPC.GetHooks().GetOnError(), 1, "the upload grant must retry custom-role propagation")
	require.Equal(t, "fixture-example-dispatch-files", grant.Inputs.Mappable()["bucket"])
	require.Equal(t, "principal://iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/example-project.svc.id.goog/kubernetes.serviceaccount.uid/example-dispatch-uid", grant.Inputs.Mappable()["member"])
	require.Equal(t, `resource.name.startsWith("projects/_/buckets/fixture-example-dispatch-files/objects/files/sha256/")`, grant.Inputs["condition"].ObjectValue()["expression"].StringValue())
	role := m.One(t, dispatchStorageRoleType)
	require.ElementsMatch(t, []any{"storage.objects.create", "storage.objects.get"}, role.Inputs.Mappable()["permissions"])
	require.Equal(t, "projects/example-project/roles/"+role.Inputs["roleId"].StringValue(), grant.Inputs.Mappable()["role"])
	require.Contains(t, m.Named(t, "kubernetes:apps/v1:Deployment", "example-dispatch").RPC.GetDependencies(), registrationURN(grant))
}

func TestDispatchStorageRejectsAnAmbiguousOrInvalidBucket(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		file string
		make bool
	}{
		{"managed and external", "existing-example-files", true},
		{"object URL", "gs://existing-example-files/payload", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			inputs := dispatchConstructBaseInputs()
			inputs["enableFileStore"], inputs["fileStoreBucket"] = property.New(row.make), property.New(row.file)
			m, _, err := constructDispatch(t, inputs, false)
			require.ErrorContains(t, err, "fileStoreBucket")
			require.NotContains(t, m.Types(), dispatchStorageBucketType)
		})
	}
}

func TestDispatchStorageExportsAnExistingDatabaseWithoutManagingIt(t *testing.T) {
	t.Parallel()
	inputs := dispatchConstructBaseInputs()
	inputs["existingDatabaseInstance"] = property.New("separate-project:us-central1:held-sql").WithDependencies([]resource.URN{upstream})
	inputs["databaseName"] = property.New("held_dispatch")
	inputs["databaseBackup"] = property.New(property.NewMap(map[string]property.Value{
		"image":                property.New(dispatchToolsImage),
		"notificationChannels": property.New(property.NewArray([]property.Value{property.New("projects/example-project/notificationChannels/1234")})),
	}))
	m := newDispatchStorageMocks("separate-project", "held-sql")
	constructDispatchStorage(t, m, inputs)
	for _, typ := range []string{sqlInstanceType, sqlDatabaseType, sqlUserType} {
		require.NotContains(t, m.Types(), typ)
	}
	_, _, env := dispatchStorageCron(t, m, "example-dispatch-database-dump", "export")
	require.Equal(t, "held_dispatch", env["DUMP_DATABASE"])
	require.Equal(t, "held-sql", env["DUMP_INSTANCE"])
	require.Equal(t, "separate-project", env["DUMP_PROJECT"])
	bucket := m.One(t, dispatchStorageBucketType)
	require.Equal(t, "example-project", bucket.Inputs["project"].StringValue())
	grant := m.Named(t, dispatchStorageMemberType, "example-dispatch-database-dumps-create")
	require.Equal(t, "serviceAccount:sql-instance@separate-project.iam.gserviceaccount.com", grant.Inputs["member"].StringValue())
	caller := m.One(t, "gcp:projects/iAMMember:IAMMember")
	require.Equal(t, "separate-project", caller.Inputs["project"].StringValue())
	require.Equal(t, `resource.service == "sqladmin.googleapis.com" && resource.name == "projects/separate-project/instances/held-sql"`, caller.Inputs["condition"].ObjectValue()["expression"].StringValue())
	role := m.Named(t, dispatchStorageRoleType, caller.Name)
	require.Equal(t, "separate-project", role.Inputs["project"].StringValue())
	require.Equal(t, "projects/separate-project/roles/"+role.Inputs["roleId"].StringValue(), caller.Inputs["role"].StringValue())
	require.Equal(t, []any{"cloudsql.instances.export"}, role.Inputs.Mappable()["permissions"])
}

func TestDispatchStorageRefusesBackupInputsBeforeRegisteringResources(t *testing.T) {
	t.Parallel()
	seed, _ := testnats.User(t)
	for _, row := range []struct {
		name, image, channel, input string
	}{
		{"mutable image", "example.invalid/google-cloud-cli:latest", "projects/example-project/notificationChannels/1234", "databaseBackup.image"},
		{"channel shortcode", dispatchToolsImage, "1234", "databaseBackup.notificationChannels"},
		{"seed in image", "example.invalid/" + seed + "@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", "projects/example-project/notificationChannels/1234", "databaseBackup.image"},
		{"seed in channel", dispatchToolsImage, seed, "databaseBackup.notificationChannels"},
	} {
		t.Run(row.name, func(t *testing.T) {
			inputs := dispatchConstructBaseInputs()
			inputs["databaseBackup"] = property.New(property.NewMap(map[string]property.Value{
				"image":                property.New(row.image),
				"notificationChannels": property.New(property.NewArray([]property.Value{property.New(row.channel)})),
			}))
			m, _, err := constructDispatch(t, inputs, false)
			require.ErrorContains(t, err, row.input)
			require.NotContains(t, err.Error(), seed)
			require.NotContains(t, m.Types(), dispatchStorageBucketType)
			require.NotContains(t, m.Types(), dispatchStorageCronType)
		})
	}
}

func TestDispatchStorageIsRefusedInClusterOnlyMode(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		input string
		value property.Value
	}{
		{"enableFileStore", property.New(true)},
		{"fileStoreBucket", property.New("external-upload-bucket")},
		{"databaseBackup", property.New(property.NewMap(map[string]property.Value{
			"image":                property.New(dispatchToolsImage),
			"notificationChannels": property.New(property.NewArray([]property.Value{property.New("projects/example-project/notificationChannels/1234")})),
		}))},
	} {
		t.Run(row.input, func(t *testing.T) {
			inputs := map[string]property.Value{
				"hostname":    property.New("example-dispatch"),
				"region":      property.New("us-central1"),
				"clusterOnly": property.New(true),
				row.input:     row.value,
			}
			m, _, err := constructDispatch(t, inputs, false)
			require.ErrorContains(t, err, row.input+" configures Dispatch")
			require.NotContains(t, m.Types(), dispatchStorageBucketType)
		})
	}
}

func TestDispatchStorageBackupWatchesOnlyVerifiedObjects(t *testing.T) {
	t.Parallel()
	inputs := dispatchConstructBaseInputs()
	inputs["databaseBackup"] = property.New(property.NewMap(map[string]property.Value{
		"image":                property.New("example.invalid/google-cloud-cli@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"),
		"notificationChannels": property.New(property.NewArray([]property.Value{property.New("projects/example-project/notificationChannels/1234")})),
	}))
	m := newDispatchStorageMocks("example-project", "example-dispatch")
	constructDispatchStorage(t, m, inputs)
	require.NotContains(t, appEnv(t, m), dispatchStorageEnv)
	bucket := m.One(t, dispatchStorageBucketType)
	require.True(t, bucket.RPC.GetProtect())
	require.True(t, bucket.RPC.GetRetainOnDelete())
	require.Equal(t, "enforced", bucket.Inputs.Mappable()["publicAccessPrevention"])
	alarm := m.One(t, dispatchStorageAlarmType)
	metric := m.One(t, dispatchStorageMetricType)
	require.Equal(t, []any{"projects/example-project/notificationChannels/1234"}, alarm.Inputs.Mappable()["notificationChannels"])
	require.Contains(t, metric.Inputs["filter"].StringValue(), `resource.labels.cluster_name="example-dispatch"`)
	require.Contains(t, metric.Inputs["filter"].StringValue(), `resource.labels.namespace_name="dispatch"`)
	require.Contains(t, metric.Inputs["filter"].StringValue(), `resource.labels.container_name="verify"`)
	require.Contains(t, metric.Inputs["filter"].StringValue(), `jsonPayload.event="dispatch_database_dump_verified"`)
	require.Contains(t, metric.Inputs["filter"].StringValue(), `jsonPayload.bucket="fixture-example-dispatch-database-dumps"`)
	condition := alarm.Inputs.Mappable()["conditions"].([]any)[0].(map[string]any)["conditionPrometheusQueryLanguage"].(map[string]any)
	require.Equal(t, `(sum(increase({__name__="logging.googleapis.com/user/example-dispatch-database-dump-check-verified",monitored_resource="k8s_container",project_id="example-project"}[30m])) or vector(0)) <= 0`, condition["query"])
	require.Equal(t, "300s", condition["duration"])
	require.Equal(t, "60s", condition["evaluationInterval"])
	require.Equal(t, true, condition["disableMetricValidation"], "the log metric may take time to propagate to Monitoring")

	exportSpec, dump, dumpEnv := dispatchStorageCron(t, m, "example-dispatch-database-dump", "export")
	verifySpec, verify, verifyEnv := dispatchStorageCron(t, m, "example-dispatch-database-dump-check", "verify")
	require.Equal(t, "0 2 * * *", exportSpec["schedule"])
	require.Equal(t, "*/10 * * * *", verifySpec["schedule"])
	require.Equal(t, float64(10800), exportSpec["jobTemplate"].(map[string]any)["spec"].(map[string]any)["activeDeadlineSeconds"])
	require.Equal(t, float64(300), verifySpec["jobTemplate"].(map[string]any)["spec"].(map[string]any)["activeDeadlineSeconds"])
	require.Equal(t, map[string]string{"DUMP_BUCKET": "fixture-example-dispatch-database-dumps", "DUMP_DATABASE": "dispatch", "DUMP_INSTANCE": "example-dispatch", "DUMP_PROJECT": "example-project"}, dumpEnv)
	require.Equal(t, map[string]string{"DUMP_BUCKET": "fixture-example-dispatch-database-dumps"}, verifyEnv)
	grants := registrationsOf(m, dispatchStorageMemberType)
	require.Len(t, grants, 2)
	writer := m.Named(t, dispatchStorageMemberType, "example-dispatch-database-dumps-create")
	reader := m.Named(t, dispatchStorageMemberType, "example-dispatch-database-dumps-read")
	require.Len(t, writer.RPC.GetHooks().GetOnError(), 1, "the dump writer grant must retry custom-role propagation")
	require.Len(t, reader.RPC.GetHooks().GetOnError(), 1, "the dump verifier grant must retry custom-role propagation")
	require.Equal(t, "fixture-example-dispatch-database-dumps", writer.Inputs["bucket"].StringValue())
	require.Equal(t, "fixture-example-dispatch-database-dumps", reader.Inputs["bucket"].StringValue())
	require.Equal(t, "serviceAccount:sql-instance@example-project.iam.gserviceaccount.com", writer.Inputs["member"].StringValue())
	require.Equal(t, "principal://iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/example-project.svc.id.goog/kubernetes.serviceaccount.uid/example-dispatch-database-dump-check-uid", reader.Inputs["member"].StringValue())
	caller := m.One(t, "gcp:projects/iAMMember:IAMMember")
	require.Equal(t, "principal://iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/example-project.svc.id.goog/kubernetes.serviceaccount.uid/example-dispatch-database-dump-uid", caller.Inputs["member"].StringValue())
	require.Contains(t, caller.Inputs["condition"].ObjectValue()["expression"].StringValue(), `resource.name == "projects/example-project/instances/example-dispatch"`)
	for _, row := range []struct {
		grant pulumitest.Registration
		perms []any
	}{
		{writer, []any{"storage.objects.create"}},
		{reader, []any{"storage.objects.get"}},
		{caller, []any{"cloudsql.instances.export"}},
	} {
		role := m.Named(t, dispatchStorageRoleType, row.grant.Name)
		require.Equal(t, "projects/example-project/roles/"+role.Inputs["roleId"].StringValue(), row.grant.Inputs["role"].StringValue())
		require.ElementsMatch(t, row.perms, role.Inputs.Mappable()["permissions"])
	}
	require.NotContains(t, writer.Inputs, resource.PropertyKey("condition"), "Cloud SQL checks create permission on the dedicated bucket")
	require.Equal(t, `resource.name.startsWith("projects/_/buckets/fixture-example-dispatch-database-dumps/objects/dispatch/")`, reader.Inputs["condition"].ObjectValue()["expression"].StringValue())

	bin := t.TempDir()
	writeDispatchStorageTool(t, bin, "date", `case "$*" in
	'-u +%F %H')
	  case "$FIXTURE_DUMP_SIZE" in
	    before-cutoff) printf '%s\n' '2026-01-03 05';;
	    after-cutoff) printf '%s\n' '2026-01-03 06';;
	    *) printf '%s\n' '2026-01-03 07';;
	  esac;;
	'-u -d 2026-01-03 yesterday +%F') printf '%s\n' '2026-01-02';;
	'-u +%F') printf '%s\n' '2026-01-03';;
	*) exit 7;;
	esac`)
	writeDispatchStorageTool(t, bin, "gcloud", `case "$*" in
	'info --format=value(basic.python_location) --quiet') printf '%s\n' "${0%/*}/export-python";;
	'auth print-access-token --quiet') printf '%s\n' 'fixture-access-token';;
	'storage objects describe gs://fixture-example-dispatch-database-dumps/dispatch/2026-01-03.sql.gz --format=value(size) --quiet')
	  case "$FIXTURE_DUMP_SIZE" in
	    before-cutoff|after-cutoff) exit 1;;
	    denied) printf '%s' '512'; exit 77;;
	    *) cat "$FIXTURE_OBJECT";;
	  esac;;
	'storage objects describe gs://fixture-example-dispatch-database-dumps/dispatch/2026-01-02.sql.gz --format=value(size) --quiet') printf '%s' '512';;
	*) exit 8;;
	esac`)
	python, err := exec.LookPath("python3")
	require.NoError(t, err, "the export fixture exercises the embedded Python request")
	dumpEnv["FIXTURE_PYTHON"] = python
	writeDispatchStorageTool(t, bin, "export-python", `[ "$#" -eq 3 ] && [ "$1" = -c ] && [ "$3" = 2026-01-03 ] || exit 9
case "$2" in *fixture-access-token*) exit 10;; esac
[ "$FIXTURE_DUMP_SIZE" != timeout ] || exit 124
exec "$FIXTURE_PYTHON" -I -c '
import io
import json
import os
import sys
from pathlib import Path
import urllib.request

def capture(request, timeout):
    assert os.environ.get("SSL_CERT_FILE") == "/etc/ssl/certs/ca-certificates.crt", "the bundled Python needs the system CA bundle"
    Path(os.environ["FIXTURE_OBJECT"] + ".request").write_text(json.dumps({
        "url": request.full_url,
        "method": request.get_method(),
        "authorization": request.get_header("Authorization"),
        "contentType": request.get_header("Content-type"),
        "timeout": timeout,
        "body": json.loads(request.data),
    }), encoding="utf-8")
    if os.environ["FIXTURE_DUMP_SIZE"] == "no-operation":
        return io.BytesIO(b"{}")
    return io.BytesIO(b"{\"name\":\"fixture-operation\"}")

urllib.request.urlopen = capture
source, day = sys.argv[1:]
sys.argv = ["-c", day]
exec(compile(source, "<dispatch-export>", "exec"))
' "$2" "$3"`)
	object := filepath.Join(bin, "dump-object")
	out, err := runDispatchStorageScript(t, bin, object, "512", verify, verifyEnv)
	require.Error(t, err, "a missing object must fail the observed check")
	require.NotContains(t, string(out), "dispatch_database_dump_verified")
	out, err = runDispatchStorageScript(t, bin, object, "timeout", dump, dumpEnv)
	var timedOut *exec.ExitError
	require.ErrorAs(t, err, &timedOut)
	require.Equal(t, 124, timedOut.ExitCode())
	require.NoFileExists(t, object)
	require.NotContains(t, string(out), "dispatch_database_dump_verified")
	out, err = runDispatchStorageScript(t, bin, object, "no-operation", dump, dumpEnv)
	require.Error(t, err)
	require.Contains(t, string(out), "Cloud SQL did not accept the Dispatch export request")
	out, err = runDispatchStorageScript(t, bin, object, "512", dump, dumpEnv)
	require.NoError(t, err, "%s", out)
	require.NotContains(t, string(out), "dispatch_database_dump_verified", "a dump invocation is not a verification")
	require.NoFileExists(t, object, "an accepted export may finish after the Job exits")
	request, err := os.ReadFile(object + ".request")
	require.NoError(t, err)
	require.JSONEq(t, `{
		"url": "https://sqladmin.googleapis.com/v1/projects/example-project/instances/example-dispatch/export",
		"method": "POST",
		"authorization": "Bearer `+"fixture-access-token"+`",
		"contentType": "application/json",
		"timeout": 60,
		"body": {"exportContext": {
			"fileType": "SQL",
			"uri": "gs://fixture-example-dispatch-database-dumps/dispatch/2026-01-03.sql.gz",
			"databases": ["dispatch"],
			"offload": true
		}}
	}`, string(request))
	require.NoError(t, os.WriteFile(object, []byte("512"), 0o600))
	out, err = runDispatchStorageScript(t, bin, object, "512", verify, verifyEnv)
	require.NoError(t, err, "%s", out)
	require.JSONEq(t, `{"event":"dispatch_database_dump_verified","bucket":"fixture-example-dispatch-database-dumps","date":"2026-01-03"}`, string(out))
	out, err = runDispatchStorageScript(t, bin, object, "denied", verify, verifyEnv)
	require.Error(t, err, "a failed Storage API call must not be read as success")
	require.NotContains(t, string(out), "dispatch_database_dump_verified")
	out, err = runDispatchStorageScript(t, bin, object, "before-cutoff", verify, verifyEnv)
	require.NoError(t, err, "%s", out)
	require.JSONEq(t, `{"event":"dispatch_database_dump_verified","bucket":"fixture-example-dispatch-database-dumps","date":"2026-01-02"}`, string(out))
	out, err = runDispatchStorageScript(t, bin, object, "after-cutoff", verify, verifyEnv)
	require.Error(t, err, "yesterday's object must not mask today's missing dump after the deadline")
	require.NotContains(t, string(out), "dispatch_database_dump_verified")
	require.NoError(t, os.WriteFile(object, []byte("0"), 0o600))
	out, err = runDispatchStorageScript(t, bin, object, "512", verify, verifyEnv)
	require.Error(t, err, "an empty object must fail the observed check")
	require.NotContains(t, string(out), "dispatch_database_dump_verified")
}

func dispatchStorageCron(t *testing.T, m *pulumitest.Mocks, name, container string) (map[string]any, string, map[string]string) {
	t.Helper()
	spec := m.Named(t, dispatchStorageCronType, name).Inputs.Mappable()["spec"].(map[string]any)
	require.Equal(t, "Etc/UTC", spec["timeZone"])
	require.Equal(t, "Forbid", spec["concurrencyPolicy"])
	job := spec["jobTemplate"].(map[string]any)["spec"].(map[string]any)
	require.Equal(t, float64(0), job["backoffLimit"])
	template := job["template"].(map[string]any)
	pod := template["spec"].(map[string]any)
	require.Equal(t, name, pod["serviceAccountName"])
	require.Equal(t, false, pod["automountServiceAccountToken"])
	args := podContainer(t, template, container)
	require.Equal(t, []any{"/bin/sh", "-ec"}, args["command"])
	env := make(map[string]string)
	for _, item := range args["env"].([]any) {
		entry := item.(map[string]any)
		env[entry["name"].(string)] = entry["value"].(string)
	}
	return spec, args["args"].([]any)[0].(string), env
}

func writeDispatchStorageTool(t *testing.T, bin, name, script string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script+"\n"), 0o700))
}

func runDispatchStorageScript(t *testing.T, bin, object, size, script string, env map[string]string) ([]byte, error) {
	t.Helper()
	command := exec.CommandContext(t.Context(), "/bin/sh", "-ec", script)
	command.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "FIXTURE_OBJECT=" + object, "FIXTURE_DUMP_SIZE=" + size}
	for key, value := range env {
		command.Env = append(command.Env, key+"="+value)
	}
	return command.CombinedOutput()
}
