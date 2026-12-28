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
    claudeVersion: () => undefined,
    engine: () => engine,
    send: (event) => void sent.push(event),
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

test("a prompt of another plugin, or one that holds the Send's words among others, is not stamped with the Send", async () => {
  const { engine, written } = writer()
  await written.writeMessage(engine, {
    content,
    message: { kind: "person", messageId: MESSAGE, text: WORDS },
  })
  const quoting: ModContentBlock[] = [{ text: `Earlier: ${WORDS}`, type: "text" }]

  expect(written.claimRow(content, { asUser: true, kind: "plugin", name: "other-plugin" })).toBe(
    undefined,
  )
  expect(written.claimRow(content, { kind: "plugin" })).toBeUndefined()
  expect(
    written.claimRow(quoting, { asUser: true, kind: "plugin", name: "claude-envoy" }),
  ).toBeUndefined()
  expect(written.claimRow(content, { asUser: true, kind: "plugin", name: "claude-envoy" })).toEqual(
    { dispatchMessageId: MESSAGE, person: true, wrote: "message" },
  )
})

test("the prompt row of a card an idle session took is the card under Claude Code's frame, and the card's words alone are not it", async () => {
  const { engine, written } = writer()
  const card = "envoy:\n  from: alice\n  message: The card's words."
  await written.writeMessage(engine, {
    content: [{ text: card, type: "text" }],
    message: { dispatchMessageId: MESSAGE, kind: "card", text: card },
  })
  const plugin = { kind: "plugin", name: "claude-envoy" } as const

  expect(written.claimRow([{ text: card, type: "text" }], plugin)).toBeUndefined()
  expect(
    written.claimRow(
      [{ text: `The claude-envoy plugin sent a message:\n${card}`, type: "text" }],
      plugin,
    ),
  ).toEqual({ dispatchMessageId: MESSAGE, wrote: "message" })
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
