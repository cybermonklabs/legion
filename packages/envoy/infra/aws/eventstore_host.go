package aws

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/infra/eventstore"
)

const (
	eventStoreDataMount     = "/var/lib/event-store"
	eventStoreDataDir       = eventStoreDataMount + "/clickhouse"
	eventStoreHostDir       = "/etc/event-store"
	eventStoreConfigDir     = eventStoreHostDir + "/config.d"
	eventStoreUsersDir      = eventStoreHostDir + "/users.d"
	eventStoreScriptsDir    = eventStoreHostDir + "/scripts"
	eventStoreReaderDir     = eventStoreHostDir + "/reader"
	eventStoreReaderEnv     = eventStoreHostDir + "/reader.env"
	eventStoreMountData     = eventStoreHostDir + "/mount-data"
	eventStoreFetch         = eventStoreHostDir + "/fetch-reader-secrets"
	eventStoreRunDir        = "/run/event-store"
	eventStoreSecretEnv     = eventStoreRunDir + "/reader.env"
	eventStoreSeedFile      = eventStoreRunDir + "/nats-seed"
	eventStoreSeedMount     = "/run/secrets/nats-seed"
	eventStoreDockerNetwork = "event-store"
	eventStoreNVMePrefix    = "/dev/disk/by-id/nvme-Amazon_Elastic_Block_Store_"

	eventStoreDataService   = "event-store-data.service"
	eventStoreServerService = "clickhouse.service"
	eventStoreSyncService   = "event-store-access-sync.service"
	eventStoreReaderService = "event-store-reader.service"
	eventStoreServer        = "clickhouse"
	eventStoreSync          = "event-store-access-sync"
	eventStoreReader        = "event-store-reader"
	eventStoreLiveness      = eventStoreHostDir + "/check-liveness"
	eventStoreBackupService = "event-store-backup.service"
	eventStoreBackupTimer   = "event-store-backup.timer"
	eventStoreBackupClient  = "backup-client.xml"
)

type eventStoreHost struct {
	name                       string
	volumeID                   string
	diskSizeGb                 int
	image, readerImage         string
	readerEnv                  []eventstore.EnvVar
	seedSecret, passwordSecret string
	logGroup, region           string
	usersXML                   string
	address, backupURL         string
	keeperHosts                []string
	standby                    bool
}

type hostFile struct {
	Path        string
	Permissions string
	Content     string
}

const eventStoreBootstrap = `#cloud-config
runcmd:
  - systemctl enable --now amazon-ssm-agent.service
`

const maxUserData = 16384

const unitDirectory = "/etc/systemd/system/"

func eventStoreUserData(config string) (string, error) {
	var b bytes.Buffer
	w, err := gzip.NewWriterLevel(&b, gzip.BestCompression)
	if err != nil {
		return "", err
	}
	if _, err := w.Write([]byte(config)); err != nil {
		return "", err
	}
	if err := w.Close(); err != nil {
		return "", err
	}
	if b.Len() > maxUserData {
		return "", fmt.Errorf("the instance's gzipped user data is %d bytes, and EC2 takes at most %d", b.Len(), maxUserData)
	}
	return base64.StdEncoding.EncodeToString(b.Bytes()), nil
}

func (h eventStoreHost) commandDocument() (string, error) {
	config, accessSync := eventstore.ConfigXML(), eventstore.AccessSync()
	if len(h.keeperHosts) != 0 {
		config = eventstore.EnsembleConfigXML(h.keeperHosts)
	}
	if h.standby {
		accessSync = eventstore.AccessSyncJoining()
	}
	files := []hostFile{
		{Path: eventStoreConfigDir + "/" + eventstore.ConfigFile, Permissions: "0644", Content: config},
		{Path: eventStoreUsersDir + "/" + eventstore.UsersFile, Permissions: "0644", Content: h.usersXML},
		{Path: eventStoreScriptsDir + "/" + eventstore.AccessSyncFile, Permissions: "0755", Content: accessSync},
		{Path: eventStoreReaderDir + "/" + eventstore.ReaderConfigFile, Permissions: "0644", Content: eventstore.ReaderConfig()},
		{Path: eventStoreReaderEnv, Permissions: "0644", Content: envFile(h.readerEnv)},
		{Path: eventStoreMountData, Permissions: "0755", Content: mountDataScript},
		{Path: eventStoreFetch, Permissions: "0755", Content: fetchReaderSecretsScript},
		{Path: eventStoreLiveness, Permissions: "0755", Content: eventStoreLivenessScript},
		{Path: eventStoreConfigDir + "/" + eventstore.BackupFile, Permissions: "0644", Content: eventstore.BackupEndpointXML(h.backupURL,
			"<use_environment_credentials>true</use_environment_credentials>\n            <use_insecure_imds_request>false</use_insecure_imds_request>")},
		{Path: eventStoreHostDir + "/standalone-restore.xml", Permissions: "0644", Content: eventstore.ConfigXML()},
		{Path: eventStoreUsersDir + "/" + eventstore.BackupFile, Permissions: "0644", Content: eventstore.LocalBackupUsersXML(h.backupURL)},
		{Path: eventStoreScriptsDir + "/" + eventstore.BackupScriptFile, Permissions: "0755", Content: eventstore.LifecycleBackupScript()},
		{Path: eventStoreScriptsDir + "/" + eventStoreBackupClient, Permissions: "0644", Content: eventstore.BackupClientXML("")},
	}
	units := []unitFile{
		{eventStoreDataService, h.dataUnit()},
		{eventStoreServerService, h.serverUnit()},
		{eventStoreSyncService, h.syncUnit()},
		{eventStoreReaderService, h.readerUnit()},
		{eventStoreBackupService, h.backupUnit()},
		{eventStoreBackupTimer, eventStoreBackupTimerUnit()},
	}
	enabled := []string{eventStoreSyncService}
	stopped := []string{eventStoreBackupTimer, eventStoreBackupService, eventStoreReaderService, eventStoreSyncService, eventStoreServerService}
	if !h.standby {
		enabled = append(enabled, eventStoreReaderService, eventStoreBackupTimer)
	}
	for _, check := range []struct {
		container, service string
		port               int
	}{
		{eventStoreServer, eventStoreServerService, eventstore.HTTPPort},
		{eventStoreReader, eventStoreReaderService, eventstore.ReaderHTTPPort},
	} {
		name := "event-store-liveness-" + check.container
		units = append(units, livenessUnits(name, check.service, check.port)...)
		enabled = append(enabled, name+".timer")
		stopped = append([]string{name + ".timer", name + ".service"}, stopped...)
	}
	return renderEventStoreCommand(files, units, eventStoreServerService, enabled, stopped,
		[]string{h.image, h.readerImage}, "curl --noproxy '*' --fail --silent --max-time 5 http://127.0.0.1:"+strconv.Itoa(eventstore.HTTPPort)+"/ping >/dev/null")
}

func renderEventStoreCommand(files []hostFile, units []unitFile, service string, enabled, stopped, images []string,
	probe string,
) (string, error) {
	for _, u := range units {
		files = append(files, hostFile{Path: unitDirectory + u.name, Permissions: "0644", Content: u.text})
	}
	var apply strings.Builder
	fmt.Fprintln(&apply, `if ! command -v docker >/dev/null || ! command -v cmp >/dev/null || ! command -v resize2fs >/dev/null; then
  dnf install -y docker diffutils e2fsprogs
fi
systemctl enable --now docker.service`)
	for _, image := range images {
		word := eventStoreShellWord(image)
		fmt.Fprintf(&apply, "docker image inspect %s >/dev/null 2>&1 || docker pull %s\n", word, word)
	}
	apply.WriteString(`stage=$(mktemp -d)
trap 'rm -rf -- "$stage"' EXIT
put() {
  mkdir -p "$stage$(dirname "$1")"
  printf '%s' "$3" | base64 -d > "$stage$1"
  chmod "$2" "$stage$1"
}
`)
	var paths []string
	for _, file := range files {
		fmt.Fprintf(&apply, "put %s %s %s\n", file.Path, file.Permissions, base64.StdEncoding.EncodeToString([]byte(file.Content)))
		paths = append(paths, file.Path)
	}
	fmt.Fprintf(&apply, `previous=no
if [ -e %s ]; then previous=yes; fi
for unit in %s; do
  if [ "$(systemctl show --property=LoadState --value "$unit")" = loaded ]; then
    systemctl stop "$unit"
  fi
done
for path in %s; do
  mkdir -p "$(dirname "$path")"
  tmp=$(mktemp "$path.XXXXXX")
  cp -p "$stage$path" "$tmp"
  mv -f "$tmp" "$path"
done
systemctl daemon-reload
systemctl enable %s %s %s
systemctl restart %s
systemctl start %s
`, unitDirectory+service, strings.Join(stopped, " "), strings.Join(paths, " "), eventStoreDataService, service,
		strings.Join(enabled, " "), eventStoreDataService, service)
	fmt.Fprintf(&apply, `attempt=0
until %s; do
  attempt=$((attempt + 1))
  if [ "$attempt" -eq 120 ]; then
    echo "%s did not become ready after applying event-store configuration" >&2
    exit 1
  fi
  sleep 2
done
`, probe, service)
	if len(enabled) != 0 {
		fmt.Fprintln(&apply, "systemctl start "+strings.Join(enabled, " "))
	}
	revision := fmt.Sprintf("%x", sha256.Sum256([]byte(apply.String())))
	command := `#!/bin/sh
set -eu
umask 022
exec 9>/run/lock/event-store-config.lock
flock -w 600 9
installed=/etc/event-store/applied-config
` + "revision=" + revision + "\n" + `
if [ -f "$installed" ] && [ "$(cat "$installed")" = "$revision" ]; then exit 0; fi
` + apply.String() + `
printf '%s\n' "$revision" > "$installed.tmp"
mv -f "$installed.tmp" "$installed"
printf 'Applied event-store configuration %s\n' "$revision"
`
	document, err := json.Marshal(map[string]any{
		"schemaVersion": "2.2",
		"mainSteps": []any{map[string]any{
			"action": "aws:runShellScript",
			"name":   "applyEventStoreConfig",
			"inputs": map[string]any{"timeoutSeconds": "3300", "runCommand": []string{command}},
		}},
	})
	if len(document) > 65536 {
		return "", fmt.Errorf("event-store Systems Manager document is %d bytes and exceeds 64 KiB", len(document))
	}
	return string(document), err
}

func eventStoreShellWord(text string) string {
	return "'" + strings.ReplaceAll(text, "'", `'\''`) + "'"
}

func envFile(env []eventstore.EnvVar) string {
	var b strings.Builder
	for _, e := range env {
		b.WriteString(e.Name + "=" + e.Value + "\n")
	}
	return b.String()
}

type unitFile struct{ name, text string }

func systemdUnit(lines ...string) string {
	return strings.Join(lines, "\n") + "\n"
}

func (h eventStoreHost) dataUnit() string {
	return systemdUnit(
		"[Unit]",
		"Description=Mount the event store's data volume",
		"",
		"[Service]",
		"Type=oneshot",
		"RemainAfterExit=yes",
		"TimeoutStartSec=infinity",
		"ExecStart="+unitCommand(eventStoreMountData, eventStoreNVMePrefix+strings.ReplaceAll(h.volumeID, "-", ""),
			eventStoreDataMount, strconv.Itoa(h.diskSizeGb)),
		"Restart=on-failure",
		"RestartSec=30",
		"",
		"[Install]",
		"WantedBy=multi-user.target",
	)
}

func (h eventStoreHost) serverUnit() string {
	run := []string{"--network", "host",
		"--ulimit", "nofile=262144:262144",
		"-e", eventstore.ReplicaEnv + "=" + h.name,
		"-e", eventstore.SkipUserSetupEnv + "=1",
		"-v", eventStoreDataDir + ":" + eventstore.DataDir,
		"-v", eventStoreConfigDir + ":" + eventstore.ConfigDir + ":ro",
		"-v", eventStoreUsersDir + ":" + eventstore.UsersDir + ":ro",
		"-v", eventStoreScriptsDir + ":" + eventstore.ScriptsDir + ":ro"}
	start := []string{"ExecStartPre=/usr/bin/mountpoint -q " + eventStoreDataMount}
	if len(h.keeperHosts) != 0 {
		run = append(run, "--hostname", h.address, "-e", eventstore.InterserverHostEnv+"="+h.address)
		start = append(start, "ExecStartPre="+unitCommand(eventstore.KeeperWaitCommand(h.keeperHosts)...), "TimeoutStartSec=90")
	}
	return h.containerUnit("The event store's ClickHouse", eventStoreServer, eventStoreDataService, append(run, h.image), append(start,
		"ExecStartPost=/bin/systemctl restart --no-block "+eventStoreSyncService,
		"ExecStop=/usr/bin/docker stop -t 120 "+eventStoreServer,
		"TimeoutStopSec=150")...)
}

func (h eventStoreHost) syncUnit() string {
	return h.containerUnit("The event store's access sync, which makes the events database and reloads its users", eventStoreSync,
		eventStoreServerService,
		[]string{"--network", "host",
			"-v", eventStoreScriptsDir + ":" + eventstore.ScriptsDir + ":ro",
			"--entrypoint", "/bin/sh",
			h.image, eventstore.ScriptsDir + "/" + eventstore.AccessSyncFile},
		"ExecStop=/usr/bin/docker stop -t 10 "+eventStoreSync)
}

func (h eventStoreHost) readerUnit() string {
	uid := strconv.Itoa(eventstore.ReaderUID)
	return h.containerUnit("The event store's bus reader", eventStoreReader, eventStoreServerService,
		append([]string{"--network", eventStoreDockerNetwork,
			"--add-host", eventStoreServer + ":host-gateway",
			"-p", "127.0.0.1:" + strconv.Itoa(eventstore.ReaderHTTPPort) + ":" + strconv.Itoa(eventstore.ReaderHTTPPort),
			"--user", uid + ":" + uid,
			"--env-file", eventStoreReaderEnv,
			"--env-file", eventStoreSecretEnv,
			"-v", eventStoreSeedFile + ":" + eventStoreSeedMount + ":ro",
			"-v", eventStoreReaderDir + ":" + eventstore.ReaderConfigDir + ":ro",
			h.readerImage}, eventstore.ReaderArgs()...),
		append(h.recoveryGate(),
			"ExecStartPre=/bin/sh -c '/usr/bin/docker network inspect "+eventStoreDockerNetwork+" >/dev/null 2>&1 || /usr/bin/docker network create "+eventStoreDockerNetwork+"'",
			"ExecStartPre="+unitCommand(eventStoreFetch, h.seedSecret, h.passwordSecret, h.region),
			"TimeoutStartSec=600",
			"ExecStop=/usr/bin/docker stop -t 40 "+eventStoreReader,
			"TimeoutStopSec=55")...)
}

func (h eventStoreHost) containerUnit(description, name, after string, run []string, service ...string) string {
	stream := name
	if h.standby {
		stream += "-replica"
	}
	exec := append([]string{
		"/usr/bin/docker", "run", "--rm", "--name", name,
		"--log-driver", "awslogs",
		"--log-opt", "awslogs-region=" + h.region,
		"--log-opt", "awslogs-group=" + h.logGroup,
		"--log-opt", "awslogs-stream=" + stream,
	}, run...)
	lines := []string{
		"[Unit]",
		"Description=" + description,
		"Requires=docker.service",
		"Wants=network-online.target " + after,
		"After=docker.service network-online.target " + after,
		"",
		"[Service]",
		"ExecStartPre=-/usr/bin/docker rm -f " + name,
	}
	var rest []string
	for _, l := range service {
		if strings.HasPrefix(l, "ExecStartPre=") {
			lines = append(lines, l)
		} else {
			rest = append(rest, l)
		}
	}
	lines = append(lines, "ExecStart="+unitCommand(exec...))
	lines = append(lines, rest...)
	return systemdUnit(append(lines, "Restart=always", "RestartSec=10", "", "[Install]", "WantedBy=multi-user.target")...)
}

func unitCommand(args ...string) string {
	quoted := make([]string, len(args))
	for i, a := range args {
		a = strings.NewReplacer("%", "%%", "$", "$$").Replace(a)
		if strings.ContainsAny(a, " \t\"'\\") {
			a = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(a) + `"`
		}
		quoted[i] = a
	}
	return strings.Join(quoted, " ")
}

const mountDataScript = `#!/bin/sh
# mount-data DEVICE MOUNT SIZE_GIB
set -u
d=$1
m=$2
want=$(($3 * 1073741824))
tries=0
until [ -b "$d" ] && [ "$(blockdev --getsize64 "$d" 2>/dev/null || echo 0)" -ge "$want" ]; do
  tries=$((tries + 1))
  if [ "$tries" -gt 120 ]; then
    echo "mount-data: $d is not attached at $3 GiB after 10 minutes" >&2
    exit 1
  fi
  sleep 5
done
data_volume() {
  blkid -p "$d" >/dev/null; s=$?
  if [ "$s" -eq 2 ]; then
    size=$(blockdev --getsize64 "$d") || { why="blkid finds no filesystem on it, and blockdev --getsize64 exited $?"; return 1; }
    cmp -s -n "$size" /dev/zero "$d"; s=$?
    if [ "$s" -eq 1 ]; then why="blkid finds no filesystem on it, and it does not read as zeros to its end"; return 1; fi
    if [ "$s" -ne 0 ]; then why="blkid finds no filesystem on it, and cmp exited $s reading it"; return 1; fi
    mkfs.ext4 -m 0 -E lazy_itable_init=0,lazy_journal_init=0,discard "$d" || { why="mkfs.ext4 exited $?"; return 1; }
  elif [ "$s" -ne 0 ]; then
    why="blkid -p exited $s"; return 1
  fi
  fsck.ext4 -p "$d"; s=$?
  if [ "$s" -ge 4 ]; then why="fsck.ext4 -p exited $s"; return 1; fi
  mkdir -p "$m" || { why="mkdir exited $?"; return 1; }
  mount -o noatime "$d" "$m" || { why="mount exited $?"; return 1; }
}
if mountpoint -q "$m"; then
  if [ "$(findmnt -n -o MAJ:MIN --mountpoint "$m")" != "$(lsblk -dn -o MAJ:MIN "$d")" ]; then
    echo "mount-data: $m is mounted from a different device than $d" >&2
    exit 1
  fi
elif ! data_volume; then
  echo "mount-data: data volume $d left unmounted: $why" >&2
  exit 1
fi
resize2fs "$d" || exit 1
mkdir -p "$m/clickhouse"
`

var fetchReaderSecretsScript = `#!/bin/sh
# fetch-reader-secrets SEED_SECRET PASSWORD_SECRET REGION
set -u
seed_secret=$1
password_secret=$2
region=$3
umask 077
mkdir -p ` + eventStoreRunDir + ` || exit 1

fetch() {
  attempt=1
  until value=$(aws secretsmanager get-secret-value --region "$region" --secret-id "$1" --query SecretString --output text); do
    if [ "$attempt" -ge 6 ]; then
      echo "fetch-reader-secrets: nothing read from $1 after $attempt attempts" >&2
      return 1
    fi
    attempt=$((attempt + 1))
    sleep 10
  done
  case $value in
  '' | *'
'*)
    echo "fetch-reader-secrets: $1 is empty or holds more than one line" >&2
    return 1
    ;;
  esac
}

fetch "$seed_secret" || exit 1
tmp=$(mktemp ` + eventStoreSeedFile + `.XXXXXX) || exit 1
if ! { printf '%s\n' "$value" >"$tmp" && chown ` + readerOwner + ` "$tmp" && chmod 0400 "$tmp" && mv -f "$tmp" ` + eventStoreSeedFile + `; }; then
  rm -f "$tmp"
  exit 1
fi
fetch "$password_secret" || exit 1
tmp=$(mktemp ` + eventStoreSecretEnv + `.XXXXXX) || exit 1
if ! { printf '` + eventstore.ReaderPasswordEnv + `=%s\n' "$value" >"$tmp" && mv -f "$tmp" ` + eventStoreSecretEnv + `; }; then
  rm -f "$tmp"
  exit 1
fi
`

var readerOwner = strconv.Itoa(eventstore.ReaderUID) + ":" + strconv.Itoa(eventstore.ReaderUID)
