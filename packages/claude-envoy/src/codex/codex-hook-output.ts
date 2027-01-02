import { messageFor } from "@legion/envoy-client/errors"
import { type CodexInboxItem, type HookTake, statusLineShown } from "./codex-inbox"
import { processIdentity } from "./codex-process-reads"
import { rolloutThreadId } from "./codex-rollout-name"
import { codexProcessId, sharedCodexGeneration } from "./codex-session-record"

export function isRootsHook(sessionId: string, rollout: string, agentId: unknown): boolean {
  if (typeof agentId === "string" && agentId !== "") return false
  return rolloutThreadId(rollout) === sessionId.toLowerCase()
}

export async function hookProcesses(
  pluginData: string,
  sessionId: string,
): Promise<Pick<HookTake, "hook" | "codex">> {
  const codex = processIdentity(codexProcessId())
  const generation = await sharedCodexGeneration(pluginData, codex, sessionId)
  return {
    hook: processIdentity(process.pid),
    codex: { ...codex, ...(generation === undefined ? {} : { generation }) },
  }
}

export function forgetShownLines(
  inbox: string,
  taken: readonly { readonly name: string; readonly item: CodexInboxItem }[],
): void {
  for (const { name, item } of taken) {
    if (item.status !== true) continue
    try {
      statusLineShown(inbox, name, item)
    } catch (error) {
      process.stderr.write(
        `envoy: a status line that was shown can show once more — ${messageFor(error)}\n`,
      )
    }
  }
}

export async function writeHookContext(
  hookEventName: "PostToolUse" | "UserPromptSubmit",
  additionalContext: string,
): Promise<void> {
  const output = JSON.stringify({ hookSpecificOutput: { additionalContext, hookEventName } })
  if ((await Bun.write(Bun.stdout, output)) !== Buffer.byteLength(output)) {
    throw new Error("The Codex hook context was not written in full")
  }
}
