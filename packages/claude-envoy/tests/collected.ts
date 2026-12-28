export interface Collected {
  readonly text: () => string
  readonly ended: Promise<string>
  readonly cancel: () => void
}

export function collected(stream: ReadableStream<Uint8Array>): Collected {
  let text = ""
  const decoder = new TextDecoder()
  const reader = stream.getReader()
  const ended = (async () => {
    for (let chunk = await reader.read(); !chunk.done; chunk = await reader.read()) {
      text += decoder.decode(chunk.value, { stream: true })
    }
    text += decoder.decode()
    return text
  })()
  const cancel = () => void reader.cancel().catch(() => undefined)
  return { text: () => text, ended, cancel }
}
