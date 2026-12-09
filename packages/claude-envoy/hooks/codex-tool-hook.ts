// The Codex CLI's `PostToolUse` hook for the Envoy plugin: `codex/hooks/hooks.json`
// runs `dist/codex-tool-hook.js` after every tool call of a Codex session.
//
// It takes the messages waiting in the session's inbox (`../src/codex/codex-inbox`), oldest first
// and as many as fit under Codex's cap on a hook's text (`HOOK_CONTEXT_MAX_BYTES`), and hands them
// to Codex as the hook's `additionalContext`, which reaches the model in its very next request,
// inside the running turn (measured on Codex CLI 0.154.0). A message that does not fit, and every
// one behind it, waits for `codex queue` at the turn's end. With nothing waiting it prints nothing.
// It runs after every tool call, so it is a bundle of its own and imports only the inbox, the take
// markers (`../src/taken-messages`) and `configuredValue` (`../src/claude-session`), which need
// nothing but the filesystem; and it exits 0 whatever happens, because a failure here must never
// fail the tool call it follows.

import { configuredValue } from "../src/claude-session"
import {
  codexInboxDirectory,
  HOOK_CONTEXT_MAX_BYTES,
  inboxContext,
  takeInbox,
} from "../src/codex/codex-inbox"
import { recordTakenMessage } from "../src/taken-messages"

async function postToolUse(text: string): Promise<void> {
  const input: unknown = JSON.parse(text)
  const sessionId =
    typeof input === "object" && input !== null
      ? (input as { session_id?: unknown }).session_id
      : undefined
  const pluginData =
    configuredValue(process.env["PLUGIN_DATA"]) ??
    configuredValue(process.env["CLAUDE_PLUGIN_DATA"])
  if (typeof sessionId !== "string" || sessionId === "" || !pluginData) return
  // Only what fits under Codex's cap on a hook's text; a longer message waits for `codex queue`.
  const taken = await takeInbox(
    codexInboxDirectory(pluginData, sessionId),
    "hook",
    HOOK_CONTEXT_MAX_BYTES,
  )
  if (taken.length === 0) return
  await Bun.write(
    Bun.stdout,
    JSON.stringify({
      hookSpecificOutput: {
        additionalContext: inboxContext(taken.map(({ item }) => item)),
        hookEventName: "PostToolUse",
      },
    }),
  )
  // The rename only reserves the item. A take is durable only after the hook output flushed.
  await Promise.all(
    taken.map(async ({ item }) => {
      // A waiting person item from the previous release also has positive evidence now: this
      // hook just flushed it. Its inbox directory names the original recipient.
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
