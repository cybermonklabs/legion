package gcp

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/cybermonklabs/legion/packages/envoy/infra/hubfile"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

const (
	clusteredHubRecoveryPort           = 4322
	clusteredHubRecoveryUser           = "administrator"
	clusteredHubRecoveryConf           = "recovery.conf"
	clusteredHubRecoveryConfAnnotation = "envoy-infra.sjawhar.dev/recovery-conf"
	clusteredHubRecoveryLabel          = "envoy-infra.sjawhar.dev/recovery"
	clusteredHubRecoverySwitch         = "recovery-switch"
	clusteredHubStartConf              = "/var/run/nats/start.conf"

	clusteredHubStartScript = `set -e
switch=/etc/nats-recovery
until [ -e "$switch/..data" ]; do
  echo "$POD_NAME: the recovery switch is not mounted yet"
  sleep 1
done
while :; do
  conf=nats.conf reason=
  administrator=$(cat "$switch/..data/administrator" 2>/dev/null) || administrator=
  if [ -e "$switch/..data/administrator" ] || [ -L "$switch/administrator" ]; then
    conf=recovery.conf
    printf %s "$administrator" | tr '\n' ' ' | grep -qxE '[$]2[abxy][$][0-9]{2}[$][./A-Za-z0-9]{53}' ||
      reason="its entry administrator is no bcrypt hash, or cannot be read"
  fi
  if names=$(cat "$switch/..data/wait" 2>/dev/null); then
    ! printf %s "$names" | tr -c 'a-z0-9-' '\n' | grep -qxF "$POD_NAME" || reason="${reason:-its entry wait names this server}"
  elif [ -e "$switch/..data/wait" ] || [ -L "$switch/wait" ]; then
    reason="${reason:-its entry wait cannot be read}"
  fi
  [ -n "$reason" ] || break
  echo "$POD_NAME waits and does not start NATS. The recovery switch: $reason"
  sleep 5
done
if [ "$conf" = recovery.conf ]; then
  { printf 'RECOVERY_ADMINISTRATOR: "%s"\n' "$administrator"; cat /etc/nats-config/recovery.conf; } >/var/run/nats/start.conf
  echo "$POD_NAME starts NATS with the RECOVERY FILE: only the administrator signs in, on port 4322"
else
  echo 'include ../../../etc/nats-config/nats.conf' >/var/run/nats/start.conf
  echo "$POD_NAME starts NATS with the normal file"
fi
`
)

func clusteredHubRecoverySwitchName(release string) string { return release + "-recovery" }

func clusteredHubRecoverySelector(release string) map[string]string {
	return map[string]string{clusteredHubRecoveryLabel: release}
}

func newClusteredHubRecoverySwitch(ctx *pulumi.Context, s clusteredHubSettings, opts ...pulumi.ResourceOption) error {
	name := clusteredHubRecoverySwitchName(s.name)
	_, err := corev1.NewConfigMap(ctx, name, &corev1.ConfigMapArgs{Metadata: objectMeta(name, s.namespace)},
		append(opts, pulumi.IgnoreChanges([]string{"data"}))...)
	return err
}

func clusteredHubRecoverySignIn(s clusteredHubSettings) (map[string]any, error) {
	signIn := func(user string) []any {
		return []any{map[string]any{"user": user, "password": "<< $RECOVERY_ADMINISTRATOR >>"}}
	}
	if s.fileConfigMap == "" {
		return map[string]any{"authorization": map[string]any{"users": signIn(clusteredHubRecoveryUser)}}, nil
	}
	graph, err := natslayout.DeclaredGraphOf([]byte(s.authConf))
	if err != nil {
		return nil, err
	}
	accounts := map[string]any{}
	for _, name := range slices.Sorted(maps.Keys(graph.Accounts)) {
		account := map[string]any{}
		if jetStream, stores := graph.Accounts[name]["jetstream"]; stores {
			user := clusteredHubRecoveryUser
			if name != natslayout.SourceGlobal {
				user += "-" + name
			}
			account["jetstream"], account["users"] = jetStream, signIn(user)
		}
		accounts[name] = account
	}
	return map[string]any{"accounts": accounts}, nil
}

func clusteredHubRecoveryConfTemplate(s clusteredHubSettings) (string, error) {
	signIn, err := clusteredHubRecoverySignIn(s)
	if err != nil {
		return "", err
	}
	signIn["port"] = clusteredHubRecoveryPort
	changes, err := json.Marshal(signIn)
	if err != nil {
		return "", err
	}
	return clusteredHubConfigRead +
		`{{ $config = mergeOverwrite (omit $config "$include" "websocket") (` + fmt.Sprintf("%q", changes) + ` | fromJson) }}` +
		clusteredHubConfigText, nil
}

func clusteredHubStartContainer(s clusteredHubSettings) pulumi.Map {
	config := "config"
	if s.fileConfigMap != "" {
		config = hubfile.OwnVolume
	}
	mount := func(volume, path string) pulumi.Map {
		return pulumi.Map{"name": pulumi.String(volume), "mountPath": pulumi.String(path)}
	}
	return pulumi.Map{
		"name":    pulumi.String(clusteredHubRecoverySwitch),
		"image":   pulumi.String(s.images.reloader),
		"command": pulumi.Array{pulumi.String("/bin/sh"), pulumi.String("-c"), pulumi.String(clusteredHubStartScript)},
		"env": pulumi.Array{pulumi.Map{
			"name": pulumi.String("POD_NAME"), "valueFrom": pulumi.Map{"fieldRef": pulumi.Map{"fieldPath": pulumi.String("metadata.name")}},
		}},
		"resources": chartResources(clusteredHubReloaderCPU, clusteredHubReloaderMemory),
		"volumeMounts": pulumi.Array{
			mount(config, "/etc/nats-config"), mount("pid", "/var/run/nats"), mount(clusteredHubRecoverySwitch, "/etc/nats-recovery"),
		},
	}
}

func clusteredHubRecoveryVolume(s clusteredHubSettings) pulumi.Map {
	return pulumi.Map{"op": pulumi.String("add"), "path": pulumi.String("/spec/volumes/-"), "value": pulumi.Map{
		"name": pulumi.String(clusteredHubRecoverySwitch),
		"configMap": pulumi.Map{
			"name": pulumi.String(clusteredHubRecoverySwitchName(s.name)), "optional": pulumi.Bool(true),
		},
	}}
}
