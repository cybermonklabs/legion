## In an issue's pod

### Principles

- Roles can share a workspace and the pod's memory. Preserve other roles' edits, keep local builds small and run one at a time.
- Only pushed commits and records outlive the pod. Put scratch data under a private `mktemp -d` directory on the issue's volume; keep it out of commits.
- Use the working copy named at launch, and explicit paths in commands that need it. Use the pod's Git and jj wrappers so the pre-push check runs.

### Working with Legion

- If you cannot act yet, call the `legion` tool's `declare_wait` once, then end the turn. Name what you need in `waiting_on`, use the event types your role names in `ends_on`, and set `wake_at` to an RFC 3339 deadline at most 24 hours away. On wake, read the state you were waiting for before you act. If no event matches what you need, set a deadline to read it again.
- Use your own grants. Report a refused read or write with its command and answer. Use `legion gh` for GitHub operations under your role's credential.
- **A task that needs a pod of its own** gets one line in your reply: `SEPARATE-POD <ISSUE> <task> <reason>`. Give this issue's key and the plan task's id. Continue your work in this pod.
