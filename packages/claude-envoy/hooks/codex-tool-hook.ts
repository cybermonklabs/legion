import { registeredCodexSession } from "@legion/envoy-client/dispatch-session-directory"
import { pluginDataDirectory } from "../src/claude-session"
import {
  forgetShownLines,
  hookProcesses,
  isRootsHook,
  writeHookContext,
} from "../src/codex/codex-hook-output"
import {
  codexInboxDirectory,
  HOOK_CONTEXT_MAX_BYTES,
  inboxContext,
  noteHookFinished,
  noteHookTake,
  recordCodexTake,
  retryHookTake,
  takeInbox,
} from "../src/codex/codex-inbox"

async function postToolUse(text: string): Promise<void> {
  const input: unknown = JSON.parse(text)
  if (typeof input !== "object" || input === null || !("session_id" in input)) return
  const sessionId = input.session_id
  const pluginData = pluginDataDirectory(process.env, "codex")
  if (typeof sessionId !== "string" || sessionId === "" || !pluginData) return
  const rollout = "transcript_path" in input ? input.transcript_path : undefined
  const agentId = "agent_id" in input ? input.agent_id : undefined
  if (typeof rollout !== "string" || !isRootsHook(sessionId, rollout, agentId)) return
  const turnId = "turn_id" in input && typeof input.turn_id === "string" ? input.turn_id : undefined
  const toolUseId =
    "tool_use_id" in input && typeof input.tool_use_id === "string" ? input.tool_use_id : null
  const inbox = codexInboxDirectory(pluginData, sessionId)
  const reservation = crypto.randomUUID()
  let processes: ReturnType<typeof hookProcesses> | undefined
  const taken = await takeInbox(inbox, "hook", HOOK_CONTEXT_MAX_BYTES, async (name) => {
    processes ??= hookProcesses(pluginData, sessionId)
    return await noteHookTake(inbox, name, {
      id: reservation,
      ...(await processes),
      turnId: turnId ?? null,
      toolUseId,
    })
  })
  if (taken.length === 0) return
  const requeue = async (): Promise<void> => {
    const results = await Promise.allSettled(
      taken.map(async ({ name }) => retryHookTake(inbox, name)),
    )
    if (results.some(({ status }) => status === "rejected")) {
      process.stderr.write("envoy: could not requeue or release the full Codex hook batch\n")
    }
  }
  try {
    await writeHookContext("PostToolUse", inboxContext(taken.map(({ item }) => item)))
  } catch (error) {
    await requeue()
    throw error
  }
  forgetShownLines(inbox, taken)
  const session = registeredCodexSession(process.env) ?? sessionId
  await Promise.all(
    taken.map(async ({ item }) => {
      const take =
        item.take ??
        (item.dispatchMessageId === undefined
          ? undefined
          : { sessionId: session, messageId: item.dispatchMessageId })
      if (take === undefined) return
      try {
        await recordCodexTake(pluginData, take)
      } catch (error) {
        process.stderr.write(`envoy: could not record a Codex hook take — ${String(error)}\n`)
      }
    }),
  )
  if (taken.every(({ item }) => item.status === true)) return
  try {
    await noteHookFinished(inbox, reservation)
  } catch (error) {
    process.exitCode = 1
    throw error
  }
}

try {
  await postToolUse(await Bun.stdin.text())
} catch (error) {
  process.stderr.write(
    `envoy: codex-tool-hook: ${error instanceof Error ? error.message : String(error)}\n`,
  )
}
process.exit(process.exitCode ?? 0)
