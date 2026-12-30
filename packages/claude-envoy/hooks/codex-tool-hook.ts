import { registeredCodexSession } from "@legion/envoy-client/dispatch-session-directory"
import { pluginDataDirectory } from "../src/claude-session"
import {
  type CodexInboxItem,
  codexInboxDirectory,
  HOOK_CONTEXT_MAX_BYTES,
  type HookTake,
  inboxContext,
  noteHookFinished,
  noteHookTake,
  recordCodexTake,
  retryHookTake,
  takeInbox,
} from "../src/codex/codex-inbox"
import { processIdentity } from "../src/codex/codex-process-reads"
import { rolloutThreadId } from "../src/codex/codex-rollout-name"
import { codexProcessId, sharedCodexGeneration } from "../src/codex/codex-session-record"
import {
  codexHookContextDigest,
  completeCodexHookOutput,
  prepareCodexHookNews,
  releaseCodexHookTake,
  returnCodexHookTake,
} from "../src/legion/codex-phase-news"
import {
  CodexRoleBinding,
  codexRoleBindingPath,
  readCodexThreadMarker,
  readPrivateRoleState,
} from "../src/legion/codex-role-binding"
import { readUpdateAnsweredMark } from "../src/update-answered-marker"

async function managedParent(sessionID: string) {
  const home = process.env["CODEX_HOME"]
  const markerFile = process.env["LEGION_CODEX_THREAD_FILE"]
  if (home === undefined || markerFile === undefined) return undefined
  const marker = await readCodexThreadMarker(markerFile)
  if (marker.threadId !== sessionID) return undefined
  const binding = CodexRoleBinding.parse(
    await readPrivateRoleState(codexRoleBindingPath(markerFile), "Codex role receipt"),
  )
  const generation = Number(process.env["LEGION_GENERATION"])
  if (binding.threadId !== sessionID || !Number.isSafeInteger(generation) || generation < 1) {
    throw new Error("The Codex hook has no current parent role receipt")
  }
  return {
    home,
    sessionID,
    claimToken: binding.claimToken,
    generation,
    updateDirectory: `${markerFile}.update`,
    retryLockedUntil: AbortSignal.abort(),
  }
}

function isAcceptedDispatchMessage(
  item: CodexInboxItem,
  sessionId: string,
): item is CodexInboxItem & { readonly dispatchMessageId: string } {
  return (
    item.dispatchMessageId !== undefined &&
    item.take?.sessionId === sessionId &&
    item.take.messageId === item.dispatchMessageId
  )
}

async function postToolUse(text: string): Promise<void> {
  const input: unknown = JSON.parse(text)
  if (typeof input !== "object" || input === null || !("session_id" in input)) return
  const sessionId = input.session_id
  const pluginData = pluginDataDirectory(process.env, "codex")
  if (typeof sessionId !== "string" || sessionId === "" || !pluginData) return
  if ("agent_id" in input && typeof input.agent_id === "string" && input.agent_id !== "") return
  const rollout = "transcript_path" in input ? input.transcript_path : undefined
  if (typeof rollout !== "string" || rolloutThreadId(rollout) !== sessionId.toLowerCase()) return
  const turnId = "turn_id" in input && typeof input.turn_id === "string" ? input.turn_id : undefined
  const toolUseId =
    "tool_use_id" in input && typeof input.tool_use_id === "string" ? input.tool_use_id : null
  const parent = await managedParent(sessionId)
  const inbox = codexInboxDirectory(pluginData, sessionId)
  const reservation = crypto.randomUUID()
  const returnTake = async (name: string, item: CodexInboxItem): Promise<void> => {
    if (parent !== undefined && isAcceptedDispatchMessage(item, sessionId)) {
      await returnCodexHookTake(parent, inbox, name, reservation)
    } else {
      retryHookTake(inbox, name)
    }
  }
  let processes: Pick<HookTake, "hook" | "codex"> | undefined
  const taken = await takeInbox(
    inbox,
    "hook",
    HOOK_CONTEXT_MAX_BYTES,
    async (name, item) => {
      if (item.status === true) return undefined
      let release = async (): Promise<void> => undefined
      if (parent !== undefined && isAcceptedDispatchMessage(item, sessionId)) {
        if (!turnId) return false
        const reserved = await prepareCodexHookNews(parent, inbox, name, {
          messageId: item.dispatchMessageId,
          turnId,
          reservation,
        })
        if (!reserved) return false
        release = () => releaseCodexHookTake(parent, inbox, name, reservation)
      }
      try {
        if (processes === undefined) {
          const codex = processIdentity(codexProcessId())
          const generation = await sharedCodexGeneration(pluginData, codex, sessionId)
          processes = {
            hook: processIdentity(process.pid),
            codex: { ...codex, ...(generation === undefined || process.env["LEGION_CONTROL"] === "v1-load" ? {} : { generation }) },
          }
        }
        const forget = await noteHookTake(inbox, name, {
          id: reservation,
          ...processes,
          turnId: turnId ?? null,
          toolUseId,
        })
        return async () => {
          await forget()
          await release()
        }
      } catch (error) {
        await release()
        throw error
      }
    },
    returnTake,
  )
  if (taken.length === 0) return
  const requeue = async (): Promise<void> => {
    const results = await Promise.allSettled(taken.map(({ name, item }) => returnTake(name, item)))
    if (results.some(({ status }) => status === "rejected")) {
      process.stderr.write("envoy: could not requeue or release the full Codex hook batch\n")
    }
  }
  const additionalContext = inboxContext(taken.map(({ item }) => item))
  const context = JSON.stringify({
    hookSpecificOutput: {
      additionalContext,
      hookEventName: "PostToolUse",
    },
  })
  let updateMark: string | undefined
  try {
    if (parent !== undefined) updateMark = readUpdateAnsweredMark(parent.updateDirectory)
    if ((await Bun.write(Bun.stdout, context)) !== Buffer.byteLength(context)) {
      throw new Error("The Codex hook context was not written in full")
    }
  } catch (error) {
    await requeue()
    throw error
  }
  if (parent !== undefined) {
    const entries = taken
      .filter(({ item }) => isAcceptedDispatchMessage(item, sessionId))
      .map(({ name }) => name)
    if (entries.length > 0) {
      try {
        await completeCodexHookOutput(
          parent,
          inbox,
          entries,
          codexHookContextDigest(additionalContext),
          reservation,
          updateMark,
        )
      } catch (error) {
        process.exitCode = 1
        await requeue()
        throw error
      }
    }
  }
  const session = registeredCodexSession(process.env) ?? sessionId
  await Promise.all(
    taken.map(async ({ item }) => {
      if (parent !== undefined && isAcceptedDispatchMessage(item, sessionId)) return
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
