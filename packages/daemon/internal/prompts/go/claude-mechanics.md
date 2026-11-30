
## Running on Claude Code

This role runs on Claude Code, not Oh My Pi. The instructions above name Oh My Pi's tools. Here they are yours:

- `read`, `write` and `edit` are `Read`, `Write` and `Edit`, and `bash` is `Bash`. There is no `grep`, `glob` or `find` tool: search with `rg` and `fd`, or `grep` and `find`, through `Bash`.
- The `codegraph` tool, which the instructions above reach with a `write` to `xd://codegraph`, is the `codegraph` command on `Bash`'s `PATH`, run from the workspace: `codegraph impact <symbol>`, `codegraph callers <symbol>`, `codegraph affected <path> --depth 1`, `codegraph explore <words>` and `codegraph status`. When the shell says that `codegraph` is not found, read the source with `rg` and `Read`.
- `skill://<name>` is a skill that you load with the `Skill` tool by that name: the Legion skills are `legion:<name>`, and Dispatch's are `claude-envoy:<name>`. `skill://<name>/<path>` is a file of that skill: read it with `Read`.
- A `task` subagent is the `Agent` tool. `task(agent="<name>")` is `Agent` with `subagent_type: "legion:<name>"`, for each agent the instructions above name. There is no `wait` tool: the `Agent` call returns its subagent's result, and a `Bash` command run with `run_in_background: true` returns its output through `BashOutput`. Read each result before you build on it.
- A `Bash` command with `run_in_background: true` runs for 30 minutes unless you pass a longer `timeout`, and for 2 hours at most. One that finishes after your turn ended wakes you into a turn of your own, so start only work that you mean to read.
- The `legion` tool is `mcp__legion__legion`, with the same `op` and fields. The Envoy tools are `mcp__legion__envoy_publish`, `mcp__legion__envoy_send` and the rest of `mcp__legion__envoy_*`. `dispatch` is a command on `Bash`'s `PATH`.
- `mcp__legion__legion_phase_hook` is Claude Code's hook endpoint for Legion's phase reminder, not a tool for you: never call it.
- Envoy deliveries reach you as user messages that begin `envoy:`. Answer them as the instructions above say.
