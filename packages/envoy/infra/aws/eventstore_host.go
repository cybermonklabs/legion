package aws

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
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
	eventStoreKeeperWait    = eventStoreScriptsDir + "/wait-for-keeper"
	eventStoreBackupService = "event-store-backup.service"
	eventStoreBackupTimer   = "event-store-backup.timer"
	eventStoreBackupClient  = "backup-client.xml"
)

type eventStoreHost struct {
	name                               string
	volumeID                           string
	diskSizeGb                         int
	image, readerImage, envoyImage     string
	readerEnv                          []eventstore.EnvVar
	natsAudience, passwordSecret       string
	natsURLs                           []string
	roleArn                            string
	logGroup, region                   string
	metricNamespace, metricEnvironment string
	usersXML                           string
	address, backupURL                 string
	keeperHosts                        []string
	standby                            bool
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
		{Path: eventStoreReaderDir + "/" + eventstore.ReaderConfigFile, Permissions: "0644", Content: eventstore.ReaderTokenConfig()},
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
	if len(h.keeperHosts) != 0 {
		files = append(files, hostFile{Path: eventStoreKeeperWait, Permissions: "0755", Content: eventstore.KeeperWaitScript()})
	}
	files = append(files, eventStoreTokenFiles()...)
	files = append(files, hostFile{Path: eventStoreSignIn, Permissions: "0755", Content: h.signInScript()})
	units := []unitFile{
		{eventStoreDataService, h.dataUnit()},
		{eventStoreServerService, h.serverUnit()},
		{eventStoreSyncService, h.syncUnit()},
		{eventStoreReaderService, h.readerUnit()},
		{eventStoreBackupService, h.backupUnit()},
		{eventStoreBackupTimer, eventStoreBackupTimerUnit()},
	}
	units = append(units, h.tokenUnits()...)
	enabled := append([]string{eventStoreSyncService}, eventStoreTokenEnabled...)
	stopped := append(slices.Clone(eventStoreTokenStopped),
		eventStoreBackupTimer, eventStoreBackupService, eventStoreReaderService, eventStoreSyncService, eventStoreServerService)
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
		[]string{h.image, h.readerImage, h.envoyImage}, eventStoreSteps{
			preflight:     eventStoreSignInPreflight,
			afterStop:     eventStoreTokenReset,
			rollbackStart: eventStoreRollbackStartOrWarn,
			probe:         "curl --noproxy '*' --fail --silent --max-time 5 http://127.0.0.1:" + strconv.Itoa(eventstore.HTTPPort) + "/ping >/dev/null",
		})
}

type eventStoreSteps struct {
	preflight, afterStop, rollbackStart, probe string
}

func renderEventStoreCommand(files []hostFile, units []unitFile, service string, enabled, stopped, images []string, steps eventStoreSteps) (string, error) {
	for _, u := range units {
		files = append(files, hostFile{Path: unitDirectory + u.name, Permissions: "0644", Content: u.text})
	}
	var apply strings.Builder
	fmt.Fprintln(&apply, `if ! command -v docker >/dev/null || ! command -v cmp >/dev/null || ! command -v resize2fs >/dev/null; then
  for attempt in 1 2 3 4 5; do
    dnf install -y docker diffutils e2fsprogs && break
    status=$?
    if [ "$attempt" -eq 5 ]; then exit "$status"; fi
    sleep 60
  done
fi
systemctl enable --now docker.service`)
	for _, image := range images {
		word := eventStoreShellWord(image)
		fmt.Fprintf(&apply, "docker image inspect %s >/dev/null 2>&1 || docker pull %s\n", word, word)
	}
	stopped = append(stopped, eventStoreDataService)
	enableUnits := append([]string{eventStoreDataService, service}, enabled...)
	fmt.Fprintf(&apply, "units='%s'\nenable_units='%s'\n", strings.Join(stopped, " "), strings.Join(enableUnits, " "))
	fmt.Fprintf(&apply, "backup_service='%s'\n", eventStoreBackupService)
	apply.WriteString(eventStoreApplyTransaction)
	apply.WriteString(cmp.Or(steps.rollbackStart, eventStoreRollbackStart))
	apply.WriteString(eventStoreApplyTransactionEnd)
	for _, file := range files {
		fmt.Fprintf(&apply, "put %s %s %s\n", file.Path, file.Permissions, base64.StdEncoding.EncodeToString([]byte(file.Content)))
	}
	apply.WriteString(steps.preflight)
	fmt.Fprintf(&apply, `previous=no
if [ -f "$installed" ]; then previous=yes; fi
pending_revision=$(mktemp "$stage/revision.XXXXXX")
printf '%%s\n' "$revision" > "$pending_revision"
for unit in $units; do
  if [ "$(systemctl show --property=LoadState --value "$unit")" = loaded ]; then
    loaded="$loaded $unit"
    [ "$unit" != "$backup_service" ] || continue
    case "$(systemctl show --property=ActiveState --value "$unit")" in
      active|activating|reloading) running="$running $unit" ;;
    esac
  fi
done
updating=yes
for unit in $loaded; do systemctl stop "$unit"; done
%swhile read -r path pending; do mv -fT "$pending/new" "$path"; done < "$stage/files"
systemctl daemon-reload
starting=yes
systemctl start %s
systemctl start %s
`, steps.afterStop, eventStoreDataService, service)
	fmt.Fprintf(&apply, `attempt=0
until %s; do
  attempt=$((attempt + 1))
  if [ "$attempt" -eq 120 ]; then
    echo "%s did not become ready after applying event-store configuration" >&2
    exit 1
  fi
  sleep 2
done
`, steps.probe, service)
	if len(enabled) != 0 {
		fmt.Fprintln(&apply, "systemctl start "+strings.Join(enabled, " "))
	}
	apply.WriteString(`for unit in $enable_units; do
  case "$(systemctl is-enabled "$unit" 2>/dev/null || :)" in
    enabled) ;;
    enabled-runtime) enabled_runtime="$enabled_runtime $unit" ;;
    *) disabled="$disabled $unit" ;;
  esac
done
enabling=yes
`)
	fmt.Fprintln(&apply, "systemctl enable "+strings.Join(enableUnits, " "))
	apply.WriteString(`mv -fT "$pending_revision" "$installed"
updating=no
`)
	revision := fmt.Sprintf("%x", sha256.Sum256([]byte(apply.String())))
	command := `#!/bin/sh
set -eu
umask 022
exec 9>/run/lock/event-store-config.lock
flock -w 600 9
installed=/etc/event-store/applied-config
for manifest in "${installed%/*}"/.apply.*/files; do
  [ -e "$manifest" ] || continue
  echo "Event-store apply refused: recover the interrupted transaction listed in $manifest first" >&2
  exit 1
done
` + "revision=" + revision + "\n" + `
if [ -f "$installed" ] && [ "$(cat "$installed")" = "$revision" ]; then exit 0; fi
` + apply.String() + `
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

const eventStoreApplyTransaction = `mkdir -p "${installed%/*}"
stage=$(mktemp -d "${installed%/*}/.apply.XXXXXX")
loaded=
running=
disabled=
enabled_runtime=
updating=no
starting=no
enabling=no
restored=yes
: > "$stage/files"

put() {
  mkdir -p "$(dirname "$1")"
  pending=$(mktemp -d "$1.apply.XXXXXX")
  printf '%s %s\n' "$1" "$pending" >> "$stage/files"
  printf '%s' "$3" | base64 -d > "$pending/new"
  chmod "$2" "$pending/new"
  if [ -e "$1" ] || [ -L "$1" ]; then cp -a -- "$1" "$pending/old"; fi
}

restore_file() {
  cp -a -- "$2/old" "$2/restore" && mv -fT "$2/restore" "$1"
}

undo() {
  if ! "$@"; then
    echo "event-store rollback failed: $*" >&2
    restored=no
  fi
}

finish() {
  status=$?
  trap - EXIT
  trap '' HUP INT TERM
  if [ "$updating" = yes ] && ! { [ -f "$installed" ] && [ "$(cat "$installed")" = "$revision" ]; }; then
    echo "Restoring the prior event-store configuration" >&2
    if [ "$starting" = yes ]; then
      for unit in $units; do undo systemctl stop "$unit"; done
    fi
    if [ "$enabling" = yes ]; then
      for unit in $disabled $enabled_runtime; do undo systemctl disable "$unit"; done
      for unit in $enabled_runtime; do undo systemctl enable --runtime "$unit"; done
    fi
    while read -r path pending; do
      [ ! -e "$pending/new" ] || continue
      if [ -e "$pending/old" ] || [ -L "$pending/old" ]; then
        undo restore_file "$path" "$pending"
      else
        undo rm -f -- "$path"
      fi
    done < "$stage/files"
    undo systemctl daemon-reload
`

const eventStoreRollbackStart = `    if [ -n "$running" ]; then undo systemctl start $running; fi
`

const eventStoreRollbackStartOrWarn = `    if [ -n "$running" ] && ! systemctl start $running; then
      echo "Event-store rollback restored the earlier files, but not every unit that ran before started again:$running. The next apply goes on from these files" >&2
    fi
`

const eventStoreApplyTransactionEnd = `    for unit in $loaded; do
      case " $running $backup_service " in
        *" $unit "*) ;;
        *) undo systemctl stop "$unit" ;;
      esac
    done
  fi
  if [ "$restored" = yes ]; then
    while read -r path pending; do rm -rf -- "$pending"; done < "$stage/files"
    rm -rf -- "$stage"
  else
    echo "Event-store rollback files remain listed in $stage/files" >&2
  fi
  exit "$status"
}

trap finish EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
`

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
		start = append(start, "ExecStartPre="+unitCommand(append([]string{eventStoreKeeperWait}, h.keeperHosts...)...), "TimeoutStartSec=90")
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
			"--env-file", eventStoreNATSEnv,
			"-v", eventStoreReaderDir + ":" + eventstore.ReaderConfigDir + ":ro",
			h.readerImage}, eventstore.ReaderArgs()...),
		append(h.recoveryGate(),
			"ExecStartPre=/bin/sh -c '/usr/bin/docker network inspect "+eventStoreDockerNetwork+" >/dev/null 2>&1 || /usr/bin/docker network create "+eventStoreDockerNetwork+"'",
			"ExecStartPre="+unitCommand(eventStoreFetch, h.passwordSecret, h.region),
			"ExecStartPre="+unitCommand(eventStoreNATSEnvWriter, eventStoreTokenFile, eventStoreNATSEnv),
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
	requires, wants, order := "docker.service", "network-online.target", "docker.service network-online.target"
	switch after {
	case "":
	case eventStoreDataService:
		requires += " " + after
	default:
		wants += " " + after
	}
	if after != "" {
		order += " " + after
	}
	lines := []string{
		"[Unit]",
		"Description=" + description,
		"Requires=" + requires,
		"Wants=" + wants,
		"After=" + order,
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
# fetch-reader-secrets PASSWORD_SECRET REGION
set -u
password_secret=$1
region=$2
umask 077
mkdir -p ` + eventStoreRunDir + ` || exit 1
rm -f ` + eventStoreRunDir + `/nats-seed || exit 1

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

fetch "$password_secret" || exit 1
tmp=$(mktemp ` + eventStoreSecretEnv + `.XXXXXX) || exit 1
if ! { printf '` + eventstore.ReaderPasswordEnv + `=%s\n' "$value" >"$tmp" && mv -f "$tmp" ` + eventStoreSecretEnv + `; }; then
  rm -f "$tmp"
  exit 1
fi
`
