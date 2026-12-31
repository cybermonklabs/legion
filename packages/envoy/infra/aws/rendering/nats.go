package rendering

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/infra/core"
)

const (
	NatsClientPort  = 4222
	natsMonitorPort = 8222
)

const tailnetLocalAddrPort = "127.0.0.1:41234"

type NatsContainers struct {
	NatsImage              string
	Launch                 Launch
	TailscaleImage         string
	TailnetHostname        string
	TailnetTags            []string
	TailnetEphemeral       bool
	TailnetSecretArn       string
	LogGroup               string
	Region                 string
	EcsExec                bool
	GoMemoryLimit          string
	RoutePasswordSecretArn string
	Websocket              bool
}

func natsHealthCheck(command string) core.Object {
	return core.Object{
		{Key: "command", Value: []string{"CMD-SHELL", command}},
		{Key: "interval", Value: 30},
		{Key: "timeout", Value: 5},
		{Key: "retries", Value: 10},
		{Key: "startPeriod", Value: 300},
	}
}

func NatsContainerDefinitions(c NatsContainers) string {
	nats := core.Object{
		{Key: "name", Value: "nats"},
		{Key: "image", Value: c.NatsImage},
		{Key: "essential", Value: true},
	}
	nats = append(nats,
		core.Field{Key: "entryPoint", Value: []string{"/bin/sh", "-c"}},
		core.Field{Key: "command", Value: []string{c.Launch.Script}},
	)
	ports := []core.Object{portMapping(NatsClientPort)}
	if c.RoutePasswordSecretArn != "" {
		ports = append(ports, portMapping(NatsRoutePort))
		nats = append(nats, core.Field{Key: "secrets", Value: []core.Object{secret(routePasswordEnv, c.RoutePasswordSecretArn)}})
	}
	if c.Websocket {
		ports = append(ports, portMapping(NatsWebsocketPort))
	}
	if c.GoMemoryLimit != "" {
		nats = append(nats, core.Field{Key: "environment", Value: []core.Object{environment("GOMEMLIMIT", c.GoMemoryLimit)}})
	}
	probe := c.Launch.healthCommand
	if probe == "" {
		probe = fmt.Sprintf("wget -qO- http://%s:%d/healthz || exit 1", c.Launch.monitorHost(), natsMonitorPort)
	}
	nats = append(nats,
		core.Field{Key: "portMappings", Value: ports},
		core.Field{Key: "stopTimeout", Value: 120},
		core.Field{Key: "mountPoints", Value: []core.Object{mountPoint("nats-data", "/data")}},
		core.Field{Key: "healthCheck", Value: natsHealthCheck(probe)},
		core.Field{Key: "logConfiguration", Value: logConfiguration(c.LogGroup, c.Region, "nats")},
	)
	nats = append(nats, EcsExecLabels(c.EcsExec)...)

	script := strings.Join([]string{
		"set -eu;",
		"exec 9<>/var/lib/tailscale/.envoy-tailnet-writer.lock;",
		"/bin/busybox flock -x 9;",
		"mkdir -p /tmp/ts;",
		fmt.Sprintf(`echo '{"TCP":{"%d":{"TCPForward":"127.0.0.1:%d"}}}' > /tmp/ts/serve.json;`, NatsClientPort, NatsClientPort),
		`export TS_AUTHKEY="${TS_OAUTH_SECRET}?ephemeral=` + strconv.FormatBool(c.TailnetEphemeral) + `&preauthorized=true";`,
		"unset TS_OAUTH_SECRET;",
		"exec /usr/local/bin/containerboot",
	}, " ")
	sidecar := core.Object{
		{Key: "name", Value: "tailscale-sidecar"},
		{Key: "image", Value: c.TailscaleImage},
		{Key: "essential", Value: true},
		{Key: "entryPoint", Value: []string{"/bin/sh", "-c"}},
		{Key: "command", Value: []string{script}},
		{Key: "environment", Value: []core.Object{
			environment("TS_HOSTNAME", c.TailnetHostname),
			environment("TS_USERSPACE", "true"),
			environment("TS_STATE_DIR", "/var/lib/tailscale"),
			environment("TS_SERVE_CONFIG", "/tmp/ts/serve.json"),
			environment("TS_EXTRA_ARGS", "--advertise-tags="+strings.Join(c.TailnetTags, ",")),
			environment("TS_AUTH_ONCE", "true"),
			environment("TS_ENABLE_HEALTH_CHECK", "true"),
			environment("TS_LOCAL_ADDR_PORT", tailnetLocalAddrPort),
		}},
		{Key: "secrets", Value: []core.Object{secret("TS_OAUTH_SECRET", c.TailnetSecretArn)}},
		{Key: "mountPoints", Value: []core.Object{mountPoint("tsnet-state", "/var/lib/tailscale")}},
		{Key: "healthCheck", Value: healthCheck("wget -qO- http://"+tailnetLocalAddrPort+"/healthz || exit 1", 60)},
		{Key: "logConfiguration", Value: logConfiguration(c.LogGroup, c.Region, "tailscale-sidecar")},
	}
	return core.PyJSON([]core.Object{nats, sidecar}, core.PyJSONOptions{EnsureASCII: true})
}

type Launch struct {
	Script             string
	ServerName         string
	monitorOnLoopback  bool
	healthCommand      string
	authorization      *core.Authorization
	configPath         string
	header, serverArgs []string
}

func (l Launch) monitorHost() string {
	if l.monitorOnLoopback {
		return core.PrivateMonitorHost
	}
	return "localhost"
}

func NatsLaunch(authorization *core.Authorization, header, serverArgs []string, configPath string) (Launch, error) {
	script, err := authorization.AWSStartScript(header, serverArgs, configPath)
	if err != nil {
		return Launch{}, err
	}
	return Launch{
		Script:            script,
		monitorOnLoopback: authorization.PrivateProjects,
		authorization:     authorization,
		configPath:        configPath,
		header:            header,
		serverArgs:        serverArgs,
	}, nil
}
