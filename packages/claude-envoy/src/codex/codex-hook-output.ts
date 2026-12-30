import { rolloutThreadId } from "./codex-rollout-name"

export function isRootsHook(sessionId: string, rollout: string, agentId: unknown): boolean {
  if (typeof agentId === "string" && agentId !== "") return false
  return rolloutThreadId(rollout) === sessionId.toLowerCase()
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
