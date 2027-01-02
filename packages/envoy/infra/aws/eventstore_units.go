package aws

import (
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/infra/eventstore"
)

const (
	eventStoreKeeperService = "event-store-keeper.service"
	eventStoreKeeperFile    = eventStoreHostDir + "/" + eventstore.KeeperConfigFile
	eventStoreKeeperDiskGb  = 10
)

func (h eventStoreHost) recoveryGate() []string {
	if len(h.keeperHosts) == 0 {
		return nil
	}
	return []string{
		"ExecCondition=" + unitCommand("/bin/sh", "-c",
			"[ ! -d "+eventStoreDataDir+"/coordination ] || [ -f "+eventStoreDataDir+"/.ensemble-recovered ]"),
	}
}

func (h eventStoreHost) backupUnit() string {
	lines := []string{
		"[Unit]",
		"Description=Back up the ClickHouse event store to Amazon S3",
		"After=" + eventStoreServerService,
		"",
		"[Service]",
		"Type=oneshot",
		"TimeoutStartSec=3h",
	}
	lines = append(lines, h.recoveryGate()...)
	return systemdUnit(append(lines,
		"ExecStart="+unitCommand("/usr/bin/docker", "exec",
			"-e", eventstore.BackupHostEnv+"=127.0.0.1",
			"-e", eventstore.BackupPortEnv+"="+strconv.Itoa(eventstore.NativePort),
			"-e", eventstore.BackupClientConfigEnv+"="+eventstore.ScriptsDir+"/"+eventStoreBackupClient,
			"-e", eventstore.BackupURLEnv+"="+h.backupURL,
			eventStoreServer, "/bin/bash", eventstore.ScriptsDir+"/"+eventstore.BackupScriptFile))...)
}

func eventStoreBackupTimerUnit() string {
	return systemdUnit(
		"[Unit]",
		"Description=Run the ClickHouse event store backup daily",
		"",
		"[Timer]",
		"OnCalendar=*-*-* 03:25:00 UTC",
		"Persistent=true",
		"",
		"[Install]",
		"WantedBy=timers.target",
	)
}

func livenessUnits(name, service string, port int) []unitFile {
	return []unitFile{
		{name + ".service", systemdUnit(
			"[Unit]",
			"Description=Check the liveness of "+service,
			"",
			"[Service]",
			"Type=oneshot",
			"TimeoutStartSec=35",
			"ExecStart="+unitCommand(eventStoreLiveness, service, strconv.Itoa(port)),
		)},
		{name + ".timer", systemdUnit(
			"[Unit]",
			"Description=Check "+service+" every 30 seconds",
			"",
			"[Timer]",
			"OnBootSec=3min",
			"OnUnitInactiveSec=30s",
			"AccuracySec=1s",
			"",
			"[Install]",
			"WantedBy=timers.target",
		)},
	}
}

const eventStoreLivenessScript = `#!/bin/sh
set -eu
unit=$1
port=$2
systemctl is-active --quiet "$unit" || exit 0
invocation=$(systemctl show --property=InvocationID --value "$unit")
entered=$(systemctl show --property=ActiveEnterTimestamp --value "$unit")
started=$(date --date="$entered" +%s) || exit 0
now=$(date +%s)
[ "$((now - started))" -ge 600 ] || exit 0
if ! curl --noproxy '*' --fail --silent --show-error --output /dev/null --max-time 5 \
    --retry 2 --retry-all-errors --retry-delay 5 --retry-max-time 25 "http://127.0.0.1:$port/ping"; then
    [ "$invocation" = "$(systemctl show --property=InvocationID --value "$unit")" ] || exit 0
    echo "Requesting restart of $unit after /ping failed" >&2
    systemctl --no-block try-restart "$unit"
fi
`

func keeperCommandDocument(volumeID, image string, id int, hosts []string) (string, error) {
	files := []hostFile{
		{Path: eventStoreKeeperFile, Permissions: "0644", Content: eventstore.KeeperConfigXML(hosts)},
		{Path: eventStoreMountData, Permissions: "0755", Content: mountDataScript},
	}
	data := eventStoreHost{volumeID: volumeID, diskSizeGb: eventStoreKeeperDiskGb}
	units := []unitFile{{eventStoreDataService, data.dataUnit()}, {eventStoreKeeperService, keeperUnit(image, id)}}
	probe := []string{"timeout", "5"}
	for _, arg := range eventstore.KeeperReadyCommand() {
		probe = append(probe, eventStoreShellWord(arg))
	}
	return renderEventStoreCommand(files, units, eventStoreKeeperService, nil, []string{eventStoreKeeperService},
		[]string{image}, eventStoreSteps{probe: `[ "$previous" = no ] || ` + strings.Join(probe, " ")})
}

func keeperUnit(image string, id int) string {
	const container = "event-store-keeper"
	run := []string{"/usr/bin/docker", "run", "--rm", "--name", container, "--network", "host", "--log-driver", "local",
		"--user", strconv.Itoa(eventstore.ServerUID), "-e", eventstore.KeeperServerIDEnv + "=" + strconv.Itoa(id),
		"-v", eventStoreDataDir + ":" + eventstore.KeeperDataDir,
		"-v", eventStoreKeeperFile + ":" + eventstore.KeeperConfigDir + "/" + eventstore.KeeperConfigFile + ":ro",
		"--entrypoint", "clickhouse", image}
	return systemdUnit(
		"[Unit]",
		"Description=ClickHouse Keeper for the event store",
		"Requires=docker.service "+eventStoreDataService,
		"Wants=network-online.target",
		"After=docker.service network-online.target "+eventStoreDataService,
		"",
		"[Service]",
		"ExecStartPre=/usr/bin/mountpoint -q "+eventStoreDataMount,
		"ExecStartPre="+unitCommand("/usr/bin/chown", strconv.Itoa(eventstore.ServerUID), eventStoreDataDir),
		"ExecStartPre=-/usr/bin/docker rm -f "+container,
		"ExecStart="+unitCommand(append(run, eventstore.KeeperArgs()[1:]...)...),
		"ExecStop=/usr/bin/docker stop -t 30 "+container,
		"TimeoutStopSec=45",
		"Restart=always",
		"RestartSec=10",
		"",
		"[Install]",
		"WantedBy=multi-user.target",
	)
}
