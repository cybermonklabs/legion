import { expect, test } from "bun:test"
import { join } from "node:path"
import { legacyAgentSubject } from "@legion/contracts"
import { renderInbound } from "@legion/envoy-client/delivery"
import type { DispatchClient } from "@legion/envoy-client/dispatch-http"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import type { ModCallArguments, ModCallName, ModCallResults, ModEvent } from "../hooks/mod-protocol"
import { ModRequestUnansweredError } from "../src/mod-link"
import { modSession } from "../src/mod-session"
import { createUserTurnRouter } from "../src/user-turn-router"
import { readUserTurnState, userTurnState } from "../src/user-turn-state"
import { conversationFrames, running, SESSION, settle, watchRequest } from "./agent-stream-harness"
import { waitFor } from "./channel-session-harness"
import { personPostFrame } from "./dispatch-frames"
import { NO_TRANSCRIPT } from "./no-transcript"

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
  const stateFile = join(temp(), "turns.json")
  const state = userTurnState(stateFile, await readUserTurnState(stateFile))
  const router = createUserTurnRouter({
    ...NO_TRANSCRIPT,
    tell: () => undefined,
    dispatch: async () =>
      ({
        acceptCommentDelivery: async (id: string) => ({
          body: WORDS,
          delivery: "steer",
          comment_id: id,
        }),
      }) as unknown as DispatchClient,
    effortPicked: () => undefined,
    refreshSettings: () => undefined,
    reply: async () => undefined,
    session,
    sessionId: () => SESSION,
    state,
    taken: async () => undefined,
    warn: () => undefined,
  })
  const live = running(undefined, SESSION, {
    appendedRow: (row) => session.appendedRow(row),
    observe: (event) => {
      session.observe(event)
      router.observe(event)
    },
    tagFor: (row) => state.messageOf(row),
  })
  await live.control(SESSION, watchRequest)
  return {
    live,
    state,
    send: async (messageId: string) => {
      const rendered = renderInbound(
        personPostFrame({
          body: WORDS,
          eventId: `evt-${messageId}`,
          postId: messageId,
          session: SESSION,
        }),
        SESSION,
        legacyAgentSubject(SESSION),
      )
      const write = await router.prepare(
        rendered,
        () => undefined,
        () => undefined,
      )
      try {
        return await write?.handoff()
      } catch (error) {
        if (error instanceof ModRequestUnansweredError) return "unanswered"
        throw error
      }
    },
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
      await router.idle()
    },
  }
}

test.each([
  ["a prompt the mod then answers", promptRow("row-send", MESSAGE), { as: "prompt" }, "taken"],
  [
    "a row the mod's answer then names",
    appendedRow("row-send", MESSAGE),
    { as: "row", uuid: "row-send" },
    "taken",
  ],
  ["a prompt whose answer never comes", promptRow("row-send", MESSAGE), "lost", "unanswered"],
] as const)(
  "in a terminal session, a Send's row that comes while its write waits for the mod is drawn at once, as the Send, and once: %s",
  async (_case, row, end, outcome) => {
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
      if (end === "lost") view.lose(0)
      else view.answer(0, end)
      expect(await sending).toBe(outcome)
      await settle()
      expect(view.drawn()).toEqual(drawn)
      expect(view.state.messageOf("row-send")).toBe(MESSAGE)
    } finally {
      await view.close()
    }
  },
)

test("in a terminal session, two Sends of the same words whose writes wait for the mod are drawn once each, as their own Send, in the order their rows came", async () => {
  const view = await terminalView()
  try {
    const first = view.send(MESSAGE)
    await view.written(1)
    const second = view.send(SECOND)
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
    expect(await Promise.all([first, second])).toEqual(["taken", "taken"])
    await settle()
    expect(view.drawn()).toEqual(drawn)
  } finally {
    await view.close()
  }
})
