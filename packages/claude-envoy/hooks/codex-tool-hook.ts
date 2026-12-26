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
  await Promise.all(
    taken.map(async ({ item }) => {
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
