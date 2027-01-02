package aws_test

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

func eventStoreHostFiles(t *testing.T, children map[string]pulumitest.Registration, machine string) (map[string]string, string) {
	t.Helper()
	command := eventStoreCommand(t, children, machine)
	files := map[string]string{}
	var enabled string
	for line := range strings.SplitSeq(command, "\n") {
		if strings.HasPrefix(line, "put ") {
			parts := strings.Fields(line)
			require.Len(t, parts, 4)
			contents, err := base64.StdEncoding.DecodeString(parts[3])
			require.NoError(t, err)
			files[parts[1]] = string(contents)
		}
		if strings.HasPrefix(line, "systemctl enable ") && !strings.HasPrefix(line, "systemctl enable --now ") {
			enabled = line
		}
	}
	require.NotEmpty(t, files)
	require.NotEmpty(t, enabled)
	return files, enabled
}

func eventStoreCommand(t *testing.T, children map[string]pulumitest.Registration, machine string) string {
	t.Helper()
	var document struct {
		MainSteps []struct {
			Action string
			Inputs struct {
				RunCommand []string
			}
		}
	}
	require.NoError(t, json.Unmarshal([]byte(inputsOf(t, children, machine+"-config")["content"].(string)), &document))
	require.Len(t, document.MainSteps, 1)
	step := document.MainSteps[0]
	require.Equal(t, "aws:runShellScript", step.Action)
	require.Len(t, step.Inputs.RunCommand, 1)
	return step.Inputs.RunCommand[0]
}

func TestEventStoreConfigureInstallsTheTokenReader(t *testing.T) {
	children, _ := mustRunStore(t, exampleStoreArgs())
	files, _ := eventStoreHostFiles(t, children, "example-store")
	const path = "/etc/event-store/reader/redpanda-connect.yaml"
	require.Contains(t, files, path, "the configure document must install the reader configuration")
	require.Equal(t, readGolden(t, "eventstore-reader.golden.yaml"), files[path])
	command := eventStoreCommand(t, children, "example-store")
	require.Equal(t, 1, strings.Count(command, "\nput "+path+" "), "the configure document must install the reader configuration once")
	require.Contains(t, command, "\nput "+path+" 0644 ", "the non-root reader must be able to read its configuration")
}

func TestEventStoreDoesNotFormatUnknownNonzeroData(t *testing.T) {
	children, _ := mustRunStore(t, exampleStoreArgs())
	files, _ := eventStoreHostFiles(t, children, "example-store")
	script := files["/etc/event-store/mount-data"]
	deviceCheck := `[ -b "$d" ]`
	require.Equal(t, 1, strings.Count(script, deviceCheck))
	script = strings.Replace(script, deviceCheck, `[ -f "$d" ]`, 1)

	dir := t.TempDir()
	disk, mount := filepath.Join(dir, "disk"), filepath.Join(dir, "mount")
	const diskSize = (128 << 20) + 4096
	file, err := os.OpenFile(disk, os.O_CREATE|os.O_RDWR, 0600)
	require.NoError(t, err)
	defer file.Close()
	require.NoError(t, file.Truncate(diskSize))
	want := []byte("This data must survive a mount attempt.")
	offset := int64(diskSize - len(want))
	_, err = file.WriteAt(want, offset)
	require.NoError(t, err)
	for name, body := range map[string]string{
		"blockdev":   fmt.Sprintf("printf '%d\\n'", diskSize),
		"blkid":      "exit 2",
		"mountpoint": "exit 1",
		"mkfs.ext4":  `printf 'erase' > "$FORMAT_CALLED"; exit 91`,
	} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0700))
	}
	called := filepath.Join(dir, "format-called")
	cmd := exec.Command("/bin/sh", "-c", script, "mount-data", disk, mount, "0")
	cmd.Env = []string{"PATH=" + dir + ":/usr/sbin:/usr/bin:/bin", "FORMAT_CALLED=" + called}
	output, err := cmd.CombinedOutput()
	require.Error(t, err)
	require.Contains(t, string(output), "does not read as zeros to its end")
	require.NoFileExists(t, called)
	require.NoDirExists(t, mount)
	got := make([]byte, len(want))
	_, err = file.ReadAt(got, offset)
	require.NoError(t, err)
	require.Equal(t, want, got)
}

func requireEventStoreGrant(t *testing.T, policy, action, arn string, allowed bool) {
	t.Helper()
	require.Equal(t, allowed, eventStorePolicyAllows(t, policy, action, arn, ""), "%s %s", action, arn)
}

func eventStorePolicyAllows(t *testing.T, policy, action, arn, sourceInstance string) bool {
	t.Helper()
	var document struct{ Statement []map[string]any }
	require.NoError(t, json.Unmarshal([]byte(policy), &document))
	require.NotEmpty(t, document.Statement)
	matches := func(patterns any, value string) bool {
		pattern, single := patterns.(string)
		if single {
			patterns = []any{pattern}
		}
		list, valid := patterns.([]any)
		require.True(t, valid, "expected an IAM action or resource list")
		for _, raw := range list {
			pattern := strings.NewReplacer(`\*`, `.*`, `\?`, `.`).Replace(regexp.QuoteMeta(raw.(string)))
			if regexp.MustCompile("^" + pattern + "$").MatchString(value) {
				return true
			}
		}
		return false
	}
	got := false
	for _, statement := range document.Statement {
		require.NotContains(t, statement, "NotAction")
		require.NotContains(t, statement, "NotResource")
		if matches(statement["Action"], action) && matches(statement["Resource"], arn) {
			if raw := statement["Condition"]; raw != nil {
				condition := raw.(map[string]any)
				require.Len(t, condition, 1)
				arnEquals := condition["ArnEquals"].(map[string]any)
				require.Len(t, arnEquals, 1)
				require.Contains(t, arnEquals, "ec2:SourceInstanceARN")
				if arnEquals["ec2:SourceInstanceARN"] != sourceInstance {
					continue
				}
			}
			if statement["Effect"] == "Deny" {
				got = false
				break
			}
			got = got || statement["Effect"] == "Allow"
		}
	}
	return got
}

// TestEventStoreSchedulesBackupsToRetainedPrivateS3 checks the grants for the
// archive and lock requests captured from TestLifecycleBackupReadsBackFromAnIsolatedKeeper
// in eventstore/backup_live_test.go. It also checks the archive discovery step in
// docs/aws-event-store.md and the multipart upload and recovery permissions.
// See https://docs.aws.amazon.com/AmazonS3/latest/userguide/using-with-s3-policy-actions.html
// for the S3 operation-to-permission mapping.
func TestEventStoreSchedulesBackupsToRetainedPrivateS3(t *testing.T) {
	children, _ := mustRunStore(t, exampleStoreArgs())
	bucket := children["example-store-backups"]
	require.Equal(t, "aws:s3/bucket:Bucket", bucket.Type, "the backup has a separate object store")
	require.True(t, bucket.RPC.GetProtect(), "removing or replacing the only archive bucket requires unprotecting it")
	require.True(t, bucket.RPC.GetRetainOnDelete(), "removing the unprotected bucket from the stack keeps its archives")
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
	policy := inputsOf(t, children, "example-store-instance-backups")["policy"].(string)
	const bucketArn = "arn:aws:s3:::example-event-archives"
	const archive = bucketArn + "/events/fixture.tar"
	const lock = archive + ".lock"
	type request struct{ operation, arn string }
	backupAndReadback := []request{
		{"HeadObject", archive},
		{"HeadObject", lock},
		{"PutObject", lock},
		{"GetObject", lock},
		{"PutObject", archive},
		{"DeleteObject", lock},
		{"GetObject", archive},
	}
	discoveryAndMultipart := []request{
		{"ListObjectsV2", bucketArn},
		{"CreateMultipartUpload", archive},
		{"UploadPart", archive},
		{"CompleteMultipartUpload", archive},
		{"ListParts", archive},
		{"AbortMultipartUpload", archive},
	}
	for _, req := range append(backupAndReadback, discoveryAndMultipart...) {
		action := req.operation
		switch req.operation {
		case "HeadObject":
			action = "GetObject"
		case "ListObjectsV2":
			action = "ListBucket"
		case "CreateMultipartUpload", "UploadPart", "CompleteMultipartUpload":
			action = "PutObject"
		case "ListParts":
			action = "ListMultipartUploadParts"
		}
		t.Run(req.operation+strings.TrimPrefix(req.arn, bucketArn), func(t *testing.T) {
			requireEventStoreGrant(t, policy, "s3:"+action, req.arn, true)
		})
	}
	for _, refused := range []struct{ action, arn string }{
		{"s3:ListBucket", bucketArn + "-other"},
		{"s3:PutObject", bucketArn + "/events-old/fixture.tar"},
		{"s3:GetObject", bucketArn + "-other/events/fixture.tar"},
		{"s3:DeleteObject", archive},
		{"s3:DeleteBucket", bucketArn},
	} {
		requireEventStoreGrant(t, policy, refused.action, refused.arn, false)
	}

	files, enabled := eventStoreHostFiles(t, children, "example-store")
	require.Contains(t, strings.Fields(enabled), "event-store-backup.timer")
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
	files, enabled := eventStoreHostFiles(t, children, "example-store")
	probe := files["/etc/event-store/check-liveness"]
	require.NotEmpty(t, probe, "the host update installs the executable invoked by the liveness services")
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
show)
  case "$2" in
    --property=ActiveEnterTimestamp) printf 'fixture start\n' ;;
    --property=InvocationID) printf 'service-invocation\n' ;;
    *) exit 94 ;;
  esac
  ;;
--no-block) printf '%s %s\n' "$2" "$3" >> "$PROBE_TRACE" ;;
*) exit 93 ;;
esac
`)
	write("date", `#!/bin/sh
case "$1" in
--date=*) printf '%s\n' "$STARTED_AT" ;;
+%s) printf '10000\n' ;;
*) exit 95 ;;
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
		require.Contains(t, strings.Fields(enabled), "event-store-liveness-"+name+".timer")
		require.Contains(t, files[prefix+name+".timer"], "OnUnitInactiveSec=")
		require.Contains(t, files[prefix+name+".service"], "TimeoutStartSec=")
		require.Contains(t, files[prefix+name+".service"], "/etc/event-store/check-liveness "+unit+" "+strconv.Itoa(port))
		for _, tc := range []struct {
			name, active, entered, ping, want string
		}{
			{"healthy", "0", "9000", "0", "http://127.0.0.1:" + strconv.Itoa(port) + "/ping\n"},
			{"stalled", "0", "9000", "28", "http://127.0.0.1:" + strconv.Itoa(port) + "/ping\ntry-restart " + unit + "\n"},
			{"starting", "0", "9910", "28", ""},
			{"operator stopped", "3", "9000", "28", ""},
		} {
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				trace := filepath.Join(t.TempDir(), "probe")
				require.NoError(t, os.WriteFile(trace, nil, 0600))
				cmd := exec.Command(script, unit, strconv.Itoa(port))
				cmd.Env = append(os.Environ(), "PATH="+bin+":/usr/bin:/bin", "PROBE_TRACE="+trace, "ACTIVE_STATUS="+tc.active,
					"STARTED_AT="+tc.entered, "PING_STATUS="+tc.ping)
				out, err := cmd.CombinedOutput()
				require.NoError(t, err, "%s", out)
				got, err := os.ReadFile(trace)
				require.NoError(t, err)
				require.Equal(t, tc.want, string(got))
			})
		}
	}
}

func TestEventStoreSystemdKeepsTheKeeperQuorumGate(t *testing.T) {
	args := replicatedStoreArgs()
	children, _, err := runStoreOn(t, zonedStoreMocks(), args)
	require.NoError(t, err)
	files, _ := eventStoreHostFiles(t, children, "example-store")
	unit := files["/etc/systemd/system/clickhouse.service"]
	var gate []string
	for _, line := range strings.Split(unit, "\n") {
		if line == "" || strings.HasPrefix(line, "[") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		require.True(t, ok, "systemd would discard the line %q", line)
		require.Equal(t, strings.TrimSpace(key), key, "a shell line escaped into the unit: %q", line)
		if key == "ExecStartPre" && strings.Contains(value, "10.0.0.23") {
			gate = strings.Fields(value)
		}
	}
	require.Len(t, gate, 4, "systemd must run one program with three Keeper addresses")
	program := files[gate[0]]
	require.NotEmpty(t, program, "the program systemd runs must be installed on the host")
	bin := t.TempDir()
	script := filepath.Join(bin, "quorum")
	require.NoError(t, os.WriteFile(script, []byte(program), 0700))
	require.NoError(t, os.WriteFile(filepath.Join(bin, "timeout"), []byte(`#!/bin/sh
printf '%s\n' "$6" >> "$QUORUM_TRACE"
case "$6" in
10.0.0.23) exit 1 ;;
10.0.0.24) exit "$QUORUM_STATUS" ;;
10.0.0.25) exit 1 ;;
*) exit 91 ;;
esac
`), 0700))
	require.NoError(t, os.WriteFile(filepath.Join(bin, "sleep"), []byte("#!/bin/sh\nkill -TERM \"$PPID\"\n"), 0700))
	for _, tc := range []struct {
		name, status, probes string
	}{
		{"no quorum", "1", "10.0.0.23\n10.0.0.24\n10.0.0.25\n"},
		{"second member in quorum", "0", "10.0.0.23\n10.0.0.24\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			trace := filepath.Join(t.TempDir(), "probed-hosts")
			cmd := exec.Command(script, gate[1:]...)
			cmd.Env = append(os.Environ(), "PATH="+bin+":/usr/bin:/bin", "QUORUM_STATUS="+tc.status, "QUORUM_TRACE="+trace)
			out, err := cmd.CombinedOutput()
			if tc.status == "1" {
				require.Error(t, err, "the quorum gate returned success without a member in quorum: %s", out)
			} else {
				require.NoError(t, err, "%s", out)
			}
			got, err := os.ReadFile(trace)
			require.NoError(t, err, "the quorum gate must probe its Keeper members")
			require.Equal(t, tc.probes, string(got))
		})
	}
}

func TestEventStoreRetriesKeeperFirstInstallWithoutQuorum(t *testing.T) {
	args := replicatedStoreArgs()
	children, _, err := runStoreOn(t, zonedStoreMocks(), args)
	require.NoError(t, err)
	root, run := eventStoreShell(t, eventStoreCommand(t, children, "example-store-keeper-1"))
	require.Error(t, run("FAIL_START=event-store-keeper.service"))
	_, err = os.Stat(filepath.Join(root, "etc/event-store/applied-config"))
	require.ErrorIs(t, err, os.ErrNotExist)
	runUnit := filepath.Join(root, "etc/systemd/system/event-store-keeper.service")
	require.NoError(t, os.WriteFile(runUnit, []byte("[Service]\n"), 0644),
		"simulate a pre-existing unit file with no applied revision")
	require.NoError(t, run(), "the next member cannot start until this association succeeds")
	require.FileExists(t, filepath.Join(root, "etc/event-store/applied-config"))
}

func TestEventStoreFailedApplyRestoresRuntime(t *testing.T) {
	children, _ := mustRunStore(t, exampleStoreArgs())
	root, run := eventStoreShell(t, eventStoreCommand(t, children, "example-store"))
	const old = "[Service]\n# existing unit\n"
	systemDir := filepath.Join(root, "etc/systemd/system")
	active := []string{"event-store-data.service", "clickhouse.service", "event-store-access-sync.service",
		"event-store-reader.service", "event-store-liveness-clickhouse.timer"}
	for _, unit := range active {
		require.NoError(t, os.WriteFile(filepath.Join(systemDir, unit), []byte(old), 0644))
		require.NoError(t, os.WriteFile(filepath.Join(root, unit+".active"), nil, 0600))
	}
	const stopped = "event-store-backup.timer"
	require.NoError(t, os.WriteFile(filepath.Join(systemDir, stopped), []byte(old), 0644))
	revision := filepath.Join(root, "etc/event-store/applied-config")
	require.NoError(t, os.WriteFile(revision, []byte("old revision\n"), 0644))

	require.Error(t, run("FAIL_STAGE=1"))
	require.NoFileExists(t, filepath.Join(root, "stopped-units"), "staging errors must leave the running services untouched")

	require.Error(t, run("FAIL_PROBE=1"))
	for _, unit := range active {
		require.FileExists(t, filepath.Join(root, unit+".active"))
		contents, err := os.ReadFile(filepath.Join(systemDir, unit))
		require.NoError(t, err)
		require.Equal(t, old, string(contents), unit)
	}
	require.NoFileExists(t, filepath.Join(root, stopped+".active"))
	require.NoFileExists(t, filepath.Join(systemDir, "event-store-liveness-event-store-reader.timer"))
	contents, err := os.ReadFile(revision)
	require.NoError(t, err)
	require.Equal(t, "old revision\n", string(contents))
	require.NoError(t, run(), "a completed rollback must allow the association to retry")
}

func TestEventStoreApplySignsInToNATSBeforeItStopsTheReader(t *testing.T) {
	children, _, err := runStoreOn(t, zonedStoreMocks(), replicatedStoreArgs())
	require.NoError(t, err)
	for host, role := range map[string]string{"example-store": storeRoleArn, "example-store-replica": storeReplicaRoleArn} {
		files, _ := eventStoreHostFiles(t, children, host)
		require.Equal(t, "#!/bin/sh\nexec 'docker' 'run' '--rm' '--network' 'host' '-e' 'AWS_REGION=example-region-1' "+
			"'--entrypoint' '/usr/local/bin/envoy-infra' 'example.registry/envoy@sha256:"+strings.Repeat("5", 64)+"' "+
			"'aws-role-token' '--sign-in' '--audience' '"+storeNatsAudience+"' '--role' '"+role+"' "+
			"'--nats' 'nats://example-bus.example-namespace.internal.example:4222' '--nats-user' 'clickhouse' </dev/null\n",
			files["/etc/event-store/nats-sign-in"], "each host signs in as clickhouse with its own role")
	}

	root, run := eventStoreShell(t, eventStoreCommand(t, children, "example-store"))
	systemDir := filepath.Join(root, "etc/systemd/system")
	const old = "[Service]\n# the reader that signs in with a seed\n"
	for _, unit := range []string{"event-store-data.service", "clickhouse.service", "event-store-reader.service", "event-store-nats-token.service"} {
		require.NoError(t, os.WriteFile(filepath.Join(systemDir, unit), []byte(old), 0644))
		require.NoError(t, os.WriteFile(filepath.Join(root, unit+".active"), nil, 0600))
	}
	signIns := func() int {
		trace, err := os.ReadFile(filepath.Join(root, "sign-ins"))
		if errors.Is(err, os.ErrNotExist) {
			return 0
		}
		require.NoError(t, err)
		return strings.Count(string(trace), "\n")
	}
	stops := func() int {
		trace, err := os.ReadFile(filepath.Join(root, "stopped-units"))
		if errors.Is(err, os.ErrNotExist) {
			return 0
		}
		require.NoError(t, err)
		return strings.Count(string(trace), "\n")
	}
	token := filepath.Join(root, "run/event-store/nats-token/token")
	require.NoError(t, os.MkdirAll(filepath.Dir(token), 0700))
	require.NoError(t, os.WriteFile(token, []byte("fixture-earlier-audience-token"), 0600))
	later := time.Now().Add(time.Hour)
	require.NoError(t, os.Chtimes(token, later, later))

	err = run("FAIL_SIGN_IN=1")
	var failed *exec.ExitError
	require.ErrorAs(t, err, &failed)
	require.Equal(t, 1, failed.ExitCode())
	require.ErrorContains(t, err, "the reader could not sign in to NATS with this host's role in 40 tries, so the apply stopped nothing and changed no file")
	require.ErrorContains(t, err, "A reader that still signs in with a seed keeps its connection, but it cannot start again under this role")
	require.Equal(t, 40, signIns())
	require.Zero(t, stops(), "a refused sign-in stops nothing")
	require.FileExists(t, filepath.Join(root, "event-store-reader.service.active"), "the seed reader keeps running")
	contents, err := os.ReadFile(filepath.Join(systemDir, "event-store-reader.service"))
	require.NoError(t, err)
	require.Equal(t, old, string(contents))
	require.NoFileExists(t, filepath.Join(root, "etc/event-store/nats-sign-in"))
	require.NoFileExists(t, filepath.Join(root, "etc/event-store/applied-config"))
	require.FileExists(t, token, "a refused apply leaves the token file as it was")
	staged, err := filepath.Glob(filepath.Join(root, "etc/event-store/.apply.*"))
	require.NoError(t, err)
	require.Empty(t, staged, "a refused apply leaves no transaction behind")

	require.NoError(t, run(), "control: the same apply goes on once NATS admits the token")
	require.Equal(t, 41, signIns())
	require.NotZero(t, stops())
	require.FileExists(t, filepath.Join(root, "etc/event-store/nats-sign-in"))
	require.NoFileExists(t, token, "the reader starts with a token minted after the check, not one the token service wrote before the apply")
	atStop, err := os.ReadFile(filepath.Join(root, "token-at-writer-stop"))
	require.NoError(t, err, "the apply stops the token service")
	require.Equal(t, "present\n", string(atStop), "the apply deletes the token only once it has stopped the token service, which could write it again")

	require.NoError(t, os.Remove(filepath.Join(root, "etc/event-store/applied-config")))
	stopped := stops()
	err = run("FAIL_SIGN_IN=1")
	require.ErrorContains(t, err, "the reader could not sign in to NATS", "every apply restarts the reader, so every apply checks its sign-in, also one that keeps nats-sign-in as installed")
	require.Equal(t, 81, signIns())
	require.Equal(t, stopped, stops(), "the refused apply stops nothing")
}

func TestEventStoreRetriesAfterARollbackThatCannotStartTheSeedReader(t *testing.T) {
	children, _ := mustRunStore(t, exampleStoreArgs())
	root, run := eventStoreShell(t, eventStoreCommand(t, children, "example-store"))
	systemDir := filepath.Join(root, "etc/systemd/system")
	const old = "[Service]\n# the reader that signs in with a seed\n"
	for _, unit := range []string{"event-store-data.service", "clickhouse.service", "event-store-reader.service"} {
		require.NoError(t, os.WriteFile(filepath.Join(systemDir, unit), []byte(old), 0644))
		require.NoError(t, os.WriteFile(filepath.Join(root, unit+".active"), nil, 0600))
	}

	err := run("FAIL_PROBE=1", "FAIL_START=event-store-reader.service")
	var failed *exec.ExitError
	require.ErrorAs(t, err, &failed)
	require.Equal(t, 1, failed.ExitCode(), "the apply fails for ClickHouse")
	require.ErrorContains(t, err, "did not become ready after applying event-store configuration")
	require.ErrorContains(t, err, "Event-store rollback restored the earlier files, but not every unit that ran before started again:")
	require.NotContains(t, err.Error(), "rollback files remain")
	contents, err := os.ReadFile(filepath.Join(systemDir, "event-store-reader.service"))
	require.NoError(t, err)
	require.Equal(t, old, string(contents), "the rollback restores the seed reader's files")
	require.NoFileExists(t, filepath.Join(root, "event-store-reader.service.active"), "the seed reader cannot start under the new role")
	staged, err := filepath.Glob(filepath.Join(root, "etc/event-store/.apply.*"))
	require.NoError(t, err)
	require.Empty(t, staged, "restored files leave no transaction that would refuse the next apply")

	require.NoError(t, run(), "the next apply goes on from the restored files once ClickHouse is ready")
	require.FileExists(t, filepath.Join(root, "etc/event-store/applied-config"))
	require.FileExists(t, filepath.Join(root, "event-store-reader.service.active"))
}

func TestEventStoreMovesAHostToANewRoleThroughANewInstanceProfile(t *testing.T) {
	children, _, err := runStoreOn(t, zonedStoreMocks(), replicatedStoreArgs())
	require.NoError(t, err)
	for _, host := range []string{"example-store", "example-store-replica"} {
		profile := children[host+"-instance-profile"]
		require.Contains(t, profile.RPC.GetReplaceOnChanges(), "role",
			"a new role takes a new profile, and EC2 replaces the instance's profile association, which brings the role's credentials at once")
		require.False(t, profile.RPC.GetDeleteBeforeReplace(), "the instance keeps its profile until the new one is associated")
		require.NotContains(t, inputsOf(t, children, host+"-instance-profile"), "name", "the new profile takes a new name beside the old one")
	}
}

func TestEventStoreInterruptedApplyPreservesRollbackFiles(t *testing.T) {
	children, _ := mustRunStore(t, exampleStoreArgs())
	command := eventStoreCommand(t, children, "example-store")
	for _, tc := range []struct {
		name, interrupt string
		restored        bool
	}{
		{name: "starting new configuration", interrupt: "KILL_START=event-store-data.service"},
		{name: "restoring prior configuration", interrupt: "KILL_ROLLBACK=1", restored: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, run := eventStoreShell(t, command)
			const old = "[Service]\n# prior ClickHouse unit\n"
			unit := filepath.Join(root, "etc/systemd/system/clickhouse.service")
			require.NoError(t, os.WriteFile(unit, []byte(old), 0644))
			require.NoError(t, os.WriteFile(filepath.Join(root, "clickhouse.service.active"), nil, 0600))
			revision := filepath.Join(root, "etc/event-store/applied-config")
			require.NoError(t, os.WriteFile(revision, []byte("prior revision\n"), 0644))

			var interrupted *exec.ExitError
			require.ErrorAs(t, run(tc.interrupt, "FAIL_START_ONCE=clickhouse.service"), &interrupted)
			require.Equal(t, syscall.SIGKILL, interrupted.Sys().(syscall.WaitStatus).Signal())
			require.NoFileExists(t, filepath.Join(root, "clickhouse.service.active"))
			staged, err := os.ReadFile(unit)
			require.NoError(t, err)
			if tc.restored {
				require.Equal(t, old, string(staged), "the kill must land after the original unit is restored")
			} else {
				require.NotEqual(t, old, string(staged), "the kill must land after installing the new unit")
			}
			manifests, err := filepath.Glob(filepath.Join(root, "etc/event-store/.apply.*/files"))
			require.NoError(t, err)
			require.Len(t, manifests, 1)
			manifest, err := os.ReadFile(manifests[0])
			require.NoError(t, err)
			for _, entry := range strings.Split(string(manifest), "\n") {
				path, pending, _ := strings.Cut(entry, " ")
				if path == unit {
					original, err := os.ReadFile(filepath.Join(pending, "old"))
					require.NoError(t, err, "the manifest must retain the prior ClickHouse unit")
					require.Equal(t, old, string(original))
				}
			}
			require.Contains(t, string(manifest), unit+" ")
			stops := filepath.Join(root, "stopped-units")
			before, err := os.ReadFile(stops)
			require.NoError(t, err)

			require.ErrorContains(t, run(), manifests[0], "a second apply must point to the interrupted run's manifest")
			after, err := os.ReadFile(stops)
			require.NoError(t, err)
			require.Equal(t, before, after, "the second apply must leave the units untouched")
			after, err = os.ReadFile(manifests[0])
			require.NoError(t, err)
			require.Equal(t, manifest, after)
			after, err = os.ReadFile(revision)
			require.NoError(t, err)
			require.Equal(t, "prior revision\n", string(after))
		})
	}
}

func TestEventStoreRollbackResumesTheBackupTimer(t *testing.T) {
	children, _ := mustRunStore(t, exampleStoreArgs())
	root, run := eventStoreShell(t, eventStoreCommand(t, children, "example-store"))
	const service, timer = "event-store-backup.service", "event-store-backup.timer"
	for _, unit := range []string{service, timer} {
		require.NoError(t, os.WriteFile(filepath.Join(root, "etc/systemd/system", unit), []byte("[Unit]\n"), 0644))
	}
	require.NoError(t, os.WriteFile(filepath.Join(root, service+".activating"), nil, 0600))
	require.NoError(t, os.WriteFile(filepath.Join(root, timer+".active"), nil, 0600))
	var failed *exec.ExitError
	require.ErrorAs(t, run("FAIL_START_ONCE=clickhouse.service"), &failed)
	require.Equal(t, 42, failed.ExitCode(), "the new ClickHouse unit failed to start")

	stops, err := os.ReadFile(filepath.Join(root, "stopped-units"))
	require.NoError(t, err)
	require.Contains(t, strings.Fields(string(stops)), service)
	starts, err := os.ReadFile(filepath.Join(root, "started-units"))
	require.NoError(t, err)
	require.NotContains(t, strings.Fields(string(starts)), service, "rollback must not launch a new full backup")
	require.FileExists(t, filepath.Join(root, timer+".active"), "the restored timer schedules the next backup")
	require.NoFileExists(t, filepath.Join(root, service+".activating"))
	require.NoFileExists(t, filepath.Join(root, service+".active"))
}

func TestEventStoreRetriesHostPackageInstallation(t *testing.T) {
	children, _ := mustRunStore(t, exampleStoreArgs())
	command := eventStoreCommand(t, children, "example-store")
	const install = "install -y docker diffutils e2fsprogs\n"
	const pause = "sleep 60\n"
	for _, tc := range []struct {
		name, failures, trace string
		exitCode              int
	}{
		{"transient failure", "1", install + pause + install, 0},
		{"attempts exhausted", "5", strings.Repeat(install+pause, 4) + install, 23},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, run := eventStoreShell(t, command)
			err := run("PACKAGE_INSTALL_FAILURES=" + tc.failures)
			got, readErr := os.ReadFile(filepath.Join(root, "package-install"))
			require.NoError(t, readErr)
			require.Equal(t, tc.trace, string(got), "host apply: %v", err)
			revision := filepath.Join(root, "etc/event-store/applied-config")
			if tc.exitCode == 0 {
				require.NoError(t, err)
				require.FileExists(t, revision)
				return
			}
			var failed *exec.ExitError
			require.ErrorAs(t, err, &failed)
			require.Equal(t, tc.exitCode, failed.ExitCode())
			require.NoFileExists(t, revision)
			require.NoFileExists(t, filepath.Join(root, "stopped-units"))
		})
	}
}

func eventStoreShell(t *testing.T, script string) (string, func(...string) error) {
	t.Helper()
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	systemDir := filepath.Join(root, "etc/systemd/system")
	hostDir := filepath.Join(root, "etc/event-store")
	lockDir := filepath.Join(root, "run/lock")
	for _, dir := range []string{bin, systemDir, hostDir, lockDir} {
		require.NoError(t, os.MkdirAll(dir, 0700))
	}
	script = strings.NewReplacer("/etc/systemd/system", systemDir, "/etc/event-store", hostDir, "/run/lock", lockDir,
		"/run/event-store", filepath.Join(root, "run/event-store")).Replace(script)
	script = `#!/bin/sh
command() {
  if [ "$*" = "-v docker" ] && [ -n "${PACKAGE_INSTALL_FAILURES:-}" ] && [ ! -e "$FIXTURE/packages-installed" ]; then
    return 1
  fi
  (unset -f command; command "$@")
}
sleep() {
  if [ -n "${PACKAGE_INSTALL_FAILURES:-}" ]; then printf 'sleep %s\n' "$*" >> "$FIXTURE/package-install"; fi
}
curl() { return "${FAIL_PROBE:-0}"; }
` + strings.TrimPrefix(script, "#!/bin/sh\n")
	for name, contents := range map[string]string{
		"apply": script,
		"docker": `#!/bin/sh
case " $* " in
*" --sign-in "*) printf '%s\n' "$*" >> "$FIXTURE/sign-ins"; exit "${FAIL_SIGN_IN:-0}" ;;
esac
`,
		"timeout": "#!/bin/sh\nexit 1\n",
		"cp":      "#!/bin/sh\n[ \"${FAIL_STAGE:-0}\" = 0 ] || exit 43\nexec /usr/bin/cp \"$@\"\n",
		"dnf": `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "$FIXTURE/package-install"
attempts=$(grep -c '^install ' "$FIXTURE/package-install")
if [ "$attempts" -le "$PACKAGE_INSTALL_FAILURES" ]; then exit 23; fi
touch "$FIXTURE/packages-installed"
`,
		"systemctl": `#!/bin/sh
set -eu
operation=$1; shift
case "$operation" in
  daemon-reload)
    if [ "${KILL_ROLLBACK:-0}" = 1 ] && [ -f "$FIXTURE/reloaded" ]; then kill -KILL 0; fi
    touch "$FIXTURE/reloaded"
    exit 0 ;;
  enable|disable) exit 0 ;;
  is-enabled) printf 'disabled\n'; exit 1 ;;
  show)
    case "$1" in
      --property=LoadState)
        if [ -f "$SYSTEM_DIR/$3" ]; then printf 'loaded\n'; else printf 'not-found\n'; fi ;;
      --property=ActiveState)
        if [ -f "$FIXTURE/$3.active" ]; then printf 'active\n'
        elif [ -f "$FIXTURE/$3.activating" ]; then printf 'activating\n'
        else printf 'inactive\n'; fi ;;
      *) exit 94 ;;
    esac
    exit 0 ;;
  is-active) shift; test -f "$FIXTURE/$1.active"; exit ;;
esac
for unit do
  case "$operation" in
    start|restart)
      printf '%s\n' "$unit" >> "$FIXTURE/started-units"
      if [ "$unit" = "${KILL_START:-}" ]; then kill -KILL 0; fi
      [ "$unit" != "${FAIL_START:-}" ] || exit 42
      if [ "$unit" = "${FAIL_START_ONCE:-}" ] && [ ! -f "$FIXTURE/start-failed" ]; then
        : > "$FIXTURE/start-failed"
        exit 42
      fi
      test -f "$SYSTEM_DIR/$unit"
      touch "$FIXTURE/$unit.active" ;;
    stop)
      printf '%s\n' "$unit" >> "$FIXTURE/stopped-units"
      if [ "$unit" = event-store-nats-token.service ]; then
        if [ -e "$FIXTURE/run/event-store/nats-token/token" ]; then echo present; else echo absent; fi >> "$FIXTURE/token-at-writer-stop"
      fi
      rm -f "$FIXTURE/$unit.active" "$FIXTURE/$unit.activating" ;;
    *) exit 91 ;;
  esac
done
`,
	} {
		require.NoError(t, os.WriteFile(filepath.Join(bin, name), []byte(contents), 0700))
	}
	run := func(env ...string) error {
		cmd := exec.Command(filepath.Join(bin, "apply"))
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Env = append(append(os.Environ(), "FIXTURE="+root, "SYSTEM_DIR="+systemDir, "PATH="+bin+":/usr/sbin:/usr/bin:/bin"), env...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("host apply: %s: %w", out, err)
		}
		return nil
	}
	return root, run
}

func TestEventStorePlacesItsReplicaAndKeeperInThreeZones(t *testing.T) {
	m := zonedStoreMocks()
	args := inputs(t, exampleStoreArgs(), fromUpstream)
	args["replicaSubnetIds"] = property.New([]property.Value{fromUpstream("example-subnet-b"), fromUpstream("example-subnet-c")})
	args["replicaInstanceRoleArn"] = fromUpstream(storeReplicaRoleArn)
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
		require.NotEmpty(t, inputsOf(t, children, name+"-instance")["iamInstanceProfile"])
		files, enabled := eventStoreHostFiles(t, children, name)
		require.Contains(t, strings.Fields(enabled), "event-store-keeper.service")
		require.Contains(t, files["/etc/systemd/system/event-store-keeper.service"], "KEEPER_SERVER_ID="+strconv.Itoa(index+1))
		require.Contains(t, files["/etc/event-store/keeper.xml"], "<hostname>10.0.0.23</hostname>")
		require.Contains(t, files["/etc/event-store/keeper.xml"], "<hostname>10.0.0.24</hostname>")
		require.Contains(t, files["/etc/event-store/keeper.xml"], "<hostname>10.0.0.25</hostname>")
	}
	files, enabled := eventStoreHostFiles(t, children, "example-store-replica")
	require.Contains(t, files["/etc/systemd/system/clickhouse.service"], "CLICKHOUSE_INTERSERVER_HOST=10.0.0.22")
	require.Contains(t, files["/etc/event-store/config.d/legion.xml"], "<zookeeper>")
	require.NotContains(t, files["/etc/event-store/config.d/legion.xml"], "<keeper_server>")
	require.NotContains(t, strings.Fields(enabled), "event-store-reader.service")
	require.NotContains(t, strings.Fields(enabled), "event-store-backup.timer")
}

func TestEventStoreStandbyCanReadButCannotOverwriteBackups(t *testing.T) {
	args := replicatedStoreArgs()
	children, _, err := runStoreOn(t, zonedStoreMocks(), args)
	require.NoError(t, err)
	primary := inputsOf(t, children, "example-store-instance")["iamInstanceProfile"]
	replica := inputsOf(t, children, "example-store-replica-instance")["iamInstanceProfile"]
	require.NotEqual(t, primary, replica, "a standby with the primary's profile can overwrite its backups")
	role := inputsOf(t, children, "example-store-replica-instance-profile")["role"]
	const archive = "arn:aws:s3:::example-event-archives/events/fixture.tar"
	var readArchive bool
	for _, resource := range children {
		if resource.Type != rolePolicyType || resource.Inputs["role"].StringValue() != role {
			continue
		}
		policy := resource.Inputs["policy"].StringValue()
		allowed := eventStorePolicyAllows(t, policy, "s3:GetObject", archive, "")
		readArchive = readArchive || allowed
		requireEventStoreGrant(t, policy, "s3:PutObject", archive, false)
		requireEventStoreGrant(t, policy, "s3:DeleteObject", archive+".lock", false)
	}
	require.True(t, readArchive, "a standby can read the primary's archive for recovery")

	type statement struct {
		Sid, Effect string
		Principal   any
		Action      json.RawMessage
		Resource    []string
		Condition   map[string]map[string]string
	}
	statements := func(t *testing.T, children map[string]pulumitest.Registration) []statement {
		t.Helper()
		var document struct{ Statement []statement }
		require.NoError(t, json.Unmarshal([]byte(inputsOf(t, children, "example-store-backups-policy")["policy"].(string)), &document))
		return document.Statement
	}
	all := statements(t, children)
	denial := slices.IndexFunc(all, func(s statement) bool { return s.Sid == "DenyTheCopyAnyWrite" })
	require.NotEqual(t, -1, denial, "the bucket refuses the copy's role any write, also one that a policy of its own would allow")
	deny := all[denial]
	require.Equal(t, "Deny", deny.Effect)
	require.Equal(t, "*", deny.Principal)
	require.Equal(t, map[string]map[string]string{"ArnEquals": {"aws:PrincipalArn": storeReplicaRoleArn}}, deny.Condition)
	var actions []string
	require.NoError(t, json.Unmarshal(deny.Action, &actions))
	for _, action := range []string{"s3:Put*", "s3:Delete*", "s3:Replicate*", "s3:RestoreObject", "s3:AbortMultipartUpload", "s3:BypassGovernanceRetention"} {
		require.Contains(t, actions, action)
	}
	require.Len(t, deny.Resource, 2)
	require.True(t, strings.HasSuffix(deny.Resource[1], "/*"), "the denial covers every object: %v", deny.Resource)

	onlyTransport := func(t *testing.T, children map[string]pulumitest.Registration) {
		t.Helper()
		only := statements(t, children)
		require.Len(t, only, 1, "the policy keeps its one statement, so a store that runs no copy keeps the policy it had")
		require.Equal(t, "DenyInsecureTransport", only[0].Sid)
	}
	t.Run("a store without a copy", func(t *testing.T) {
		children, _ := mustRunStore(t, exampleStoreArgs())
		onlyTransport(t, children)
	})
	t.Run("a recovering store that runs no copy", func(t *testing.T) {
		args := replicatedStoreArgs()
		args.ReplicaCount = pulumi.IntRef(1)
		children, _, err := runStoreOn(t, zonedStoreMocks(), args)
		require.NoError(t, err)
		onlyTransport(t, children)
	})
}

func TestEventStoreChangesRuntimeOnTheSameHost(t *testing.T) {
	args := exampleStoreArgs()
	before, _ := mustRunStore(t, args)
	args.Image = "example.registry/clickhouse-next@sha256:" + strings.Repeat("3", 64)
	args.ReaderImage = "example.registry/reader-next@sha256:" + strings.Repeat("4", 64)
	m := newStoreMocks()
	computed := m.Computed
	m.Computed = func(args pulumi.MockResourceArgs) (string, resource.PropertyMap) {
		if args.TypeToken == "aws:ssm/document:Document" {
			return "", resource.PropertyMap{"latestVersion": resource.NewProperty("23")}
		}
		return computed(args)
	}
	after, _, err := runStoreOn(t, m, args)
	require.NoError(t, err)
	for _, name := range []string{"example-store-instance", "example-store-data", "example-store-eni", "example-store-data-attachment"} {
		require.Equal(t, inputsOf(t, before, name), inputsOf(t, after, name), name)
	}
	require.Contains(t, after["example-store-instance"].RPC.GetIgnoreChanges(), "userDataBase64",
		"the first upgrade inherits the instance's previously applied launch data")
	association := inputsOf(t, after, "example-store-config-apply")
	require.Equal(t, []any{map[string]any{"key": "InstanceIds", "values": []any{"example-store-instance-id"}}}, association["targets"])
	require.Equal(t, "7", inputsOf(t, before, "example-store-config-apply")["documentVersion"])
	require.Equal(t, "23", association["documentVersion"], "the association must follow the newly published version")
	require.Contains(t, after["example-store-config-apply"].RPC.GetReplaceOnChanges(), "documentVersion")
	require.NotEmpty(t, association["waitForSuccessTimeoutSeconds"])
	require.NotEqual(t, inputsOf(t, before, "example-store-config")["content"], inputsOf(t, after, "example-store-config")["content"])
	files, _ := eventStoreHostFiles(t, after, "example-store")
	require.Contains(t, files["/etc/systemd/system/clickhouse.service"], args.Image)
	require.Contains(t, files["/etc/systemd/system/event-store-reader.service"], args.ReaderImage)
	require.Contains(t, strings.Join(after["example-store-config-apply"].RPC.GetDependencies(), " "), "::example-store-data-attachment")
}

func TestEventStorePreservesPlacementWhenReplicaSubnetsAreReordered(t *testing.T) {
	args := replicatedStoreArgs()
	before, _, err := runStoreOn(t, zonedStoreMocks(), args)
	require.NoError(t, err)
	args.ReplicaSubnetIds[0], args.ReplicaSubnetIds[1] = args.ReplicaSubnetIds[1], args.ReplicaSubnetIds[0]
	after, _, err := runStoreOn(t, zonedStoreMocks(), args)
	require.NoError(t, err)
	for _, name := range []string{"example-store-replica", "example-store-keeper-1", "example-store-keeper-2", "example-store-keeper-3"} {
		for _, suffix := range []string{"-eni", "-data", "-instance", "-data-attachment", "-config", "-config-apply"} {
			require.Equal(t, inputsOf(t, before, name+suffix), inputsOf(t, after, name+suffix), name+suffix)
		}
	}
}

func TestEventStoreAddsTheCopyAfterRecoveryWithoutChangingThePrimary(t *testing.T) {
	args := replicatedStoreArgs()
	args.ReplicaCount = pulumi.IntRef(1)
	args.ReplicaInstanceRoleArn = nil
	recovering, _, err := runStoreOn(t, zonedStoreMocks(), args)
	require.NoError(t, err, "the recovering store runs no copy and needs no role for it")
	require.NotContains(t, recovering, "example-store-replica-instance")
	require.Contains(t, recovering, "example-store-keeper-3-instance")
	files, _ := eventStoreHostFiles(t, recovering, "example-store")
	for _, service := range []string{"event-store-reader.service", "event-store-backup.service"} {
		require.Contains(t, files["/etc/systemd/system/"+service], "/var/lib/event-store/clickhouse/.ensemble-recovered")
	}

	args.ReplicaCount = pulumi.IntRef(2)
	_, _, err = runStoreOn(t, zonedStoreMocks(), args)
	requireInputError(t, err, "replicaInstanceRoleArn")
	require.ErrorContains(t, err, "list it in BROKER_NATS_SERVICES as a second clickhouse/-/*=<role ARN> entry",
		"the copy's step needs its own role, as the replication runbook says")
	args.ReplicaInstanceRoleArn = pulumi.String(storeReplicaRoleArn)
	replicated, _, err := runStoreOn(t, zonedStoreMocks(), args)
	require.NoError(t, err)
	require.Contains(t, replicated, "example-store-replica-instance")
	for _, name := range []string{"example-store-instance", "example-store-data", "example-store-eni", "example-store-data-attachment", "example-store-config", "example-store-config-apply"} {
		require.Equal(t, inputsOf(t, recovering, name), inputsOf(t, replicated, name), name)
	}
}

func TestEventStoreRefusesReplicaSubnetsInOneZone(t *testing.T) {
	args := replicatedStoreArgs()
	args.ReplicaSubnetIds[1] = pulumi.String("other-subnet-b")
	_, _, err := runStoreOn(t, zonedStoreMocks(), args)
	require.Error(t, err)
	args.ReplicaSubnetIds[1] = pulumi.String("example-subnet-c")
	children, _, err := runStoreOn(t, zonedStoreMocks(), args)
	require.NoError(t, err)
	require.Contains(t, children, "example-store-replica-instance")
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
