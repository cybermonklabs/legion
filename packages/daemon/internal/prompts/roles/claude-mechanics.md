### Running on Claude Code

Translate Oh My Pi tool names as follows:

- Use `Read`, `Write`, `Edit` and `Bash`. Run `codegraph` through `Bash` when the managed index is ready.
- Use `mcp__legion__legion` with the same `op` and fields. Use `mcp__legion__envoy_*` for Envoy. Run `dispatch` from `PATH`.
- Load skills with `Skill` using `<plugin>:<name>`. Use `legion` for Legion skills and `claude-envoy` for Dispatch, Envoy and `thermonuclear-code-quality`. Use `superpowers` or `compound-engineering` for their skills. If `Skill` hides a required skill, use `Read` on its `SKILL.md`. For a skill reference, read the named file in its directory.
- Claude Code reads `CLAUDE.md`. Read applicable `AGENTS.md` guides yourself if it does not import them.
- Use `Agent` for `task`. Select `legion:<agent>` for a named agent. Use `general-purpose` for an unnamed agent or a fresh reader that must load skills. Use `legion:fresh-reader` for other fresh readers.
- Use the workspace Legion assigns, not `EnterWorktree`. Treat messages starting with `envoy:` as Envoy messages.
