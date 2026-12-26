import { pluginDataDirectory } from "../src/claude-session"
import {
  type CodexInboxItem,
  codexInboxDirectory,
  HOOK_CONTEXT_MAX_BYTES,
  inboxContext,
  retryHookTake,
  takeInbox,
} from "../src/codex/codex-inbox"
import { prepareCodexHookNews } from "../src/legion/codex-phase-news"
import { CodexRoleBinding, codexRoleBindingPath, readCodexThreadMarker, readPrivateRoleState } from "../src/legion/codex-role-binding"
import { recordTakenMessage } from "../src/taken-messages"
import { clearUpdateAnswered } from "../src/update-answered-marker"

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
  return { home, sessionID, claimToken: binding.claimToken, generation, updateDirectory: `${markerFile}.update` }
}

function isAcceptedDispatchMessage(item: CodexInboxItem, sessionId: string): boolean {
  return item.dispatchMessageId !== undefined &&
    item.take?.sessionId === sessionId &&
    item.take.messageId === item.dispatchMessageId
}

async function postToolUse(text: string): Promise<void> {
  const input: unknown = JSON.parse(text)
  const sessionId =
    typeof input === "object" && input !== null && "session_id" in input
      ? input.session_id
      : undefined
  const pluginData = pluginDataDirectory(process.env, "codex")
  if (typeof sessionId !== "string" || sessionId === "" || !pluginData) return
  const parent = await managedParent(sessionId)
  const inbox = codexInboxDirectory(pluginData, sessionId)
  const taken = await takeInbox(inbox, "hook", HOOK_CONTEXT_MAX_BYTES,
    parent === undefined ? undefined : async (name, item) => {
      if (isAcceptedDispatchMessage(item, sessionId)) await prepareCodexHookNews(parent, inbox, name)
    },
  )
  if (taken.length === 0) return
  const context = JSON.stringify({
    hookSpecificOutput: {
      additionalContext: inboxContext(taken.map(({ item }) => item)),
      hookEventName: "PostToolUse",
    },
  })
  try {
    if (await Bun.write(Bun.stdout, context) !== Buffer.byteLength(context)) {
      throw new Error("The Codex hook context was not written in full")
    }
  } catch (error) {
    await Promise.all(taken.map(({ name }) => retryHookTake(inbox, name)))
    throw error
  }
  if (parent !== undefined && taken.some(({ item }) => isAcceptedDispatchMessage(item, sessionId))) {
    clearUpdateAnswered(parent.updateDirectory)
  }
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
