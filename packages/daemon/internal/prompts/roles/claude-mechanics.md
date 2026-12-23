### Running on Claude Code

Use these Claude Code equivalents for Oh My Pi tools:

- **Shell and files:** Use `Read`, `Write`, `Edit` and `Bash`. Run `codegraph` in `Bash` when the managed index is ready.
- **Legion, Envoy and Dispatch:** Use `mcp__legion__legion` with the same `op` and fields. Use `mcp__legion__envoy_*` for Envoy. Run `dispatch` from `PATH`.
- **Skills:** Use `Skill` with `<plugin>:<name>`. Use `legion` for Legion skills. Use `claude-envoy` for Dispatch, Envoy and `thermonuclear-code-quality`. Use `superpowers` or `compound-engineering` for their skills. If you cannot invoke a required skill with `Skill`, use `Read` on its `SKILL.md`. For a skill reference, read the named file in the skill's directory.
- **Guides:** Claude Code reads `CLAUDE.md`. Read applicable `AGENTS.md` guides yourself if Claude Code does not import them.
- **Agents:** Use `Agent` for `task`. For a fresh reader that needs to load skills, select `general-purpose`. For other fresh readers, select `legion:fresh-reader`. For other tasks, select `legion:<agent>` if the task names an agent, or `general-purpose` if it does not.
- **Workspace:** Use the workspace Legion assigns, not `EnterWorktree`.
- **Messages:** Treat messages starting with `envoy:` as Envoy messages.
