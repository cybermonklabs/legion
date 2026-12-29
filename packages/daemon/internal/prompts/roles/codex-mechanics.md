### Running on Codex

Use the Codex tools for shell commands, file edits, and delegation. When a role instruction names an Oh My Pi task agent, pass its purpose and file scope to a native Codex subagent and wait for its result before using its work. Keep the Legion assignment and its phase actions in the parent thread.

Use the Envoy plugin's `dispatch` tool for reads and writes as this session. Use its Envoy tools for messages and collaboration. A message delivered to your conversation by Envoy can bring a new Dispatch answer or an operator instruction.

Use the `legion` tool from the Legion server for role operations. Complete the implementation with its `handoff_complete` operation and the report that the task requests. A completed Codex turn leaves the assignment open until that operation succeeds.

When the assignment gives a `legion working-copy` command, call `prepare_working_copy` on the `legion` tool. On success, use the returned workspace as your working directory.
Copy `--from` as `from` or the paired `--base` and `--merged-head` as `base` and `merged_head` when the command includes them.

Select installed skills with Codex's skill notation. If a role instruction names a skill with `skill://`, resolve the name in the installed skill directories and read the `SKILL.md` and any named reference there.

Use the checkout and branch named by the assignment for ordinary work and delivery.
If preparation fails, follow step 2 under “Before your turn's first commit” in the pod instructions.
If the assigned branch cannot take work you want to keep, follow “Recovery push” there.
Re-read the working copy and the current issue before continuing an interrupted turn.
A delegated child thread supplies work back to the parent, which integrates the result and makes the handoff.
