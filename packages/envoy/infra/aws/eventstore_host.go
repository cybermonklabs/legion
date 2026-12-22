package aws

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/infra/eventstore"
)

// Where the store's instance keeps what its units read. The root volume outlives a reboot, so
// cloud-init writes the files and enables the units once per instance and each boot starts them;
// /run is a tmpfs, so the reader's secrets are fetched again before each start of its container.
const (
	eventStoreDataMount = "/var/lib/event-store"
	eventStoreDataDir   = eventStoreDataMount + "/clickhouse"
	eventStoreHostDir   = "/etc/event-store"
	// The directories the containers mount whole, each holding the eventstore package's file of
	// the same name.
	eventStoreConfigDir  = eventStoreHostDir + "/config.d"
	eventStoreUsersDir   = eventStoreHostDir + "/users.d"
	eventStoreScriptsDir = eventStoreHostDir + "/scripts"
	eventStoreReaderDir  = eventStoreHostDir + "/reader"
	eventStoreReaderEnv  = eventStoreHostDir + "/reader.env"
	eventStoreMountData  = eventStoreHostDir + "/mount-data"
	eventStoreFetch      = eventStoreHostDir + "/fetch-reader-secrets"
	eventStoreRunDir     = "/run/event-store"
	eventStoreSecretEnv  = eventStoreRunDir + "/reader.env"
	eventStoreSeedFile   = eventStoreRunDir + "/nats-seed"
	// eventStoreSeedMount is where the reader's container reads its seed, LEGION_READER_NATS_NKEY_FILE.
	eventStoreSeedMount = "/run/secrets/nats-seed"
	// eventStoreDockerNetwork is the bridge the server and the reader are on: the reader reaches
	// the server by its container's name, and neither reaches the instance's metadata, a hop away.
	eventStoreDockerNetwork = "event-store"
	// eventStoreNVMePrefix is how a Nitro instance names an attached EBS volume by its id, the id's
	// hyphen dropped (amazon-ec2-utils' udev rules, which Amazon Linux ships).
	eventStoreNVMePrefix = "/dev/disk/by-id/nvme-Amazon_Elastic_Block_Store_"

	eventStoreDataService   = "event-store-data.service"
	eventStoreServerService = "clickhouse.service"
	eventStoreSyncService   = "event-store-access-sync.service"
	eventStoreReaderService = "event-store-reader.service"
	eventStoreServer        = "clickhouse"
	eventStoreSync          = "event-store-access-sync"
	eventStoreReader        = "event-store-reader"
)

// eventStoreHost is what the store's instance's cloud-config is built from: the component's name,
// which is the server's {replica} macro; the data volume's id and size; the two images; the
// reader's environment but its password; the secrets the instance reads before each start of the
// reader; where the containers log; and the users file.
type eventStoreHost struct {
	name                       string
	volumeID                   string
	diskSizeGb                 int
	image, readerImage         string
	readerEnv                  []eventstore.EnvVar
	seedSecret, passwordSecret string
	logGroup, region           string
	usersXML                   string
}

// hostFile is one file cloud-init writes.
type hostFile struct {
	Path        string `yaml:"path"`
	Permissions string `yaml:"permissions"`
	Content     string `yaml:"content"`
}

// hostCloudConfig is the document cloud-init reads from the instance's user data.
type hostCloudConfig struct {
	WriteFiles []hostFile `yaml:"write_files"`
	Runcmd     []string   `yaml:"runcmd"`
}

// maxUserData is the most user data EC2 takes, before its base64 encoding.
const maxUserData = 16384

// unitDirectory is where systemd reads the units an administrator adds.
const unitDirectory = "/etc/systemd/system/"

// userData returns the instance's user data as EC2's userDataBase64 takes it: the cloud-config,
// gzipped, which cloud-init unpacks. The cloud-config alone is larger than the 16 KiB EC2 takes,
// most of it the eventstore package's files. gzip writes no time or name into its header here, so
// the same cloud-config is the same user data at every preview.
func (h eventStoreHost) userData() (string, error) {
	config, err := h.cloudConfig()
	if err != nil {
		return "", err
	}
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

// cloudConfig returns the instance's cloud-config: YAML after the #cloud-config line that marks it.
//
// write_files holds the eventstore package's files (the server's config.d and users.d, the
// access-sync script and the reader's configuration), the reader's environment but its password,
// the two scripts and the units. runcmd installs Docker and the tools the data volume's check
// runs, then enables the units and starts them without waiting, since the data unit waits for the
// volume, which Pulumi attaches once the instance runs.
func (h eventStoreHost) cloudConfig() (string, error) {
	files := []hostFile{
		{Path: eventStoreConfigDir + "/" + eventstore.ConfigFile, Permissions: "0644", Content: eventstore.ConfigXML()},
		{Path: eventStoreUsersDir + "/" + eventstore.UsersFile, Permissions: "0644", Content: h.usersXML},
		{Path: eventStoreScriptsDir + "/" + eventstore.AccessSyncFile, Permissions: "0755", Content: eventstore.AccessSync()},
		{Path: eventStoreReaderDir + "/" + eventstore.ReaderConfigFile, Permissions: "0644", Content: eventstore.ReaderConfig()},
		{Path: eventStoreReaderEnv, Permissions: "0644", Content: envFile(h.readerEnv)},
		{Path: eventStoreMountData, Permissions: "0755", Content: mountDataScript},
		{Path: eventStoreFetch, Permissions: "0755", Content: fetchReaderSecretsScript},
	}
	units := []unitFile{
		{eventStoreDataService, h.dataUnit()},
		{eventStoreServerService, h.serverUnit()},
		{eventStoreSyncService, h.syncUnit()},
		{eventStoreReaderService, h.readerUnit()},
	}
	names := make([]string, len(units))
	for i, u := range units {
		files = append(files, hostFile{Path: unitDirectory + u.name, Permissions: "0644", Content: u.text})
		names[i] = u.name
	}
	var b bytes.Buffer
	b.WriteString("#cloud-config\n")
	encoder := yaml.NewEncoder(&b)
	encoder.SetIndent(2)
	if err := encoder.Encode(hostCloudConfig{
		WriteFiles: files,
		// The install is tried again a minute later, up to five times: runcmd runs once per
		// instance, and a unit with no Docker never starts.
		Runcmd: []string{
			"for try in 1 2 3 4 5; do dnf install -y docker diffutils e2fsprogs && break; sleep 60; done",
			"systemctl daemon-reload",
			"systemctl enable --now --no-block docker.service " + strings.Join(names, " "),
		},
	}); err != nil {
		return "", err
	}
	if err := encoder.Close(); err != nil {
		return "", err
	}
	return b.String(), nil
}

// envFile is env as docker run --env-file reads it: one NAME=value a line, taken as it is.
// eventstore.ReaderEnv has refused a value holding a line break.
func envFile(env []eventstore.EnvVar) string {
	var b strings.Builder
	for _, e := range env {
		b.WriteString(e.Name + "=" + e.Value + "\n")
	}
	return b.String()
}

// unitFile is one of the instance's systemd units: its file name under unitDirectory, and its text.
type unitFile struct{ name, text string }

// systemdUnit joins a unit file's lines, each ending in a newline.
func systemdUnit(lines ...string) string {
	return strings.Join(lines, "\n") + "\n"
}

// dataUnit mounts the data volume once per boot, waiting for its attachment, which can come after
// the instance has booted, and for the device to show the volume's whole size. It never times out,
// since the first mount of a new volume reads it whole to prove it empty (mountDataScript), and a
// failed run is run again 30 seconds later.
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

// serverUnit runs ClickHouse with its data on the volume, publishing its HTTP and native ports on
// the instance's address. config.d and users.d are mounted whole, as the eventstore package
// requires, and the image's entrypoint writes no users file (SkipUserSetupEnv). Its {replica} is
// the component's name, which the next instance keeps with the volume. Each start refuses while
// the data volume is not mounted, rather than keep the store on the root volume beneath, so the
// server starts within 10 seconds of the mount, whenever that comes. It is stopped with docker
// stop -t 120, since a server finishing its merges can take a while. Each start of it, a restart
// after its container exited among them, restarts the access sync, whose container joins the
// network namespace of the server's container that runs then.
func (h eventStoreHost) serverUnit() string {
	return h.containerUnit("The event store's ClickHouse", eventStoreServer, eventStoreDataService,
		[]string{"--network", eventStoreDockerNetwork,
			"-p", strconv.Itoa(eventstore.HTTPPort) + ":" + strconv.Itoa(eventstore.HTTPPort),
			"-p", strconv.Itoa(eventstore.NativePort) + ":" + strconv.Itoa(eventstore.NativePort),
			"--ulimit", "nofile=262144:262144",
			"-e", eventstore.ReplicaEnv + "=" + h.name,
			"-e", eventstore.SkipUserSetupEnv + "=1",
			"-v", eventStoreDataDir + ":" + eventstore.DataDir,
			"-v", eventStoreConfigDir + ":" + eventstore.ConfigDir + ":ro",
			"-v", eventStoreUsersDir + ":" + eventstore.UsersDir + ":ro",
			h.image},
		"ExecStartPre=/usr/bin/mountpoint -q "+eventStoreDataMount,
		"ExecStartPre=/bin/sh -c '/usr/bin/docker network inspect "+eventStoreDockerNetwork+" >/dev/null 2>&1 || /usr/bin/docker network create "+eventStoreDockerNetwork+"'",
		"ExecStartPost=/bin/systemctl restart --no-block "+eventStoreSyncService,
		"ExecStop=/usr/bin/docker stop -t 120 "+eventStoreServer,
		"TimeoutStopSec=150")
}

// syncUnit runs the access-sync script (eventstore.AccessSync) in the server's image, in the
// network namespace of the server's container, where it reaches the server's administrator over
// loopback as the script requires. A start before the server's container exists fails, and the
// unit starts again 10 seconds later.
func (h eventStoreHost) syncUnit() string {
	return h.containerUnit("The event store's access sync, which makes the events database and reloads its users", eventStoreSync,
		eventStoreServerService,
		[]string{"--network", "container:" + eventStoreServer,
			"-v", eventStoreScriptsDir + ":" + eventstore.ScriptsDir + ":ro",
			"--entrypoint", "/bin/sh",
			h.image, eventstore.ScriptsDir + "/" + eventstore.AccessSyncFile},
		"ExecStop=/usr/bin/docker stop -t 10 "+eventStoreSync)
}

// readerUnit runs the bus reader once the server has started, as the reader image's own user,
// which alone reads the seed file, with its secrets fetched before every start: a fetch that fails
// fails the start, and the unit's restart fetches again 10 seconds later. It is stopped with
// docker stop -t 40, past the reader's own 30-second shutdown_timeout.
func (h eventStoreHost) readerUnit() string {
	uid := strconv.Itoa(eventstore.ReaderUID)
	return h.containerUnit("The event store's bus reader", eventStoreReader, eventStoreServerService,
		append([]string{"--network", eventStoreDockerNetwork,
			"--user", uid + ":" + uid,
			"--env-file", eventStoreReaderEnv,
			"--env-file", eventStoreSecretEnv,
			"-v", eventStoreSeedFile + ":" + eventStoreSeedMount + ":ro",
			"-v", eventStoreReaderDir + ":" + eventstore.ReaderConfigDir + ":ro",
			h.readerImage}, eventstore.ReaderArgs()...),
		"ExecStartPre="+unitCommand(eventStoreFetch, h.seedSecret, h.passwordSecret, h.region),
		"TimeoutStartSec=600",
		"ExecStop=/usr/bin/docker stop -t 40 "+eventStoreReader)
}

// containerUnit is a unit that runs one container, name, logging to the store's log group in a
// stream of its own name, with run its docker run arguments after the log options and service its
// [Service] lines around its ExecStart, which comes after any ExecStartPre among them. It requires
// docker, and wants and starts after the network and after: wants, not requires, so a first start
// of after that fails, as the data volume's mount before its attachment does, fails no start of
// this unit for good. It is restarted 10 seconds after its container exits or a start fails. Each
// start first removes a container of its name that an earlier start left, which would refuse the
// name.
func (h eventStoreHost) containerUnit(description, name, after string, run []string, service ...string) string {
	exec := append([]string{
		"/usr/bin/docker", "run", "--rm", "--name", name,
		"--log-driver", "awslogs",
		"--log-opt", "awslogs-region=" + h.region,
		"--log-opt", "awslogs-group=" + h.logGroup,
		"--log-opt", "awslogs-stream=" + name,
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

// unitCommand is a command line of a unit's Exec lines, each argument as systemd reads it whole:
// % and $ doubled, so systemd expands neither a specifier nor a variable in it, and an argument
// holding a space, a quote or a backslash quoted, those two escaped. The component's name, the
// images, the log group, the region and the secrets' ARNs reach these lines from the consumer.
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

// mountDataScript mounts the data volume, run by /bin/sh at each boot. It waits up to 10 minutes
// for the device, which appears once Pulumi attaches the volume, to show the volume's size in GiB,
// which a resize takes a moment to reach. It formats the volume only when it is proven empty end to
// end, as gcp:NatsHub formats its data disk: blkid finds no filesystem on it (exit status 2) and cmp
// reads the whole device, blockdev's size of it, against /dev/zero, stopping at the first byte that
// is not zero; on a new 100 GiB volume at gp3's baseline 125 MiB/s that takes about 14 minutes,
// once. A volume blkid finds a filesystem on is not read: it is checked with fsck.ext4 -p and
// mounted when fsck left no error it could not fix (exit status below 4). Every other volume is left
// unmounted and unformatted, among them a filesystem whose first MiB or primary superblock was
// zeroed, which still holds its files' blocks for mkfs.ext4's discard to destroy. The script then
// prints one line naming the device and the reason, and nothing the volume holds, and exits 1, so
// the server, which needs the mount, does not start. Once mounted, the filesystem grows online to
// the device's size: a larger volume takes a new instance, whose boot grows it.
const mountDataScript = `#!/bin/sh
# mount-data DEVICE MOUNT SIZE_GIB
set -u
d=$1
m=$2
want=$(($3 * 1073741824))
if mountpoint -q "$m"; then exit 0; fi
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
if ! data_volume; then
  echo "mount-data: data volume $d left unmounted: $why" >&2
  exit 1
fi
resize2fs "$d" || echo "mount-data: resize2fs exited $? growing $d to $3 GiB" >&2
mkdir -p "$m/clickhouse"
`

// fetchReaderSecretsScript writes the reader's secrets, run by /bin/sh before every start of the
// reader, as the instance's role, with the AWS CLI Amazon Linux ships. It writes the NATS seed to a
// file the reader's user alone reads, and the ClickHouse password as docker run --env-file reads
// it, readable by root alone, since docker reads an env file as root. It tries each read six
// times, ten seconds apart: a new role's grant can take a while to reach Secrets Manager. A value
// that is empty or of more than one line is refused, since a further line of the env file would be
// another variable. Nothing of a value is printed or passed in a command's arguments.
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

// readerOwner is the reader image's user and group, which own the seed file.
var readerOwner = strconv.Itoa(eventstore.ReaderUID) + ":" + strconv.Itoa(eventstore.ReaderUID)
