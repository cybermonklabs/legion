import { afterAll, beforeAll, expect, test } from "bun:test"
import { mkdirSync, readdirSync, renameSync, rmSync, symlinkSync, writeFileSync } from "node:fs"
import { dirname, join } from "node:path"
import { setImmediate as nextLoop } from "node:timers/promises"
import { digestOfWords, type HandledIdentity } from "@legion/envoy-client/host/identity"
import { type HostRecord, hostRecord } from "@legion/envoy-client/host/records"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import type { QueuedInput } from "../src/codex/codex-cli"
import {
  type CodexHeldInput,
  type CodexHostRecords,
  createCodexHostRecords,
} from "../src/codex/codex-host-records"
import {
  type CodexInboxItem,
  codexInboxDirectory,
  inboxContext,
  noteHookFinished,
  noteHookTake,
  putInbox,
  takeInbox,
} from "../src/codex/codex-inbox"
import { processIdentity } from "../src/codex/codex-process-reads"
import { serveCodexSession } from "../src/codex/codex-served-session"
import {
  type CodexSessionRecord,
  codexSessionRecordFile,
  markSessionEnded,
  writeCodexSessionRecord,
} from "../src/codex/codex-session-record"
import {
  type CodexHandoffSpot,
  type CodexPlaces,
  codexWhereabouts,
  type Whereabouts,
} from "../src/codex/codex-whereabouts"
import { hostFileSteps } from "../src/host-file-records"
import {
  hookContextRow,
  inputRows,
  type Rollout,
  TOOL_USE,
  toolCallRow,
  turnEnded,
  turnInterrupted,
  turnLeftOpen,
  turnStarted,
  writeRollout,
} from "./codex-record-fixture"

const scratch = temporaryDirectories("codex-whereabouts")
const EARLIER = "01a2b5d3-56bd-7681-b489-339810d0ce48"
const NOW = "01a2b5d3-56bd-7681-b489-339810d0ce49"
const POD = "01a2b5d3-0000-7681-b489-339810d0ce40"
const TURN = String(turnEnded.payload["turn_id"])
const MINUTE = 60_000

const SCENES = {
  "the running thread": { sessionId: NOW, thread: NOW },
  "an older thread of the pod's session": { sessionId: POD, thread: EARLIER },
  "the session before, outside a pod": { sessionId: EARLIER, thread: EARLIER },
} as const
type Scene = keyof typeof SCENES
const scenes = Object.keys(SCENES) as readonly Scene[]

const envelope = (id: string): string => `envoy:\n  id: ${id}\n  from: ses_peer\n  message: Ready.`

const KINDS = {
  "a card with a key": (sessionId: string): CodexInboxItem => ({
    content: envelope("evt-keyed"),
    eventId: "evt-keyed",
    cardIdentity: {
      sessionId,
      source: "github",
      eventId: "evt-keyed",
      dedupeKey: "github:evt-keyed",
    },
  }),
  "a card without a key": (sessionId: string): CodexInboxItem => ({
    content: envelope("evt-agent"),
    eventId: "evt-agent",
    cardIdentity: {
      sessionId,
      source: "agent",
      sessionMail: true,
      eventId: "evt-agent",
      sender: "ses_peer",
      wordsDigest: digestOfWords("Ready."),
    },
  }),
  "a notice": (sessionId: string): CodexInboxItem => ({
    content: envelope("evt-notice"),
    eventId: "evt-notice",
    cardIdentity: {
      sessionId,
      source: "envoy",
      eventId: "evt-notice",
      sender: "envoy",
      wordsDigest: digestOfWords("Messages were lost."),
    },
  }),
  "a person's message": (sessionId: string): CodexInboxItem => person(sessionId, "msg-one"),
} as const
type Kind = keyof typeof KINDS
const kinds = Object.keys(KINDS) as readonly Kind[]

function person(sessionId: string, id: string, content = "Ship it."): CodexInboxItem {
  const target = `session:${sessionId}`
  return {
    content,
    dispatchMessageId: id,
    dispatchAttempt: 1,
    identity: {
      sessionId,
      source: "dispatch",
      person: { resource: "comment", direct: true, id, target, mode: "steer", attempt: 1 },
    },
  }
}

let ended: CodexHeldInput["process"]
beforeAll(async () => {
  const child = Bun.spawn(["cat"], { stdin: "pipe", stdout: "ignore" })
  ended = processIdentity(child.pid)
  await child.stdin.end()
  await child.exited
})

const closes: (() => Promise<void>)[] = []
afterAll(async () => {
  for (const close of closes) await close()
})

async function world(scene: Scene, kind: Kind) {
  const { sessionId, thread } = SCENES[scene]
  const binding = { sessionId, journalId: sessionId }
  const home = scratch()
  const inbox = codexInboxDirectory(home, thread)
  const rollouts: Readonly<Record<string, Rollout>> = {
    [EARLIER]: writeRollout(home, { thread: EARLIER, made: 1 }),
    [NOW]: writeRollout(home, { thread: NOW, made: 2 }),
  }
  const rollout = rollouts[thread]
  if (rollout === undefined) throw new Error(`no rollout of ${thread}`)
  const clock = { behindMs: MINUTE, leftMs: -MINUTE }
  const open = (own: string): CodexHostRecords => {
    const store = createCodexHostRecords({
      binding,
      thread: own,
      codexHome: home,
      stateDirectory: home,
      steps: hostFileSteps(),
      now: () => Date.now() - clock.behindMs,
    })
    closes.push(() => store.close())
    return store
  }
  if (sessionId === POD) expect((await open(EARLIER).nameThread()).kind).toBe("found")
  const records = open(sessionId === POD ? NOW : thread)
  const plain = KINDS[kind](sessionId)
  const marked =
    plain.cardIdentity === undefined
      ? undefined
      : await records.prepareCard(plain.cardIdentity, plain.content)
  const item = marked?.kind === "found" ? { ...plain, content: marked.value } : plain
  const identity = item.identity ?? item.cardIdentity
  if (identity === undefined) throw new Error(`${kind} has no identity`)

  const queued = new Map<string, QueuedInput[]>()
  const handoffs: CodexHandoffSpot[] = []
  const unread = new Set<"queue" | "handoffs">()
  const readOnce = <Value>(place: "queue" | "handoffs", value: Value): Value => {
    if (unread.delete(place)) throw new Error(`the ${place} cannot be read`)
    return value
  }
  const adds = { running: new Set<string>(), over: new Set<string>(), refused: new Set<string>() }
  const queue: CodexPlaces["queue"] = {
    list: async (of) => readOnce("queue", queued.get(of) ?? []),
  }
  const append = async (saved: HostRecord): Promise<void> => {
    expect((await records.append(binding, [saved])).kind).toBe("committed")
  }
  let threadReads = 0
  let beforeHooks = (): void => undefined
  const read: CodexHostRecords = {
    ...records,
    nameThread: async () => {
      threadReads += 1
      if (threadReads === 2) beforeHooks()
      return await records.nameThread()
    },
  }
  const stopping = new AbortController()
  let looks = 0
  let beforeSecondLook = (): void => undefined
  const places: CodexPlaces = {
    stateDirectory: home,
    records: () => read,
    async ask(_sessionId, question) {
      for (;;) {
        const answer = await question()
        if (answer.kind !== "unavailable") return answer as never
        await nextLoop()
      }
    },
    queue,
    handoffs: async () => {
      looks += 1
      if (looks === 2) beforeSecondLook()
      return readOnce("handoffs", handoffs)
    },
    process: () => ({ pid: process.pid }),
    adds: {
      isRunning: (id) => adds.running.has(id),
      isOver: (id) => adds.over.has(id),
      refused: adds.refused,
    },
    signal: stopping.signal,
    lookAgainMs: 5,
  }
  const whereabouts = codexWhereabouts(places)
  return {
    home,
    inbox,
    thread,
    rollout,
    records,
    clock,
    item,
    identity,
    handoffs,
    unread,
    adds,
    whereIs: async (asked: HandledIdentity = identity) =>
      named(
        scene === "the session before, outside a pod"
          ? await whereabouts.whereWas(asked, thread, Date.now() - clock.leftMs)
          : await whereabouts.whereIs(asked, NOW),
      ),
    async isHandled(): Promise<void> {
      const outcome = { kind: "passed-over", shown: false, reason: "it was handled" } as const
      const payload = { identity, confirmation: "confirmed", outcome } as const
      await append(hostRecord(binding, "completion", payload, Date.now() - clock.behindMs))
    },
    async accepts(): Promise<void> {
      const at = Date.now() - clock.behindMs
      await append(hostRecord(binding, "acceptance-attempt", { identity, acceptedAt: at }, at))
    },
    beforeHooksAreRead(change: () => void): void {
      beforeHooks = change
    },
    async saves(
      of: CodexInboxItem = item,
      from: { readonly clientId?: string; readonly process?: CodexHeldInput["process"] } = {},
    ): Promise<string> {
      const own = of.identity ?? of.cardIdentity
      if (own === undefined) throw new Error("the item has no identity")
      const { clientId, process: by = { pid: process.pid } } = from
      if (own.person !== undefined) {
        expect((await records.recordRun(own, of.content, clientId)).kind).toBe("found")
      }
      const held = await records.recordHeld(own, of.content, thread, by, undefined, clientId)
      if (held.kind !== "found") throw new Error(`the input was not saved: ${held.kind}`)
      return held.value
    },
    queues(clientId: string = Bun.randomUUIDv7(), text: string = item.content): void {
      const inputs = queued.get(thread) ?? []
      queued.set(thread, [...inputs, { id: crypto.randomUUID(), clientId, text }])
    },
    betweenLooks(change: () => void): void {
      beforeSecondLook = change
    },
    archives: () => renameSync(join(home, "sessions"), join(home, "archived_sessions")),
    deletes: () => rmSync(rollout.path),
    async hookTakes(
      end: "runs" | "killed" | "finished",
      { codexEnded = false }: { readonly codexEnded?: boolean } = {},
    ): Promise<string> {
      const name = await putInbox(inbox, item)
      const running = processIdentity(process.pid)
      const id = crypto.randomUUID()
      const over = { pid: ended.pid, started: ended.started ?? "ended" }
      await noteHookTake(inbox, name, {
        id,
        hook: end === "runs" ? running : over,
        codex: codexEnded ? over : running,
        turnId: TURN,
        toolUseId: TOOL_USE,
      })
      if (end === "finished") await noteHookFinished(inbox, id)
      expect((await takeInbox(inbox, "hook")).map(({ name: taken }) => taken)).toEqual([name])
      return id
    },
  }
}
type World = Awaited<ReturnType<typeof world>>

function named(where: Whereabouts): string {
  switch (where.kind) {
    case "with codex":
      return where.spot === "queue" && where.isUnserved ? "queue, unserved" : where.spot
    case "in our inbox":
      return where.lane
    default:
      return where.kind
  }
}

type Row = readonly [string, (world: World) => unknown, string]

const EVERYWHERE: readonly Row[] = [
  ["nothing names it", () => undefined, "nowhere"],
  ["its add was recorded and never ran", ({ saves }) => saves(), "nowhere"],
  [
    "it waits in the queue",
    async ({ saves, queues }) => {
      await saves()
      queues(Bun.randomUUIDv7("hex", Date.now() - MINUTE + 1_000))
    },
    "queue",
  ],
  [
    "it waits in the queue under the client id of its record",
    async ({ saves, queues }) => {
      const clientId = Bun.randomUUIDv7()
      await saves(undefined, { clientId })
      queues(clientId)
    },
    "queue",
  ],
  [
    "the same words wait under another client id than its record's",
    async ({ saves, queues }) => {
      await saves(undefined, { clientId: Bun.randomUUIDv7() })
      queues(Bun.randomUUIDv7("hex", Date.now() - MINUTE + 1_000))
    },
    "nowhere",
  ],
  [
    "the same words were queued before its record",
    async ({ saves, queues }) => {
      await saves()
      queues(Bun.randomUUIDv7("hex", Date.now() - 2 * MINUTE))
    },
    "nowhere",
  ],
  [
    "the same words were queued long after its record",
    async ({ saves, queues }) => {
      await saves()
      queues()
    },
    "nowhere",
  ],
  [
    "its add still runs",
    async ({ saves, adds }) => {
      adds.running.add(await saves())
    },
    "running add",
  ],
  [
    "its add ended without an entry, and just now",
    async ({ saves, adds, clock }) => {
      clock.behindMs = 0
      adds.over.add(await saves())
    },
    "nowhere",
  ],
  [
    "two adds of it were saved, and only the older one waits in the queue",
    async ({ saves, queues }) => {
      const clientId = Bun.randomUUIDv7()
      await saves(undefined, { clientId })
      await saves(undefined, { clientId: Bun.randomUUIDv7() })
      queues(clientId)
    },
    "queue",
  ],
  [
    "a killed process left an add that may still run",
    async ({ saves, clock }) => {
      clock.behindMs = 0
      await saves()
    },
    "running add",
  ],
  [
    "a killed process left an add under a client id",
    async ({ saves, clock }) => {
      clock.behindMs = 0
      await saves(undefined, { clientId: Bun.randomUUIDv7() })
    },
    "nowhere",
  ],
  [
    "Codex refused its add",
    async ({ saves, adds, clock }) => {
      clock.behindMs = 0
      adds.refused.add(await saves())
    },
    "nowhere",
  ],
  [
    "the turn that took it from the queue goes on",
    async ({ saves, rollout }) => {
      await saves()
      rollout.append(turnStarted)
    },
    "open turn",
  ],
  [
    "a kill of Codex left a turn open",
    async ({ saves, rollout }) => {
      await saves()
      rollout.append(turnLeftOpen())
    },
    "nowhere",
  ],
  [
    "its row is there",
    async ({ saves, rollout, item }) => {
      await saves()
      rollout.append(...inputRows(item.content))
    },
    "shown",
  ],
  [
    "Codex writes its row between the two looks",
    async ({ saves, betweenLooks, rollout, item }) => {
      await saves()
      betweenLooks(() => rollout.append(...inputRows(item.content)))
    },
    "shown",
  ],
  [
    "its row is there and nothing else can be read",
    async ({ saves, rollout, item, unread }) => {
      await saves()
      rollout.append(...inputRows(item.content))
      unread.add("queue").add("handoffs")
    },
    "shown",
  ],
  ["its file waits", ({ inbox, item }) => putInbox(inbox, item), "waiting"],
  ["a hook that runs has it", ({ hookTakes }) => hookTakes("runs"), "hook"],
  ["a hook that was killed had it", ({ hookTakes }) => hookTakes("killed"), "taken"],
  ["a hook gave it to a turn that goes on", ({ hookTakes }) => hookTakes("finished"), "hook"],
  [
    "a hook gave it to a turn that ended without it",
    async ({ hookTakes, rollout }) => {
      await hookTakes("finished")
      rollout.append(turnStarted, toolCallRow(), turnEnded)
    },
    "taken",
  ],
  [
    "a hook gave it to a Codex that ended",
    ({ hookTakes }) => hookTakes("finished", { codexEnded: true }),
    "taken",
  ],
  [
    "a hook showed it",
    async ({ hookTakes, rollout, item }) => {
      await hookTakes("finished")
      rollout.append(hookContextRow(inboxContext([item])))
    },
    "shown",
  ],
]

for (const scene of scenes) {
  for (const kind of kinds) {
    test.each([...EVERYWHERE])(`${scene}, ${kind}: %s`, async (_name, make, where) => {
      const each = await world(scene, kind)
      await make(each)
      expect(await each.whereIs()).toBe(where)
    })
  }
}

test.each(
  kinds.map((kind) => [kind, kind === "a person's message" ? "nowhere" : "queue"] as const),
)(
  "%s, whose words wait under an id that tells no time: only a card's words are its own",
  async (kind, where) => {
    const { saves, queues, whereIs } = await world("an older thread of the pod's session", kind)
    await saves()
    queues(crypto.randomUUID())
    expect(await whereIs()).toBe(where)
  },
)

const loops = (path: string): (() => void) => {
  mkdirSync(dirname(path), { recursive: true })
  const kept = `${path}.kept`
  try {
    renameSync(path, kept)
  } catch {
    mkdirSync(kept)
  }
  symlinkSync(path, path)
  return () => {
    rmSync(path)
    renameSync(kept, path)
  }
}

const UNREAD: readonly (readonly [
  string,
  (world: World) => Promise<() => unknown>,
  "not known" | "hook",
  string,
])[] = [
  [
    "Codex's queue",
    async ({ saves, queues, unread }) => {
      await saves()
      queues(Bun.randomUUIDv7("hex", Date.now() - MINUTE + 1_000))
      unread.add("queue")
      return () => undefined
    },
    "not known",
    "queue",
  ],
  [
    "the managed handoffs",
    async ({ handoffs, unread, queues, thread }) => {
      const clientId = Bun.randomUUIDv7()
      handoffs.push({ clientId, thread, admission: "attempted" })
      queues(clientId)
      unread.add("handoffs")
      return () => undefined
    },
    "not known",
    "queue",
  ],
  [
    "the waiting files",
    async ({ inbox, item }) => {
      await putInbox(inbox, item)
      return loops(join(inbox, "waiting"))
    },
    "not known",
    "waiting",
  ],
  [
    "one waiting file",
    async ({ inbox, item }) => loops(join(inbox, "waiting", await putInbox(inbox, item))),
    "not known",
    "waiting",
  ],
  [
    "the takes of the hooks",
    async ({ hookTakes, inbox }) => {
      await hookTakes("runs")
      return loops(join(inbox, "takes"))
    },
    "not known",
    "hook",
  ],
  [
    "the note that a hook finished",
    async ({ hookTakes, inbox }) => {
      const id = await hookTakes("finished")
      return loops(join(inbox, "finished", `${id}.json`))
    },
    "not known",
    "hook",
  ],
]

for (const scene of scenes) {
  for (const kind of kinds) {
    test.each([...UNREAD])(
      `${scene}, ${kind}: %s cannot be read once`,
      async (_name, make, first, then) => {
        const each = await world(scene, kind)
        const repair = await make(each)
        expect(await each.whereIs()).toBe(first)
        await repair()
        expect(await each.whereIs()).toBe(then)
      },
    )
  }
}

test.each([
  ["a waiting file", "waiting"],
  ["the note of a take", "takes"],
] as const)("%s that is damaged counts as missing", async (_name, lane) => {
  const each = await world("the running thread", "a card with a key")
  if (lane === "waiting") await putInbox(each.inbox, each.item)
  else await each.hookTakes("runs")
  const directory = join(each.inbox, lane)
  const [name = ""] = readdirSync(directory)
  const notes = lane === "waiting" ? [name] : readdirSync(join(directory, name))
  for (const note of notes) {
    writeFileSync(join(directory, lane === "waiting" ? note : join(name, note)), "{")
  }
  expect(await each.whereIs()).toBe(lane === "waiting" ? "nowhere" : "hook")
})

const OLDER_THREAD: readonly Row[] = [
  [
    "a person interrupted the thread",
    ({ rollout }) => rollout.append(turnStarted, turnInterrupted),
    "queue, unserved",
  ],
  [
    "the thread's last turn ended",
    ({ rollout }) => rollout.append(turnStarted, turnEnded),
    "queue",
  ],
  ["the thread's turn goes on", ({ rollout }) => rollout.append(turnStarted), "queue"],
]

test.each([...OLDER_THREAD])(
  "an older thread's queue holds the message, and %s",
  async (_name, make, where) => {
    const each = await world("an older thread of the pod's session", "a card with a key")
    await each.saves()
    each.queues(Bun.randomUUIDv7("hex", Date.now() - MINUTE + 1_000))
    await make(each)
    expect(await each.whereIs()).toBe(where)
  },
)

test("an older thread's queue holds the message, and its Codex ended", async () => {
  const each = await world("an older thread of the pod's session", "a card with a key")
  await each.saves(undefined, { process: ended })
  each.queues(Bun.randomUUIDv7("hex", Date.now() - MINUTE + 1_000))
  expect(await each.whereIs()).toBe("queue, unserved")
})

test("the running thread's queue is served also after an interrupted turn", async () => {
  const each = await world("the running thread", "a card with a key")
  await each.saves()
  each.queues(Bun.randomUUIDv7("hex", Date.now() - MINUTE + 1_000))
  each.rollout.append(turnStarted, turnInterrupted)
  expect(await each.whereIs()).toBe("queue")
})

test.each([
  ["archived", true, "shown"],
  ["archived", false, "nowhere"],
  ["deleted", false, "nowhere"],
] as const)(
  "an older thread that was %s, with a row of the message: %p",
  async (fate, hasRow, where) => {
    const each = await world("an older thread of the pod's session", "a card with a key")
    await each.saves()
    if (hasRow) each.rollout.append(...inputRows(each.item.content))
    if (fate === "archived") each.archives()
    else each.deletes()
    expect(await each.whereIs()).toBe(where)
  },
)

const HANDOFFS: readonly Row[] = [
  [
    "was tried and waits in the queue",
    ({ handoffs, queues, thread }) => {
      const clientId = Bun.randomUUIDv7()
      handoffs.push({ clientId, thread, admission: "attempted" })
      queues(clientId)
    },
    "queue",
  ],
  [
    "was tried and is nowhere",
    ({ handoffs, thread }) => {
      handoffs.push({ clientId: Bun.randomUUIDv7(), thread, admission: "attempted" })
    },
    "nowhere",
  ],
  [
    "was accepted and is nowhere",
    ({ handoffs, thread }) => {
      handoffs.push({ clientId: Bun.randomUUIDv7(), thread, admission: "accepted" })
    },
    "nowhere",
  ],
  [
    "was accepted into the turn that goes on",
    ({ handoffs, thread, rollout }) => {
      handoffs.push({ clientId: Bun.randomUUIDv7(), thread, admission: "accepted" })
      rollout.append(turnStarted)
    },
    "open turn",
  ],
  [
    "was not tried, whatever its record says",
    async ({ handoffs, thread, rollout, saves }) => {
      const clientId = Bun.randomUUIDv7()
      await saves(undefined, { clientId })
      handoffs.push({ clientId, thread, admission: "prepared" })
      rollout.append(turnStarted)
    },
    "nowhere",
  ],
]

test.each([...HANDOFFS])("a managed handoff that %s", async (_name, make, where) => {
  const each = await world("the running thread", "a person's message")
  await make(each)
  expect(await each.whereIs()).toBe(where)
})

test.each([...scenes])(
  "%s: an entry belongs to the newest equal message that was saved before it",
  async (scene) => {
    const each = await world(scene, "a person's message")
    const { sessionId } = each.identity
    const [first, second] = ["msg-first", "msg-second"].map((id) =>
      person(sessionId, id, "continue"),
    )
    if (first?.identity === undefined || second?.identity === undefined) throw new Error("no items")
    await each.saves(first)
    each.clock.behindMs = MINUTE - 5_000
    await each.saves(second)
    const queuedAt = Date.now() - each.clock.behindMs + 500
    each.queues(Bun.randomUUIDv7("hex", queuedAt), "continue")
    expect(await each.whereIs(first.identity)).toBe("nowhere")
    expect(await each.whereIs(second.identity)).toBe("queue")
  },
)

test.each([
  ["the later one's client id", true],
  ["a client id that no record names", false],
] as const)(
  "of two equal messages, the later one saved under a client id, an entry under %s belongs to the right one",
  async (_name, isLater) => {
    const each = await world("the running thread", "a person's message")
    const { sessionId } = each.identity
    const [first, second] = ["msg-first", "msg-second"].map((id) =>
      person(sessionId, id, "continue"),
    )
    if (first?.identity === undefined || second?.identity === undefined) throw new Error("no items")
    await each.saves(first)
    const clientId = Bun.randomUUIDv7("hex", Date.now() - MINUTE + 2_000)
    each.clock.behindMs = MINUTE - 5_000
    await each.saves(second, { clientId })
    const queuedAt = Date.now() - each.clock.behindMs + 500
    each.queues(isLater ? clientId : Bun.randomUUIDv7("hex", queuedAt), "continue")
    expect({
      first: await each.whereIs(first.identity),
      second: await each.whereIs(second.identity),
    }).toEqual(
      isLater ? { first: "nowhere", second: "queue" } : { first: "queue", second: "nowhere" },
    )
  },
)

const LEFT_MS = MINUTE / 2

const LEFT_BEHIND: readonly Row[] = [
  [
    "showed it by a hook whose notes are gone",
    async ({ accepts, rollout, item, clock }) => {
      await accepts()
      clock.leftMs = -MINUTE
      rollout.append(hookContextRow(inboxContext([item])))
    },
    "shown",
  ],
  ["handled it, as its record says", ({ isHandled }) => isHandled(), "shown"],
  [
    "had it with Codex at the move and showed it later",
    async ({ saves, isHandled, clock }) => {
      await saves()
      clock.behindMs = 0
      await isHandled()
    },
    "shown",
  ],
  [
    "had it in Codex's queue at the move",
    async ({ saves, queues }) => {
      await saves()
      queues(Bun.randomUUIDv7("hex", Date.now() - MINUTE + 1_000))
    },
    "queue",
  ],
  [
    "handled it after the move",
    async ({ isHandled, clock }) => {
      clock.behindMs = 0
      await isHandled()
    },
    "nowhere",
  ],
  [
    "showed it after the move",
    async ({ saves, rollout, item, clock }) => {
      clock.behindMs = 0
      await saves()
      rollout.append(...inputRows(item.content))
    },
    "nowhere",
  ],
  [
    "got it into Codex's queue after the move",
    async ({ saves, queues, clock }) => {
      clock.behindMs = 0
      await saves()
      queues()
    },
    "nowhere",
  ],
  ["got it into its inbox after the move", ({ inbox, item }) => putInbox(inbox, item), "nowhere"],
]

for (const kind of ["a card with a key", "a card without a key", "a person's message"] as const) {
  test.each([...LEFT_BEHIND])(
    `outside a pod, ${kind}: the session before %s`,
    async (_name, make, where) => {
      const each = await world("the session before, outside a pod", kind)
      each.clock.leftMs = LEFT_MS
      await make(each)
      expect(await each.whereIs()).toBe(where)
    },
  )
}

test("a Retry of a message that the session before handled is nowhere", async () => {
  const each = await world("the session before, outside a pod", "a person's message")
  await each.isHandled()
  const { person: first } = each.identity
  if (first === undefined) throw new Error("the message has no person")
  expect(await each.whereIs({ ...each.identity, person: { ...first, attempt: 2 } })).toBe("nowhere")
})

const recordOf = ({ home, rollout, thread }: World): CodexSessionRecord => ({
  session_id: thread,
  transcript_path: rollout.path,
  codex_home: home,
  cwd: home,
  source: "startup",
  codex_executable: null,
  codex_started: null,
})

async function codexLeaves(each: World): Promise<void> {
  const { home, thread } = each
  await writeCodexSessionRecord(codexSessionRecordFile(home, process.pid), recordOf(each))
  await markSessionEnded(home, process.pid, thread)
}

test.each(["an older thread of the pod's session", "the session before, outside a pod"] as const)(
  "a turn that a move left open in %s holds nothing",
  async (scene) => {
    const each = await world(scene, "a card with a key")
    await each.saves()
    each.rollout.append(turnStarted)
    expect(await each.whereIs()).toBe("open turn")
    await codexLeaves(each)
    expect(await each.whereIs()).toBe("nowhere")
  },
)

test.each(["an older thread of the pod's session", "the session before, outside a pod"] as const)(
  "a hook that ended in a turn that a move left open in %s brings no row any more",
  async (scene) => {
    const each = await world(scene, "a card with a key")
    each.rollout.append(turnStarted, toolCallRow())
    await each.hookTakes("finished")
    expect(await each.whereIs()).toBe("hook")
    await codexLeaves(each)
    expect(await each.whereIs()).toBe("taken")
  },
)

test.each([
  ["the same rollout", ({ rollout }: World) => rollout],
  [
    "a later rollout of the thread",
    ({ home, rollout, thread }: World) =>
      writeRollout(home, {
        thread,
        made: 3,
        suffix: Bun.randomUUIDv7(),
        base: rollout.here(),
      }),
  ],
] as const)(
  "a hook that ended in a turn that a move left open brings no row once the thread, resumed, began another turn in %s",
  async (_, resumedIn) => {
    const each = await world("the running thread", "a card with a key")
    each.rollout.append(turnStarted, toolCallRow())
    await each.hookTakes("finished")
    await codexLeaves(each)
    await serveCodexSession(each.home, process.pid, recordOf(each))
    expect(await each.whereIs()).toBe("hook")
    const payload = { ...turnStarted.payload, turn_id: Bun.randomUUIDv7() }
    resumedIn(each).append({ ...turnStarted, payload })
    expect(await each.whereIs()).toBe("taken")
  },
)

test("a hook that still runs in a turn that a move left open keeps its message", async () => {
  const each = await world("the session before, outside a pod", "a card with a key")
  each.rollout.append(turnStarted, toolCallRow())
  await each.hookTakes("runs")
  await codexLeaves(each)
  expect(await each.whereIs()).toBe("hook")
})

test("a waiting file that goes away while the hooks are read is not nowhere", async () => {
  const each = await world("the running thread", "a card with a key")
  const name = await putInbox(each.inbox, each.item)
  each.beforeHooksAreRead(() => rmSync(join(each.inbox, "waiting", name)))
  expect(await each.whereIs()).toBe("waiting")
})
