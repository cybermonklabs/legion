package aws_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

func eventStoreHostFiles(t *testing.T, cloudConfig string) (map[string]string, []string) {
	t.Helper()
	var config struct {
		Files []struct {
			Path    string `yaml:"path"`
			Content string `yaml:"content"`
		} `yaml:"write_files"`
		Commands []string `yaml:"runcmd"`
	}
	require.NoError(t, yaml.Unmarshal([]byte(cloudConfig), &config))
	files := make(map[string]string, len(config.Files))
	for _, f := range config.Files {
		files[f.Path] = f.Content
	}
	return files, config.Commands
}

func TestEventStoreSchedulesBackupsToRetainedPrivateS3(t *testing.T) {
	children, _ := mustRunStore(t, exampleStoreArgs())
	bucket := children["example-store-backups"]
	require.Equal(t, "aws:s3/bucket:Bucket", bucket.Type, "the backup has a separate object store")
	require.True(t, bucket.RPC.GetProtect())
	require.True(t, bucket.RPC.GetRetainOnDelete())
	block := inputsOf(t, children, "example-store-backups-public-access-block")
	for _, setting := range []string{"blockPublicAcls", "blockPublicPolicy", "ignorePublicAcls", "restrictPublicBuckets"} {
		require.Equal(t, true, block[setting], setting)
	}
	lifecycle := inputsOf(t, children, "example-store-backups-lifecycle")
	require.Equal(t, "example-store-backups-id", lifecycle["bucket"])
	rules := lifecycle["rules"].([]any)
	require.NotEmpty(t, rules)
	rule := rules[0].(map[string]any)
	require.Equal(t, "Enabled", rule["status"])
	require.Equal(t, "events/", rule["filter"].(map[string]any)["prefix"])
	require.Positive(t, rule["expiration"].(map[string]any)["days"].(float64))
	var rolePolicy map[string]any
	require.NoError(t, json.Unmarshal([]byte(inputsOf(t, children, "example-store-instance-backups")["policy"].(string)), &rolePolicy))
	require.Equal(t, []any{
		map[string]any{"Effect": "Allow", "Action": []any{"s3:ListBucket"}, "Resource": "arn:aws:s3:::example-event-archives"},
		map[string]any{"Effect": "Allow", "Action": []any{"s3:GetObject", "s3:PutObject", "s3:AbortMultipartUpload", "s3:ListMultipartUploadParts"}, "Resource": "arn:aws:s3:::example-event-archives/events/*"},
		map[string]any{"Effect": "Allow", "Action": []any{"s3:DeleteObject"}, "Resource": "arn:aws:s3:::example-event-archives/events/*.lock"},
	}, rolePolicy["Statement"])

	files, commands := eventStoreHostFiles(t, storeCloudConfig(t, children))
	require.Contains(t, strings.Join(commands, "\n"), "event-store-backup.timer")
	require.Contains(t, files["/etc/systemd/system/event-store-backup.timer"], "OnCalendar=")
	require.Contains(t, files["/etc/systemd/system/event-store-backup.service"], "backup.sh")
	require.Contains(t, files["/etc/systemd/system/event-store-backup.service"], "BACKUP_URL=https://example-event-archives.s3.example-region-1.amazonaws.com/events/")
	require.Contains(t, files["/etc/event-store/config.d/backup.xml"], "<use_environment_credentials>true</use_environment_credentials>")
	require.Contains(t, files["/etc/systemd/system/clickhouse.service"], "--network host")
	require.NotContains(t, files["/etc/systemd/system/event-store-reader.service"], "--network host")
	require.Equal(t, float64(1), inputsOf(t, children, "example-store-instance")["metadataOptions"].(map[string]any)["httpPutResponseHopLimit"])

	dir := t.TempDir()
	script := filepath.Join(dir, "backup.sh")
	require.NoError(t, os.WriteFile(script, []byte(files["/etc/event-store/scripts/backup.sh"]), 0700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "date"), []byte("#!/bin/sh\nprintf '20310403T120505Z\\n'\n"), 0700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "clickhouse"), []byte("#!/bin/sh\nprintf 'arg: %s\\n' \"$@\"\n"), 0700))
	cmd := exec.Command(script)
	cmd.Env = append(os.Environ(), "PATH="+dir+":/usr/bin:/bin", "CLICKHOUSE_CONFIG=/scratch/client.xml", "CLICKHOUSE_HOST=fixture",
		"CLICKHOUSE_PORT=19100", "BACKUP_URL=https://example.test/archive/")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
	require.Contains(t, string(out), "arg: BACKUP DATABASE events, TABLE system.roles TO S3('https://example.test/archive/20310403T120505Z.tar')\n")
}

func TestEventStoreLivenessRestartsOnlyTheStalledService(t *testing.T) {
	children, _ := mustRunStore(t, exampleStoreArgs())
	files, commands := eventStoreHostFiles(t, storeCloudConfig(t, children))
	probe := files["/etc/event-store/check-liveness"]
	require.NotEmpty(t, probe, "cloud-init installs the executable invoked by the liveness services")
	bin := t.TempDir()
	write := func(name, content string) string {
		path := filepath.Join(bin, name)
		require.NoError(t, os.WriteFile(path, []byte(content), 0700))
		return path
	}
	script := write("check-liveness", probe)
	write("systemctl", `#!/bin/sh
case "$1" in
is-active) exit "$ACTIVE_STATUS" ;;
--no-block) printf '%s %s\n' "$2" "$3" >> "$PROBE_TRACE" ;;
*) exit 93 ;;
esac
`)
	write("curl", `#!/bin/sh
for arg do
  case "$arg" in
  http://127.0.0.1:*/ping) printf '%s\n' "$arg" >> "$PROBE_TRACE"; exit "$PING_STATUS" ;;
  esac
done
exit 92
`)
	for unit, port := range map[string]int{"clickhouse.service": 8123, "event-store-reader.service": 4195} {
		const prefix = "/etc/systemd/system/event-store-liveness-"
		name := strings.TrimSuffix(unit, ".service")
		require.Contains(t, strings.Join(commands, "\n"), "event-store-liveness-"+name+".timer")
		require.Contains(t, files[prefix+name+".timer"], "OnUnitInactiveSec=")
		require.Contains(t, files[prefix+name+".service"], "TimeoutStartSec=")
		require.Contains(t, files[prefix+name+".service"], "/etc/event-store/check-liveness "+unit+" "+strconv.Itoa(port))
		for _, tc := range []struct {
			name, active, ping, want string
		}{
			{"healthy", "0", "0", "http://127.0.0.1:" + strconv.Itoa(port) + "/ping\n"},
			{"stalled", "0", "28", "http://127.0.0.1:" + strconv.Itoa(port) + "/ping\ntry-restart " + unit + "\n"},
			{"operator stopped", "3", "28", ""},
		} {
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				trace := filepath.Join(t.TempDir(), "probe")
				require.NoError(t, os.WriteFile(trace, nil, 0600))
				cmd := exec.Command(script, unit, strconv.Itoa(port))
				cmd.Env = append(os.Environ(), "PATH="+bin+":/usr/bin:/bin", "PROBE_TRACE="+trace, "ACTIVE_STATUS="+tc.active, "PING_STATUS="+tc.ping)
				out, err := cmd.CombinedOutput()
				require.NoError(t, err, "%s", out)
				got, err := os.ReadFile(trace)
				require.NoError(t, err)
				require.Equal(t, tc.want, string(got))
			})
		}
	}
}

func TestEventStorePlacesItsReplicaAndKeeperInThreeZones(t *testing.T) {
	m := zonedStoreMocks()
	args := inputs(t, exampleStoreArgs(), fromUpstream)
	args["replicaSubnetIds"] = property.New([]property.Value{fromUpstream("example-subnet-b"), fromUpstream("example-subnet-c")})
	_, err := pulumitest.Construct(t, m, eventStoreType, "example-store", args, false,
		map[tokens.Package]p.ProviderReference{
			"aws":    {Urn: resource.URN(providerURN), ID: "example-aws-id"},
			"random": {Urn: "urn:pulumi:s::p::pulumi:providers:random::example-random", ID: "example-random-id"},
		})
	require.NoError(t, err)
	children := childrenOf(t, m)
	var instanceNames []string
	for name, r := range children {
		if r.Type == "aws:ec2/instance:Instance" {
			instanceNames = append(instanceNames, name)
		}
	}
	require.ElementsMatch(t, []string{"example-store-instance", "example-store-replica-instance", "example-store-keeper-1-instance", "example-store-keeper-2-instance", "example-store-keeper-3-instance"}, instanceNames)
	require.Equal(t, "example-region-1a", inputsOf(t, children, "example-store-data")["availabilityZone"])
	require.Equal(t, "example-region-1b", inputsOf(t, children, "example-store-replica-data")["availabilityZone"])
	require.True(t, children["example-store-data"].RPC.GetProtect())
	for index, subnet := range []string{"example-subnet-a", "example-subnet-b", "example-subnet-c"} {
		name := "example-store-keeper-" + strconv.Itoa(index+1)
		require.Equal(t, subnet, inputsOf(t, children, name+"-eni")["subnetId"])
		require.NotContains(t, inputsOf(t, children, name+"-instance"), "iamInstanceProfile")
		files, commands := eventStoreHostFiles(t, storeCloudConfigFor(t, children, name+"-instance"))
		require.Contains(t, strings.Join(commands, "\n"), "event-store-keeper.service")
		require.Contains(t, files["/etc/systemd/system/event-store-keeper.service"], "KEEPER_SERVER_ID="+strconv.Itoa(index+1))
		require.Contains(t, files["/etc/event-store/keeper.xml"], "<hostname>10.0.0.23</hostname>")
		require.Contains(t, files["/etc/event-store/keeper.xml"], "<hostname>10.0.0.24</hostname>")
		require.Contains(t, files["/etc/event-store/keeper.xml"], "<hostname>10.0.0.25</hostname>")
	}
	files, commands := eventStoreHostFiles(t, storeCloudConfigFor(t, children, "example-store-replica-instance"))
	require.Contains(t, files["/etc/systemd/system/clickhouse.service"], "CLICKHOUSE_INTERSERVER_HOST=10.0.0.22")
	require.Contains(t, files["/etc/event-store/config.d/legion.xml"], "<zookeeper>")
	require.NotContains(t, files["/etc/event-store/config.d/legion.xml"], "<keeper_server>")
	require.NotContains(t, strings.Join(commands, "\n"), " event-store-reader.service")
	require.NotContains(t, strings.Join(commands, "\n"), " event-store-backup.timer")
}

func TestEventStoreAddsTheCopyAfterRecoveryWithoutChangingThePrimary(t *testing.T) {
	args := exampleStoreArgs()
	args.ReplicaSubnetIds = []pulumi.StringInput{pulumi.String("example-subnet-b"), pulumi.String("example-subnet-c")}
	args.ReplicaCount = pulumi.IntRef(1)
	recovering, _, err := runStoreOn(t, zonedStoreMocks(), args)
	require.NoError(t, err)
	require.NotContains(t, recovering, "example-store-replica-instance")
	require.Contains(t, recovering, "example-store-keeper-3-instance")
	files, _ := eventStoreHostFiles(t, storeCloudConfig(t, recovering))
	for _, service := range []string{"event-store-reader.service", "event-store-backup.service"} {
		require.Contains(t, files["/etc/systemd/system/"+service], "/var/lib/event-store/clickhouse/.ensemble-recovered")
	}

	args.ReplicaCount = pulumi.IntRef(2)
	replicated, _, err := runStoreOn(t, zonedStoreMocks(), args)
	require.NoError(t, err)
	require.Contains(t, replicated, "example-store-replica-instance")
	for _, name := range []string{"example-store-instance", "example-store-data", "example-store-eni", "example-store-data-attachment"} {
		require.Equal(t, inputsOf(t, recovering, name), inputsOf(t, replicated, name), name)
	}
}

func TestEventStoreRefusesReplicaSubnetsInOneZone(t *testing.T) {
	args := exampleStoreArgs()
	args.ReplicaSubnetIds = []pulumi.StringInput{pulumi.String("example-subnet-b"), pulumi.String("other-subnet-b")}
	_, _, err := runStoreOn(t, zonedStoreMocks(), args)
	require.ErrorContains(t, err, "subnetId and replicaSubnetIds must be in vpcId and three distinct availability zones")
}

func zonedStoreMocks() *pulumitest.Mocks {
	m := newStoreMocks()
	computed := m.Computed
	m.Computed = func(a pulumi.MockResourceArgs) (string, resource.PropertyMap) {
		address := map[string]string{
			"example-store-replica-eni":  "10.0.0.22",
			"example-store-keeper-1-eni": "10.0.0.23",
			"example-store-keeper-2-eni": "10.0.0.24",
			"example-store-keeper-3-eni": "10.0.0.25",
		}[a.Name]
		if address != "" && a.TypeToken == networkInterfaceType {
			return "", resource.PropertyMap{"privateIp": resource.NewProperty(address)}
		}
		return computed(a)
	}
	answer := m.CallResult
	m.CallResult = func(a pulumi.MockCallArgs) (resource.PropertyMap, error) {
		if a.Token != "aws:ec2/getSubnet:getSubnet" {
			return answer(a)
		}
		subnet := a.Args["id"].StringValue()
		return resource.PropertyMap{
			"id": resource.NewProperty(subnet), "vpcId": resource.NewProperty("example-vpc"),
			"availabilityZone": resource.NewProperty("example-region-1" + subnet[len(subnet)-1:]),
		}, nil
	}
	return m
}
