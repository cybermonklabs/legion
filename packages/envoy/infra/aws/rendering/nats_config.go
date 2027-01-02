package rendering

import (
	"fmt"
	"math"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
)

const (
	NatsRoutePort     = 6222
	NatsWebsocketPort = 8443
	routePasswordEnv  = "ENVOY_NATS_ROUTE_PASSWORD"
)

// NatsMemberConfig configures one ECS task's NATS identity, store and private listeners.
type NatsMemberConfig struct {
	Name           string   `json:"name"`
	Cluster        string   `json:"cluster"`
	WebsocketHost  string   `json:"websocketHost"`
	Routes         []string `json:"routes"`
	MaxFileStoreGb int      `json:"maxFileStoreGb"`
	Primary        bool     `json:"primary"`
	SyncAlways     bool     `json:"syncAlways"`
}

var (
	routeHost        = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9.-]*[a-zA-Z0-9])?$`)
	singleServerName = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	natsClusterName  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,248}$`)
)

// Member renders a fenced startup on the existing store mount and the task's local readiness probe.
func (l Launch) Member(c NatsMemberConfig) (Launch, error) {
	args, store, oldName, err := memberServerArgs(l.serverArgs)
	if err != nil {
		return Launch{}, err
	}
	name := c.Name
	if c.Primary && oldName != "" {
		name = oldName
	}
	if c.Cluster != "" && !routeHost.MatchString(name) {
		return Launch{}, core.InputErrorf("primaryServerName", "primaryServerName: the NATS server name of a cluster member, from primaryServerName, tailnetHostname or the server name in serverArgs, must contain only letters, digits, hyphens and dots")
	}
	if c.Cluster == "" && !singleServerName.MatchString(name) {
		return Launch{}, core.InputErrorf("primaryServerName", "primaryServerName: the NATS server name, from primaryServerName, tailnetHostname or the server name in serverArgs, must contain only letters, digits, underscores, hyphens and dots")
	}
	if c.Cluster != "" && !natsClusterName.MatchString(c.Cluster) {
		return Launch{}, core.InputErrorf("cluster", "cluster must contain only letters, digits, hyphens and underscores and have at most 248 characters")
	}
	if c.MaxFileStoreGb < 0 || int64(c.MaxFileStoreGb) > math.MaxInt64>>30 {
		return Launch{}, core.InputErrorf("maxFileStoreGb", "maxFileStoreGb must be a positive GiB value that fits in a signed 64-bit byte count, or unset for a single member")
	}
	if c.MaxFileStoreGb == 0 && c.Cluster != "" {
		return Launch{}, core.InputErrorf("maxFileStoreGb", "maxFileStoreGb is required for a cluster member: give a positive GiB value")
	}
	authorization := *l.authorization
	if c.WebsocketHost != "" {
		authorization.StaticUsersTCPOnly = true
	}
	config, err := authorization.AWSConfig(l.header)
	if err != nil {
		return Launch{}, err
	}
	var settings strings.Builder
	fmt.Fprintf(&settings, "\nserver_name: %s\nport: %d\njetstream {\n  store_dir: %s\n", strconv.Quote(name), NatsClientPort, strconv.Quote(store))
	if c.MaxFileStoreGb > 0 {
		fmt.Fprintf(&settings, "  max_file_store: %d\n", int64(c.MaxFileStoreGb)<<30)
	}
	settings.WriteString("  max_memory_store: 1\n")
	if c.SyncAlways {
		settings.WriteString("  sync_interval: always\n")
	}
	settings.WriteString("}\n")
	if !authorization.PrivateProjects {
		fmt.Fprintf(&settings, "http: \"127.0.0.1:%d\"\n", natsMonitorPort)
	} else {
		args = append(args, "--http_port", strconv.Itoa(natsMonitorPort))
	}
	if c.WebsocketHost != "" {
		fmt.Fprintf(&settings, "websocket {\n  port: %d\n  no_tls: true\n  advertise: %s\n  allowed_origins: [%s]\n}\n", NatsWebsocketPort, strconv.Quote(c.WebsocketHost+":443"), strconv.Quote("https://"+c.WebsocketHost))
	}
	if c.Cluster != "" && c.SyncAlways {
		return Launch{}, core.InputErrorf("syncAlways", "syncAlways requires a single NATS member")
	}
	for _, route := range c.Routes {
		if !routeHost.MatchString(route) {
			return Launch{}, core.InputErrorf("cloudMapNamespaceName", "a cluster route needs a DNS name")
		}
	}

	command := append([]string{"nats-server", "--config", l.configPath}, args...)
	writeConfig := "printf '%s' " + core.ShellQuote(config+settings.String()) + " > " + core.ShellQuote(l.configPath)
	locked := "set -eu\numask 077\nexec 9<>/data/.envoy-nats-writer.lock\n/bin/busybox flock -x 9\n"
	var startup string
	if c.Cluster != "" {
		startup = routePasswordCheck + "\n" + clusterStoreGuard(store, c.Cluster, name) + "\n" + writeConfig + "\n" + clusterConfigScript(c, l.configPath)
	} else {
		startup = clusterStoreGuard(store, "", name) + "\n" + writeConfig
	}
	return Launch{
		Script:        locked + startup + "\nexec " + core.ShellJoin(command),
		ServerName:    name,
		healthCommand: memberHealthCommand(c.Cluster != "" && c.Primary),
	}, nil
}

func memberServerArgs(args []string) (rest []string, store, serverName string, err error) {
	store = "/data"
	for i := 0; i < len(args); i++ {
		arg := args[i]
		flag, value, hasValue := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		if !strings.HasPrefix(arg, "-") {
			return nil, "", "", core.InputErrorf("serverArgs", "serverArgs[%d] is not a supported NATS flag", i)
		}
		switch flag {
		case "jetstream", "js":
			if hasValue && value != "true" {
				return nil, "", "", core.InputErrorf("serverArgs", "JetStream must stay enabled")
			}
			continue
		case "store_dir", "sd", "name", "server_name", "n", "port", "p", "http_port", "m":
			if !hasValue {
				if i+1 == len(args) || strings.HasPrefix(args[i+1], "-") {
					return nil, "", "", core.InputErrorf("serverArgs", "serverArgs[%d] needs a value", i)
				}
				i++
				value = args[i]
			}
			switch flag {
			case "store_dir", "sd":
				if value != path.Clean(value) || (value != "/data" && !strings.HasPrefix(value, "/data/")) {
					return nil, "", "", core.InputErrorf("serverArgs", "JetStream's store directory must be under its /data mount")
				}
				store = value
			case "name", "server_name", "n":
				serverName = value
			case "port", "p":
				if value != "4222" {
					return nil, "", "", core.InputErrorf("serverArgs", "the NATS client port must be 4222")
				}
			case "http_port", "m":
				if value != "8222" {
					return nil, "", "", core.InputErrorf("serverArgs", "the NATS monitor port must be 8222")
				}
			}
		case "D", "V", "DV", "debug", "trace", "trace_verbose":
			rest = append(rest, arg)
		default:
			return nil, "", "", core.InputErrorf("serverArgs", "serverArgs[%d] is not a supported setting for a managed NATS member", i)
		}
	}
	return rest, store, serverName, nil
}

func clusterStoreGuard(store, cluster, name string) string {
	script := `store=` + core.ShellQuote(store) + `
mkdir -p "$store"
cluster_metadata=false
for metadata in "$store"/jetstream/*/_js_/_meta_/peers.idx; do
    if [ -s "$metadata" ]; then cluster_metadata=true; break; fi
done
identity="$store/.envoy-cluster-identity"`
	if cluster == "" {
		return script + `
if [ "$cluster_metadata" = true ] || [ -e "$identity" ]; then
    echo 'Refusing to open a clustered JetStream store in standalone mode' >&2
    exit 1
fi`
	}
	return script + `
if [ "$cluster_metadata" = false ]; then
    for stream in "$store"/jetstream/*/streams/*; do
        [ ! -d "$stream" ] || { echo 'Refusing to open a standalone JetStream store as a cluster member. Keep natsReplicas at 1 until its streams are migrated.' >&2; exit 1; }
    done
fi
expected=` + core.ShellQuote(cluster+"/"+name) + `
if [ -e "$identity" ]; then
    [ "$(cat "$identity")" = "$expected" ] || { echo 'Refusing to change the name of a clustered JetStream member' >&2; exit 1; }
else
    printf '%s\n' "$expected" > "$identity.next"
    mv "$identity.next" "$identity"
fi`
}

const routePasswordCheck = `case "${ENVOY_NATS_ROUTE_PASSWORD:-}" in
    ''|*[!A-Za-z0-9_-]*) echo 'Invalid NATS route password: use 32 or more URL-safe characters' >&2; exit 1;;
esac
[ "${#ENVOY_NATS_ROUTE_PASSWORD}" -ge 32 ] || { echo 'Invalid NATS route password: use 32 or more URL-safe characters' >&2; exit 1; }`

func clusterConfigScript(c NatsMemberConfig, configPath string) string {
	const password = `"$ENVOY_NATS_ROUTE_PASSWORD"`
	header := fmt.Sprintf("cluster {\n  name: %s\n  listen: 0.0.0.0:%d\n  no_advertise: true\n  ping_interval: %s\n  ping_max: %d",
		strconv.Quote(c.Cluster), NatsRoutePort, strconv.Quote(core.RoutePingInterval), core.RoutePingMax)
	lines := []string{
		core.ShellQuote(header),
		core.ShellQuote(`  authorization { user: route; password: "`) + password + core.ShellQuote(`" }`),
		core.ShellQuote("  routes: ["),
	}
	for _, route := range c.Routes {
		suffix := fmt.Sprintf("@%s:%d\",", route, NatsRoutePort)
		lines = append(lines, core.ShellQuote(`    "nats-route://route:`)+password+core.ShellQuote(suffix))
	}
	lines = append(lines, core.ShellQuote("  ]\n}"))
	return "printf '%s\\n' " + strings.Join(lines, " ") + " >> " + core.ShellQuote(configPath) + "\nunset " + routePasswordEnv
}

func memberHealthCommand(bootstrap bool) string {
	full := "wget -qO- http://127.0.0.1:8222/healthz"
	if !bootstrap {
		return full + " || exit 1"
	}
	return "if " + full + "; then touch /data/.envoy-cluster-healthy; " +
		"elif [ -e /data/.envoy-cluster-healthy ]; then exit 1; " +
		"else wget -qO- 'http://127.0.0.1:8222/healthz?js-enabled-only=true' || exit 1; fi"
}
