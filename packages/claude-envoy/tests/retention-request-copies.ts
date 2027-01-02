interface Seen {
  readonly body: Record<string, unknown>
}

export function countText(request: Seen, text: string): number {
  const messages = request.body["messages"]
  if (!Array.isArray(messages)) return 0
  let count = 0
  for (const message of messages) {
    if (typeof message !== "object" || message === null || !("content" in message)) continue
    const content: unknown = message.content
    if (typeof content === "string") count += content.split(text).length - 1
    if (!Array.isArray(content)) continue
    for (const part of content) {
      if (typeof part === "object" && part !== null && typeof part.text === "string")
        count += part.text.split(text).length - 1
    }
  }
  return count
}

export function noticeCopies(requests: readonly Seen[]): number[] {
  return requests.map((request) => countText(request, "messages may be missing"))
}
