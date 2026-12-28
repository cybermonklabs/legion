import type { CodexTranscriptEvent } from "./codex-transcript"

export const DISPATCH_MARKER = "[[dispatch-message:"
const HOOK_CONTEXT = "[[dispatch-hook-context:v1]]"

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

export function escapeMarkers(text: string): string {
  return text.replace(/^(?=\[\[dispatch-)/gm, "\\")
}

export function hookContextEntry(messageId: string, text: string): string {
  return `A person wrote to you from Dispatch:\n${HOOK_CONTEXT}\n${dispatchPrompt(messageId, escapeMarkers(text))}`
}

export function hookMessageIds(text: string): string[] {
  return text.split("\n").flatMap((line, index, lines) => {
    if (line !== HOOK_CONTEXT || !lines[index - 1] || (index > 1 && lines[index - 2] !== ""))
      return []
    const id = dispatchMessageId(`${lines[index + 1] ?? ""}\n`)
    return id === undefined ? [] : [id]
  })
}

export function messageIdsOf(event: CodexTranscriptEvent): readonly string[] {
  if (event.kind === "hook-context") return hookMessageIds(event.text)
  if (event.kind !== "user" && event.kind !== "native-user") return []
  if (event.kind === "user" && event.clientId !== undefined) {
    return event.dispatchMessageId === undefined || event.card !== undefined
      ? []
      : [event.dispatchMessageId]
  }
  const id = dispatchMessageId(event.text)
  return id === undefined ? [] : [id]
}
