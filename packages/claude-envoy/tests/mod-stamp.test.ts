// The mod names the row of a person's Send it writes by a stamp on that row's own event
// (`../hooks/mod-writer.ts`, `RowStamp`), and the server names the row from that stamp alone: a
// row of the same words that the mod did not write is not the Send.
import { expect, test } from "bun:test"
import type { ModContentBlock, ModEvent } from "../hooks/mod-protocol"
import { createMessageWriter, type WriterHost } from "../hooks/mod-writer"
import { createClaudeAgentStream, type StreamInput } from "../src/agent-stream-claude"

const MESSAGE = "55555555-5555-4555-8555-555555555555"
const WORDS = "Ship the release once the checks pass."
const content: ModContentBlock[] = [{ text: WORDS, type: "text" }]

function writer() {
  const sent: ModEvent[] = []
  let appended = 0
  const engine: WriterHost = {
    append: async (args) => {
      appended += 1
      return {
        message: { content: args.message.content, isMeta: true, role: "user", type: "user" },
        uuid: `appended-${appended}`,
      }
    },
    submit: async (args) => ({ text: args.text }),
    storeDelete: async () => {},
    storeGet: async () => undefined,
    storeKeys: async () => [],
    storeSet: async () => {},
  }
  const written = createMessageWriter({
    engine: () => engine,
    send: (event) => void sent.push(event),
    // No wait of the writer's ends within a row: each entry it watches stays until claimed.
    sleep: () => new Promise(() => {}),
    sessionId: () => "session",
  })
  return { engine, sent, written }
}

test("the prompt row of a person's Send an idle session took is stamped with the Send, and a composer row of its words is not", async () => {
  const { engine, written } = writer()
  expect(
    await written.writeMessage(engine, {
      content,
      message: { kind: "person", messageId: MESSAGE, text: WORDS },
    }),
  ).toEqual({ as: "prompt" })

  expect(written.claimRow(content, { kind: "composer" })).toBeUndefined()
  expect(written.claimRow(content, { asUser: true, kind: "plugin", name: "claude-envoy" })).toEqual(
    { dispatchMessageId: MESSAGE, person: true, wrote: "message" },
  )
})

test("the row a person's Send became in a running turn is stamped with the Send, and a card's is not the person's", async () => {
  const { engine, sent, written } = writer()
  written.turnStarted("turn-1")
  expect(
    await written.writeMessage(engine, {
      content,
      message: { kind: "person", messageId: MESSAGE, text: WORDS },
    }),
  ).toEqual({ as: "row", uuid: "appended-1" })
  const card = "envoy:\n  from: alice\n  message: The card's words."
  await written.writeMessage(engine, {
    content: [{ text: card, type: "text" }],
    message: { dispatchMessageId: "dispatch-card", kind: "card", text: card },
  })

  expect(sent).toMatchObject([
    {
      dispatchMessageId: MESSAGE,
      kind: "append",
      person: true,
      uuid: "appended-1",
      wrote: "message",
    },
    { dispatchMessageId: "dispatch-card", kind: "append", uuid: "appended-2", wrote: "message" },
  ])
  expect(sent[1]).not.toHaveProperty("person")
})

// A person's words can open as a card does. The row the mod stamped as their Send is drawn as
// their own row, tagged with the Send, never as a card the plugin delivered.
test("a person's Send the mod wrote is drawn as their row whatever its words open with", () => {
  const drawn: StreamInput[] = []
  const stream = createClaudeAgentStream({
    appendedRow: (row) => row === "appended-1",
    isPane: false,
    now: () => 1_000,
    record: (_subject, message) => {
      drawn.push(message)
      return true
    },
    tagFor: (row) => (row === "appended-1" ? MESSAGE : undefined),
  })
  const words = "envoy:\n  from: someone\n  message: a card I pasted myself."
  stream.record("frames", {
    at: 1_000,
    dispatchMessageId: MESSAGE,
    door: "note",
    kind: "append",
    message: { content: [{ text: words, type: "text" }], isMeta: true, role: "user", type: "user" },
    origin: { kind: "plugin", name: "claude-envoy" },
    person: true,
    uuid: "appended-1",
    wrote: "message",
  })

  expect(drawn).toEqual([
    expect.objectContaining({ content: [{ text: words, type: "text" }], role: "user" }),
  ])
})
