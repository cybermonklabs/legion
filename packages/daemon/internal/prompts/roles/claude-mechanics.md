### Running on Claude Code

- Use `Read`, `Write`, `Edit` and `Bash`. Run `codegraph` in `Bash` when the managed index is ready. If the index cannot answer, search and read the source.
- Run `dispatch` and `envoy` from `PATH` in `Bash`. `envoy --help` lists its commands for other agents, topics, roles and your own messages.
- `skill://<name>` in a text means the skill `<name>`. Use `Skill` with the name of the skill alone, also where a text puts a plugin's name before it, such as `superpowers:`. The skills for Dispatch, Envoy and keys have no prefix either: `using-dispatch`, `asking-well`, `dispatch-writing-specs`, `plain-words`, `envoy` and `agent-secrets`. If `Skill` refuses a skill of your role, use `Read` on `$CLAUDE_CONFIG_DIR/skills/<name>/SKILL.md`.
- Read applicable `AGENTS.md` guides yourself if Claude Code does not import them.
- Use `Agent` for `task`. For a fresh reader that needs to load skills, select `general-purpose`. For other fresh readers, select `fresh-reader`. For other tasks, select the agent that the task names, by that name alone, or `general-purpose` if it names none.
- Use the workspace named in your brief for delivery. Prepare it with the brief's command rather than `EnterWorktree`. For recovery, follow “Recovery push” under “In an issue's pod”.
- Treat messages starting with `envoy:` or `Envoy message` as Envoy messages.
