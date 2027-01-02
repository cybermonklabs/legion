### Running on Claude Code

- Use `Read`, `Write`, `Edit` and `Bash`. Run `codegraph` in `Bash` when the managed index is ready. If the index cannot answer, search and read the source.
- Use `mcp__legion__legion` with the same `op` and fields. Use `mcp__legion__envoy_*` for Envoy. Run `dispatch` from `PATH`. <!-- task_by_command: no -->
- Use `mcp__legion__envoy_*` for Envoy if you have those tools. If you do not, run `envoy` from `PATH`: `envoy --help` lists its commands. Where a skill names an `envoy_*` tool, use the command that does the same. Run `dispatch` from `PATH`. <!-- task_by_command: yes -->
- Use `Skill` with `<plugin>:<name>`. Use `legion` for Legion skills. Use `claude-envoy` for Dispatch, Envoy and `thermonuclear-code-quality`. Use `superpowers` or `compound-engineering` for their skills. If you cannot invoke a required skill with `Skill`, use `Read` on its `SKILL.md`. <!-- task_by_command: no -->
- `skill://<name>` in a text means the skill `<name>`. Use `Skill` with the name of the skill alone, also where a text puts a plugin's name before it, such as `superpowers:`. The skills for Dispatch, Envoy and keys have no prefix either: `using-dispatch`, `asking-well`, `dispatch-writing-specs`, `plain-words`, `envoy` and `agent-secrets`. If `Skill` does not know one of them, use `claude-envoy:<name>`. If `Skill` refuses a skill of your role, use `Read` on `$CLAUDE_CONFIG_DIR/skills/<name>/SKILL.md`. <!-- task_by_command: yes -->
- Read applicable `AGENTS.md` guides yourself if Claude Code does not import them.
- Use `Agent` for `task`. For a fresh reader that needs to load skills, select `general-purpose`. For other fresh readers, select `legion:fresh-reader`. For other tasks, select `legion:<agent>` if the task names an agent, or `general-purpose` if it does not. <!-- task_by_command: no -->
- Use `Agent` for `task`. For a fresh reader that needs to load skills, select `general-purpose`. For other fresh readers, select `fresh-reader`. For other tasks, select the agent that the task names, by that name alone, or `general-purpose` if it names none. <!-- task_by_command: yes -->
- Use the workspace named in your brief for delivery. Prepare it with the brief's command rather than `EnterWorktree`. For recovery, follow “Recovery push” under “In an issue's pod”.
- Treat messages starting with `envoy:` or `Envoy message` as Envoy messages.
