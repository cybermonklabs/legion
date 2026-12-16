import type { CodexTranscriptEvent } from "./codex-transcript"

export const DISPATCH_MARKER = "[[dispatch-message:"
const HOOK_CONTEXT = "[[dispatch-hook-context:v1]]"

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

/** A line of `text` that begins as a marker does gets a backslash before it: text a frame carries,
 *  a card's or a person's own, then holds no line a reader takes for a marker. */
export function escapeMarkers(text: string): string {
  return text.replace(/^(?=\[\[dispatch-)/gm, "\\")
}

/** The machine frame is independent of the explanation a person or model reads above it. */
export function hookContextEntry(messageId: string, text: string): string {
  return `A person wrote to you from Dispatch:\n${HOOK_CONTEXT}\n${dispatchPrompt(messageId, escapeMarkers(text))}`
}

/** Only framed hook entries name receipts, never ordinary equal user words: a frame's line follows
 *  its entry's one header line, which starts the text or follows a blank line. */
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
  const id = dispatchMessageId(event.text)
  return id === undefined ? [] : [id]
}
