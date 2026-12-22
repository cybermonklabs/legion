### Running on Claude Code

Translate Oh My Pi tool names as follows:

- Use `Read`, `Write`, `Edit` and `Bash`. Before any `codegraph` call, run `find .codegraph/legion-warm.lock -mmin -1 2>/dev/null` in the workspace. If it prints the path, read source instead. Otherwise run `codegraph` through `Bash`. Read changed files from source.
- Use `mcp__legion__legion` with the same `op` and fields. Use `mcp__legion__envoy_*` for Envoy. Run `dispatch` from `PATH`.
- Leave `mcp__legion__legion_phase_hook` to the phase reminder.
- Load skills with `Skill` using `<plugin>:<name>`. Use `legion` for Legion skills and `claude-envoy` for Dispatch, Envoy and `thermonuclear-code-quality`. Use `superpowers` or `compound-engineering` for their skills. If `Skill` hides a required skill, use `Read` on its `SKILL.md`. For a skill reference, read the named file in its directory.
- Claude Code reads `CLAUDE.md`. Read applicable `AGENTS.md` guides yourself if it does not import them.
- Use `Agent` for `task`. Select `legion:<agent>` for a named agent. Use `general-purpose` for an unnamed agent or a fresh reader that must load skills. Use `legion:fresh-reader` for other fresh readers.
- A later message can carry an `Agent` result instead of `wait`. Use the result only after it arrives. Start background work only if you need its result.
- Use Legion's workspace, not `EnterWorktree`. Envoy messages start with `envoy:`.
