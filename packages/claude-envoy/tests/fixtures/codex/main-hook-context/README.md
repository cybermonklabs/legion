# One hook context of `main`'s Codex plugin that carried an agent's card and a person's Dispatch message

These files were made by the Codex plugin at commit `b29a7d9a77a56035638243b50edeec6829a8f2cc`, the first parent of the merge of cybermonklabs/legion#6995, run once by `make.ts` beside them.
That plugin's delivery (`createCodexDelivery`) put an agent's Envoy card and then a person's Dispatch message into the inbox of a session whose turn ran, and that plugin's `PostToolUse` hook (`hooks/codex-tool-hook.ts`) took both into one context.
No plugin puts two deliveries in one hook context on a served stack, since each writes a line only once a hook took the one before, so the script calls the delivery twice itself.

- `taken/` holds the files the hook left in the session's inbox, under the names that plugin gave them.
- `context.txt` holds the `additionalContext` the hook printed, which Codex records in the rollout as the context's developer item.
- `make.ts` made them, from a tree of that commit with its packages installed:

```sh
git archive b29a7d9a77a56035638243b50edeec6829a8f2cc | tar -x -C /tmp/main
(cd /tmp/main && bun install --frozen-lockfile)
bun tests/fixtures/codex/main-hook-context/make.ts /tmp/main
```

The card's words, the message's words and every id are the script's own.
