import { expect, test } from "bun:test"
import { settled, until } from "@legion/test-fixtures/wait"
import { type ModSession, modSession } from "../src/mod-session"
import { heldClock, startMod } from "./started-mod"

const WORDS = "Not that file."

async function loopTurns(): Promise<void> {
  for (let turns = 0; turns < 8; turns += 1) {
    await new Promise((resolve) => setImmediate(resolve))
  }
}

test("a message whose row waits for its save as the server is replaced goes back to Envoy from the next server", async () => {
  const { clock, passes } = heldClock()
  let own: ModSession | undefined
  const { directory, engine, enters, events, run, server, startServer } = await startMod({
    clock,
    observe: (event) => own?.observe(event),
    attribute: async (row) => (await own?.attributeRow(row)) ?? { saved: false },
    submit: async ({ text }) => ({ text }),
  })
  const message = {
    text: WORDS,
    messageId: "m1",
    content: [{ type: "text", text: WORDS }],
    eventId: "e1",
    saveAttempt: async () => undefined,
    attribute: async () => undefined,
  } as const
  await run("session.start", { cwd: directory, isInteractive: true })
  await run("turn.start", { text: "go", turnId: "turn" })
  own = modSession({ link: server, warn: () => undefined })
  const first = await settled("the first server's hand-over", own.deliver(message))
  first.end?.catch(() => undefined)
  await loopTurns()
  await server.close()
  const { fetch } = engine.http
  const handedOver = Promise.withResolvers<void>()
  engine.http.fetch = async (url, init) => {
    if (url.includes("attribut")) await handedOver.promise
    return await fetch(url, init)
  }
  const line = enters({ text: WORDS, uuid: "line" })
  await loopTurns()
  const next = await startServer()
  own = modSession({ link: next, warn: () => undefined })
  const again = own.deliver(message)
  await until("the mod to take the next server", () => {
    passes(1_000)
    return next.connected()
  })
  const { end } = await settled("the next server's hand-over", again)
  let ended = "never"
  end?.then(
    (as) => {
      ended = as
    },
    () => {
      ended = "goes back"
    },
  )
  handedOver.resolve()
  const text = await line
  await run("turn.complete", {
    answer: "",
    durationMs: 1,
    isAborted: false,
    reason: "answer",
    turnId: "turn",
  })
  await until("the mod to give the message back", () =>
    events.some(({ kind }) => kind === "rows-given-back"),
  )
  await loopTurns()
  expect({ hasWords: text.includes(WORDS), waited: end !== undefined, ended }).toEqual({
    hasWords: false,
    waited: true,
    ended: "goes back",
  })
})
