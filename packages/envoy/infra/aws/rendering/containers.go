package rendering

import (
	"fmt"
	"path"
	"strings"

	"github.com/sjawhar/envoy/infra/core"
)

func portMapping(port int) core.Object {
	return core.Object{{Key: "containerPort", Value: port}, {Key: "protocol", Value: "tcp"}}
}

func mountPoint(volume, path string) core.Object {
	return core.Object{
		{Key: "sourceVolume", Value: volume},
		{Key: "containerPath", Value: path},
		{Key: "readOnly", Value: false},
	}
}

func healthCheck(command string, startPeriod int) core.Object {
	return core.Object{
		{Key: "command", Value: []string{"CMD-SHELL", command}},
		{Key: "interval", Value: 30},
		{Key: "timeout", Value: 5},
		{Key: "retries", Value: 3},
		{Key: "startPeriod", Value: startPeriod},
	}
}

func logConfiguration(group, region, streamPrefix string) core.Object {
	return core.Object{
		{Key: "logDriver", Value: "awslogs"},
		{Key: "options", Value: core.Object{
			{Key: "awslogs-group", Value: group},
			{Key: "awslogs-region", Value: region},
			{Key: "awslogs-stream-prefix", Value: streamPrefix},
		}},
	}
}

func environment(name, value string) core.Object {
	return core.Object{{Key: "name", Value: name}, {Key: "value", Value: value}}
}

func secret(name, arn string) core.Object {
	return core.Object{{Key: "name", Value: name}, {Key: "valueFrom", Value: arn}}
}

func EcsExecLabels(enabled bool) []core.Field {
	if enabled {
		return nil
	}
	return []core.Field{{Key: "dockerLabels", Value: core.Object{{Key: "envoy-infra.ecs-exec", Value: "off"}}}}
}

// RoleTokenWaitSeconds is how long StartAfterRoleTokens waits for one file.
const RoleTokenWaitSeconds = 120

// StartAfterRoleTokens is the entry point and the command that start program once each of files holds a token.
// A program reads its NATS credential when it starts, and ends without it.
func StartAfterRoleTokens(program string, files ...string) (entryPoint, command []string) {
	script := AwaitRoleTokens(strings.TrimPrefix(path.Base(program), "envoy-")) + `
exec "$0"`
	return []string{"/bin/sh", "-ec"}, append([]string{script, program}, files...)
}

// AwaitRoleTokens is the shell text that waits until each positional parameter names a file that holds a token.
// The trap ends the shell on a stop: a container's first process has no default action for SIGTERM.
func AwaitRoleTokens(service string) string {
	return fmt.Sprintf(`trap 'exit 143' TERM INT
attempts=%d
for token_file do
    until [ -f "$token_file" ] && [ -r "$token_file" ] && [ -s "$token_file" ]; do
        if [ "$attempts" -eq 0 ]; then
            printf '%s role-token file did not become readable: %%s\n' "$token_file" >&2
            exit 1
        fi
        attempts=$((attempts - 1))
        sleep 2
    done
done`, RoleTokenWaitSeconds/2, service)
}
