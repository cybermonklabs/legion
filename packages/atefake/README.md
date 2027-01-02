# legion-atefake

A local Agent Substrate test server and the `legion-atefake` command.
`ARCHITECTURE.md` beside this file says how it is built; this file says how to run it.

## Exercise actor lifecycle calls locally

`legion-atefake` runs trusted test commands as local processes, not as isolated virtual machines.
Start the server on loopback, then create and run an actor from a second terminal:

```sh
go -C packages/atefake run ./cmd/legion-atefake serve --listen 127.0.0.1:8543 --state "$(mktemp -d)"
```

```sh
go -C packages/atefake run ./cmd/legion-atefake ctl create --actor demo
go -C packages/atefake run ./cmd/legion-atefake ctl resume --actor demo
go -C packages/atefake run ./cmd/legion-atefake ctl suspend --actor demo
go -C packages/atefake run ./cmd/legion-atefake ctl get --actor demo
```

Pass `serve --config FILE` to define template commands and worker slots.
For example, `{"templates":{"local":{"command":["sleep","60"]}},"workers":{"local":{"class":"test"}}}` defines one command and one labeled worker.
The command receives the paths `ATEFAKE_SHARE`, `ATEFAKE_VOLUME` and `ATEFAKE_METADATA`.
The last path stands in for the guest's SystemInfo mount, with `actor-name`, `atespace`, `actor-uid` and `activation-uid` files.

Set `"external_volume": true` on a template to give its actors an external volume, as Legion's templates have.
The fake acts as a server with the ExternalVolumes and EgressTCPHostnameRules preview gates on, so a create from that template needs the `Ate-Preview-Allowed: true` header, which `ctl create --preview` sends.
The actor's `status.external_volumes` names the volume `volume` at create, and gets its `ExternalVolume` at the first resume, also one that finds no worker.

On Linux the server uses a delegated cgroup v2 directory when available; set `cgroup_root` in the configuration to require one.
The fake stops a cgroup through its `cgroup.kill` file, which Linux added in 5.14: on an older kernel a found cgroup is not used, and a required one makes each resume fail.
Without a cgroup, suspend stops the process group, so it cannot freeze children that leave the group.
A freeze or thaw that takes longer than `serve --process-timeout` (default one minute) fails with `atefake.ErrFreezeTimeout` and leaves the actor suspending or resuming, so the caller can retry.
A warm resume keeps memory while that local process is alive.
Once the process dies, the fake can start a new process with the same volume, but it cannot restore a dead process's memory.
Egress policies are recorded, not enforced.
A policy write with a `tcp` rule also needs the `Ate-Preview-Allowed: true` header.

`ctl drain --worker NAME` stops new placement on that worker without signaling its actors.
Use `ctl terminate --worker NAME` to simulate worker shutdown.
It sends `SIGTERM` to the worker's actors.
When the shutdown budget expires, it stops each signaled process that still runs the signaled activation, or that a revert or delete detached from its actor.
An actor suspended or resumed on another worker since the signal keeps its process.
Use `serve --termination-budget` to shorten the budget in a test.

A module of the root Go workspace can import `github.com/sjawhar/legion/atefake`, as `packages/daemon` does: the workspace includes atefake and applies its fork replacement.
A standalone module command such as `GOWORK=off go mod tidy` does not read the workspace, so the importing module's `go.mod` needs two `replace` lines for it.
The first is the fork replacement from `packages/atefake/go.mod`, because Go does not apply a dependency's replacements.
The second is `replace github.com/sjawhar/legion/atefake => <path to packages/atefake>`, as `packages/daemon/go.mod` has.
