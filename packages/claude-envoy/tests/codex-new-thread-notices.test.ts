import { expect, test } from "bun:test"
import { appendFileSync, readdirSync, statSync, truncateSync } from "node:fs"
import { join } from "node:path"
import { legacyAgentSubject } from "@legion/contracts"
import { codexHostRecordsFile } from "../src/codex/codex-host-records"
import {
  codexInboxDirectory,
  hookTakeState,
  noteHookTake,
  putInbox,
  takeInbox,
  waitingItems,
} from "../src/codex/codex-inbox"
import { sessionHandoffFile, writeSessionHandoff } from "../src/session-identity"
import { CLOCK_AHEAD_MS, codexConversations, type Rollout } from "./codex-record-fixture"
import { otherProcess } from "./other-process"

const openConversation = codexConversations()
const FIRST = "01a2b5d3-56bd-7681-b489-339810d0ce49"
const NEXT = "01a2b5d3-56bd-7681-b489-339810d0ce50"

type Conversation = ReturnType<typeof openConversation>

const takesUpBy = [
  [
    "a person's prompt",
    (run: Conversation, session: Rollout): Promise<unknown> => run.prompt(session, "user"),
  ],
  [
    "a new Codex",
    (run: Conversation, session: Rollout): Promise<unknown> => run.sessionStart(session),
  ],
] as const

test.each(takesUpBy)(
  "%s that takes up a session shows no notice from before it there, and leaves a message where it is",
  async (_, takesUp) => {
    const run = openConversation(FIRST)
    const inbox = codexInboxDirectory(run.state, FIRST)
    const notice = await putInbox(inbox, { content: "notice: the file is damaged", status: true })
    const message = await putInbox(inbox, { content: "A card." })
    await run.record(run.rollout({ thread: NEXT, made: 2 }))

    await takesUp(run, run.rollout({ made: 1 }))
    expect(await hookTakeState(inbox, notice)).toBeUndefined()
    expect(await hookTakeState(inbox, message)).toBe("waiting")
  },
)

test.each(takesUpBy)(
  "%s that takes up a session leaves there the end of an outage that it has read about, and of no other",
  async (_, takesUp) => {
    const run = openConversation(FIRST)
    const inbox = codexInboxDirectory(run.state, FIRST)
    const put = (outage: number, isOver: boolean): Promise<string> => {
      const line = { of: "records", session: FIRST, outage, isOver } as const
      return putInbox(inbox, { content: `outage ${outage}`, status: true, line })
    }
    const take = async (outage: number): Promise<string> => {
      const name = await put(outage, false)
      expect(await takeInbox(inbox, "hook")).toHaveLength(1)
      return name
    }
    const killed = otherProcess()
    await killed.end()
    await take(1)
    await noteHookTake(inbox, await take(3), {
      id: crypto.randomUUID(),
      hook: killed.identity,
      codex: killed.identity,
      turnId: null,
      toolUseId: null,
    })
    const lines = [await put(1, true), await put(2, false), await put(2, true), await put(3, true)]
    await run.record(run.rollout({ thread: NEXT, made: 2 }))

    await takesUp(run, run.rollout({ made: 1 }))
    const isLeft = async (name: string): Promise<boolean> =>
      (await hookTakeState(inbox, name)) !== undefined
    expect(await Promise.all(lines.map(isLeft))).toEqual([true, false, false, false])
  },
)

const REFUSED = "durable delivery is disconnected — Invalid complete host record JSON"

test.each([
  [
    "a new Codex's hook",
    (run: Conversation, session: Rollout): Promise<void> => run.sessionStart(session),
  ],
  [
    "the hand-off file, before it has read the session's record",
    (run: Conversation, { thread }: Rollout): Promise<void> =>
      writeSessionHandoff(sessionHandoffFile(run.state, process.pid), thread),
  ],
] as const)(
  "a session that a person goes back to hears again, itself, that its records are damaged, where the server learns of it from %s",
  async (_, goesBack) => {
    const run = openConversation(FIRST)
    const first = run.rollout({ made: 1 })
    const next = run.rollout({ thread: NEXT, made: 2 })
    await run.start(first)
    await run.kill()
    appendFileSync(codexHostRecordsFile(run.state, FIRST), "damaged\n")
    const clock = run.clockThatJumps()
    await run.start(first, { preload: clock.preload })
    clock.jump()
    await run.until("the notice to wait for a hook", () => run.waiting() === 1)
    const [earlier] = readdirSync(join(codexInboxDirectory(run.state, FIRST), "waiting"))
    await run.record(next)
    await run.until("the next session to register", run.subscribed)

    await goesBack(run, first)
    await run.until("the damaged records to be refused again", () => run.timesLogged(REFUSED) === 2)
    const before = run.registrations.length
    const subject = legacyAgentSubject(NEXT)
    await run.record(next)
    await run.until("the next session to register again", () =>
      run.registrations.slice(before).some(({ topics }) => topics.includes(subject)),
    )
    const newIn = async (thread: string): Promise<number> => {
      const waiting = await waitingItems(codexInboxDirectory(run.state, thread))
      return waiting.filter(({ name }) => name !== earlier).length
    }
    expect({ back: await newIn(FIRST), left: await newIn(NEXT) }).toEqual({ back: 1, left: 0 })
  },
)

test("a session that has read that its records are damaged, and that a person goes back to, hears of the repair, although it has not read the line that it was told again", async () => {
  const run = openConversation(FIRST)
  const first = run.rollout({ made: 1 })
  await run.start(first)
  await run.kill()
  const records = codexHostRecordsFile(run.state, FIRST)
  const { size } = statSync(records)
  appendFileSync(records, "damaged\n")
  const clock = run.clockThatJumps()
  await run.start(first, { preload: clock.preload })
  clock.jump()
  expect(await run.postToolUse()).toContain("Envoy inbound unavailable")
  await run.record(run.rollout({ thread: NEXT, made: 2 }))
  await run.until("the next session to register", run.subscribed)
  await run.record(first)
  await run.until("the line to wait again", () => run.waiting() === 1)

  truncateSync(records, size)
  clock.jump()
  await run.until("the session to take mail", run.subscribed)
  run.send(run.mail("evt-after", "after the repair"))
  const queued = await run.nextRun()
  queued.end()
  const waiting = await waitingItems(codexInboxDirectory(run.state, FIRST))
  expect(waiting.map(({ item }) => item.content)).toEqual([
    expect.stringContaining("Envoy inbound restored"),
  ])
})

test.each([
  ["has read", true],
  ["has not read", false],
] as const)(
  "a session that %s that Codex's queue cannot be read, and that a person leaves, alone hears of the end, also after a return",
  async (_, hasRead) => {
    const run = openConversation(FIRST)
    const first = run.rollout({ made: 1 })
    await run.start(first)
    const mail = run.mail("evt-first", "for the first session")
    run.send(mail)
    const queued = await run.nextRun()
    queued.end()
    await run.kill()

    const repair = run.breakQueueReads()
    const clock = run.clockThatJumps(CLOCK_AHEAD_MS)
    await run.start(first, { preload: clock.preload })
    run.send(mail)
    await run.until("the message to wait for the queue", () =>
      run.logs("a message waits until every place where it can be was read"),
    )
    clock.jump()
    await run.until("the line on the queue", () => run.waiting() === 1)
    if (hasRead) expect(await run.postToolUse()).toContain("Envoy inbound unavailable")
    await run.record(run.rollout({ thread: NEXT, made: 2 }))
    await run.until("the next session to register", run.subscribed)

    const linesIn = async (thread: string): Promise<readonly string[]> => {
      const waiting = await waitingItems(codexInboxDirectory(run.state, thread))
      return waiting.map(({ item }) => /Envoy inbound \w+/.exec(item.content)?.[0] ?? item.content)
    }
    const lines = async () => ({ first: await linesIn(FIRST), next: await linesIn(NEXT) })
    const before = await lines()
    repair()
    clock.jump()
    await run.until("the end of the outage", async () => !Bun.deepEquals(await lines(), before))
    const ended = { first: hasRead ? ["Envoy inbound restored"] : [], next: [] }
    expect(await lines()).toEqual(ended)
    await run.sessionStart(first)
    expect(await lines()).toEqual(ended)
  },
)
