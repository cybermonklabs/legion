import { expect, test } from "bun:test"
import { settled, until } from "@legion/test-fixtures/wait"
import type { ModEvent } from "../hooks/mod-protocol"
import { type MessageEnd, type ModSession, modSession } from "../src/mod-session"
import { writeSessionHandoff } from "../src/session-identity"
import { heldClock, STARTED_SESSION, startMod } from "./started-mod"

const WORDS = "Not that file."

async function loopTurns(): Promise<void> {
  for (let turns = 0; turns < 5; turns += 1) {
    await new Promise((resolve) => setImmediate(resolve))
  }
}

test.each([
  ["nothing", false],
  ["a /clear", true],
] as const)(
  "a person's message that the next server hands over before the mod finds it ends once the model has it, after %s without a server",
  async (_, isCleared) => {
    const { clock, passes } = heldClock()
    let session = STARTED_SESSION
    let read = ""
    let own: ModSession | undefined
    const heard: ModEvent[] = []
    const { directory, events, handoffFile, request, run, server, startServer } = await startMod({
      clock,
      sessionId: () => {
        read = session
        return session
      },
      observe: (event) => {
        if (own === undefined) return
        heard.push(event)
        own.observe(event)
      },
      attribute: async (row) => (await own?.attributeRow(row)) ?? { saved: false },
      submit: async ({ text }, claude) => {
        await claude.enters({ text, uuid: "line" })
        await claude.run("turn.start", { text, turnId: "turn" })
        return { text }
      },
    })
    await run("session.start", { cwd: directory, isInteractive: true })
    await until("the start at the first server", () => events.some(({ kind }) => kind === "hello"))
    await server.close()
    if (isCleared) {
      session = "after-the-clear"
      await writeSessionHandoff(handoffFile, session)
      await run("session.end", { reason: "clear" })
      await until("the mod to read its next session", () => read === session)
    }
    await loopTurns()
    const next = await startServer()
    own = modSession({ link: next, warn: () => undefined })
    const delivered = own.deliver({
      text: WORDS,
      messageId: "m1",
      content: [{ type: "text", text: WORDS }],
      eventId: "e1",
      saveAttempt: async () => undefined,
      attribute: async () => undefined,
    })
    await until("the mod to take the next server", () => {
      passes(1_000)
      return next.connected()
    })
    const { end } = await settled("the mod's answer to the message", delivered)
    await request("turn")
    await until("the read of the message's row", () =>
      heard.some((event) => event.kind === "rows-read" && event.uuids.includes("line")),
    )
    let ended: MessageEnd | "never" = "never"
    void end?.then((as) => {
      ended = as
    })
    await loopTurns()
    expect({ waited: end !== undefined, ended, kinds: heard.map(({ kind }) => kind) }).toMatchObject({
      waited: true,
      ended: "taken",
    })
  },
)
