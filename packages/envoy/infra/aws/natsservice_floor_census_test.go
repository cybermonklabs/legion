package aws_test

import (
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
)

const floorCensusRule = "example-nats-sg-ingress-floor-census-prometheus"

var floorCensusImage = "example.registry/envoy@sha256:" + strings.Repeat("0", 64)

func natsFloorCensus() *envoyaws.NatsFloorCensusArgs {
	return &envoyaws.NatsFloorCensusArgs{
		Image: floorCensusImage, Hub: "example-bus.example-namespace.internal.example:4222",
		Clients: []envoyaws.TaskClientArgs{{Key: "prometheus", SecurityGroupId: pulumi.String("sg-prometheus")}},
	}
}

func onItsOwnGroup(args *envoyaws.NatsServiceArgs) *envoyaws.NatsServiceArgs {
	args.SecurityGroupId = nil
	args.Clients = []envoyaws.TaskClientArgs{{Key: "dispatch", SecurityGroupId: pulumi.String("sg-dispatch")}}
	return args
}

// The census runs in the server's own task and reads the monitoring port there, so the task's group
// admits nobody to that port, and beside privateProjects the port still listens on loopback alone.
// The one port it opens is that of its series, to the clients that it names.
func TestTheFloorCensusRunsInTheNatsTaskAndOpensItsMonitoringPortToNobody(t *testing.T) {
	for _, row := range []struct {
		name    string
		args    func() *envoyaws.NatsServiceArgs
		private bool
	}{
		{"with privateProjects", privateNatsService, true},
		{"without privateProjects", exampleArgs, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			const task = "example-nats-task"
			_, without := runNats(t, onItsOwnGroup(row.args()))
			args := onItsOwnGroup(row.args())
			args.FloorCensus = natsFloorCensus()
			_, with := runNats(t, args)

			containers := containerDefinitions(t, with, task)
			require.Len(t, containers, 3)
			require.Equal(t, map[string]any{
				"name": "floor-census", "image": floorCensusImage, "essential": false,
				"entryPoint": []any{"/usr/local/bin/envoy-floor-census"},
				"environment": []any{
					map[string]any{"name": "ENVOY_FLOOR_CENSUS_HUB", "value": "example-bus.example-namespace.internal.example:4222"},
					map[string]any{"name": "ENVOY_FLOOR_CENSUS_SERVERS", "value": "http://127.0.0.1:8222"},
					map[string]any{"name": "ENVOY_FLOOR_CENSUS_METRICS_ADDR", "value": ":9090"},
				},
				"portMappings": []any{map[string]any{"containerPort": 9090.0, "protocol": "tcp"}},
				"logConfiguration": map[string]any{"logDriver": "awslogs", "options": map[string]any{
					"awslogs-group": "/ecs/envoy-nats", "awslogs-region": "example-region-1", "awslogs-stream-prefix": "floor-census",
				}},
			}, containers[2])
			require.Equal(t, containerDefinitions(t, without, task), containers[:2], "floorCensus changes no other container")
			if row.private {
				require.Contains(t, containers[0]["command"].([]any)[0], "\nhttp: \"127.0.0.1:0\"\n", "monitoring listens on loopback alone")
			}

			require.Equal(t, map[string]any{
				"type": "ingress", "securityGroupId": "example-nats-sg-id", "protocol": "tcp",
				"fromPort": 9090.0, "toPort": 9090.0, "sourceSecurityGroupId": "sg-prometheus",
			}, inputsOf(t, with, floorCensusRule))
			for name, child := range with {
				if child.Type != ruleType || child.Inputs["type"].StringValue() != "ingress" {
					continue
				}
				from, to := child.Inputs["fromPort"].NumberValue(), child.Inputs["toPort"].NumberValue()
				require.False(t, from <= 8222 && 8222 <= to, "%s admits the monitoring port", name)
			}
			require.Len(t, with, len(without)+1, "floorCensus registers its client's rule alone")
			for name := range without {
				if name != task {
					require.Equal(t, inputsOf(t, without, name), inputsOf(t, with, name), "%s changes with floorCensus", name)
				}
			}
		})
	}
	t.Run("on a named group it makes no rule", func(t *testing.T) {
		args := privateNatsService()
		args.FloorCensus = natsFloorCensus()
		args.FloorCensus.Clients = nil
		_, children := runNats(t, args)
		require.Len(t, containerDefinitions(t, children, "example-nats-task"), 3)
		require.NotContains(t, children, floorCensusRule)
	})
}

func TestConstructTakesAFloorCensusClientFromAnotherResource(t *testing.T) {
	args := onItsOwnGroup(exampleArgs())
	args.FloorCensus = natsFloorCensus()
	m, _, err := construct(t, natsServiceType, "example-nats", inputs(t, args, fromUpstream), false)
	require.NoError(t, err)
	rule := childrenOf(t, m)[floorCensusRule]
	require.NotNil(t, rule.RPC, "%s is registered", floorCensusRule)
	require.Contains(t, rule.RPC.GetPropertyDependencies()["sourceSecurityGroupId"].GetUrns(), string(upstream),
		"the rule's source depends on the resource that the client's group comes from")
}

func TestNatsServiceRefusesAFloorCensusItCannotRun(t *testing.T) {
	for _, row := range []struct {
		name, input, err string
		mutate           func(*envoyaws.NatsServiceArgs)
	}{
		{"an image by tag", "floorCensus.image", "is not an image by digest", func(a *envoyaws.NatsServiceArgs) {
			a.FloorCensus.Image = "example.registry/envoy:latest"
		}},
		{"no hub", "floorCensus.hub", "one host and port", func(a *envoyaws.NatsServiceArgs) { a.FloorCensus.Hub = "" }},
		{"a hub with a credential", "floorCensus.hub", "(not echoed)", func(a *envoyaws.NatsServiceArgs) {
			a.FloorCensus.Hub = "user:example-secret@example-bus:4222"
		}},
		{"no client", "floorCensus.clients", "names no security group", func(a *envoyaws.NatsServiceArgs) { a.FloorCensus.Clients = nil }},
		{"clients beside a named group", "floorCensus.clients", "is given beside securityGroupId", func(a *envoyaws.NatsServiceArgs) {
			a.SecurityGroupId, a.Clients = pulumi.String("example-nats-sg"), nil
		}},
		{"a client's key twice", "floorCensus.clients[1].key", "must be a distinct lowercase key", func(a *envoyaws.NatsServiceArgs) {
			a.FloorCensus.Clients = append(a.FloorCensus.Clients, envoyaws.TaskClientArgs{Key: "prometheus", SecurityGroupId: pulumi.String("sg-other")})
		}},
		{"a client with no group", "floorCensus.clients[0].securityGroupId", "names no security group", func(a *envoyaws.NatsServiceArgs) {
			a.FloorCensus.Clients[0].SecurityGroupId = nil
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := onItsOwnGroup(exampleArgs())
			args.FloorCensus = natsFloorCensus()
			require.NoError(t, args.Validate())
			row.mutate(args)
			err := args.Validate()
			require.ErrorContains(t, err, row.err)
			require.NotContains(t, err.Error(), "example-secret")
			requireInputError(t, err, row.input)
		})
	}
}
