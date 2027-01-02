package aws

import (
	"strings"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/eventstore"
	"github.com/sjawhar/envoy/natscred"
)

const (
	eventStoreTokenDir      = eventStoreRunDir + "/nats-token"
	eventStoreTokenFile     = eventStoreTokenDir + "/token"
	eventStoreNATSEnv       = eventStoreRunDir + "/reader-nats.env"
	eventStoreNATSEnvWriter = eventStoreHostDir + "/write-reader-nats-env"
	eventStoreTokenRestart  = eventStoreHostDir + "/restart-reader-on-renewal"
	eventStoreTokenMonitor  = eventStoreHostDir + "/nats-token-monitor"
	eventStoreSignIn        = eventStoreHostDir + "/nats-sign-in"

	eventStoreToken          = "event-store-nats-token"
	eventStoreTokenService   = eventStoreToken + ".service"
	eventStoreMonitor        = "event-store-nats-token-monitor"
	eventStoreMonitorService = eventStoreMonitor + ".service"
	eventStoreRenewal        = "event-store-reader-token"
	eventStoreRenewalService = eventStoreRenewal + ".service"
	eventStoreRenewalPath    = eventStoreRenewal + ".path"
	eventStoreRenewalTimer   = eventStoreRenewal + ".timer"
)

var (
	eventStoreTokenEnabled = []string{eventStoreTokenService, eventStoreMonitorService, eventStoreRenewalPath, eventStoreRenewalTimer}
	eventStoreTokenStopped = []string{eventStoreRenewalTimer, eventStoreRenewalPath, eventStoreRenewalService, eventStoreMonitorService, eventStoreTokenService}
)

func eventStoreTokenFiles() []hostFile {
	return []hostFile{
		{Path: eventStoreNATSEnvWriter, Permissions: "0755", Content: eventStoreNATSEnvScript},
		{Path: eventStoreTokenRestart, Permissions: "0755", Content: eventStoreTokenRestartScript},
		{Path: eventStoreTokenMonitor, Permissions: "0644", Content: roleTokenMonitorScript + "\n"},
	}
}

func (h eventStoreHost) tokenUnits() []unitFile {
	return []unitFile{
		{eventStoreTokenService, h.containerUnit("The event store's AWS role token, which signs its reader in to NATS", eventStoreToken, "",
			[]string{"--network", "host", "--user", "0",
				"-e", "AWS_REGION=" + h.region,
				"-v", eventStoreTokenDir + ":" + eventStoreTokenDir,
				"--entrypoint", core.EnvoyInfraExecutable,
				h.envoyImage, "aws-role-token", "--audience", h.natsAudience, "--file", eventStoreTokenFile},
			"ExecStartPre="+unitCommand("/usr/bin/install", "-d", "-m", "0700", eventStoreTokenDir),
			"ExecStop=/usr/bin/docker stop -t 10 "+eventStoreToken)},
		{eventStoreMonitorService, h.containerUnit("The freshness of the event store's NATS role token", eventStoreMonitor, eventStoreTokenService,
			[]string{"--network", "none", "--user", "0",
				"-e", "ROLE_TOKEN_METRIC_NAMESPACE=" + core.PyJSON(h.metricNamespace, core.PyJSONOptions{}),
				"-e", "ROLE_TOKEN_METRIC_ENVIRONMENT=" + core.PyJSON(h.metricEnvironment, core.PyJSONOptions{}),
				"-v", eventStoreTokenDir + ":" + eventStoreTokenDir + ":ro",
				"-v", eventStoreTokenMonitor + ":" + eventStoreTokenMonitor + ":ro",
				"--entrypoint", "/bin/sh",
				h.envoyImage, "-e", eventStoreTokenMonitor, eventStoreTokenFile},
			"ExecStartPre="+unitCommand("/usr/bin/install", "-d", "-m", "0700", eventStoreTokenDir),
			"ExecStop=/usr/bin/docker stop -t 10 "+eventStoreMonitor)},
		{eventStoreRenewalService, systemdUnit(
			"[Unit]",
			"Description=Restart the event store's reader when its NATS role token is newer than the one it holds",
			"",
			"[Service]",
			"Type=oneshot",
			"TimeoutStartSec=30",
			"ExecStart="+unitCommand(eventStoreTokenRestart, eventStoreTokenFile, eventStoreNATSEnv, eventStoreReaderService),
		)},
		{eventStoreRenewalPath, systemdUnit(
			"[Unit]",
			"Description=Watch the event store's NATS role token for renewal",
			"",
			"[Path]",
			"PathChanged="+eventStoreTokenFile,
			"Unit="+eventStoreRenewalService,
			"",
			"[Install]",
			"WantedBy=multi-user.target",
		)},
		{eventStoreRenewalTimer, systemdUnit(
			"[Unit]",
			"Description=Check each minute that the event store's reader holds its newest NATS role token",
			"",
			"[Timer]",
			"OnActiveSec=1min",
			"OnUnitInactiveSec=1min",
			"AccuracySec=1s",
			"Unit="+eventStoreRenewalService,
			"",
			"[Install]",
			"WantedBy=timers.target",
		)},
	}
}

func (h eventStoreHost) signInScript() string {
	words := []string{"docker", "run", "--rm", "--network", "host", "-e", "AWS_REGION=" + h.region,
		"--entrypoint", core.EnvoyInfraExecutable, h.envoyImage, "aws-role-token", "--sign-in",
		"--audience", h.natsAudience, "--role", h.roleArn, "--nats", strings.Join(h.natsURLs, ","), "--nats-user", natscred.ClickHouseUser}
	for i, word := range words {
		words[i] = eventStoreShellWord(word)
	}
	return "#!/bin/sh\nexec " + strings.Join(words, " ") + " </dev/null\n"
}

const eventStoreSignInPreflight = `while read -r path pending; do
  [ "$path" = ` + eventStoreSignIn + ` ] || continue
  attempt=0
  until "$pending/new" </dev/null; do
    attempt=$((attempt + 1))
    if [ "$attempt" -ge 40 ]; then
      echo "Event-store apply refused: the reader could not sign in to NATS with this host's role in 40 tries, so the apply stopped nothing and changed no file. Read the envoy-infra lines above, fix the role, the broker's clickhouse/-/*=<role ARN> entry or natsAudience, and apply again. A reader that still signs in with a seed keeps its connection, but it cannot start again under this role: apply again before it must restart" >&2
      exit 1
    fi
    sleep 15
  done
done < "$stage/files"
`

const eventStoreTokenReset = "rm -f -- " + eventStoreTokenFile + "\n"

const eventStoreNATSEnvScript = `#!/bin/sh
# write-reader-nats-env TOKEN ENV_FILE
set -u
token=$1
env=$2
attempt=0
until [ -s "$token" ] && [ "$(stat -c %Y -- "$token")" -gt "$(date +%s)" ]; do
  attempt=$((attempt + 1))
  if [ "$attempt" -ge 120 ]; then
    echo "write-reader-nats-env: $token holds no current role token after 240 seconds; read the ` + eventStoreToken + ` log stream" >&2
    exit 1
  fi
  sleep 2
done
expiry=$(stat -c %Y -- "$token") || exit 1
value=$(cat -- "$token") || exit 1
case $value in
'' | *[!A-Za-z0-9._-]*)
  echo "write-reader-nats-env: $token holds something other than one token" >&2
  exit 1
  ;;
esac
umask 077
mkdir -p -- "${env%/*}" || exit 1
tmp=$(mktemp "$env.XXXXXX") || exit 1
if ! { printf '` + eventstore.ReaderNATSPasswordEnv + `=%s\n' "$value" >"$tmp" && touch -d "@$expiry" -- "$tmp" && mv -f -- "$tmp" "$env"; }; then
  rm -f -- "$tmp"
  exit 1
fi
`

const eventStoreTokenRestartScript = `#!/bin/sh
# restart-reader-on-renewal TOKEN ENV_FILE UNIT
set -u
token=$1
env=$2
unit=$3
[ -s "$token" ] || exit 0
renewed=$(stat -c %Y -- "$token" 2>/dev/null) || exit 0
held=$(stat -c %Y -- "$env" 2>/dev/null || echo 0)
[ "$renewed" -gt "$held" ] || exit 0
systemctl is-active --quiet "$unit" || exit 0
echo "Restarting $unit: $token expires later than the token it holds" >&2
systemctl --no-block try-restart "$unit"
`
