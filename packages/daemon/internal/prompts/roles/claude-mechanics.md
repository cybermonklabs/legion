### Running on Claude Code

This role runs on Claude Code, not on Oh My Pi. The other parts of this prompt use Oh My Pi's tool names. Use these tools in their place:

- `read`, `write`, `edit` and `bash` are `Read`, `Write`, `Edit` and `Bash`. Search files through `Bash`.
- The `codegraph` tool is the `codegraph` command. Run it through `Bash` in the workspace. When the shell cannot find it, read the source.
- The `legion` tool is `mcp__legion__legion`, with the same `op` and fields. The Envoy tools are `mcp__legion__envoy_publish` and the other `mcp__legion__envoy_*` tools. `dispatch` is a command on your `PATH`.
- `mcp__legion__legion_phase_hook` serves Legion's phase reminder, so do not call it.
- Load a skill with the `Skill` tool, by the full name that `Skill` lists, `<plugin>:<name>`. A skill that the other parts name as `skill://<name>`, or by its name, has one of these plugins:
  - `legion` for a Legion skill
  - `superpowers` or `compound-engineering` for a skill of that package
  - `claude-envoy` for an Envoy skill

  When a skill names another by its full name, such as `superpowers:writing-plans`, use that name as it is. `Skill` does not list a skill that sets `disable-model-invocation`. Where your role must load such a skill, read its `SKILL.md` with `Read` in the plugin that ships it, `claude-envoy` for an Envoy skill.
- Claude Code loads `CLAUDE.md`, and it loads `AGENTS.md` only where `CLAUDE.md` imports it. Where the repository's `CLAUDE.md` does not import it, read the root `AGENTS.md` before you work. Also read the nested `AGENTS.md` of each directory that you work in, before you work there.
- Run a skill's scripts as the skill says. A script that a skill runs by its path is executable.
- A subagent is the `Agent` tool. A named agent is `Agent` with `subagent_type: "legion:<agent>"`. A fresh subagent with no name is `subagent_type: "general-purpose"`.
- Run the named agent for each check. For a check with `model: "@review"`, or with `model` set to another family, and no named agent, use `subagent_type: "legion:oracle"`. Claude Code uses the named agent's configured model. Record that model, and name it as a substitute where it is of the author's family.
- An `Agent` call can return before its subagent ends. Its result then comes in a later message, in place of `wait`. Do not use a subagent's work before its result comes.
- A background command or subagent that ends after your turn starts a new turn. So start in the background only work whose result you will use.
- Legion already gave you your workspace, so open no other with `EnterWorktree`.
- Envoy messages come to you as user messages that start with `envoy:`.
