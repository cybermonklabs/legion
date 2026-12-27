import { expect, test } from "bun:test"
import { createMessageWriter, type WriterHost } from "../hooks/mod-writer"

function host() {
  let appends = 0
  const engine: WriterHost = {
    async append({ message }) { appends++; return { uuid: `row-${appends}`, message } },
    async submit({ text }) { return { text } },
    async storeGet() { return { as: "row", uuid: "old-private-record" } },
  }
  return { engine, appends: () => appends }
}

test("a restarted mod never answers a delivery from its private repeat store", async () => {
  const f = host()
  const writer = createMessageWriter({ engine: () => f.engine, send: () => undefined, sleep: async () => new Promise(() => undefined), sessionId: () => "session" })
  writer.turnStarted("busy")
  const result = await writer.writeOnce(f.engine, "event", { content: [{ type: "text", text: "words" }], message: { kind: "card", text: "words" } })
  expect(result).toEqual({ as: "row", uuid: "row-1" })
  expect(f.appends()).toBe(1)
})

test("equal typed words cannot claim a plugin's awaited person UUID", async () => {
  const f = host()
  const writer = createMessageWriter({ engine: () => f.engine, send: () => undefined, sleep: async () => new Promise(() => undefined), sessionId: () => "session" })
  await writer.writeMessage(f.engine, { content: [{ type: "text", text: "same words" }], attributionToken: "owned", message: { kind: "person", messageId: "person", text: "same words" } })
  expect(writer.claimRow([{ type: "text", text: "same words" }], { kind: "composer" }, "prompt")).toBeUndefined()
  const stamp = writer.claimRow([{ type: "text", text: "same words" }], { kind: "plugin", name: "claude-envoy" }, "prompt")
  expect(stamp?.attributionToken).toBe("owned")
})
