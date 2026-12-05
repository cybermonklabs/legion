import nativeHooks from "../../codex/hooks/hooks.json" with { type: "json" }
import type { CodexTranscriptEvent } from "./codex-transcript"

export const DISPATCH_MARKER = "[[dispatch-message:"
const HOOK_CONTEXT = "[[dispatch-hook-context:v1]]"

/** The manifest uses the literal native variable; hooks/list returns its expanded path. */
export function admissionHookCommand(pluginRoot: string): string {
  const command = nativeHooks.hooks.UserPromptSubmit[0]?.hooks[0]?.command
  if (command === undefined) throw new Error("the shipped admission hook command is missing")
  // biome-ignore lint/suspicious/noTemplateCurlyInString: the manifest's native expansion variable.
  return command.replace("${PLUGIN_ROOT}", pluginRoot)
}

/** A stable Dispatch identity survives each fresh native `codex queue` client id. */
export function dispatchPrompt(messageId: string, text: string): string {
  return `${DISPATCH_MARKER}${encodeURIComponent(messageId)}]]\n${text}`
}

export function dispatchMessageId(text: string): string | undefined {
  const encoded = /^\[\[dispatch-message:([^\]\n]+)\]\]\n/.exec(text)?.[1]
  if (encoded === undefined) return undefined
  try {
    return decodeURIComponent(encoded)
  } catch {
    return undefined
  }
}

export function withoutDispatchMarker(text: string): string {
  return dispatchMessageId(text) === undefined ? text : text.slice(text.indexOf("\n") + 1)
}

/** The machine frame is independent of the explanation a person or model reads above it. */
export function hookContextEntry(messageId: string, text: string): string {
  return `A person wrote to you from Dispatch:\n${HOOK_CONTEXT}\n${dispatchPrompt(messageId, text)}`
}

/** Only framed hook entries name receipts, never ordinary equal user words. */
export function hookMessageIds(text: string): string[] {
  return text.split("\n").flatMap((line, index, lines) => {
    if (line !== HOOK_CONTEXT) return []
    const id = dispatchMessageId(`${lines[index + 1] ?? ""}\n`)
    return id === undefined ? [] : [id]
  })
}

export function messageIdsOf(event: CodexTranscriptEvent): readonly string[] {
  if (event.kind === "hook-context") return hookMessageIds(event.text)
  if (event.kind !== "user" && event.kind !== "native-user") return []
  const id = dispatchMessageId(event.text)
  return id === undefined ? [] : [id]
}
