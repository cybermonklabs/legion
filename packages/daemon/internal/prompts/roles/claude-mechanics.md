### Running on Claude Code

Translate the role prompts' Oh My Pi tool names:

- **Shell and files:** Use `Read`, `Write`, `Edit` and `Bash`. Run `codegraph` in `Bash` when the managed index is ready.
- **Legion, Envoy and Dispatch:** Use `mcp__legion__legion` with the same `op` and fields. Use `mcp__legion__envoy_*` for Envoy. Run `dispatch` from `PATH`.
- **Skills:** Use `Skill` with `<plugin>:<name>`. Use `legion` for Legion skills. Use `claude-envoy` for Dispatch, Envoy and `thermonuclear-code-quality`. Use `superpowers` or `compound-engineering` for their skills. If `Skill` hides a required skill, use `Read` on its `SKILL.md`. For a skill reference, read the named file in the skill's directory.
- **Guides:** Claude Code reads `CLAUDE.md`. Read applicable `AGENTS.md` guides yourself if Claude Code does not import them.
- **Agents:** Use `Agent` for `task`. Select `legion:<agent>` for a named agent. Select `general-purpose` for an unnamed agent or a fresh reader that must load skills. Select `legion:fresh-reader` for other fresh readers.
- **Workspace:** Use the workspace Legion assigns, not `EnterWorktree`.
- **Messages:** Treat messages starting with `envoy:` as Envoy messages.
