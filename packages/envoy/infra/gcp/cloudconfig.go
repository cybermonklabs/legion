package gcp

import (
	"bytes"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/infra/core"
)

const (
	dataDevice       = "/dev/disk/by-id/google-" + dataDeviceName
	dataMount        = "/mnt/disks/data"
	natsConfPath     = "/etc/nats/nats-server.conf"
	fetchPath        = "/etc/envoy/fetch-secret"
	joinedPath       = "/etc/envoy/tailnet-joined"
	seedEnvPath      = "/etc/envoy/listener-seed-env"
	serveDir         = "/etc/tailscale-serve"
	servePath        = serveDir + "/serve.json"
	joinedMarker     = dataMount + "/tailnet-joined"
	keyDir           = "/run/envoy"
	keyPath          = keyDir + "/tailnet-auth-key"
	listenerEnvPath  = keyDir + "/listener.env"
	unitDir          = "/etc/systemd/system/"
	tailnetInterface = "tailscale0"
	localNATS        = "nats://127.0.0.1:4222"

	fetchKeyService   = "fetch-tailnet-key.service"
	tailscaledService = "tailscaled.service"
	joinedService     = "tailnet-joined.service"
	firewallService   = "nats-firewall.service"
	natsService       = "nats.service"
	listenerService   = "envoy-listener.service"
	censusService     = "envoy-floor-census.service"
)

type vm struct {
	hostname       string
	keySecret      string
	tags           []string
	natsImage      string
	tailscaleImage string
	natsConf       string
	listener       *listener
	floorCensus    *core.FloorCensus
}

type listener struct {
	image      string
	seedSecret string
	env        []string
}

type cloudConfig struct {
	Bootcmd    []string    `yaml:"bootcmd"`
	WriteFiles []writeFile `yaml:"write_files"`
	Runcmd     []string    `yaml:"runcmd"`
}

type writeFile struct {
	Path        string `yaml:"path"`
	Permissions string `yaml:"permissions"`
	Content     string `yaml:"content"`
}

func (v vm) document() cloudConfig {
	files := []writeFile{
		{Path: natsConfPath, Permissions: "0644", Content: v.natsConf},
		{Path: fetchPath, Permissions: "0755", Content: fetchScript},
		{Path: joinedPath, Permissions: "0755", Content: joinedScript},
	}
	if v.listener != nil {
		files = append(files, writeFile{Path: seedEnvPath, Permissions: "0755", Content: seedEnvScript})
	}
	files = append(files, writeFile{Path: servePath, Permissions: "0644", Content: serveConfig(v.listener != nil)})
	runcmd := []string{"systemctl daemon-reload"}
	for _, u := range v.units() {
		files = append(files, writeFile{Path: unitDir + u.name, Permissions: "0644", Content: u.text})
		runcmd = append(runcmd, "systemctl start "+u.name)
	}
	return cloudConfig{
		Bootcmd: []string{
			"test -c /dev/net/tun || modprobe tun",
			"mkdir -p " + dataMount,
			dataDiskEntry,
			"mkdir -p " + dataMount + "/nats " + dataMount + "/tailscale",
			"mkdir -p -m 0700 " + keyDir,
			"install -m 0600 /dev/null " + keyPath,
		},
		WriteFiles: files,
		Runcmd:     runcmd,
	}
}

const dataDiskEntry = `d=` + dataDevice + `
data_disk() {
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
  mount -o discard,defaults "$d" ` + dataMount + ` || { why="mount exited $?"; return 1; }
}
data_disk || echo "envoy-hub: data disk $d left unmounted: $why; see docs/nats-hub.md, \"Repairing the data disk\"" >&2`

type unitFile struct{ name, text string }

func (v vm) units() []unitFile {
	units := []unitFile{
		{fetchKeyService, v.fetchKeyUnit()},
		{tailscaledService, v.tailscaledUnit()},
		{joinedService, joinedUnit()},
		{firewallService, firewallUnit()},
		{natsService, v.natsUnit()},
	}
	if v.listener != nil {
		units = append(units, unitFile{listenerService, v.listenerUnit()})
	}
	if v.floorCensus != nil {
		units = append(units, unitFile{censusService, v.floorCensusUnit()})
	}
	return units
}

func (v vm) userData() (string, error) {
	var b bytes.Buffer
	b.WriteString("#cloud-config\n")
	encoder := yaml.NewEncoder(&b)
	encoder.SetIndent(2)
	if err := encoder.Encode(v.document()); err != nil {
		return "", err
	}
	if err := encoder.Close(); err != nil {
		return "", err
	}
	return b.String(), nil
}

const fetchScript = `#!/bin/sh
# fetch-secret OUT SECRET writes the latest version of the Secret Manager secret SECRET, in this
# VM's project, to the file OUT, readable by root alone. It authenticates as the VM's service
# account, with a token from the metadata server, and tries six times, ten seconds apart: a new
# grant on the secret can take a while to reach Secret Manager.
# GCE_METADATA_HOST and SECRET_MANAGER_ENDPOINT replace the metadata server's host and Secret
# Manager's base URL. Nothing of the value or the token is printed or passed in a command's
# arguments.
set -u
out=$1
secret=$2
metadata=http://${GCE_METADATA_HOST:-metadata.google.internal}/computeMetadata/v1
endpoint=${SECRET_MANAGER_ENDPOINT:-https://secretmanager.googleapis.com}

fetch() {
  project=$(curl -fsS --max-time 30 -H 'Metadata-Flavor: Google' "$metadata/project/project-id") || return 1
  token=$(curl -fsS --max-time 30 -H 'Metadata-Flavor: Google' "$metadata/instance/service-accounts/default/token") || return 1
  token=$(printf '%s' "$token" | jq -er .access_token) || return 1
  response=$(printf 'header = "Authorization: Bearer %s"\n' "$token" |
    curl -fsS --max-time 30 --config - "$endpoint/v1/projects/$project/secrets/$secret/versions/latest:access") || return 1
  data=$(printf '%s' "$response" | jq -er .payload.data) || return 1
  tmp=$(mktemp "$out.XXXXXX") || return 1
  if printf '%s' "$data" | base64 -d >"$tmp" && [ -s "$tmp" ] && mv -f "$tmp" "$out"; then
    return 0
  fi
  rm -f "$tmp"
  echo "fetch-secret: the latest version of $secret is empty" >&2
  return 1
}

attempt=1
until fetch; do
  if [ "$attempt" -ge 6 ]; then
    echo "fetch-secret: nothing fetched from $secret after $attempt attempts" >&2
    exit 1
  fi
  attempt=$((attempt + 1))
  sleep 10
done
`

const seedEnvScript = `#!/bin/sh
# listener-seed-env ENV_FILE SECRET writes the latest version of the Secret Manager secret SECRET,
# an nkey seed, to ENV_FILE as the one line ` + core.EnvNATSSeed + `=<seed>, readable by root alone. It
# fetches with the fetch-secret beside it, and so retries as that does. Nothing of the seed is
# printed or passed in a command's arguments.
set -u
env_file=$1
secret=$2
raw=$(mktemp "$env_file.raw.XXXXXX") || exit 1
trap 'rm -f "$raw"' EXIT
trap 'rm -f "$raw"; exit 1' INT TERM
"$(dirname "$0")/fetch-secret" "$raw" "$secret" || exit 1
seed=$(cat "$raw") || exit 1
case $seed in
*'
'*)
  echo "listener-seed-env: the latest version of $secret holds more than one line" >&2
  exit 1
  ;;
esac
tmp=$(mktemp "$env_file.XXXXXX") || exit 1
if printf '` + core.EnvNATSSeed + `=%s\n' "$seed" >"$tmp" && mv -f "$tmp" "$env_file"; then
  exit 0
fi
rm -f "$tmp"
exit 1
`

func serveConfig(withListener bool) string {
	if !withListener {
		return "{}\n"
	}
	port := strconv.Itoa(core.DefaultListenerPort)
	return `{"TCP":{"` + port + `":{"TCPForward":"127.0.0.1:` + port + `"}}}` + "\n"
}

func (v vm) fetchKeyUnit() string {
	return unit(
		"[Unit]",
		"Description=Fetch the tailnet auth key from Secret Manager",
		"Wants=network-online.target",
		"After=network-online.target",
		"ConditionPathExists=!"+joinedMarker,
		"RequiresMountsFor="+dataMount,
		"AssertPathIsMountPoint="+dataMount,
		"",
		"[Service]",
		"Type=oneshot",
		"RemainAfterExit=yes",
		"ExecStart="+fetchPath+" "+keyPath+" "+v.keySecret,
	)
}

const joinedScript = `#!/bin/sh
# tailnet-joined MARKER KEY_FILE
set -u
marker=$1
key=$2
command -v jq >/dev/null 2>&1 ||
  { echo 'tailnet-joined: no jq on this machine, so the node status cannot be read' >&2; exit 1; }
until docker exec tailscaled tailscale --socket=/tmp/tailscaled.sock status --json 2>/dev/null |
  jq -es 'length == 1 and .[0].BackendState == "Running"' >/dev/null 2>&1; do
  sleep 5
done
: >"$key" && touch "$marker"
`

func joinedUnit() string {
	return unit(
		"[Unit]",
		"Description=Mark this hub joined to the tailnet once Tailscale runs, and drop the tailnet auth key",
		"After="+tailscaledService,
		"ConditionPathExists=!"+joinedMarker,
		"RequiresMountsFor="+dataMount,
		"AssertPathIsMountPoint="+dataMount,
		"",
		"[Service]",
		"Type=simple",
		"RemainAfterExit=yes",
		"ExecStart="+joinedPath+" "+joinedMarker+" "+keyPath,
		"Restart=on-failure",
		"RestartSec=10",
	)
}

func (v vm) tailscaledUnit() string {
	run := []string{
		"--cap-add", "NET_ADMIN", "--device", "/dev/net/tun",
		"-v", dataMount + "/tailscale:/var/lib/tailscale",
		"-v", keyPath + ":" + keyPath + ":ro",
		"-v", serveDir + ":" + serveDir + ":ro", "-e", "TS_SERVE_CONFIG=" + servePath,
		"-e", "TS_AUTHKEY=file:" + keyPath,
		"-e", "TS_AUTH_ONCE=true",
		"-e", "TS_STATE_DIR=/var/lib/tailscale",
		"-e", "TS_USERSPACE=false",
		"-e", "TS_HOSTNAME=" + v.hostname,
		"-e", "TS_EXTRA_ARGS=--advertise-tags=" + strings.Join(v.tags, ","),
		v.tailscaleImage,
	}
	return containerUnit("Tailscale, which joins this hub to the tailnet", fetchKeyService, "tailscaled", run)
}

func firewallUnit() string {
	healthChecks := "INPUT -p tcp -s " + strings.Join(healthCheckRanges, ",") + " --dport " + strconv.Itoa(monitorPort) + " -j ACCEPT"
	return unit(
		"[Unit]",
		"Description=Open the host firewall to Google's health checks on NATS's monitoring port, and to the tailnet on its client port",
		"",
		"[Service]",
		"Type=oneshot",
		"RemainAfterExit=yes",
		"ExecStart="+admit(healthChecks),
		"ExecStart="+admit(fromTailnet(natsPort)),
	)
}

func fromTailnet(port int) string {
	return "INPUT -i " + tailnetInterface + " -p tcp --dport " + strconv.Itoa(port) + " -j ACCEPT"
}

func admit(rule string) string {
	return "/bin/sh -c '/sbin/iptables -w -C " + rule + " || /sbin/iptables -w -A " + rule + "'"
}

func (v vm) natsUnit() string {
	return containerUnit("NATS with JetStream", firewallService, "nats", []string{
		"-v", dataMount + "/nats:/data",
		"-v", natsConfPath + ":" + natsConfPath + ":ro",
		v.natsImage,
		"-c", natsConfPath, "-js", "--store_dir", "/data", "-m", strconv.Itoa(monitorPort), "--server_name", v.hostname,
	}, "ExecStop=/usr/bin/docker stop -t 30 nats")
}

func (v vm) listenerUnit() string {
	run := []string{"--env-file", listenerEnvPath}
	for _, e := range v.listener.env {
		run = append(run, "-e", e)
	}
	return containerUnit("Envoy's listener, which the tailnet reaches through Tailscale Serve", natsService, "envoy-listener",
		append(run, v.listener.image),
		"ExecStartPre="+seedEnvPath+" "+listenerEnvPath+" "+v.listener.seedSecret,
		"TimeoutStartSec=600",
		"ExecStop=/usr/bin/docker stop -t 30 envoy-listener")
}

func (v vm) floorCensusUnit() string {
	run := []string{"--entrypoint", core.FloorCensusProgram}
	for _, e := range v.floorCensus.Env(monitorPort) {
		run = append(run, "-e", e[0]+"="+e[1])
	}
	return containerUnit("Envoy's floor census, which reads NATS's monitoring port here and serves its series to the tailnet", natsService, "envoy-floor-census",
		append(run, v.floorCensus.Image),
		"ExecStartPre="+admit(fromTailnet(core.FloorCensusSeriesPort)))
}

func containerUnit(description, after, name string, run []string, service ...string) string {
	exec := append([]string{"/usr/bin/docker", "run", "--rm", "--name", name, "--network", "host"}, run...)
	lines := []string{
		"[Unit]",
		"Description=" + description,
		"Requires=docker.service",
		"Wants=network-online.target " + after,
		"After=docker.service network-online.target " + after,
		"RequiresMountsFor=" + dataMount,
		"AssertPathIsMountPoint=" + dataMount,
		"",
		"[Service]",
		"ExecStart=" + strings.Join(exec, " "),
	}
	lines = append(lines, service...)
	return unit(append(lines, "Restart=always", "RestartSec=10")...)
}

func unit(lines ...string) string {
	return strings.Join(lines, "\n") + "\n"
}
