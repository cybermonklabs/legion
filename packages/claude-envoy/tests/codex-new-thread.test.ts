import { expect, test } from "bun:test"
import { mkdirSync, readdirSync, rmSync, writeFileSync } from "node:fs"
import { dirname, join } from "node:path"
import { legacyAgentSubject, ROLE_TOPIC_PREFIX } from "@legion/contracts"
import { codexInboxDirectory, takenBy } from "../src/codex/codex-inbox"
import { roleStateFile } from "../src/session-identity"
import {
  codexConversations,
  inputRows,
  type RelayedFrame,
  type Rollout,
  toolCallRow,
  toolResultRow,
  turnEnded,
  turnStarted,
} from "./codex-record-fixture"
import { ISSUE_MESSAGE_TOPIC } from "./dispatch-frames"

const openConversation = codexConversations()
const FIRST = "01a2b5d3-56bd-7681-b489-339810d0ce49"
const NEXT = "01a2b5d3-56bd-7681-b489-339810d0ce50"
const SEND = "019c0000-0000-7000-8000-000000000001"
const ROLE = "team.keeper"

type Conversation = ReturnType<typeof openConversation>

test.each([
  ["that no hook took", false],
  ["whose hook ended without its note", true],
] as const)(
  "outside a pod and without a role, a message %s stays with its own session at a /new",
  async (_, isTaken) => {
    const run = openConversation(FIRST)
    const first = run.rollout({ made: 1 })
    first.append(turnStarted, toolCallRow())
    await run.start(first)
    run.send(run.mail("evt-first", "for the first session"))
    run.send(run.person(SEND, "A person, to the first session."))
    await run.until("both messages waiting", () => run.waiting() === 2)
    if (isTaken) {
      expect(await run.postToolUse()).toContain("A person, to the first session.")
      rmSync(join(codexInboxDirectory(run.state, FIRST), "finished"), { recursive: true })
    }

    await run.record(run.rollout({ thread: NEXT, made: 2 }))
    await run.until("the next session to register", run.subscribed)
    run.send(run.mail("evt-next", "for the next session"))
    const queued = await run.nextRun()
    expect(queued.thread).toBe(NEXT)
    expect(queued.message).toContain("for the next session")
    expect(run.queuedRuns()).toBe(1)
  },
)

test("a person's prompt in a thread that Codex still holds gives that session its mail again, and a queued turn there does not", async () => {
  const run = openConversation(FIRST)
  const first = run.rollout({ made: 1 })
  await run.start(first)
  const fork = run.rollout({ thread: NEXT, made: 2, base: first.here(), forkedFrom: FIRST })
  await run.record(fork)
  const servesOnly = (one: string, other: string) => () =>
    run.subscribed(one) && !run.subscribed(other)
  await run.until("the fork alone to be registered", servesOnly(NEXT, FIRST))

  expect(await run.prompt(first, "queue")).toBe(NEXT)
  expect(await run.prompt(first, "user")).toBe(FIRST)
  await run.until("the first session alone to be registered", servesOnly(FIRST, NEXT))
  run.send(run.mail("evt-back", "for the session that the person went back to"))
  const queued = await run.nextRun()
  expect(queued.thread).toBe(FIRST)
  expect(queued.message).toContain("for the session that the person went back to")
  expect(run.queuedRuns()).toBe(1)
  queued.end()

  expect(await run.prompt(fork, "user")).toBe(NEXT)
  await run.until("the fork to be registered again", () => run.subscribed(NEXT))
})

async function startWithRole(run: Conversation, journal: Rollout): Promise<void> {
  const file = roleStateFile(run.state, journal.thread)
  mkdirSync(dirname(file), { recursive: true })
  writeFileSync(file, JSON.stringify({ session_id: journal.thread, role: ROLE }))
  await run.start(journal)
}

const holdsRole = (run: Conversation, { thread }: Rollout): Promise<boolean> =>
  run.until(
    `the role with ${thread}`,
    () => run.subscribed(thread) && run.roleClaims.at(-1)?.session_id === thread,
  )

const directAndRole = (run: Conversation, name: string) => ({
  direct: run.mail(`evt-${name}-direct`, `${name}, to the session`),
  toRole: run.mail(`evt-${name}-role`, `${name}, to the role`, `${ROLE_TOPIC_PREFIX}${ROLE}`),
})

function listenerCopy({ payload, subject }: RelayedFrame, { thread }: Rollout): RelayedFrame {
  const item = JSON.parse(payload)
  const copied =
    item.topic === subject
      ? { topic: legacyAgentSubject(thread), dedupe_key: `agent.takeover.${item.event_id}` }
      : {
          dedupe_key: `envoy.role.forward.publish.${item.event_id}`,
          kept_at: item.issued_at + 1_000,
        }
  return { subject: legacyAgentSubject(thread), payload: JSON.stringify({ ...item, ...copied }) }
}

async function shows(run: Conversation, { append, thread }: Rollout): Promise<string> {
  const queued = await run.nextRun()
  expect(queued.thread).toBe(thread)
  queued.end()
  append(...inputRows(queued.message, queued.clientId))
  return queued.message
}

test.each([
  ["/new", ""],
  ["/new", " and a restart between the copies"],
  ["/resume", ""],
  ["/resume", " and a restart between the copies"],
] as const)(
  "with a role, after %s%s a message that the plugin held for the left session shows once, whichever of its copies comes first",
  async (way, restart) => {
    const run = openConversation(FIRST, { follows: [ISSUE_MESSAGE_TOPIC] })
    const first = run.rollout({ made: 1 })
    const next = run.rollout({ thread: NEXT, made: 2 })
    await startWithRole(run, first)
    await holdsRole(run, first)
    if (way === "/resume") {
      await run.record(next)
      await holdsRole(run, next)
    }
    const [left, current] = way === "/new" ? [first, next] : [next, first]
    left.append(turnStarted, toolCallRow())
    const late = directAndRole(run, "with a hook")
    for (const frame of Object.values(late)) run.send(frame)
    await run.until("two messages for the hook", () => run.waiting() === 2)
    await run.postToolUse()
    const inbox = codexInboxDirectory(run.state, left.thread)
    const withHook = readdirSync(join(inbox, "taken"))
    expect(withHook).toHaveLength(2)
    const words = "A person, to the left session."
    const early = directAndRole(run, "waiting")
    const others = [run.person(SEND, words), run.topicPost("evt-topic", "waiting, to the topic")]
    for (const frame of [...Object.values(early), ...others]) run.send(frame)
    await run.until("four waiting messages", () => run.waiting() === 4)

    if (way === "/new") await run.record(current)
    else expect(await run.prompt(current, "user")).toBe(current.thread)
    const moved = []
    for (let shown = 0; shown < 4; shown++) moved.push(await shows(run, current))
    for (const said of ["waiting, to the session", "waiting, to the role", "to the topic", words]) {
      expect(moved.filter((message) => message.includes(said))).toHaveLength(1)
    }
    await holdsRole(run, current)
    const copies = (frames: ReturnType<typeof directAndRole>) => ({
      direct: listenerCopy(frames.direct, current),
      toRole: listenerCopy(frames.toRole, current),
    })
    const copiesOfMoved = () => run.fates({ ...copies(early), person: run.person(SEND, words) })
    const handled = { direct: "done", toRole: "done" } as const
    if (restart === "") expect(await copiesOfMoved()).toEqual({ ...handled, person: "done" })
    const movedIds = ["evt-waiting-direct", "evt-waiting-role", "evt-topic", `event-${SEND}`]
    await run.until("the current session's record of each moved message", () =>
      movedIds.every((id) =>
        run
          .completions()
          .some(({ identity, outcome }) => identity.eventId === id && outcome.shown === true),
      ),
    )
    for (const [name, frame] of Object.entries(copies(late))) {
      const sent = run.send(frame)
      expect(await shows(run, current)).toContain("with a hook")
      await run.until(`the answer of the listener's ${name} copy`, () =>
        sent.answers().includes("done"),
      )
    }

    if (restart !== "") {
      await run.kill()
      await run.start(current)
    }
    left.append(toolResultRow("done"), turnEnded)
    if (restart === "") {
      await run.until("what the hook held to leave the left session's inbox", async () => {
        const takers = await Promise.all(withHook.map((name) => takenBy(inbox, name)))
        return takers.every((taker) => taker === "server")
      })
    }
    expect(await copiesOfMoved()).toEqual({ ...handled, person: "done" })
    expect(await run.fates(copies(late))).toEqual(handled)
    run.send(run.mail("evt-after", "after all of them"))
    expect(await shows(run, current)).toContain("after all of them")
    expect(run.queuedRuns()).toBe(7)
  },
)
