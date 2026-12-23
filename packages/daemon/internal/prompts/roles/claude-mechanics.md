### Running on Claude Code

This role runs on Claude Code, not on Oh My Pi. The other parts of this prompt use Oh My Pi's tool names. Use these tools in their place:

- `read`, `write`, `edit` and `bash` are `Read`, `Write`, `Edit` and `Bash`. Search files through `Bash`.
- The `codegraph` tool is the `codegraph` command. Run it through `Bash` in the issue's workspace, `$LEGION_WORKSPACE`. When the shell cannot find it, read the repository's source files instead.
- The `legion` tool is `mcp__legion__legion`, with the same `op` and fields. The Envoy tools are `mcp__legion__envoy_publish` and the other `mcp__legion__envoy_*` tools. `dispatch` is a command on your `PATH`. `mcp__legion__legion_phase_hook` serves Legion's phase reminder, so do not call it.
- Load a skill with the `Skill` tool, by the full name that it lists, `<plugin>:<name>`. A skill that the other parts name as `skill://<name>` is in one of these plugins:
  - `legion` for a Legion skill
  - `superpowers` or `compound-engineering` for a skill of that package
  - `claude-envoy` for a Dispatch or Envoy skill, or `skill://thermonuclear-code-quality`

  When a skill names another by its full name, such as `superpowers:writing-plans`, use that name. `Skill` does not list a skill that sets `disable-model-invocation`. Where your role must load one, read its `SKILL.md` with `Read` in the plugin that ships it. `skill://<name>/<path>` is the file `<path>` in that skill's directory; read it with `Read`.
- Claude Code loads `CLAUDE.md`, and loads `AGENTS.md` only where `CLAUDE.md` imports it.
- A script that a skill runs by its path is executable. Run it as the skill says.
- A subagent is the `Agent` tool. A named agent is `subagent_type: "legion:<agent>"`. Any other subagent is `subagent_type: "general-purpose"`. A `task(agent="fresh-reader")` whose brief tells it to load a skill is `general-purpose` too, which has the `Skill` tool. Any other fresh reader is `legion:fresh-reader`.
- An `Agent` call can return before its subagent ends. Its result then comes in a later message, in place of `wait`. Do not use a subagent's work before its result comes.
- A background command or subagent that ends after your turn starts a new turn. So start in the background only work whose result you will use.
- Legion gave you your workspace, so open no other with `EnterWorktree`.
- Envoy messages come to you as user messages that start with `envoy:`.
