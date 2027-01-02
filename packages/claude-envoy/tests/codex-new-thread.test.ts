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
  waitingItems,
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
  type ToolAnswer,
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
const LAST = "01a2b5d3-56bd-7681-b489-339810d0ce51"
const SEND = "019c0000-0000-7000-8000-000000000001"
const ROLE = "team.keeper"

type Conversation = ReturnType<typeof openConversation>

const toolJson = ({ content }: NonNullable<ToolAnswer["result"]>): unknown =>
  JSON.parse(content[0]?.text ?? "")

const servesOnly = (run: Conversation, one: string, other: string) => (): boolean =>
  run.subscribed(one) && !run.subscribed(other)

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
    const toNext = run.mail("evt-next", "for the next session")
    expect(await run.relayUntilTaken(toNext)).toBe("queued")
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
  await run.until("the fork alone to be registered", servesOnly(run, NEXT, FIRST))

  expect(await run.prompt(first, "queue")).toBe(NEXT)
  expect(await run.prompt(first, "user")).toBe(FIRST)
  await run.until("the first session alone to be registered", servesOnly(run, FIRST, NEXT))
  const back = run.mail("evt-back", "for the session that the person went back to")
  expect(await run.relayUntilTaken(back)).toBe("queued")
  const queued = await run.nextRun()
  expect(queued.thread).toBe(FIRST)
  expect(queued.message).toContain("for the session that the person went back to")
  expect(run.queuedRuns()).toBe(1)
  queued.end()

  expect(await run.prompt(fork, "user")).toBe(NEXT)
  await run.until("the fork alone to be registered again", servesOnly(run, NEXT, FIRST))
  const forks = run.mail("evt-fork", "for the fork that the person went back to")
  expect(await run.relayUntilTaken(forks)).toBe("queued")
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

test("a person's next prompt in a thread ends the registration of the session that they left, also where the hook of the prompt before it was killed between its two files", async () => {
  const run = openConversation(FIRST)
  const first = run.rollout({ made: 1 })
  await run.start(first)
  await run.record(run.rollout({ thread: NEXT, made: 2 }))
  await run.until("the next session alone to be registered", servesOnly(run, NEXT, FIRST))
  await moveHalfway(run, first)

  expect(await registeredAfterPrompt(run, first, NEXT)).toEqual({ to: true, left: false })
})

test("with a role, a message that waits because a hook was killed between its two files shows once in the next session, after the person's next prompt there", async () => {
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

test.each([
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

test("a session goes on with its own follows after its fork ended one and began another", async () => {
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
    run.relayUntilTaken({ ...run.mail(`evt-${topic}`, words, topic), subject: topic })
  const forksPost = await post(forks)
  expect({ follows: follows(FIRST, before), forksPost }).toEqual({
    follows: [own.topic],
    forksPost: "done",
  })
  expect(await post(own)).toBe("queued")
  expect(await shows(run, first)).toContain(own.words)
  expect(run.queuedRuns()).toBe(1)
})

test("an empty topic in a subscribe is refused by name, and the session still gets its mail", async () => {
  const run = openConversation(FIRST)
  const first = run.rollout({ made: 1 })
  await run.start(first)
  const topic = "notifications.dispatch.issue.CORE-2.message"
  const answer = await run.callTool("envoy_subscribe", { topics: ["", topic] })
  expect(JSON.stringify(answer)).toContain("Envoy refused the empty topic")
  const last = run.registrations.findLast(({ topics }) => topics.includes(topic))
  expect(last?.topics).not.toContain("")
  const mail = { ...run.mail("evt-after", "after the empty topic", topic), subject: topic }
  expect(await run.relayUntilTaken(mail)).toBe("queued")
  expect(await shows(run, first)).toContain("after the empty topic")
})

test("a fork's own plugin server has its Envoy tools at once, while the older conversation is still loaded", async () => {
  const topics = [ISSUE_MESSAGE_TOPIC, "notifications.dispatch.issue.CORE-2.message"] as const
  const [own, forks] = topics
  const run = openConversation(FIRST)
  const first = run.rollout({ made: 1 })
  await run.start(first)
  await run.callTool("envoy_subscribe", { topics: [own] })
  const fork = run.rollout({ thread: NEXT, made: 2, base: first.here(), forkedFrom: FIRST })
  const call = await run.startWaiting(fork)
  await run.record(fork, true)
  await run.until("the fork alone to be registered", servesOnly(run, NEXT, FIRST))

  const answers = [
    await call("envoy_unsubscribe", { topics: [own] }),
    await call("envoy_subscribe", { topics: [forks] }),
    await call("envoy_send", { session_id: "ses_peer", message: "from the fork" }),
  ]
  const subject = legacyAgentSubject(NEXT)
  const last = run.registrations.findLast((each) => each.topics.includes(subject))
  const follows = topics.filter((topic) => last?.topics.includes(topic))
  const refusals = answers.flatMap(({ error }) => error ?? [])
  expect({ refusals, follows, sent: run.sends }).toEqual({
    refusals: [],
    follows: [forks],
    sent: [{ from: NEXT, to: "ses_peer", message: "from the fork" }],
  })
})

test("the Envoy tools of a thread that Codex does not serve now send nothing, and work again after a person's prompt there", async () => {
  const run = openConversation(FIRST)
  const first = run.rollout({ made: 1 })
  await run.start(first)
  const next = run.rollout({ thread: NEXT, made: 2 })
  const call = await run.startWaiting(next)
  const send = () => call("envoy_send", { session_id: "ses_peer", message: "from the next one" })
  expect((await send()).error).toEqual(
    expect.objectContaining({
      message: expect.stringContaining("another of its threads is that session now"),
    }),
  )
  expect(run.sends).toEqual([])

  expect(await run.prompt(next, "user")).toBe(NEXT)
  await run.until("the next session alone to be registered", servesOnly(run, NEXT, FIRST))
  expect((await send()).error).toBeUndefined()
  expect(run.sends).toEqual([{ from: NEXT, to: "ses_peer", message: "from the next one" }])
})

test("a topic that a session asked for by its own name stays when it removes the wide form, also through restarts", async () => {
  const topic = "notifications.team.deploys"
  const wide = `${topic}.>`
  const run = openConversation(FIRST)
  const first = run.rollout({ made: 1 })
  const removal = async (named: string): Promise<unknown> =>
    toolJson(await run.callTool("envoy_unsubscribe", { topics: [named] }))
  const post = (name: string): Promise<Fate> =>
    run.relayUntilTaken({ ...run.mail(`evt-${name}`, `words ${name}`, topic), subject: topic })
  const restart = async (): Promise<void> => {
    await run.kill()
    await run.start(first)
  }

  await run.start(first)
  await run.callTool("envoy_subscribe", { topics: [topic] })
  await run.callTool("envoy_subscribe", { topics: [wide] })
  await restart()
  expect(await removal(wide)).toEqual({ removed: [wide], kept: [] })
  await restart()
  expect(await post("kept")).toBe("queued")
  expect(await shows(run, first)).toContain("words kept")
  expect(await removal(topic)).toEqual({ removed: [topic], kept: [] })
  expect(await post("left")).toBe("done")

  await run.callTool("envoy_subscribe", { topics: [wide] })
  await restart()
  expect(await removal(wide)).toEqual({ removed: [topic, wide], kept: [] })

  await run.callTool("envoy_subscribe", { topics: [wide] })
  await run.callTool("envoy_subscribe", { topics: [topic] })
  await restart()
  expect(await removal(wide)).toEqual({ removed: [wide], kept: [] })
  await restart()
  expect(await post("again")).toBe("queued")
  expect(await shows(run, first)).toContain("words again")
  expect(await removal(topic)).toEqual({ removed: [topic], kept: [] })
  const own = legacyAgentSubject(FIRST)
  expect(run.removals).toEqual([
    { topics: [wide], left: [own, topic] },
    { topics: [topic], left: [own] },
    { topics: [topic, wide], left: [own] },
    { topics: [wide], left: [own, topic] },
    { topics: [topic], left: [own] },
  ])
})

test("a person's removal of a wide form alone leaves a topic that the session asked for by its own name", async () => {
  const topic = "notifications.dispatch.issue.CORE-2"
  const wide = `${topic}.>`
  const spellings = [wide, "notifications.dispatch.issue.CORE.CORE-2.>"]
  const run = openConversation(FIRST)
  const first = run.rollout({ made: 1 })
  await run.start(first)
  await run.callTool("envoy_subscribe", { topics: [topic, wide] })

  const by = { kind: "user", id: "alice" }
  const own = legacyAgentSubject(FIRST)
  const removal = JSON.stringify({
    event_id: "evt-removal",
    source: "dispatch",
    topic: own,
    issued_at: Date.now(),
    payload_summary: "subscription removed",
    payload: JSON.stringify({
      issue_key: "CORE-2",
      type: "subscription.removed",
      actor: by,
      payload: { session_id: FIRST, by, topics: [wide] },
    }),
  })
  await run.relayUntilTaken({ subject: own, payload: removal })
  await run.until("the removal at the listener", () => run.removals.length > 0)
  expect(run.removals).toEqual([{ topics: spellings, left: [own, topic] }])
  expect(toolJson(await run.callTool("envoy_unsubscribe", {}))).toMatchObject({
    removed: [topic],
  })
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

async function shows(run: Conversation, { append, thread }: Rollout): Promise<string> {
  const queued = await run.nextRun()
  expect(queued.thread).toBe(thread)
  queued.end()
  append(...inputRows(queued.message, queued.clientId))
  return queued.message
}

test("without a role, a notice that waits for the end of a turn stays with its own session at a /new, and is given there once the person is back", async () => {
  const run = openConversation(FIRST)
  const first = run.rollout({ made: 1 })
  first.append(turnStarted, toolCallRow())
  run.reportGapWithoutKey()
  await run.start(first)
  await run.until("the notice to wait", () => run.waiting() === 1)
  const next = run.rollout({ thread: NEXT, made: 2 })
  await run.record(next)
  await run.until("the next session to register", run.subscribed)
  run.send(run.mail("evt-next", "for the next session"))
  expect(await shows(run, next)).toContain("for the next session")
  const left = await waitingItems(codexInboxDirectory(run.state, FIRST))
  expect(left.map(({ item }) => item.content)).toEqual([
    expect.stringContaining("messages may be missing"),
  ])

  expect(left[0]?.item.status).toBe(true)
  first.append(toolResultRow("done"), turnEnded)
  await run.record(first)
  await run.until("the original session to register again", () => run.subscribed(FIRST))
  expect(run.queuedRuns()).toBe(1)
  first.append(turnStarted, toolCallRow())
  const context = await run.postToolUse()
  expect(context).toContain("messages may be missing")
  first.append(hookContextRow(context), toolResultRow("done"), turnEnded)
  expect(await waitingItems(codexInboxDirectory(run.state, FIRST))).toHaveLength(0)
  expect(run.queuedRuns()).toBe(1)
})

test("with a role, a card that waits in the queue of an interrupted thread stays there after a /new, and its copy does not show in the next session", async () => {
  const run = openConversation(FIRST)
  const first = run.rollout({ made: 1 })
  await startWithRole(run, first)
  await holdsRole(run, first)
  first.append(turnStarted, turnInterrupted)
  const card = run.mail("evt-interrupted", "the build is green")
  expect(await run.relayUntilTaken(card)).toBe("queued")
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

const tooLargeNotice = (
  { payload, subject, ...frame }: RelayedFrame,
  streamSeq: number,
): RelayedFrame => {
  const item = JSON.parse(payload)
  const noticeId = `evt-notice-${streamSeq}`
  const said = { reason: "too_large", event_id: item.event_id, stream_seq: streamSeq, size: 900 }
  return {
    ...frame,
    subject,
    payload: JSON.stringify({
      event_id: noticeId,
      source: "envoy",
      source_event_id: item.event_id,
      topic: item.topic,
      dedupe_key: `envoy.too_large.${noticeId}`,
      issued_at: item.issued_at,
      payload_summary: `a message too large to deliver: ${item.event_id}`,
      payload: JSON.stringify(said),
      trace_id: item.trace_id,
    }),
  }
}

test.each([
  ["the session", undefined],
  ["its role", `${ROLE_TOPIC_PREFIX}${ROLE}`],
] as const)(
  "after a /new, Envoy's notice of a message to %s that was too large shows once, although the listener makes another one for the next session's copy",
  async (_, topic) => {
    const run = openConversation(FIRST)
    const first = run.rollout({ made: 1 })
    await startWithRole(run, first)
    await holdsRole(run, first)
    const large = run.mail("evt-large", "too large to relay", topic)
    run.send(tooLargeNotice(large, 7))
    expect(await shows(run, first)).toContain("a message too large to deliver")

    const next = run.rollout({ thread: NEXT, made: 2 })
    await run.record(next)
    await holdsRole(run, next)
    expect(await run.relayUntilTaken(tooLargeNotice(listenerCopy(large, next), 9))).toBe("done")
    run.send(run.mail("evt-after", "after it"))
    expect(await shows(run, next)).toContain("after it")
    expect(run.queuedRuns()).toBe(2)
  },
)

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

test.each([
  ["without a role", false],
  ["with a role that moves", true],
] as const)(
  "after a /resume %s, a post on a topic that both sessions follow shows in the second one too",
  async (_, hasRole) => {
    const { run, post } = await backAfterAPost(hasRole)
    expect(await run.relay(post)).toBe("queued")
    expect(run.queuedRuns()).toBe(2)
  },
)

const roleCopyOf = ({ payload }: RelayedFrame): RelayedFrame => ({
  subject: legacyAgentSubject(FIRST),
  payload: JSON.stringify({ ...JSON.parse(payload), topic: `${ROLE_TOPIC_PREFIX}${ROLE}` }),
})

test("a role's copy that the left session showed does not hide the session's own copy, which comes after it", async () => {
  const { run, post } = await backAfterAPost(true)
  expect(await run.relay(roleCopyOf(post))).toBe("done")
  expect(await run.relay(post)).toBe("queued")
  expect(run.queuedRuns()).toBe(2)
})

test("a role's copy that the left session showed does not hide the session's own copy, which comes while it waits for that session", async () => {
  const { run, post } = await backAfterAPost(true)
  const outage = run.recordOutage(NEXT)
  outage.begin()
  let toRole = run.send(roleCopyOf(post))
  while (!run.cannotRead(NEXT)) {
    await run.until(
      "the role's copy to wait or to be refused",
      () => run.cannotRead(NEXT) || toRole.answers().includes("nak"),
    )
    if (!run.cannotRead(NEXT)) toRole = run.send(roleCopyOf(post))
  }
  const own = run.send(post)
  await run.until("the session's own copy to come", () => own.answers().includes("received"))
  outage.end()
  const shown = await run.nextRun()
  expect(shown.thread).toBe(FIRST)
  shown.end()
  await run.until("the answer for the role's copy", () => toRole.answers().includes("done"))
  expect(run.queuedRuns()).toBe(2)
})

test("a role that the next session took on its own does not hide its mail for what the left session showed", async () => {
  const run = openConversation(FIRST, { follows: [ISSUE_MESSAGE_TOPIC] })
  const first = run.rollout({ made: 1 })
  await run.start(first)
  const post = run.topicPost("evt-post", "to each session that follows")
  run.send(post)
  await shows(run, first)
  const next = run.rollout({ thread: NEXT, made: 2 })
  await run.record(next)
  await run.until("the next session alone to be registered", servesOnly(run, NEXT, FIRST))
  await run.callTool("envoy_role_set", { role: ROLE })
  await holdsRole(run, next)

  const toRole = { ...roleCopyOf(post), subject: legacyAgentSubject(NEXT) }
  expect(await run.relayUntilTaken(toRole)).toBe("queued")
  expect(await shows(run, next)).toContain("to each session that follows")
})

test.each([
  ["comes back with", "ends"],
  ["comes back with", "is killed"],
  ["goes to a third thread with", "ends"],
] as const)(
  "a role %s the person where the server of the thread that they leave %s before the next one starts",
  async (way, how) => {
    const run = openConversation(FIRST)
    const first = run.rollout({ made: 1 })
    await startWithRole(run, first)
    await holdsRole(run, first)
    const next = run.rollout({ thread: NEXT, made: 2 })
    await run.record(next)
    await holdsRole(run, next)
    await run.until("the next thread's role record", () =>
      existsSync(roleStateFile(run.state, NEXT)),
    )
    const { toRole } = directAndRole(run, "shown")
    run.send(toRole)
    expect(await shows(run, next)).toContain("shown, to the role")

    await (how === "ends" ? run.end() : run.kill())
    expect(await run.prompt(first, "user")).toBe(FIRST)
    const isBack = way === "comes back with"
    const current = isBack ? first : run.rollout({ thread: LAST, made: 3 })
    if (!isBack) expect(await run.prompt(current, "user")).toBe(LAST)
    await run.start(current)
    await holdsRole(run, current)
    expect(await run.relayUntilTaken(listenerCopy(toRole, current))).toBe("done")
    expect(run.queuedRuns()).toBe(1)
  },
)

const RELEASES = ["this release", "the release before it"] as const

const waitingFiles = (run: Conversation): string[] =>
  readdirSync(join(codexInboxDirectory(run.state, FIRST), "waiting"))

function rewriteAsLeftBy(
  release: (typeof RELEASES)[number],
  run: Conversation,
): readonly unknown[] {
  const waiting = join(codexInboxDirectory(run.state, FIRST), "waiting")
  return waitingFiles(run).map((name) => {
    const item = JSON.parse(readFileSync(join(waiting, name), "utf8"))
    if (release === "this release") return item
    const { cardIdentity: _card, identity: _own, ...older } = item
    older.content = withoutCardMark(older.content)
    writeFileSync(join(waiting, name), JSON.stringify(older))
    return older
  })
}

test.each(RELEASES)(
  "a message that a killed process of %s left in a session's inbox shows once there, after the person comes back to that session",
  async (release) => {
    const run = openConversation(FIRST)
    const first = run.rollout({ made: 1 })
    first.append(turnStarted, toolCallRow())
    await run.start(first)
    const frame = run.mail("evt-left", "in the inbox at the kill")
    run.send(frame)
    await run.until("the message in the inbox", () => run.waiting() === 1)
    await run.kill()
    first.append(toolResultRow("done"), turnEnded)
    const [left] = rewriteAsLeftBy(release, run)
    if (release === "the release before it") {
      expect(left).toEqual({ content: run.card(frame), eventId: "evt-left" })
    }

    await run.start(run.rollout({ thread: NEXT, made: 2 }))
    expect(waitingFiles(run)).toHaveLength(1)
    expect(await run.prompt(first, "user")).toBe(FIRST)
    await run.until("the first session to register again", () => run.subscribed(FIRST))
    const sent = run.send(frame)
    expect(await shows(run, first)).toContain("in the inbox at the kill")
    await run.until("the answer of the message", () => sent.answers().includes("done"))
    run.send(run.mail("evt-after", "after it"))
    expect(await shows(run, first)).toContain("after it")
    expect(run.queuedRuns()).toBe(2)
    expect(waitingFiles(run)).toEqual([])
  },
)

test("a card of which the release before this one left only its queue receipt shows again, and its late line lets no third one through", async () => {
  const run = openConversation(FIRST)
  const first = run.rollout({ made: 1 })
  const frame = run.mail("evt-queued", "in Codex's queue at the kill")
  const card = run.card(frame)
  const queuedAt = Date.now()
  const inbox = codexInboxDirectory(run.state, FIRST)
  recordQueued(inbox, card, { content: card, eventId: "evt-queued" }, queuedAt)

  await run.start(first)
  const sent = run.send(frame)
  expect(await shows(run, first)).toContain("in Codex's queue at the kill")
  await run.until("the answer of the listener's copy", () => sent.answers().includes("done"))
  first.append(...inputRows(card, Bun.randomUUIDv7("hex", queuedAt)))
  const handled = { repeat: "done" } as const
  expect(await run.fates({ repeat: frame })).toEqual(handled)
  await run.kill()
  await run.start(first)
  expect(await run.fates({ repeat: frame })).toEqual(handled)
  expect(run.queuedRuns()).toBe(1)
  expect(run.completions().map(({ identity }) => identity.eventId)).toEqual(["evt-queued"])
  const sameWords = run.mail("evt-later", "in Codex's queue at the kill")
  expect(await run.fates({ sameWords })).toEqual({ sameWords: "queued" })
})

test.each([
  ["this release", "comes before a hook takes the file", true],
  ["this release", "comes after a hook took the file", false],
  ["the release before it", "comes before a hook takes the file", true],
  ["the release before it", "comes after a hook took the file", false],
] as const)(
  "a message that a killed process of %s left in an inbox shows once when its session comes back while another message goes to Codex, and its copy %s",
  async (release, _, isCopyFirst) => {
    const run = openConversation(FIRST, { follows: [ISSUE_MESSAGE_TOPIC] })
    const first = run.rollout({ made: 1 })
    const turnBefore = { turn_id: "01a2b5d3-0000-7000-8000-000000000000" }
    first.append(
      { ...turnStarted, payload: { ...turnStarted.payload, ...turnBefore } },
      toolCallRow("call_before"),
    )
    await run.start(first)
    const [mail, post, send] = ["mail at the kill", "a post at the kill", "a Send at the kill"]
    const frames = [
      run.mail("evt-left", mail),
      run.topicPost("evt-topic", post),
      run.person(SEND, send),
    ]
    for (const frame of frames) run.send(frame)
    await run.until("the messages in the inbox", () => run.waiting() === 3)
    await run.kill()
    first.append(toolResultRow("done", "call_before"), {
      ...turnEnded,
      payload: { ...turnEnded.payload, ...turnBefore },
    })
    rewriteAsLeftBy(release, run)
    const inbox = () => waitingFiles(run)
    const left = inbox()

    const next = run.rollout({ thread: NEXT, made: 2 })
    next.append(turnStarted, toolCallRow())
    await run.start(next)
    const toNext = run.mail("evt-next", "for the next session")
    let last = run.send(toNext)
    await run.until("the message for the next session", () => {
      if (last.answers().includes("nak")) last = run.send(toNext)
      return run.waiting() === 1
    })
    next.append(toolResultRow("done"), turnEnded)
    const placing = await run.nextRun()
    expect(placing.thread).toBe(NEXT)
    first.append(turnStarted, toolCallRow())
    await run.record(first)
    await run.until("the first session to register again", () => run.subscribed(FIRST))
    placing.end()
    run.send(run.mail("evt-during", "during the turn"))
    await run.until("the message of the running turn", () => run.waiting() === 4)
    expect(inbox()).toEqual(expect.arrayContaining(left))

    const take = async (): Promise<string> => {
      const context = await run.postToolUse()
      first.append(hookContextRow(context))
      return context
    }
    const early = isCopyFirst ? undefined : await take()
    const sent = frames.map((frame) => run.send(frame))
    if (isCopyFirst) {
      await run.until("each copy in place of its file", () => {
        const files = inbox()
        return files.length === 4 && !files.some((name) => left.includes(name))
      })
    }
    const context = early ?? (await take())
    for (const words of [mail, post, send]) expect(context).toContain(words)
    await run.until("the answer of each copy", () =>
      sent.every((one) => one.answers().includes("done")),
    )
    first.append(toolResultRow("done"), turnEnded)
    run.send(run.mail("evt-after", "after them"))
    expect(await shows(run, first)).toContain("after them")
    expect(inbox()).toEqual([])
    expect(run.queuedRuns()).toBe(2)
  },
)

test.each([
  ["/new", "whichever of its copies comes first", false],
  ["/resume", "whichever of its copies comes first", false],
  ["/new", "also where a restart comes before the listener's copy", true],
  ["/resume", "also where a restart comes before the listener's copy", true],
] as const)(
  "with a role, after %s a message that the plugin held for the left session shows once, %s",
  async (way, _, restarts) => {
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
    if (!restarts) expect(await copiesOfMoved()).toEqual({ ...handled, person: "done" })
    const movedIds = ["evt-waiting-direct", "evt-waiting-role", "evt-topic", `event-${SEND}`]
    await run.until("the current session's record of each moved message", () =>
      movedIds.every((id) =>
        run
          .completions()
          .some(({ identity, outcome }) => identity.eventId === id && outcome.shown === true),
      ),
    )
    if (restarts) {
      await run.kill()
      await run.start(current)
    }
    const sent = Object.values(copies(late)).map((frame) => run.send(frame))
    run.send(run.mail("evt-meanwhile", "while the hook has two messages"))
    expect(await shows(run, current)).toContain("while the hook has two messages")
    left.append(toolResultRow("done"), turnEnded)
    for (const _copy of sent) expect(await shows(run, current)).toContain("with a hook")
    await run.until("the answer of each copy of what the hook held", () =>
      sent.every((copy) => copy.answers().includes("done")),
    )
    const takers = () => Promise.all(withHook.map((name) => takenBy(inbox, name)))
    if (!restarts) {
      await run.until("what the hook held to leave the left session's inbox", async () =>
        (await takers()).every((taker) => taker === "server"),
      )
    }
    expect(await copiesOfMoved()).toEqual({ ...handled, person: "done" })
    expect(await run.fates(copies(late))).toEqual(handled)
    run.send(run.mail("evt-after", "after all of them"))
    expect(await shows(run, current)).toContain("after all of them")
    expect(run.queuedRuns()).toBe(8)
    if (restarts) expect(await takers()).toEqual(["hook", "hook"])
  },
)
