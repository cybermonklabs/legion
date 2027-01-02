import { expect, test } from "bun:test"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import type { ModCallArguments, ModCallName, ModCallResults, ModEvent } from "../hooks/mod-protocol"
import { ModRequestUnansweredError } from "../src/mod-link"
import { modSession } from "../src/mod-session"
import { createUserTurnRouter } from "../src/user-turn-router"
import { conversationFrames, running, SESSION, settle, watchRequest } from "./agent-stream-harness"
import { carry, openRuntime } from "./carried-turn"
import { waitFor } from "./channel-session-harness"
import { personSendFrame } from "./dispatch-frames"

const temp = temporaryDirectories("claude-send-rows-")
const WORDS = "ship it"
const MESSAGE = "33333333-3333-4333-8333-333333333333"
const SECOND = "44444444-4444-4444-8444-444444444444"
const PLUGIN = { kind: "plugin", name: "claude-envoy" } as const

type Append = Extract<ModEvent, { kind: "append" }>
type Written = ModCallResults["session.message"]

function promptRow(uuid: string, messageId: string): Append {
  return {
    dispatchMessageId: messageId,
    door: "prompt",
    kind: "append",
    message: { content: [{ text: WORDS, type: "text" }], type: "user" },
    origin: { ...PLUGIN, asUser: true },
    uuid,
    wrote: "message",
  }
}

function appendedRow(uuid: string, messageId: string): Append {
  return {
    dispatchMessageId: messageId,
    door: "note",
    kind: "append",
    message: { content: [{ text: WORDS, type: "text" }], isMeta: true, role: "user", type: "user" },
    origin: PLUGIN,
    uuid,
    wrote: "message",
  }
}

async function terminalView() {
  const writes: PromiseWithResolvers<Written>[] = []
  const session = modSession({
    link: {
      connected: () => true,
      request: <N extends ModCallName>(
        call: N,
        _args: ModCallArguments[N],
      ): Promise<ModCallResults[N]> => {
        if (call !== "session.message") return Promise.reject(new Error(`no answer for ${call}`))
        const write = Promise.withResolvers<Written>()
        writes.push(write)
        return write.promise as Promise<ModCallResults[N]>
      },
    },
    warn: () => undefined,
  })
  const runtime = await openRuntime(SESSION, temp())
  const router = createUserTurnRouter({
    dispatch: async () => undefined,
    effortPicked: () => undefined,
    lateRowMs: 1,
    records: runtime,
    refreshSettings: () => undefined,
    reply: async () => undefined,
    session,
    warn: () => undefined,
  })
  const live = running(SESSION, {
    appendedRow: (row) => session.appendedRow(row),
    observe: (event) => {
      session.observe(event)
      runtime.observe(event)
    },
    tagFor: (row) => runtime.messageOf(row),
  })
  await live.control(SESSION, watchRequest)
  return {
    live,
    messageOf: (row: string) => runtime.messageOf(row),
    send: (messageId: string) =>
      carry(
        router,
        SESSION,
        personSendFrame({ body: WORDS, eventId: `evt-${messageId}`, messageId, session: SESSION }),
      ),
    written: (count: number) => waitFor(async () => writes.length === count, "the Send's write"),
    answer: (index: number, result: Written) => writes[index]?.resolve(result),
    lose: (index: number) =>
      writes[index]?.reject(
        new ModRequestUnansweredError("the mod did not answer session.message within 30000 ms"),
      ),
    drawn: () =>
      conversationFrames(live.frames(SESSION)).map(({ message }) => [
        message.id,
        message.dispatchMessageId,
      ]),
    close: async () => {
      live.runner.stop()
      live.mod.close()
      await runtime.close()
    },
  }
}

test.each([
  ["a prompt the mod then answers", promptRow("row-send", MESSAGE), { as: "prompt" }],
  [
    "a row the mod's answer then names",
    appendedRow("row-send", MESSAGE),
    { as: "row", uuid: "row-send" },
  ],
  ["a prompt whose answer never comes", promptRow("row-send", MESSAGE), "lost"],
] as const)(
  "in a terminal session, a Send's row that comes while its write waits for the mod is drawn at once, as the Send, and once: %s",
  async (_case, row, end) => {
    const view = await terminalView()
    try {
      const sending = view.send(MESSAGE)
      await view.written(1)
      view.live.mod.push(row, {
        done: true,
        index: 0,
        kind: "step",
        model: "claude-sonnet-5",
        parts: [{ text: "Shipped.", type: "text" }],
        turnId: "turn-1",
      })
      await settle()
      const drawn = [
        ["u:row-send", MESSAGE],
        ["a:turn-1:0", undefined],
      ]
      expect(view.drawn()).toEqual(drawn)
      if (end === "lost") {
        view.lose(0)
        await expect(sending.effect).rejects.toBeInstanceOf(ModRequestUnansweredError)
      } else view.answer(0, end)
      await settle()
      expect(view.drawn()).toEqual(drawn)
      expect(view.messageOf("row-send")).toBe(MESSAGE)
    } finally {
      await view.close()
    }
  },
)

test("in a terminal session, two Sends of the same words whose writes wait for the mod are drawn once each, as their own Send, in the order their rows came", async () => {
  const view = await terminalView()
  try {
    view.send(MESSAGE)
    await view.written(1)
    view.send(SECOND)
    await view.written(2)
    view.live.mod.push(appendedRow("row-second", SECOND), promptRow("row-first", MESSAGE))
    await settle()
    const drawn = [
      ["u:row-second", SECOND],
      ["u:row-first", MESSAGE],
    ]
    expect(view.drawn()).toEqual(drawn)
    view.answer(1, { as: "row", uuid: "row-second" })
    view.answer(0, { as: "prompt" })
    await settle()
    expect(view.drawn()).toEqual(drawn)
  } finally {
    await view.close()
  }
})
