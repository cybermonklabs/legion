import { z } from "zod"
import { pluginDataDirectory } from "../src/claude-session"
import { claimAdmission, hookHost, recordHanded } from "../src/codex/codex-admission"
import {
  codexInboxDirectory,
  HOOK_CONTEXT_MAX_BYTES,
  inboxContext,
  takeInbox,
} from "../src/codex/codex-inbox"
import { recordTakenMessage } from "../src/taken-messages"

async function postToolUse(text: string): Promise<void> {
  const input = z
    .object({
      session_id: z.string().min(1),
      transcript_path: z.string().nullish(),
    })
    .parse(JSON.parse(text))
  const sessionId = input.session_id
  const pluginData = pluginDataDirectory(process.env, "codex")
  if (!pluginData) return
  const store = { stateDirectory: pluginData, sessionId }
  const taken = await takeInbox(
    codexInboxDirectory(pluginData, sessionId),
    "hook",
    HOOK_CONTEXT_MAX_BYTES,
    (item, line) => {
      if (item.dispatchMessageId === undefined) return "take"
      try {
        if (input.transcript_path == null) throw new Error("the native transcript is missing")
        return claimAdmission(
          { ...store, transcriptPath: input.transcript_path },
          item.dispatchMessageId,
          hookHost(),
          line,
        )
          ? "take"
          : "skip"
      } catch (error) {
        process.stderr.write(`envoy: codex-tool-hook: admission undecided: ${String(error)}\n`)
        return "retry"
      }
    },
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
  const sends = taken.flatMap(({ item, name }) =>
    item.dispatchMessageId === undefined ? [] : [{ messageId: item.dispatchMessageId, line: name }],
  )
  if (sends.length > 0) recordHanded(store, sends)
}

try {
  await postToolUse(await Bun.stdin.text())
} catch (error) {
  process.stderr.write(
    `envoy: codex-tool-hook: ${error instanceof Error ? error.message : String(error)}\n`,
  )
}
process.exit(0)
