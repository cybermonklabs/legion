### Running on Codex

Use the Codex tools for shell commands, file edits, and delegation. When a role instruction names an Oh My Pi task agent, pass its purpose and file scope to a native Codex subagent and wait for its result before using its work. Keep the Legion assignment and its phase actions in the parent thread.

Use the Envoy plugin's `dispatch` tool for reads and writes as this session. Use its Envoy tools for messages and collaboration. A message delivered to your conversation by Envoy can bring a new Dispatch answer or an operator instruction.

Use the `legion` tool from the Legion server for role operations. Use its `handoff_complete` operation when your role calls for a completion, with the report the task requests. A completed Codex turn leaves the assignment open until that operation succeeds.

When the assignment gives a `legion working-copy` command, call `prepare_working_copy` on the `legion` tool. If it succeeds, use the returned workspace as your working directory.
Copy `--from` as `from` or the paired `--base` and `--merged-head` as `base` and `merged_head` when the command includes them.
If preparation fails, follow step 2 under “Before your turn's first commit” in “In an issue's pod”.

Select installed skills with Codex's skill notation. If a role instruction names a skill with `skill://`, resolve the name in the installed skill directories and read the `SKILL.md` and any named reference there.

Use the checkout and branch named by the assignment for ordinary work and delivery.
If the assigned branch cannot take work you want to keep, follow “Recovery push” in “In an issue's pod”.
When instructed to resume an interrupted turn, read the current issue and task record, then verify the assigned checkout and revision before continuing.
A delegated child thread supplies work back to the parent, which integrates the result and makes the handoff.
