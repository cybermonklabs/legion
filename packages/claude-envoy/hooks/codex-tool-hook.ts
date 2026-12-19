// The Codex CLI's `PostToolUse` and `UserPromptSubmit` hook for the Envoy plugin:
// `codex/hooks/hooks.json` runs `dist/codex-tool-hook.js` after every tool call of a Codex
// session and at every prompt.
//
// After a tool call it takes the messages waiting in the session's inbox
// (`../src/codex/codex-inbox`), oldest first and as many as fit under Codex's cap on a hook's text
// (`HOOK_CONTEXT_MAX_BYTES`), and hands them to Codex as the hook's `additionalContext`, which
// reaches the model in its very next request, inside the running turn (measured on Codex CLI
// 0.154.0). A message that does not fit, and every one behind it, waits for the server to queue it
// at the turn's end. At a prompt it takes only the lines a SessionStart hook left with the rest of
// a context past that cap, so the rest reaches the session at its next prompt at the latest,
// whether or not the session calls a tool and whether or not the server runs; an Envoy message
// keeps its way in. With nothing to take it prints nothing.
// It runs after every tool call, so it is a bundle of its own and imports only the inbox, the take
// markers (`../src/taken-messages`) and `pluginDataDirectory` (`../src/claude-session`), which
// need nothing but the filesystem; and it exits 0 whatever happens, because a failure here must
// never fail the tool call or the prompt it follows.

import { pluginDataDirectory } from "../src/claude-session"
import {
  codexInboxDirectory,
  HOOK_CONTEXT_MAX_BYTES,
  inboxContext,
  takeInbox,
} from "../src/codex/codex-inbox"
import { recordTakenMessage } from "../src/taken-messages"

async function postToolUse(text: string): Promise<void> {
  const input: unknown = JSON.parse(text)
  const fields: Record<string, unknown> =
    typeof input === "object" && input !== null ? { ...input } : {}
  const sessionId = fields["session_id"]
  const prompt = fields["hook_event_name"] === "UserPromptSubmit"
  const pluginData = pluginDataDirectory(process.env, "codex")
  if (typeof sessionId !== "string" || sessionId === "" || !pluginData) return
  // Only what fits under Codex's cap on a hook's text; a longer message waits for the queue.
  const taken = await takeInbox(
    codexInboxDirectory(pluginData, sessionId),
    "hook",
    HOOK_CONTEXT_MAX_BYTES,
    prompt,
    typeof fields["transcript_path"] === "string" ? fields["transcript_path"] : undefined,
  )
  if (taken.length === 0) return
  await Bun.write(
    Bun.stdout,
    JSON.stringify({
      hookSpecificOutput: {
        additionalContext: inboxContext(taken.map(({ item }) => item)),
        hookEventName: prompt ? "UserPromptSubmit" : "PostToolUse",
      },
    }),
  )
  // The rename only reserves the item. A take is durable only after the hook output flushed.
  await Promise.all(
    taken.map(async ({ item }) => {
      // An item that names its Dispatch message but no take of its own is the person's message
      // the inbox directory's session was sent, and this hook has just flushed it.
      const take =
        item.take ??
        (item.dispatchMessageId === undefined
          ? undefined
          : { sessionId, messageId: item.dispatchMessageId })
      if (take === undefined) return
      try {
        await recordTakenMessage(pluginData, take)
      } catch (error) {
        process.stderr.write(`envoy: could not record a Codex hook take — ${String(error)}\n`)
      }
    }),
  )
}

try {
  await postToolUse(await Bun.stdin.text())
} catch (error) {
  process.stderr.write(
    `envoy: codex-tool-hook: ${error instanceof Error ? error.message : String(error)}\n`,
  )
}
process.exit(0)
