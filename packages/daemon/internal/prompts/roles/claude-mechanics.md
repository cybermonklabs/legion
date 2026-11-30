## Running on Claude Code

This role runs on Claude Code, not on Oh My Pi. The other parts of this prompt use Oh My Pi's tool names. Use these tools in their place:

- `read`, `write`, `edit` and `bash` are `Read`, `Write`, `Edit` and `Bash`. Search files through `Bash`.
- The `codegraph` tool is the `codegraph` command. Run it through `Bash` in the workspace. When the shell cannot find it, read the source.
- The `legion` tool is `mcp__legion__legion`, with the same `op` and fields. The Envoy tools are `mcp__legion__envoy_publish` and the other `mcp__legion__envoy_*` tools. `dispatch` is a command on your `PATH`.
- Do not call `mcp__legion__legion_phase_hook`. It is the hook of Legion's phase reminder, not a tool for you.
- Load a skill with the `Skill` tool, by the full name that `Skill` lists, `<plugin>:<name>`. For a skill that the other parts name as `skill://<name>` or by its name, the plugin is `legion` for a Legion skill, `superpowers` or `compound-engineering` for a skill of that package, and `claude-envoy` for an Envoy skill. When a skill names another by its full name, such as `superpowers:writing-plans`, use that name as it is.
- Run a skill's scripts as the skill says. A script that a skill runs by its path is executable.
- A subagent is the `Agent` tool. A named agent is `Agent` with `subagent_type: "legion:<agent>"`. A fresh subagent with no name is `subagent_type: "general-purpose"`.
- Each subagent here runs on a Claude model. A `model` in the other parts does not apply, and neither does a named agent's model on Oh My Pi. So a check on another model family also runs on Claude. Run the check once, on the agent that the other parts name or on a fresh subagent. Do not run it again for its model. In the step's record, say that it ran on a Claude model.
- An `Agent` call can return before its subagent ends. Its result then comes in a later message. Do not use a subagent's work before its result comes.
- A background command or subagent that ends after your turn starts a new turn. So start in the background only work whose result you will use.
- Do not use `EnterWorktree`.
- Envoy messages come to you as user messages that start with `envoy:`.
