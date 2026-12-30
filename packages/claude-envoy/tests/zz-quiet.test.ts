import { expect, test } from "bun:test"
import { existsSync, mkdirSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs"
import { dirname, join } from "node:path"
import { legacyAgentSubject, ROLE_TOPIC_PREFIX } from "@legion/contracts"
import { withoutCardMark } from "@legion/envoy-client/host/card-correlation"
import { MOVED_BTW_REFUSAL } from "@legion/pi-shared/dispatch-user-turn"
import {
  codexInboxDirectory,
  hookTakeState,
  hookTakes,
  recordQueued,
  takenBy,
} from "../src/codex/codex-inbox"
import {
  type CodexSessionRecord,
  codexSessionRecordFile,
  readCodexSessionRecord,
  writeCodexSessionRecord,
} from "../src/codex/codex-session-record"
import { roleStateFile } from "../src/session-identity"
import {
  codexConversations,
  type Fate,
  hookContextRow,
  inputRows,
  type RelayedFrame,
  type Rollout,
  toolCallRow,
  toolResultRow,
  turnEnded,
  turnInterrupted,
  turnStarted,
} from "./codex-record-fixture"
import { sideCodex } from "./codex-shared-fixture"
import { ISSUE_MESSAGE_TOPIC } from "./dispatch-frames"

const openConversation = codexConversations()
const FIRST = "01a2b5d3-56bd-7681-b489-339810d0ce49"
const NEXT = "01a2b5d3-56bd-7681-b489-339810d0ce50"
const SEND = "019c0000-0000-7000-8000-000000000001"
const ROLE = "team.keeper"

type Conversation = ReturnType<typeof openConversation>

const servesOnly = (run: Conversation, one: string, other: string) => (): boolean =>
  run.subscribed(one) && !run.subscribed(other)

test.skip.each([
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
    const inbox = codexInboxDirectory(run.state, FIRST)
    const names = waitingFiles(run)
    if (isTaken) {
      expect(await run.postToolUse()).toContain("A person, to the first session.")
      rmSync(join(inbox, "finished"), { recursive: true })
    }

    await run.record(run.rollout({ thread: NEXT, made: 2 }))
    const places = () => Promise.all(names.map((name) => hookTakeState(inbox, name)))
    await run.until("the end of the wait for each message", async () => {
      const takes = await Promise.all(names.map((name) => hookTakes(inbox, name)))
      return takes.flat().length === 0 && !(await places()).includes("waiting")
    })
    expect(await places()).not.toContain("server")
    await run.until("the next session to register", run.subscribed)
    run.send(run.mail("evt-next", "for the next session"))
    const queued = await run.nextRun()
    expect(queued.thread).toBe(NEXT)
    expect(queued.message).toContain("for the next session")
    expect(run.queuedRuns()).toBe(1)
  },
)

test.skip("a person's prompt in a thread that Codex still holds gives that session its mail again, and a queued turn there does not", async () => {
  const run = openConversation(FIRST)
  const first = run.rollout({ made: 1 })
  await run.start(first)
  const fork = run.rollout({ thread: NEXT, made: 2, base: first.here(), forkedFrom: FIRST })
  await run.record(fork)
  await run.until("the fork alone to be registered", servesOnly(run, NEXT, FIRST))

  expect(await run.prompt(first, "queue")).toBe(NEXT)
  expect(await run.prompt(first, "user")).toBe(FIRST)
  await run.until("the first session alone to be registered", servesOnly(run, FIRST, NEXT))
  const back = run.mail("evt-back", "for the session that the person went back to")
  expect(await sentUntilTaken(run, back)).toBe("queued")
  const queued = await run.nextRun()
  expect(queued.thread).toBe(FIRST)
  expect(queued.message).toContain("for the session that the person went back to")
  expect(run.queuedRuns()).toBe(1)
  queued.end()

  expect(await run.prompt(fork, "user")).toBe(NEXT)
  await run.until("the fork alone to be registered again", servesOnly(run, NEXT, FIRST))
  const forks = run.mail("evt-fork", "for the fork that the person went back to")
  expect(await sentUntilTaken(run, forks)).toBe("queued")
  const forksRun = await run.nextRun()
  expect(forksRun.thread).toBe(NEXT)
  expect(forksRun.message).toContain("for the fork that the person went back to")
  expect(run.queuedRuns()).toBe(2)
})

async function moveHalfway(
  run: Conversation,
  { path, thread }: Rollout,
  others: Partial<CodexSessionRecord> = {},
): Promise<void> {
  const file = codexSessionRecordFile(run.state, process.pid)
  const served = await readCodexSessionRecord(file)
  if (served === undefined) throw new Error("no record names the session of this Codex")
  const moved = { session_id: thread, source: "resume", transcript_path: path }
  await writeCodexSessionRecord(file, { ...served, ...moved, ...others })
}

async function registeredAfterPrompt(run: Conversation, to: Rollout, left: string) {
  expect(await run.prompt(to, "user")).toBe(to.thread)
  const prompted = run.registrations.length
  const subject = legacyAgentSubject(left)
  const heartbeatsOfLeft = () =>
    run.registrations.slice(prompted).filter(({ topics }) => topics.includes(subject)).length
  const isMoved = servesOnly(run, to.thread, left)
  await run.until(
    "the move, or a heartbeat of the left session that began after the hook",
    () => isMoved() || heartbeatsOfLeft() > 1,
  )
  return { to: run.subscribed(to.thread), left: run.subscribed(left) }
}

test.skip("a person's next prompt in a thread ends the registration of the session that they left, also where the hook of the prompt before it was killed between its two files", async () => {
  const run = openConversation(FIRST)
  const first = run.rollout({ made: 1 })
  await run.start(first)
  await run.record(run.rollout({ thread: NEXT, made: 2 }))
  await run.until("the next session alone to be registered", servesOnly(run, NEXT, FIRST))
  await moveHalfway(run, first)

  expect(await registeredAfterPrompt(run, first, NEXT)).toEqual({ to: true, left: false })
})

test.skip("with a role, a message that waits because a hook was killed between its two files shows once in the next session, after the person's next prompt there", async () => {
  const run = openConversation(FIRST)
  const first = run.rollout({ made: 1 })
  const next = run.rollout({ thread: NEXT, made: 2 })
  await startWithRole(run, first)
  await holdsRole(run, first)
  first.append(turnStarted, toolCallRow())
  const { toRole } = directAndRole(run, "half moved")
  run.send(toRole)
  await run.until("the message in the inbox", () => run.waiting() === 1)
  await moveHalfway(run, next)
  await run.until("the message to leave the inbox", () => waitingFiles(run).length === 0)
  expect(run.queuedRuns()).toBe(0)

  expect(await registeredAfterPrompt(run, next, FIRST)).toEqual({ to: true, left: false })
  await holdsRole(run, next)
  expect(await shows(run, next)).toContain("half moved, to the role")
  expect(await run.fates({ copy: listenerCopy(toRole, next) })).toEqual({ copy: "done" })
  run.send(run.mail("evt-after", "after it"))
  expect(await shows(run, next)).toContain("after it")
  expect(run.queuedRuns()).toBe(2)
})

test.skip.each([
  [
    "is asked there once the person is back",
    FIRST,
    { askedIn: FIRST, error: expect.stringContaining("probe stops at fork") },
  ],
  [
    "is answered as not sent once the move has ended",
    NEXT,
    { askedIn: undefined, error: MOVED_BTW_REFUSAL },
  ],
])(
  "while the two files of a move name different sessions, a side question to the one that the person left holds up no other message, and %s",
  async (_, prompted, answered) => {
    const run = openConversation(FIRST)
    const first = run.rollout({ made: 1 })
    const next = run.rollout({ thread: NEXT, made: 2 })
    first.append(turnStarted, toolCallRow())
    await run.start(first)
    const { codex, fork } = sideCodex(run.root)
    const held = run.send(run.mail("evt-held", "in the inbox at the move"))
    await run.until("the message in the inbox", () => run.waiting() === 1)
    await moveHalfway(run, next, { codex_executable: codex })
    await run.until("the message to go back", () => held.answers().includes("nak"))

    const question = run.send(run.person(SEND, "what changed?", { mode: "btw" }))
    expect(await run.relayOnce(run.mail("evt-behind", "behind the question"))).toBe("nak")
    expect(await run.prompt(prompted === FIRST ? first : next, "user")).toBe(prompted)
    await run.until("the answer to the question", () => question.answers().includes("done"))
    const askedIn = existsSync(fork) ? JSON.parse(readFileSync(fork, "utf8")).threadId : undefined
    const [reply, ...others] = run.dispatch.replies.map(({ body }) => body)
    expect({ askedIn, error: reply?.error }).toEqual(answered)
    expect(others).toEqual([])
  },
)

test.skip("a session goes on with its own follows after its fork ended one and began another", async () => {
  const own = { topic: ISSUE_MESSAGE_TOPIC, words: "on the source's topic" }
  const forks = {
    topic: "notifications.dispatch.issue.CORE-2.message",
    words: "on the fork's topic",
  }
  const run = openConversation(FIRST)
  const first = run.rollout({ made: 1 })
  await run.start(first)
  await run.callTool("envoy_subscribe", { topics: [own.topic] })
  const follows = (thread: string, since = 0): readonly string[] => {
    const subject = legacyAgentSubject(thread)
    const last = run.registrations.slice(since).findLast(({ topics }) => topics.includes(subject))
    return (last?.topics ?? []).filter((topic) => topic === own.topic || topic === forks.topic)
  }

  const fork = run.rollout({ thread: NEXT, made: 2, base: first.here(), forkedFrom: FIRST })
  await run.record(fork, true)
  await run.until("the fork to take the list along", () => follows(NEXT).includes(own.topic))
  await run.callTool("envoy_unsubscribe", { topics: [own.topic] })
  await run.callTool("envoy_subscribe", { topics: [forks.topic] })
  await run.until("the fork to follow its own topic alone", () => {
    const [topic, ...others] = follows(NEXT)
    return topic === forks.topic && others.length === 0
  })

  const before = run.registrations.length
  expect(await run.prompt(first, "user")).toBe(FIRST)
  await run.until("the first session to register its follows again", () => {
    return run.subscribed(FIRST) && follows(FIRST, before).includes(own.topic)
  })
  const post = ({ topic, words }: typeof own): Promise<Fate> =>
    sentUntilTaken(run, { ...run.mail(`evt-${topic}`, words, topic), subject: topic })
  const forksPost = await post(forks)
  expect({ follows: follows(FIRST, before), forksPost }).toEqual({
    follows: [own.topic],
    forksPost: "done",
  })
  expect(await post(own)).toBe("queued")
  expect(await shows(run, first)).toContain(own.words)
  expect(run.queuedRuns()).toBe(1)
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
  return {
    subject: legacyAgentSubject(thread),
    payload: JSON.stringify({ ...item, ...copied }),
    ...(item.topic === subject ? { scopeSubject: subject } : {}),
  }
}

async function sentUntilTaken(run: Conversation, frame: RelayedFrame): Promise<Fate> {
  for (;;) {
    const fate = await run.relayOnce(frame)
    if (fate !== "nak") return fate
  }
}

async function shows(run: Conversation, { append, thread }: Rollout): Promise<string> {
  const queued = await run.nextRun()
  expect(queued.thread).toBe(thread)
  queued.end()
  append(...inputRows(queued.message, queued.clientId))
  return queued.message
}

test.skip("with a role, a card that waits in the queue of an interrupted thread stays there after a /new, and its copy does not show in the next session", async () => {
  const run = openConversation(FIRST)
  const first = run.rollout({ made: 1 })
  await startWithRole(run, first)
  await holdsRole(run, first)
  first.append(turnStarted, turnInterrupted)
  const card = run.mail("evt-interrupted", "the build is green")
  run.send(card)
  const queued = await run.nextRun()
  queued.end()

  const next = run.rollout({ thread: NEXT, made: 2 })
  await run.record(next)
  await holdsRole(run, next)
  const copy = run.send(listenerCopy(card, next))
  await run.until("the answer of the listener's copy", () => copy.answers().includes("done"))
  run.send(run.mail("evt-after", "after it"))
  expect(await shows(run, next)).toContain("after it")
  expect({ runs: run.queuedRuns(), waitsInFirst: queued.waits() }).toEqual({
    runs: 2,
    waitsInFirst: true,
  })
})

async function backAfterAPost(hasRole: boolean) {
  const run = openConversation(FIRST, { follows: [ISSUE_MESSAGE_TOPIC] })
  const first = run.rollout({ made: 1 })
  const next = run.rollout({ thread: NEXT, made: 2 })
  const serves = (journal: Rollout): Promise<boolean> =>
    hasRole
      ? holdsRole(run, journal)
      : run.until("the session to register", () => run.subscribed(journal.thread))
  await (hasRole ? startWithRole(run, first) : run.start(first))
  await serves(first)
  await run.record(next)
  await serves(next)
  const post = run.topicPost("evt-post", "to each session that follows")
  const sent = run.send(post)
  const queued = await run.nextRun()
  queued.end()
  queued.take()
  next.append(...inputRows(queued.message, queued.clientId))
  await run.until("the answer for the left session", () => sent.answers().includes("done"))

  expect(await run.prompt(first, "user")).toBe(FIRST)
  await serves(first)
  return { run, post }
}


test.each([["loud", 1], ["loud", 2], ["loud", 3], ["loud", 4]] as const)(
  "zz a role's copy that the left session showed, then the session's own %s copy, sent again after each refusal (%i): the session shows it once",
  async (_, n) => {
    const { run, post } = await backAfterAPost(true)
    const topic = `${ROLE_TOPIC_PREFIX}${ROLE}`
    const envelope = JSON.parse(post.payload)
    const sent = run.send({ subject: topic, payload: JSON.stringify({ ...envelope, topic }) })
    await run.until("the answer for the role's copy", () => sent.answers().includes("done"))
    const from = performance.now()
    const refused: string[] = []
    let isShown = false
    const shown = run.nextRun().then((one) => {
      isShown = true
      return one
    })
    for (;;) {
      const mine = run.send({ subject: post.subject, payload: post.payload })
      await run.until("an end of this try", () => isShown || mine.answers().includes("nak"))
      if (isShown) break
      refused.push(`${mine.answers().join("+")} at ${Math.round(performance.now() - from)} ms`)
      await Bun.sleep(250)
    }
    const one = await shown
    one.end()
    console.log("ZZ", n, JSON.stringify({ refused, shownAfterMs: Math.round(performance.now() - from), thread: one.thread, words: one.message.includes("to each session that follows") }))
    expect(one.thread).toBe(FIRST)
    expect(one.message).toContain("to each session that follows")
  },
)
