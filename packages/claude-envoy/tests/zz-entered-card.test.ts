import { expect, test } from "bun:test"
import { until } from "@legion/test-fixtures/wait"
import { MOD_ROUTE_ROW_ATTRIBUTION } from "../hooks/mod-protocol"
import { type ModSession, modSession } from "../src/mod-session"
import { comesWithinAMinute, heldClock, holdsRequest, startMod } from "./started-mod"

const WORDS = "Not that file."
const settled = () => new Promise<void>((resolve) => setImmediate(resolve))

async function lineWaitsForNextServer() {
  const { clock, passes } = heldClock()
  const rig = await startMod({
    clock,
    observe: (event) => own.session.observe(event),
    attribute: (row) => own.session.attributeRow(row),
    submit: async ({ text }) => ({ text }),
  })
  const own: { session: ModSession } = {
    session: modSession({ link: rig.server, warn: () => undefined }),
  }
  await rig.run("session.start", { cwd: rig.directory, isInteractive: true })
  await rig.run("turn.start", { text: "go", turnId: "turn" })
  const before = (await own.session.stopState(5_000)).unread
  const first = await own.session.deliver({
    text: WORDS,
    messageId: "m1",
    content: [{ type: "text", text: WORDS }],
    eventId: "e1",
    saveAttempt: async () => undefined,
    attribute: async () => undefined,
  })
  first.end?.catch(() => undefined)
  await rig.server.close()
  const save = holdsRequest(rig.engine, MOD_ROUTE_ROW_ATTRIBUTION, rig.server.socketPath)
  const line = rig.enters({ text: WORDS, uuid: "line" })
  const next = await rig.startServer()
  own.session = modSession({ link: next, warn: () => undefined })
  const state = own.session.stopState(30_000)
  expect(await comesWithinAMinute(passes, next.connected)).toBe(true)
  return { ...rig, own, save, line, before, unread: (await state).unread }
}

test("zz the next server hears that a message whose line waits for its save is unread", async () => {
  const { save, line, before, unread } = await lineWaitsForNextServer()
  save.goesOn()
  await line
  expect({ before, unread }).toEqual({ before: [], unread: ["m1"] })
})

test("zz a card that the next server sends for a message whose line waits for its save gets an end", async () => {
  const { own, save, line, run, events } = await lineWaitsForNextServer()
  const text = `envoy:\n  mark: 0123456789abcdef01234567\n  id: e1\n  from: dispatch\n  summary: ${WORDS}`
  const { as, end } = await own.session.show({
    text,
    content: [{ type: "text", text }],
    eventId: "e1",
    dispatchMessageId: "m1",
    mayWrite: async () => undefined,
  })
  let ended = "never"
  void end?.then(
    (how) => {
      ended = how
    },
    () => {
      ended = "goes back"
    },
  )
  save.goesOn()
  const hasWords = (await line).includes(WORDS)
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
  for (let turns = 0; turns < 20; turns += 1) await settled()
  const givenBack = events.filter(({ kind }) => kind === "rows-given-back")
  console.log(JSON.stringify({ as, hasWords, waits: end !== undefined, ended, givenBack }))
  expect({ hasWords, ended }).toEqual({ hasWords: false, ended: "goes back" })
})
