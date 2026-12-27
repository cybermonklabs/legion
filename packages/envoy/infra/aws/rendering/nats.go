package rendering

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/infra/core"
)

const (
	NatsClientPort  = 4222
	natsClusterPort = 6222
	natsMonitorPort = 8222
)

const tailnetLocalAddrPort = "127.0.0.1:41234"

type NatsContainers struct {
	NatsImage        string
	Launch           Launch
	TailscaleImage   string
	TailnetHostname  string
	TailnetTags      []string
	TailnetEphemeral bool
	TailnetSecretArn string
	LogGroup         string
	Region           string
	EcsExec          bool
	FloorCensus      *core.FloorCensus
}

func NatsContainerDefinitions(c NatsContainers) string {
	nats := core.Object{
		{Key: "name", Value: "nats"},
		{Key: "image", Value: c.NatsImage},
		{Key: "essential", Value: true},
	}
	nats = append(nats, c.Launch.fields...)
	nats = append(nats,
		core.Field{Key: "portMappings", Value: []core.Object{
			portMapping(NatsClientPort), portMapping(natsClusterPort), portMapping(natsMonitorPort),
		}},
		core.Field{Key: "mountPoints", Value: []core.Object{mountPoint("nats-data", "/data")}},
		core.Field{Key: "healthCheck", Value: healthCheck(
			fmt.Sprintf("wget -qO- http://%s:%d/healthz || exit 1", c.Launch.monitorHost(), natsMonitorPort), 30)},
		core.Field{Key: "logConfiguration", Value: logConfiguration(c.LogGroup, c.Region, "nats")},
	)
	nats = append(nats, EcsExecLabels(c.EcsExec)...)

	script := strings.Join([]string{
		"set -eu;",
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
	containers := []core.Object{nats, sidecar}
	if c.FloorCensus != nil {
		containers = append(containers, floorCensus(c))
	}
	return core.PyJSON(containers, core.PyJSONOptions{EnsureASCII: true})
}

// floorCensus is not essential: a census that ends raises its own alert, and must not stop the hub.
func floorCensus(c NatsContainers) core.Object {
	var variables []core.Object
	for _, e := range c.FloorCensus.Env(natsMonitorPort) {
		variables = append(variables, environment(e[0], e[1]))
	}
	return core.Object{
		{Key: "name", Value: "floor-census"},
		{Key: "image", Value: c.FloorCensus.Image},
		{Key: "essential", Value: false},
		{Key: "entryPoint", Value: []string{core.FloorCensusProgram}},
		{Key: "environment", Value: variables},
		{Key: "portMappings", Value: []core.Object{portMapping(core.FloorCensusSeriesPort)}},
		{Key: "logConfiguration", Value: logConfiguration(c.LogGroup, c.Region, "floor-census")},
	}
}

type Launch struct {
	fields            []core.Field
	monitorOnLoopback bool
}

func (l Launch) monitorHost() string {
	if l.monitorOnLoopback {
		return core.PrivateMonitorHost
	}
	return "localhost"
}

func NatsLaunch(authorization *core.Authorization, header, serverArgs []string, configPath string) (Launch, error) {
	if authorization == nil {
		return Launch{fields: []core.Field{{Key: "command", Value: append([]string{"nats-server"}, serverArgs...)}}}, nil
	}
	script, err := authorization.StartScript(header, serverArgs, configPath)
	if err != nil {
		return Launch{}, err
	}
	return Launch{
		fields: []core.Field{
			{Key: "entryPoint", Value: []string{"/bin/sh", "-c"}},
			{Key: "command", Value: []string{script}},
		},
		monitorOnLoopback: authorization.PrivateProjects,
	}, nil
}
