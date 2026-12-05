/** A stable Dispatch identity survives each fresh native `codex queue` client id. */
export function dispatchPrompt(messageId: string, text: string): string {
  return `[[dispatch-message:${encodeURIComponent(messageId)}]]\n${text}`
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

/** Only the plugin's framed hook messages, never equal untagged user text, name a receipt. */
export function hookMessageIds(text: string): string[] {
  return [
    ...text.matchAll(
      /(?:^|\n\n)A person wrote to you from Dispatch:\n(\[\[dispatch-message:[^\]\n]+\]\]\n)/g,
    ),
  ].flatMap((match) => {
    const id = dispatchMessageId(match[1] ?? "")
    return id === undefined ? [] : [id]
  })
}
