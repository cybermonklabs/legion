import { afterAll, beforeAll, expect, spyOn, test } from "bun:test"
import {
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  renameSync,
  rmSync,
  symlinkSync,
  truncateSync,
  writeFileSync,
} from "node:fs"
import { join } from "node:path"
import { DELIVERY_DUPLICATE_WINDOW_MS } from "@legion/contracts"
import { messageFor } from "@legion/envoy-client/errors"
import {
  digestOfWords,
  type HandledIdentity,
  MAY_BE_A_REPEAT,
} from "@legion/envoy-client/host/identity"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import { type CodexHostRecords, createCodexHostRecords } from "../src/codex/codex-host-records"
import {
  type CodexInboxItem,
  codexInboxDirectory,
  discardWaiting,
  HOOK_CONTEXT_MAX_BYTES,
  hookFinishedAt,
  hookTakes,
  inboxContext,
  noteHookFinished,
  noteHookTake,
  putInbox,
  retryHookTake,
  takeInbox,
} from "../src/codex/codex-inbox"
import { type ProcessIdentity, processIdentity, psNow } from "../src/codex/codex-process-reads"
import {
  codexProcessId,
  markSharedCodexThreadEnded,
  sharedCodexRecordFile,
  writeSharedCodexRecord,
} from "../src/codex/codex-session-record"
import { hostFileSteps } from "../src/host-file-records"
import {
  completeCodexHookNews,
  confirmCodexHookTake,
  prepareCodexHookNews,
  readCodexPhaseNews,
  releaseCodexHookTake,
} from "../src/legion/codex-phase-news"
import { procStat } from "../src/session-identity"
import { StartupDeferral } from "../src/startup-deferral"
import { codexDelivery, settleAlone, takesOf } from "./codex-delivery-options"
import {
  codexConversations,
  hookContextRow,
  inputRows,
  MANAGED_ROLE,
  type RolloutRow,
  TOOL_USE,
  toolCallRow,
  toolResultRow,
  turnEnded,
  turnInterrupted,
  turnStarted,
  writeRollout,
} from "./codex-record-fixture"
import { collected } from "./row-deadline"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const scratch = temporaryDirectories("codex-hook-take")
const openConversation = codexConversations()
const THREAD = "01a2b5d3-56bd-7681-b489-339810d0ce49"
const TURN = String(turnEnded.payload["turn_id"])
const TEN_MINUTES = 10 * 60_000
const binding = { sessionId: THREAD, journalId: THREAD }

const personAttempt = (attempt: number): HandledIdentity => ({
  sessionId: THREAD,
  source: "dispatch",
  person: {
    resource: "comment",
    direct: true,
    id: "first",
    target: `session:${THREAD}`,
    mode: "steer",
    attempt,
  },
})
const personIdentity = personAttempt(1)
const person: CodexInboxItem = {
  content: "Ship it.",
  dispatchMessageId: "first",
  dispatchAttempt: 1,
  identity: personIdentity,
}
const cardWords = "envoy:\n  id: evt-first\n  from: ses_peer\n  message: The build is green."
const card: CodexInboxItem = {
  content: cardWords,
  eventId: "evt-first",
  cardIdentity: {
    sessionId: THREAD,
    source: "agent",
    sessionMail: true,
    eventId: "evt-first",
    sender: "ses_peer",
    wordsDigest: digestOfWords(JSON.stringify([null, "The build is green."])),
  },
}
const senders = [
  ["a person", person],
  ["an agent", card],
] as const

async function fixture() {
  const home = scratch()
  const rollout = writeRollout(home, { thread: THREAD, made: 1 })
  const records = createCodexHostRecords({
    binding,
    codexHome: home,
    stateDirectory: home,
    steps: hostFileSteps(),
  })
  const stopping = new AbortController()
  const accept = async (identity: HandledIdentity): Promise<void> => {
    const accepted = await records.append(binding, [
      {
        format: 1,
        required: true,
        ...binding,
        id: crypto.randomUUID(),
        recordedAt: Date.now(),
        kind: "acceptance-attempt",
        payload: { identity, acceptedAt: Date.now() },
      },
    ])
    expect(accepted.kind).toBe("committed")
  }
  await accept(personIdentity)
  return {
    home,
    rollout,
    records,
    accept,
    inbox: codexInboxDirectory(home, THREAD),
    takes: (store: CodexHostRecords = records) =>
      takesOf({
        stateDirectory: home,
        command: () => {
          throw new Error("no message was given to Codex's queue")
        },
        of: () => store,
        signal: stopping.signal,
      }),
    async marked(item: CodexInboxItem): Promise<CodexInboxItem> {
      if (item.cardIdentity === undefined) return item
      const prepared = await records.prepareCard(item.cardIdentity, item.content)
      if (prepared.kind !== "found") throw new Error(`the card has no marks: ${prepared.kind}`)
      return { ...item, content: prepared.value }
    },
    async close() {
      stopping.abort()
      rollout.close()
      await records.close()
    },
  }
}
type Fixture = Awaited<ReturnType<typeof fixture>>

type Who = "running" | "ended" | "uncollected" | "replaced"
let processes: Readonly<Record<Who, ProcessIdentity>>
let closeProcesses = async (): Promise<void> => undefined

beforeAll(async () => {
  const ended = Bun.spawn(["cat"], { stdin: "pipe", stdout: "ignore" })
  const endedIdentity = processIdentity(ended.pid)
  await ended.stdin.end()
  await ended.exited

  const parent = Bun.spawn(["sh", "-c", "sleep 600 & echo $!; exec cat"], {
    stdin: "pipe",
    stdout: "pipe",
  })
  closeProcesses = async () => {
    parent.kill()
    await parent.exited
  }
  const said = collected(parent.stdout)
  const child = Number(
    await until("the child's process ID", () => /^(\d+)\n/.exec(said.text())?.[1]),
  )
  const uncollected = processIdentity(child)
  parent.stdin.write("collects nobody\n")
  await parent.stdin.flush()
  await until("cat in the place of the shell", () => said.text().includes("collects nobody"))
  process.kill(child, "SIGKILL")
  await until("the ended child that nobody collects", () => {
    const read = psNow("stat", child)
    const state = procStat(child)?.[0] ?? ("stdout" in read ? read.stdout : "")
    return state.startsWith("Z")
  })
  const running = processIdentity(process.pid)
  processes = {
    running,
    ended: endedIdentity,
    uncollected,
    replaced: { ...running, started: "an earlier start" },
  }
})
afterAll(() => closeProcesses())

const laterTurnEnded: RolloutRow = {
  type: "event_msg",
  payload: { ...turnEnded.payload, turn_id: "01a2b5d3-0000-7000-8000-000000000000" },
}

interface HookEnd {
  readonly hook: Who
  readonly codex?: Who
  readonly finishedAgo?: number
  readonly rows?: readonly RolloutRow[]
}

const script = [toolCallRow("call_script"), toolResultRow("done", "call_script")] as const
const hookEnds: readonly (readonly [string, HookEnd, "wait" | "again"])[] = [
  ["a hook that still runs", { hook: "running", rows: [toolCallRow(), turnEnded] }, "wait"],
  [
    "a hook that still runs after its note",
    { hook: "running", finishedAgo: TEN_MINUTES, rows: [toolCallRow(), turnEnded] },
    "wait",
  ],
  ["a hook that ended without its note", { hook: "ended" }, "again"],
  ["an ended hook that nobody collected, without its note", { hook: "uncollected" }, "again"],
  ["a hook whose process ID is another's now, without its note", { hook: "replaced" }, "again"],
  ["a finished hook whose Codex ended", { hook: "ended", codex: "ended", finishedAgo: 0 }, "again"],
  [
    "a finished hook whose Codex nobody collected",
    { hook: "ended", codex: "uncollected", finishedAgo: 0 },
    "again",
  ],
  [
    "a finished hook whose Codex's process ID is another's now",
    { hook: "ended", codex: "replaced", finishedAgo: 0 },
    "again",
  ],
  [
    "a finished hook whose turn still runs, with the call answered",
    { hook: "ended", finishedAgo: TEN_MINUTES, rows: [toolCallRow(), toolResultRow("done")] },
    "wait",
  ],
  [
    "a finished hook when only another turn ended",
    { hook: "ended", finishedAgo: TEN_MINUTES, rows: [toolCallRow(), laterTurnEnded] },
    "wait",
  ],
  [
    "a finished hook of a call in the rollout, once the turn ended",
    { hook: "ended", finishedAgo: 0, rows: [toolCallRow(), turnEnded] },
    "again",
  ],
  [
    "a finished hook of a call in the rollout, once Escape ended the turn",
    { hook: "ended", finishedAgo: 0, rows: [toolCallRow(), turnInterrupted] },
    "again",
  ],
  [
    "a finished hook of a tool inside a script, just before ten minutes",
    { hook: "ended", finishedAgo: TEN_MINUTES - 1, rows: [...script, turnEnded] },
    "wait",
  ],
  [
    "a finished hook of a tool inside a script, after ten minutes",
    { hook: "ended", finishedAgo: TEN_MINUTES, rows: [...script, turnEnded] },
    "again",
  ],
  [
    "a finished hook of a tool inside a script that Escape ended, after ten minutes",
    { hook: "ended", finishedAgo: TEN_MINUTES, rows: [...script, turnInterrupted] },
    "again",
  ],
]

async function takenItem(f: Fixture) {
  const entry = await putInbox(f.inbox, person)
  expect(await takeInbox(f.inbox, "hook")).toHaveLength(1)
  return { inbox: f.inbox, entry, thread: THREAD, item: person }
}

test.each(hookEnds)("the message of %s", async (_name, end, expected) => {
  const f = await fixture()
  const now = Date.now()
  const clock = spyOn(Date, "now").mockReturnValue(now)
  try {
    f.rollout.append(turnStarted, ...(end.rows ?? []))
    const id = crypto.randomUUID()
    const held = await takenItem(f)
    await noteHookTake(f.inbox, held.entry, {
      id,
      hook: processes[end.hook],
      codex: processes[end.codex ?? "running"],
      turnId: TURN,
      toolUseId: TOOL_USE,
    })
    if (end.finishedAgo !== undefined) {
      await noteHookFinished(f.inbox, id, now - end.finishedAgo)
    }
    const takes = f.takes()
    expect(await takes.entry(held, THREAD)).toBe(expected)
    f.rollout.append(hookContextRow(inboxContext([person])))
    expect(await takes.entry(held, THREAD)).toBe("shown")
  } finally {
    clock.mockRestore()
    await f.close()
  }
})

test("a hook that was killed before it could take gives nothing back of the hook that took", async () => {
  const f = await fixture()
  try {
    f.rollout.append(turnStarted)
    const held = await takenItem(f)
    for (const hook of ["ended", "running"] as const) {
      await noteHookTake(f.inbox, held.entry, {
        id: crypto.randomUUID(),
        hook: processes[hook],
        codex: processes.running,
        turnId: TURN,
        toolUseId: TOOL_USE,
      })
    }
    expect(await hookTakes(f.inbox, held.entry)).toHaveLength(2)
    expect(await f.takes().entry(held, THREAD)).toBe("wait")
  } finally {
    await f.close()
  }
})

function startHook(f: Fixture, preload?: string) {
  const hook = join(import.meta.dir, "../hooks/codex-tool-hook.ts")
  return Bun.spawn(
    [process.execPath, ...(preload === undefined ? [] : ["--preload", preload]), hook],
    {
      env: { ...NO_TRANSPILER_CACHE, PATH: process.env["PATH"] ?? "", PLUGIN_DATA: f.home },
      stdin: new TextEncoder().encode(
        JSON.stringify({
          session_id: THREAD,
          transcript_path: f.rollout.path,
          turn_id: TURN,
          tool_use_id: TOOL_USE,
        }),
      ),
      stdout: "pipe",
      stderr: "pipe",
    },
  )
}

async function runHook(f: Fixture) {
  const hook = startHook(f)
  const [stdout, stderr, code] = await Promise.all([
    new Response(hook.stdout).text(),
    new Response(hook.stderr).text(),
    hook.exited,
  ])
  return { pid: hook.pid, code, stdout, stderr }
}

const contextOf = (stdout: string): string =>
  JSON.parse(stdout).hookSpecificOutput.additionalContext

const filesIn = (f: Fixture, lane: string): readonly string[] => {
  const directory = join(f.inbox, lane)
  return existsSync(directory) ? readdirSync(directory) : []
}

const STATUS: CodexInboxItem = { content: "envoy:\n  notice: Envoy is back", status: true }

function deliverInTurn(f: Fixture, item: CodexInboxItem, records = f.records) {
  const takes = f.takes(records)
  const delivery = codexDelivery({
    sessionId: () => THREAD,
    inboxDirectory: () => f.inbox,
    settle: takes.settle,
    entry: takes.entry,
    queue: async () => {
      throw new Error("nothing goes to Codex's queue while the turn runs")
    },
  })
  let done = false
  delivery.turnStarted()
  const settled = delivery.deliver(item).then(() => {
    done = true
  })
  settled.catch(() => undefined)
  return {
    settled,
    waits: () => until("the message waiting for a hook", () => filesIn(f, "waiting").length === 1),
    behind: () => delivery.deliver(STATUS),
    async place() {
      await delivery.sessionResumed()
      if (done) return "shown"
      return filesIn(f, "taken").length === 0 ? "given again" : "with its hook"
    },
    stop: () => delivery.stop(),
    async close() {
      await delivery.stop()
      await Promise.allSettled([settled])
      await f.close()
    },
  }
}

test("a hook notes who takes before its take, and that it finished after its output", async () => {
  const f = await fixture()
  try {
    const name = await putInbox(f.inbox, person)
    const { pid, code, stdout } = await runHook(f)
    expect({ code, context: contextOf(stdout) }).toEqual({
      code: 0,
      context: inboxContext([person]),
    })
    const notes = await hookTakes(f.inbox, name)
    expect(notes).toEqual([
      {
        id: expect.any(String),
        hook: { pid, started: expect.any(String) },
        codex: processIdentity(codexProcessId(undefined, undefined, process.pid)),
        turnId: TURN,
        toolUseId: TOOL_USE,
      },
    ])
    expect(await hookFinishedAt(f.inbox, notes[0]?.id ?? "")).toBeNumber()
  } finally {
    await f.close()
  }
})

test.each(senders)(
  "the message of %s stays with a hook that has written its whole output, and comes once more when that hook is killed before its note",
  async (_sender, sent) => {
    const f = await fixture()
    const item = await f.marked(sent)
    f.rollout.append(turnStarted, toolCallRow())
    const message = deliverInTurn(f, item)
    const written = join(f.home, "written")
    const preload = join(f.home, "stay-after-the-output.ts")
    writeFileSync(
      preload,
      `import { writeFileSync } from "node:fs"
const write = Bun.write
Bun.write = async (...args) => {
  await write(...args)
  writeFileSync(${JSON.stringify(written)}, "")
  process.kill(process.pid, "SIGSTOP")
}
`,
    )
    try {
      await message.waits()
      const hook = startHook(f, preload)
      try {
        await until("the hook's whole output", () => existsSync(written))
        expect(await message.place()).toBe("with its hook")
      } finally {
        hook.kill("SIGKILL")
        await hook.exited
      }
      expect(contextOf(await new Response(hook.stdout).text())).toBe(inboxContext([item]))
      expect(await message.place()).toBe("given again")

      const context = contextOf((await runHook(f)).stdout)
      expect(context).toBe(inboxContext([{ ...item, mayBeRepeat: true }]))
      expect(context.split(MAY_BE_A_REPEAT)).toHaveLength(2)
      expect(await message.place()).toBe("with its hook")
      f.rollout.append(hookContextRow(context))
      await message.settled
      expect((await runHook(f)).stdout).toBe("")
    } finally {
      await message.close()
    }
  },
)

test.each(senders)(
  "a new server leaves the message of %s, which comes again, with the hook that has it",
  async (_sender, sent) => {
    const f = await fixture()
    const item = await f.marked(sent)
    f.rollout.append(turnStarted, toolCallRow())
    const before = deliverInTurn(f, item)
    await before.waits()
    const context = contextOf((await runHook(f)).stdout)
    await before.stop()

    const after = deliverInTurn(f, item)
    try {
      await after.behind()
      expect(contextOf((await runHook(f)).stdout)).toBe(inboxContext([STATUS]))
      f.rollout.append(hookContextRow(context))
      await after.settled
      expect(filesIn(f, "waiting")).toEqual([])
    } finally {
      await after.close()
    }
  },
)

const asOlderRelease = ({ cardIdentity: _card, identity: _own, ...item }: CodexInboxItem) => item

test.each([
  [
    "a person",
    { ...person, eventId: "evt-send", identity: { ...personIdentity, eventId: "evt-send" } },
  ],
  ["an agent", card],
] as const)(
  "a file of the release before this one, with the message of %s, stays with the hook that has it when the message comes again",
  async (_sender, sent) => {
    const f = await fixture()
    const item = await f.marked(sent)
    f.rollout.append(turnStarted, toolCallRow())
    await putInbox(f.inbox, asOlderRelease(sent))
    const context = contextOf((await runHook(f)).stdout)
    expect(context).toBe(inboxContext([sent]))

    const again = deliverInTurn(f, item)
    try {
      await again.behind()
      expect(contextOf((await runHook(f)).stdout)).toBe(inboxContext([STATUS]))
      f.rollout.append(hookContextRow(context))
      await again.settled
      expect(filesIn(f, "waiting")).toEqual([])
    } finally {
      await again.close()
    }
  },
)

test("a file of the release before this one, whose hook can bring no row, goes to Codex's queue as the copy that came again", async () => {
  const f = await fixture()
  const item = await f.marked(card)
  f.rollout.append(turnStarted, toolCallRow())
  await putInbox(f.inbox, asOlderRelease(card))
  await runHook(f)
  const takes = f.takes()
  const looked = Promise.withResolvers<unknown>()
  const queued: CodexInboxItem[] = []
  const delivery = codexDelivery({
    sessionId: () => THREAD,
    inboxDirectory: () => f.inbox,
    settle: async (...asked) => {
      const settled = await takes.settle(...asked)
      looked.resolve(settled)
      return settled
    },
    entry: takes.entry,
    queue: async (one) => {
      queued.push(one)
    },
  })
  try {
    delivery.turnStarted()
    const again = delivery.deliver(item)
    expect(await looked.promise).toMatchObject({
      kind: "join",
      held: { thread: THREAD, item, isSame: true },
    })
    f.rollout.append(turnEnded)
    await until("the message in Codex's queue", async () => {
      await delivery.turnEnded()
      return queued.length > 0
    })
    await again
    expect(queued).toEqual([{ ...item, mayBeRepeat: true }])
    expect(filesIn(f, "waiting")).toEqual([])
  } finally {
    await delivery.stop()
    await f.close()
  }
})

test("a new server gives a message again once the hook that has it can bring no row", async () => {
  const f = await fixture()
  f.rollout.append(turnStarted, toolCallRow())
  const before = deliverInTurn(f, person)
  await before.waits()
  await runHook(f)
  await before.stop()

  const after = deliverInTurn(f, person)
  try {
    await after.behind()
    f.rollout.append(turnEnded)
    await until("the message given again", async () => (await after.place()) === "given again")
    expect(contextOf((await runHook(f)).stdout)).toBe(
      inboxContext([{ ...person, mayBeRepeat: true }, STATUS]),
    )
  } finally {
    await after.close()
  }
})

test("a Retry waits for the hook that has its first attempt, but not for a row older than the repeat window", async () => {
  const clock = spyOn(Date, "now")
  const f = await fixture()
  f.rollout.append(turnStarted, toolCallRow())
  const before = deliverInTurn(f, person)
  try {
    await before.waits()
    const context = contextOf((await runHook(f)).stdout)
    await before.stop()

    const retry = { ...person, dispatchAttempt: 2, identity: personAttempt(2) }
    const { settle } = f.takes()
    const ask = () => settle(THREAD, retry, { ...settleAlone, isOwned: async () => true })
    expect(await ask()).toMatchObject({
      kind: "join",
      held: { thread: THREAD, item: person, isSame: false },
    })
    f.rollout.append(hookContextRow(context))
    await expect(ask()).rejects.toBeInstanceOf(StartupDeferral)
    clock.mockReturnValue(Date.now() + DELIVERY_DUPLICATE_WINDOW_MS)
    expect(await ask()).toEqual({ kind: "give", wasGiven: false })
  } finally {
    clock.mockRestore()
    await before.close()
  }
})

test("a hook that cannot save its finished note exits with 1, and the next hook gets the message", async () => {
  const f = await fixture()
  f.rollout.append(turnStarted, toolCallRow())
  const message = deliverInTurn(f, person)
  try {
    await message.waits()
    symlinkSync("/dev/fd", join(f.inbox, "finished"))
    const refused = await runHook(f)
    expect({ code: refused.code, context: contextOf(refused.stdout) }).toEqual({
      code: 1,
      context: inboxContext([person]),
    })
    expect(await message.place()).toBe("given again")
    rmSync(join(f.inbox, "finished"))
    const next = await runHook(f)
    expect({ code: next.code, context: contextOf(next.stdout) }).toEqual({
      code: 0,
      context: inboxContext([{ ...person, mayBeRepeat: true }]),
    })
  } finally {
    await message.close()
  }
})

test("a finished hook that names no turn keeps its message past a turn's end and ten minutes, and once its Codex ended the message shows once more", async () => {
  const f = await fixture()
  f.rollout.append(turnStarted, toolCallRow())
  const message = deliverInTurn(f, person)
  const codex = Bun.spawn(["cat"], { stdin: "pipe", stdout: "ignore" })
  const take = async (id: string, hook: ProcessIdentity, inCodex: ProcessIdentity) => {
    const taken = await takeInbox(f.inbox, "hook", HOOK_CONTEXT_MAX_BYTES, (name) =>
      noteHookTake(f.inbox, name, {
        id,
        hook,
        codex: inCodex,
        turnId: null,
        toolUseId: TOOL_USE,
      }),
    )
    return inboxContext(taken.map(({ item }) => item))
  }
  try {
    await message.waits()
    const finished = crypto.randomUUID()
    await noteHookFinished(f.inbox, finished, Date.now() - TEN_MINUTES)
    expect(await take(finished, processes.ended, processIdentity(codex.pid))).toBe(
      inboxContext([person]),
    )
    f.rollout.append(turnEnded, {
      ...turnInterrupted,
      payload: { ...turnInterrupted.payload, turn_id: null },
    })
    expect(await message.place()).toBe("with its hook")

    await codex.stdin.end()
    await codex.exited
    expect(await message.place()).toBe("given again")
    const context = await take(crypto.randomUUID(), processes.running, processes.running)
    expect(context).toBe(inboxContext([{ ...person, mayBeRepeat: true }]))
    f.rollout.append(hookContextRow(context))
    await message.settled
    expect((await runHook(f)).stdout).toBe("")
  } finally {
    codex.kill()
    await codex.exited
    await message.close()
  }
})

test("a hook that cannot note its take leaves the message for the next one", async () => {
  const f = await fixture()
  try {
    const name = await putInbox(f.inbox, person)
    writeFileSync(join(f.inbox, "takes"), "not a directory")
    const refused = await runHook(f)
    expect(refused).toMatchObject({ code: 0, stdout: "" })
    expect(refused.stderr).toContain("the message is still waiting")
    expect(filesIn(f, "waiting")).toEqual([name])
    rmSync(join(f.inbox, "takes"))
    expect(contextOf((await runHook(f)).stdout)).toBe(inboxContext([person]))
  } finally {
    await f.close()
  }
})

test("a row that Codex writes while the message is looked up settles it", async () => {
  const f = await fixture()
  let rows: readonly RolloutRow[] = []
  const records: CodexHostRecords = {
    ...f.records,
    async whereShown(...args) {
      const seen = await f.records.whereShown(...args)
      f.rollout.append(...rows)
      rows = []
      return seen
    },
  }
  f.rollout.append(turnStarted, toolCallRow())
  const message = deliverInTurn(f, person, records)
  try {
    await message.waits()
    rows = [hookContextRow(contextOf((await runHook(f)).stdout)), turnEnded]
    expect(await message.place()).not.toBe("given again")
    await message.settled
    expect(filesIn(f, "waiting")).toEqual([])
  } finally {
    await message.close()
  }
})

test("a take that a later hook made during the look stays with that hook", async () => {
  const f = await fixture()
  let retaken = ""
  const records: CodexHostRecords = {
    ...f.records,
    async whereShown(...args) {
      const seen = await f.records.whereShown(...args)
      const [name] = filesIn(f, "taken")
      if (name !== undefined && retaken === "") {
        retryHookTake(f.inbox, name)
        retaken = contextOf((await runHook(f)).stdout)
      }
      return seen
    },
  }
  const { settle, entry } = f.takes(records)
  const delivery = codexDelivery({
    sessionId: () => THREAD,
    inboxDirectory: () => f.inbox,
    settle,
    entry,
    queue: async () => undefined,
    pollMs: 60_000,
  })
  f.rollout.append(turnStarted, toolCallRow())
  delivery.turnStarted()
  const pending = delivery.deliver(person)
  pending.catch(() => undefined)
  try {
    await until("the message waiting for a hook", () => filesIn(f, "waiting").length === 1)
    await runHook(f)
    f.rollout.append(turnEnded)
    await delivery.sessionResumed()
    expect(retaken).toBe(inboxContext([person]))
    expect(filesIn(f, "taken")).toHaveLength(1)
    expect(filesIn(f, "waiting")).toEqual([])
  } finally {
    await delivery.stop()
    await Promise.allSettled([pending])
    await f.close()
  }
})

const secondIdentity: HandledIdentity = {
  sessionId: THREAD,
  source: "dispatch",
  person: {
    resource: "comment",
    direct: true,
    id: "second",
    target: `session:${THREAD}`,
    mode: "steer",
    attempt: 1,
  },
}
const second: CodexInboxItem = {
  ...person,
  content: "Tag it.",
  dispatchMessageId: "second",
  identity: secondIdentity,
}

async function bothInOneHook(f: Fixture) {
  await f.accept(secondIdentity)
  f.rollout.append(turnStarted, toolCallRow())
  const held = [
    { item: person, name: await putInbox(f.inbox, person) },
    { item: second, name: await putInbox(f.inbox, second) },
  ]
  const context = contextOf((await runHook(f)).stdout)
  expect(context).toBe(inboxContext([person, second]))
  const [index = ""] = filesIn(f, "contexts")
  const takes = f.takes()
  return {
    index: join(f.inbox, "contexts", index),
    append: () => f.rollout.append(hookContextRow(context), turnEnded),
    answers: () =>
      Promise.all(
        held.map(({ item, name }) =>
          takes.entry({ inbox: f.inbox, entry: name, thread: THREAD, item }, THREAD),
        ),
      ),
  }
}

test("while a hook's index cannot be read, the messages of its output are neither shown nor lost", async () => {
  const f = await fixture()
  try {
    const both = await bothInOneHook(f)
    const kept = join(f.home, "index.json")
    renameSync(both.index, kept)
    mkdirSync(both.index)
    both.append()

    expect((await f.records.whereShown(secondIdentity, THREAD)).kind).toBe("unavailable")
    const answers = both.answers()
    rmSync(both.index, { recursive: true })
    renameSync(kept, both.index)
    expect(await answers).toEqual(["shown", "shown"])
  } finally {
    await f.close()
  }
})

const lostIndexes: readonly (readonly [string, (index: string) => void])[] = [
  ["is gone", (index) => rmSync(index)],
  ["was cut off", (index) => truncateSync(index, 20)],
  ["is empty", (index) => truncateSync(index, 0)],
  ["names no messages", (index) => writeFileSync(index, "{}")],
]

test.each(lostIndexes)(
  "where a hook's index %s, neither message of its output is given again",
  async (_state, lose) => {
    const f = await fixture()
    try {
      const both = await bothInOneHook(f)
      lose(both.index)
      both.append()
      expect(await both.answers()).toEqual(["shown", "shown"])
    } finally {
      await f.close()
    }
  },
)

async function takenInASharedLoad(f: Fixture) {
  const { pid, started } = processIdentity(codexProcessId(undefined, undefined, process.pid))
  const file = sharedCodexRecordFile(f.home, pid, THREAD)
  const generation = "first-load"
  await writeSharedCodexRecord(file, {
    codex_executable: null,
    codex_home: f.home,
    codex_started: started,
    cwd: f.home,
    generation,
    session_id: THREAD,
    source: "startup",
    transcript_path: f.rollout.path,
  })
  f.rollout.append(turnStarted)
  const entry = await putInbox(f.inbox, person)
  expect((await runHook(f)).code).toBe(0)
  const held = { inbox: f.inbox, entry, thread: THREAD, item: person }
  return { file, generation, answer: () => f.takes().entry(held, THREAD) }
}

test("the message of a finished hook comes again once the shared Codex has unloaded its thread", async () => {
  const f = await fixture()
  try {
    const { file, generation, answer } = await takenInASharedLoad(f)
    expect(await answer()).toBe("wait")

    await markSharedCodexThreadEnded(file, generation)
    expect(await answer()).toBe("again")
  } finally {
    await f.close()
  }
})

test("the message of a finished hook does not come again while the record of its load is damaged", async () => {
  const f = await fixture()
  try {
    const { file, answer } = await takenInASharedLoad(f)
    const whole = readFileSync(file)
    writeFileSync(file, whole.subarray(0, 20))
    expect(await answer().catch(messageFor)).toContain(file)

    writeFileSync(file, whole)
    expect(await answer()).toBe("wait")

    rmSync(file)
    expect(await answer()).toBe("again")
  } finally {
    await f.close()
  }
})

test("a hook that takes only a status line keeps no notes", async () => {
  const f = await fixture()
  try {
    f.rollout.append(turnStarted, toolCallRow())
    const name = await putInbox(f.inbox, STATUS)
    expect(contextOf((await runHook(f)).stdout)).toBe(inboxContext([STATUS]))
    expect(await hookTakes(f.inbox, name)).toEqual([])
    expect(filesIn(f, "takes")).toEqual([])
    expect(filesIn(f, "finished")).toEqual([])
  } finally {
    await f.close()
  }
})

test.each([
  ["nothing of it where the session has read no other line about it", false],
  ["its end alone where the session has read another line about it", true],
] as const)(
  "after a hook is killed with a line about an outage that is then over, the next hook shows %s",
  async (_, hasRead) => {
    const f = await fixture()
    try {
      f.rollout.append(turnStarted, toolCallRow())
      const lineOf = (isOver: boolean): CodexInboxItem => ({
        content: isOver ? "the records answer" : "the file is damaged: remove it",
        status: true,
        line: { of: "records", session: THREAD, outage: 1, isOver },
      })
      const takeLine = async (): Promise<string> => {
        const name = await putInbox(f.inbox, lineOf(false))
        expect(await takeInbox(f.inbox, "hook")).toHaveLength(1)
        return name
      }
      if (hasRead) await takeLine()
      await noteHookTake(f.inbox, await takeLine(), {
        id: crypto.randomUUID(),
        hook: processes.ended,
        codex: processes.running,
        turnId: TURN,
        toolUseId: TOOL_USE,
      })
      await putInbox(f.inbox, lineOf(true))
      const { stdout } = await runHook(f)
      expect(stdout === "" ? "" : contextOf(stdout)).toBe(
        hasRead ? inboxContext([lineOf(true)]) : "",
      )
    } finally {
      await f.close()
    }
  },
)

test("a new server drops a status line that a killed hook had taken for the one before it", async () => {
  const f = await fixture()
  try {
    f.rollout.append(turnStarted, toolCallRow())
    const name = await putInbox(f.inbox, STATUS)
    expect(await takeInbox(f.inbox, "hook")).toHaveLength(1)
    await noteHookTake(f.inbox, name, {
      id: crypto.randomUUID(),
      hook: processes.ended,
      codex: processes.running,
      turnId: TURN,
      toolUseId: TOOL_USE,
    })
    await discardWaiting(f.inbox)
    expect((await runHook(f)).stdout).toBe("")
  } finally {
    await f.close()
  }
})

test("a hook's finished note stays until the last message of its output goes back", async () => {
  const f = await fixture()
  try {
    f.rollout.append(turnStarted, toolCallRow())
    const names = [await putInbox(f.inbox, person), await putInbox(f.inbox, card)]
    await runHook(f)
    const left: number[] = []
    for (const name of names) {
      retryHookTake(f.inbox, name)
      left.push(filesIn(f, "finished").length)
    }
    expect(left).toEqual([1, 0])
    expect(filesIn(f, "takes")).toEqual([])
    expect([...filesIn(f, "waiting")].sort()).toEqual(names)
  } finally {
    await f.close()
  }
})

test("a later delivery clears the notes of a row that was already found", async () => {
  const f = await fixture()
  try {
    f.rollout.append(turnStarted, toolCallRow())
    const name = await putInbox(f.inbox, person)
    const context = contextOf((await runHook(f)).stdout)
    const [take] = await hookTakes(f.inbox, name)
    if (take === undefined) throw new Error("the hook did not record its take")
    f.rollout.append(hookContextRow(context), turnEnded)

    expect(await f.takes().settle(THREAD, card, settleAlone)).toEqual({
      kind: "give",
      wasGiven: false,
    })
    expect(await hookTakes(f.inbox, name)).toEqual([])
    expect(await hookFinishedAt(f.inbox, take.id)).toBeUndefined()
  } finally {
    await f.close()
  }
})

test.each([
  ["a session", false],
  ["a managed worker", true],
] as const)(
  "a person's message to %s whose hook ended without its note reaches the running turn at the next tool step",
  async (_session, managed) => {
    const run = openConversation(THREAD, { managed })
    const journal = run.rollout({ made: 1 })
    journal.append(turnStarted, toolCallRow())
    const env = managed ? run.managedRole(journal) : {}
    await run.start(journal, { env })
    const sent = run.send(run.person("019c0000-0000-7000-8000-000000000001", "Ship it."))
    expect(await run.postToolUse(env)).toContain("Ship it.")
    rmSync(join(codexInboxDirectory(run.state, THREAD), "finished"), { recursive: true })
    const context = await run.postToolUse(env)
    expect(context.split("Ship it.")).toHaveLength(2)
    journal.append(hookContextRow(context))
    await run.until("the shown message's answer", () => sent.answers().includes("done"))
    expect(run.queuedRuns()).toBe(0)
    expect(run.recorded()).toMatchObject([{ attempt: 1, kind: "conversation" }])
  },
)

async function managedConversation() {
  const run = openConversation(THREAD, { managed: true })
  const journal = run.rollout({ made: 1 })
  journal.append(turnStarted, toolCallRow())
  const queue = run.nativeQueue()
  const env = { ...run.managedRole(journal), ...queue }
  await run.start(journal, { env })
  const message = run.person("019c0000-0000-7000-8000-000000000001", "Ship it.")
  const source = {
    home: run.home,
    sessionID: THREAD,
    claimToken: MANAGED_ROLE,
    generation: 1,
    retryLockedUntil: new AbortController().signal,
  }
  return { run, journal, queue, env, message, source }
}

test("a managed worker's message whose hook moved it after a new lifecycle released its reservation reaches the running turn at the next tool step", async () => {
  const { run, journal, env, message, source } = await managedConversation()
  const sent = run.send(message)
  await run.until("the message to wait for a hook", () => run.waiting() === 1)
  const inbox = codexInboxDirectory(run.state, THREAD)
  const reservation = crypto.randomUUID()
  const taken = await takeInbox(inbox, "hook", HOOK_CONTEXT_MAX_BYTES, async (name) => {
    expect(
      await prepareCodexHookNews(source, inbox, name, {
        messageId: "019c0000-0000-7000-8000-000000000001",
        turnId: TURN,
        reservation,
      }),
    ).toBe(true)
    await noteHookTake(inbox, name, {
      id: crypto.randomUUID(),
      hook: processes.ended,
      codex: processes.running,
      turnId: TURN,
      toolUseId: TOOL_USE,
    })
    await releaseCodexHookTake(source, inbox, name, reservation)
  })
  expect(taken).toHaveLength(1)

  const context = await run.postToolUse(env)
  expect(context.split("Ship it.")).toHaveLength(2)
  journal.append(hookContextRow(context))
  await run.until("the shown message's answer", () => sent.answers().includes("done"))
  expect(run.recorded()).toMatchObject([{ attempt: 1, kind: "conversation" }])
})

test.each([
  ["the turn", false],
  ["a restart of Envoy in the next generation", true],
] as const)(
  "a managed worker's message whose hook Codex reported, but whose row it never wrote, shows once after %s",
  async (_, isRestarted) => {
    const { run, journal, queue, env, message, source } = await managedConversation()
    run.send(message)
    expect(await run.postToolUse(env)).toContain("Ship it.")
    const [news] = (await readCodexPhaseNews(source, true)).hooks
    if (news === undefined) throw new Error("the hook kept no news of its take")
    expect(await confirmCodexHookTake(source, news)).toBe(true)
    await completeCodexHookNews(source, news)
    if (isRestarted) await run.kill()
    journal.append(turnEnded)
    if (isRestarted) {
      await run.start(journal, { env: { ...run.managedRole(journal, 2), ...queue } })
      run.send(message)
    }
    const again = await run.nextNativeRun()
    expect(again.message).toBe(`Ship it.\n${MAY_BE_A_REPEAT}`)
    journal.append(...inputRows(again.message, again.clientId))
    await run.kill()

    await run.start(journal, { env: { ...run.managedRole(journal, 3), ...queue } })
    expect(await run.relay(message)).toBe("done")
    run.send(run.person("019c0000-0000-7000-8000-000000000002", "Tag it."))
    expect((await run.nextNativeRun()).message).toContain("Tag it.")
    expect(run.recorded()).toMatchObject([{ attempt: 1, kind: "conversation" }])
  },
)

test.each([
  ["after the turn's end, as from a tool inside a script", [turnStarted], true],
  ["just before its process is killed", [turnStarted, toolCallRow()], false],
] as const)(
  "a managed worker's message whose row comes %s shows once over the next generation",
  async (_, begun, isLate) => {
    const run = openConversation(THREAD, { managed: true })
    const journal = run.rollout({ made: 1 })
    journal.append(...begun)
    const queue = run.nativeQueue()
    const env = { ...run.managedRole(journal), ...queue }
    await run.start(journal, { env })
    const message = run.person("019c0000-0000-7000-8000-000000000001", "Ship it.")
    const sent = run.send(message)
    const context = await run.postToolUse(env)
    expect(context).toContain("Ship it.")
    if (isLate) {
      journal.append(turnEnded, hookContextRow(context))
      await run.until("the answer by the late row", () => sent.answers().includes("done"))
    } else journal.append(hookContextRow(context), turnEnded)
    await run.kill()

    await run.start(journal, { env: { ...run.managedRole(journal, 2), ...queue } })
    const again = run.send(message)
    run.send(run.person("019c0000-0000-7000-8000-000000000002", "Tag it."))
    expect((await run.nextNativeRun()).message).toContain("Tag it.")
    await run.until("the answer of the next generation", () => again.answers().includes("done"))
    expect(run.recorded()).toMatchObject([{ attempt: 1, kind: "conversation" }])
  },
)

type Conversation = ReturnType<typeof openConversation>

const notices: readonly (readonly [
  string,
  string,
  (run: Conversation, start: () => Promise<void>) => Promise<() => boolean>,
])[] = [
  [
    "a gap",
    "messages may be missing",
    async (run, start) => {
      run.reportGap({ stream_id: "stream-1", sequence: 101 })
      await start()
      return () => run.confirmedGaps.length > 0
    },
  ],
  [
    "a refused answer",
    "answer not confirmed",
    async (run, start) => {
      run.dispatch.refusesReplies = { status: 403, code: "FORBIDDEN" }
      await start()
      const command = run.send(run.person("019c0000-0000-7000-8000-000000000001", "/compact"))
      return () => command.answers().includes("done")
    },
  ],
]

test.each(notices)(
  "the notice of %s whose hook ended without its note is told again, and only its row confirms it",
  async (_, words, begin) => {
    const run = openConversation(THREAD)
    const journal = run.rollout({ made: 1 })
    journal.append(turnStarted, toolCallRow())
    const isConfirmed = await begin(run, () => run.start(journal))
    expect(await run.postToolUse()).toContain(words)
    rmSync(join(codexInboxDirectory(run.state, THREAD), "finished"), { recursive: true })
    const context = await run.postToolUse()
    expect(context).toContain(words)
    expect(isConfirmed()).toBe(false)
    journal.append(hookContextRow(context))
    await run.until("the notice to be confirmed", isConfirmed)
    expect(run.queuedRuns()).toBe(0)
  },
)

test.each(notices)(
  "the notice of %s whose finished hook's output Codex dropped is told again after the turn, and only its row confirms it",
  async (_, words, begin) => {
    const run = openConversation(THREAD)
    const journal = run.rollout({ made: 1 })
    journal.append(turnStarted, toolCallRow())
    const isConfirmed = await begin(run, () => run.start(journal))
    expect(await run.postToolUse()).toContain(words)
    journal.append(turnEnded)
    const queued = await run.nextRun()
    expect(queued.message).toContain(words)
    queued.end()
    queued.take()
    expect(isConfirmed()).toBe(false)
    journal.append(...inputRows(queued.message, queued.clientId))
    await run.until("the notice to be confirmed", isConfirmed)
    expect(run.queuedRuns()).toBe(1)
  },
)

test("a card that comes again after only the server started again shows once, by the row of its first hook", async () => {
  const run = openConversation(THREAD)
  const journal = run.rollout({ made: 1 })
  journal.append(turnStarted, toolCallRow())
  await run.start(journal)
  const first = run.mail("evt-first", "The build is green.")
  run.send(first)
  const context = await run.postToolUse()
  await run.kill()
  await run.start(journal)

  const again = run.send(first)
  const behind = run.send(run.mail("evt-behind", "The review is done."))
  const next = await run.postToolUse()
  expect(next).toContain("The review is done.")
  expect(next).not.toContain("The build is green.")
  journal.append(hookContextRow(context), hookContextRow(next), turnEnded)
  await run.until("both cards' answers", () =>
    [again, behind].every((sent) => sent.answers().includes("done")),
  )
  expect(await run.relayUntilTaken(run.mail("evt-after", "The branch is merged."))).toBe("queued")
  expect((await run.nextRun()).message).toContain("The branch is merged.")
  expect(run.queuedRuns()).toBe(1)
})
