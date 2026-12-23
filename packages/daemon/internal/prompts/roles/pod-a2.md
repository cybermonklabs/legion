## In an issue's pod

### Principles

- Roles can share a workspace and the pod's memory. Preserve other roles' edits, keep local builds small and run one at a time.
- Only pushed commits and records outlive the pod. Put scratch data under a private `mktemp -d` directory on the issue's volume; keep it out of commits.
- Use the working copy named at launch, and explicit paths in commands that need it. Use the pod's Git and jj wrappers so the pre-push check runs.

### Working with Legion

- If you cannot act yet, call the `legion` tool's `declare_wait`, then end the turn. Use a fresh `waitId` from `uuidgen`, a nonempty `endsOn` list (use `[{"type":"work.obligation_opened"}]`), a `waiting_on` reason, and a `wake_at` deadline in RFC 3339 form at most 24 hours away. Set an earlier deadline when the event may not be enough to see new work. On wake, read what you were waiting for. Retry a lost reply with the same arguments.
- Use your own grants. Report a refused read or write with its command and answer. Use `legion gh` for GitHub operations under your role's credential.
- **A task that needs a pod of its own** gets one line in your reply: `SEPARATE-POD <ISSUE> <task> <reason>`. Give this issue's key and the plan task's id. Continue your work in this pod.
