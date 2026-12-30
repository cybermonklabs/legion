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
import {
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
      person: { resource: "message", id, target, mode: "steer", attempt: 1 },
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


test.each(["an older thread of the pod's session", "the session before, outside a pod"] as const)(
  "zz a finished hook's message in a turn that a move left open in %s is given back",
  async (scene) => {
    const each = await world(scene, "a card with a key")
    each.rollout.append(turnStarted, toolCallRow())
    each.clock.leftMs = -MINUTE
    await each.hookTakes("finished")
    const open = await each.whereIs()
    await writeCodexSessionRecord(codexSessionRecordFile(each.home, process.pid), {
      session_id: each.thread,
      transcript_path: each.rollout.path,
      codex_home: each.home,
      cwd: each.home,
      source: "startup",
      codex_executable: null,
      codex_started: null,
    })
    await markSessionEnded(each.home, process.pid, each.thread)
    const left = await each.whereIs()
    const { now } = Date
    Date.now = () => now() + 24 * 60 * MINUTE
    each.clock.leftMs = -2 * 24 * 60 * MINUTE
    const nextDay = await each.whereIs().finally(() => { Date.now = now })
    each.rollout.append(turnEnded)
    each.clock.leftMs = -MINUTE
    console.log("ZZ", JSON.stringify({ scene, open, left, nextDay, control_turnEnded: await each.whereIs() }))
    expect(left).toBe("taken")
  },
)
void [mkdirSync, readdirSync, renameSync, rmSync, symlinkSync, writeFileSync, dirname, inboxContext, hookContextRow, inputRows, turnInterrupted, turnLeftOpen, kinds, scenes]
