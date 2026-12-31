import { expect, test } from "bun:test"
import { mkdir, rm, writeFile } from "node:fs/promises"
import { dirname, join, resolve } from "node:path"
import {
  AGENT_STREAM_PROTOCOL,
  agentStreamControlSubject,
  type TranscriptSources,
  UNKNOWN_TRANSCRIPT_SOURCES,
} from "@legion/contracts"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { settled } from "@legion/test-fixtures/wait"
import { codexSources } from "../src/codex/codex-transcript-sources"
import { readKeptSourcesSync, statedSources } from "../src/transcript-sources"
import { waitFor } from "./channel-session-harness"
import type { HistoryBase } from "./codex-record-fixture"
import { type ReopenServer, startReopenServer } from "./reopen-server"
import { rowReleases } from "./row-release"
import {
  expectStated,
  keptOf,
  NONE,
  recording,
  runHook,
  stated,
  writeRows,
} from "./transcript-sources-harness"

const releases = rowReleases()
const temporary = temporaryDirectories("transcript-sources-codex")

interface CodexStart {
  readonly session_id: string
  readonly source: string | null | undefined
  readonly rollout: string
}

interface CodexRow {
  readonly type: string
  readonly payload: Readonly<Record<string, unknown>> & { readonly history_base?: HistoryBase }
}

interface CodexRecording {
  readonly starts: readonly CodexStart[]
  readonly rollouts: Readonly<Record<string, readonly CodexRow[]>>
}

const sizeOf = (rows: readonly CodexRow[]): number =>
  Buffer.byteLength(rows.map((row) => `${JSON.stringify(row)}\n`).join(""))

function withRowsLeftOut(
  rows: readonly CodexRow[],
  base: HistoryBase | undefined,
): readonly CodexRow[] {
  if (base === undefined) return rows
  const leftOut = (text: string) => ({
    ordinal: base.end_ordinal_exclusive - 1,
    type: "event_msg",
    payload: { type: "left_out_of_the_recording", text },
  })
  const bytes = base.end_byte_offset - sizeOf([...rows, leftOut("")])
  return [...rows, leftOut(" ".repeat(bytes))]
}

async function codexHome(version: string) {
  const recorded = await recording<CodexRecording>(`codex/forks-${version}.json`)
  const { starts } = recorded
  const bases = Object.values(recorded.rollouts).flatMap(
    ([header]) => header?.payload.history_base ?? [],
  )
  const rollouts = Object.fromEntries(
    Object.entries(recorded.rollouts).map(([file, rows]) => [
      file,
      withRowsLeftOut(
        rows,
        bases.find(({ thread_id }) => file.includes(thread_id)),
      ),
    ]),
  )
  const home = temporary()
  const rolloutOf = (start: CodexStart) => join(home, "sessions", start.rollout)

  const begin = (
    start: CodexStart,
    stateDirectory: string,
    env: Record<string, string> = {},
  ): Promise<void> =>
    runHook(
      ["codex-hook.ts", "session-start"],
      {
        cwd: stateDirectory,
        hook_event_name: "SessionStart",
        session_id: start.session_id,
        source: start.source,
        transcript_path: rolloutOf(start),
      },
      { CODEX_HOME: home, HOME: stateDirectory, PLUGIN_DATA: stateDirectory, ...env },
    )
  const serve = async (start: CodexStart): Promise<ReopenServer> => {
    await writeRows(rolloutOf(start), rollouts[start.rollout] ?? [])
    return startReopenServer({
      args: ["--host", "codex"],
      env: (stateDirectory) => ({ CODEX_HOME: home, PLUGIN_DATA: stateDirectory }),
      prepare: (stateDirectory) => begin(start, stateDirectory),
      releases,
      sessionId: start.session_id,
    })
  }
  return { begin, home, rolloutOf, rollouts, serve, starts }
}

test.each(["0.171.0", "0.180.0"])(
  "a Codex %s session names every session that its transcript comes from, in its registration and in each answer",
  async (version) => {
    const { begin, rolloutOf, serve, starts } = await codexHome(version)
    const [first, fork, second, , resumed] = starts
    if (!first || !fork || !second || !resumed) throw new Error("the recording lacks a start")
    expect([first, fork, second, resumed].map(({ source }) => source)).toEqual([
      "startup",
      "fork",
      "fork",
      "resume",
    ])

    await expectStated(await serve(first), first.session_id, { kind: "none" })
    await expectStated(await serve(fork), fork.session_id, {
      kind: "sessions",
      sessions: [first.session_id],
    })
    const chain: TranscriptSources = {
      kind: "sessions",
      sessions: [fork.session_id, first.session_id],
    }
    await expectStated(await serve(second), second.session_id, chain)
    await expectStated(await serve(resumed), resumed.session_id, chain)

    const unproven: TranscriptSources = {
      kind: "incomplete",
      sessions: [fork.session_id, first.session_id],
    }
    for (const start of [second, fork, first]) await rm(keptOf(rolloutOf(start)))
    await expectStated(await serve(second), second.session_id, unproven)

    await rm(keptOf(rolloutOf(second)))
    await rm(rolloutOf(first))
    await begin(second, temporary())
    const kept = readKeptSourcesSync(rolloutOf(second))
    expect(statedSources(kept, second.session_id)).toEqual(unproven)
  },
)

test.each<[string, number, readonly number[]]>([
  ["a new session", 0, []],
  ["a fork", 1, [0]],
  ["a thread resumed with a history of its client's own", 2, []],
])("Codex 0.154.0 starts %s as `startup`, so it cannot tell", async (_start, at, named) => {
  const { rolloutOf, rollouts, serve, starts } = await codexHome("0.154.0")
  const start = starts[at]
  if (start === undefined) throw new Error("the recording lacks a start")
  expect(start.source).toBe("startup")

  const parents = named.flatMap((parent) => starts[parent] ?? [])
  for (const parent of parents) await writeRows(rolloutOf(parent), rollouts[parent.rollout] ?? [])
  await expectStated(await serve(start), start.session_id, {
    kind: "incomplete",
    sessions: parents.map(({ session_id }) => session_id),
  })
})

const TURN: CodexRow = { type: "event_msg", payload: { type: "task_started" } }
const SETTINGS: CodexRow = { type: "event_msg", payload: { type: "thread_settings_applied" } }
const CLIENT_WORDS: CodexRow = {
  type: "response_item",
  payload: { type: "message", role: "assistant", content: [] },
}
const PARENT = "01a2beba-523f-7280-8ed9-cc00fd0a33a8"
const PARENT_ALONE: TranscriptSources = { kind: "incomplete", sessions: [PARENT] }

const NAMED: TranscriptSources = { kind: "sessions", sessions: [PARENT] }

interface StartOptions {
  readonly hook?: boolean | undefined
  readonly readUntil?: number
  readonly prepare?: (home: string, header: CodexRow) => Promise<unknown>
}

async function statedAtStart(
  source: string | null | undefined,
  write: (rollout: string, header: CodexRow) => Promise<unknown>,
  { hook = true, prepare, readUntil = Number.POSITIVE_INFINITY }: StartOptions = {},
): Promise<TranscriptSources> {
  const { home, rolloutOf, rollouts, starts } = await codexHome("0.180.0")
  const [first] = starts
  const [header] = (first && rollouts[first.rollout]) ?? []
  if (!first || !header) throw new Error("the recording lacks a start")
  const rollout = rolloutOf(first)
  await mkdir(dirname(rollout), { recursive: true })
  await prepare?.(home, header)
  await write(rollout, header)
  const thread = first.session_id
  return hook
    ? stated(rollout, thread, (kept) =>
        codexSources({ home, kept, readUntil, rollout, source, thread }),
      )
    : statedSources(readKeptSourcesSync(rollout), thread)
}

const changed = (header: CodexRow, change: object): CodexRow => ({
  ...header,
  payload: { ...header.payload, ...change },
})

async function beginParent(home: string, header: CodexRow, change: object = {}): Promise<void> {
  const rollout = join(home, "sessions", `rollout-2026-12-28T00-00-00-${PARENT}.jsonl`)
  await writeRows(rollout, [changed(header, { id: PARENT, ...change }), TURN])
  await stated(rollout, PARENT, async () => ({ complete: true, sessions: [] }))
}

const FORKED = { forked_from_id: PARENT, history_base: { thread_id: PARENT } }

interface CodexPlace {
  readonly place: string
  readonly read: string
  readonly hook?: false
  readonly source?: string
  readonly header?: object
  readonly before?: readonly CodexRow[]
  readonly says: TranscriptSources
}

const CODEX_PLACES: readonly CodexPlace[] = [
  {
    place: "codex, /new, a new worktree, and a new conversation on another backend",
    read: "thread_start_task in app-server/src/request_processors/thread_processor.rs",
    source: "startup",
    says: NONE,
  },
  {
    place: "codex exec",
    read: "start_thread in exec/src/lib.rs, and in exec/src/remote.rs run (0.171.0) and run_turn (0.180.0)",
    source: "startup",
    before: [SETTINGS],
    says: NONE,
  },
  {
    place: "the tool create_thread, whose first prompt the other thread's agent writes anew",
    read: "execute_inner in tui/src/dynamic_tools.rs",
    source: "startup",
    says: NONE,
  },
  {
    place: "the way on from a locked chat, whose prompt asks the agent to read the saved one",
    read: "ContinueProviderChat in tui/src/app/event_dispatch.rs",
    source: "startup",
    says: NONE,
  },
  {
    place: "/clear",
    read: "ClearUi in tui/src/app/event_dispatch.rs",
    source: "clear",
    says: UNKNOWN_TRANSCRIPT_SOURCES,
  },
  {
    place: "a plan that a new thread implements",
    read: "implement_plan_in_fresh_session in tui/src/app/session_lifecycle.rs",
    source: "clear",
    before: [CLIENT_WORDS],
    says: UNKNOWN_TRANSCRIPT_SOURCES,
  },
  {
    place: "thread/inject_items before the first turn, which can hold another thread's history",
    read: "thread_inject_items_response_inner in app-server/src/request_processors/turn_processor.rs",
    source: "startup",
    before: [CLIENT_WORDS],
    says: UNKNOWN_TRANSCRIPT_SOURCES,
  },
  {
    place: "/fork, an edited prompt, codex fork, codex exec fork, /cd, fork_thread, a safety retry",
    read: "thread_fork_inner in app-server/src/request_processors/thread_processor.rs",
    source: "fork",
    header: FORKED,
    before: [SETTINGS],
    says: NAMED,
  },
  {
    place: "a fork of a thread in the old form, which copies the rows",
    read: "fork_thread_from_history in core/src/thread_manager.rs",
    source: "fork",
    header: { forked_from_id: PARENT },
    says: PARENT_ALONE,
  },
  {
    place: "a fork of a thread after thread/revert, or at a turn that its parent inherited",
    read: "revert in thread-store/src/local/revert_thread.rs",
    source: "fork",
    header: { forked_from_id: PARENT, history_base: { thread_id: "another" } },
    says: PARENT_ALONE,
  },
  {
    place: "a side chat that its parent keeps",
    read: "sidebar_fork in tui/src/app_server_session.rs",
    source: "fork",
    header: { ...FORKED, attached_thread: true },
    before: [SETTINGS, CLIENT_WORDS],
    says: PARENT_ALONE,
  },
  {
    place: "a fork before the first prompt",
    read: "fork_history_from_snapshot in core/src/thread_manager.rs",
    source: "startup",
    header: { forked_from_id: PARENT },
    says: PARENT_ALONE,
  },
  {
    place: "codex resume, codex exec resume and a restart, of a thread not seen before",
    read: "thread_resume_inner in app-server/src/request_processors/thread_processor.rs",
    source: "resume",
    says: UNKNOWN_TRANSCRIPT_SOURCES,
  },
  {
    place: "thread/resume with a history of its client's own",
    read: "resume_thread_from_history in app-server/src/request_processors/thread_processor.rs",
    source: "resume",
    before: [CLIENT_WORDS],
    says: UNKNOWN_TRANSCRIPT_SOURCES,
  },
  {
    place: "an import from another agent, and rows that a later import adds",
    read: "persist_session in app-server/src/external_agent_migration/session_importer.rs, append_existing_session in external-agent-migration/src/sessions/append.rs",
    source: "resume",
    says: UNKNOWN_TRANSCRIPT_SOURCES,
  },
  {
    place: "thread/revert, which goes on in a new rollout",
    read: "reload_paginated_thread in app-server/src/request_processors/thread_processor.rs",
    source: "resume",
    header: { history_base: { thread_id: PARENT } },
    says: UNKNOWN_TRANSCRIPT_SOURCES,
  },
  {
    place: "a compaction of a thread not seen before",
    read: "replace_compacted_history in core/src/session/mod.rs",
    source: "compact",
    says: UNKNOWN_TRANSCRIPT_SOURCES,
  },
  {
    place: "a spawned agent, a review and a guardian, for which no hook of this kind runs",
    read: "run_pending_session_start_hooks in core/src/hook_runtime.rs, run_codex_thread_interactive in core/src/codex_delegate.rs",
    hook: false,
    header: FORKED,
    says: UNKNOWN_TRANSCRIPT_SOURCES,
  },
  {
    place: "a thread without a rollout: /side, /btw, a sample, a structured request, memories",
    read: "start_temporary_thread in tui/src/temporary_structured_request.rs, run in app-server/src/thread_sample.rs, spawn_consolidation_agent in memories/write/src/runtime.rs",
    hook: false,
    says: UNKNOWN_TRANSCRIPT_SOURCES,
  },
  {
    place: "a start of a later release",
    read: "SessionStartSource in hooks/src/events/session_start.rs has no other source",
    source: "import",
    says: UNKNOWN_TRANSCRIPT_SOURCES,
  },
]

test.each(CODEX_PLACES)(
  "Codex 0.171.0 and 0.180.0, $place: the thread says where its words come from as far as that is proven ($read)",
  async ({ before = [], header: change = {}, hook, says, source }) => {
    const stated = await statedAtStart(
      source,
      (rollout, header) => writeRows(rollout, [changed(header, change), ...before, TURN]),
      { hook, prepare: beginParent },
    )
    expect(stated).toEqual(says)
  },
)

test.each(["startup", "compact", "resume"])(
  "a Codex thread goes on with a whole list at a later start with the source `%s`",
  async (later) => {
    const { home, rolloutOf, rollouts, starts } = await codexHome("0.180.0")
    const [first] = starts
    if (!first) throw new Error("the recording lacks a start")
    const rollout = rolloutOf(first)
    await writeRows(rollout, rollouts[first.rollout] ?? [])
    const thread = first.session_id
    for (const source of ["startup", later]) {
      expect(
        await stated(rollout, thread, (kept) =>
          codexSources({
            home,
            kept,
            readUntil: Number.POSITIVE_INFINITY,
            rollout,
            source,
            thread,
          }),
        ),
      ).toEqual(NONE)
    }
  },
)

test.each<[string, object]>([
  ["no release", { cli_version: undefined }],
  ["a release that is no text", { cli_version: 180 }],
  ["a release that is a word", { cli_version: "latest" }],
  ["a release that starts a fork as a new thread", { cli_version: "0.154.0" }],
  ["a pre-release", { cli_version: "0.171.0-alpha.1" }],
  ["another thread's id", { id: "01a2beba-523f-7280-8ed9-000000000000" }],
])(
  "a Codex rollout whose header has %s proves neither a beginning nor a fork",
  async (_header, change) => {
    const begun = (source: string, own: object) =>
      statedAtStart(
        source,
        (rollout, header) => writeRows(rollout, [changed(header, { ...own, ...change }), TURN]),
        { prepare: beginParent },
      )
    expect(await begun("startup", {})).toEqual(UNKNOWN_TRANSCRIPT_SOURCES)
    expect(await begun("fork", FORKED)).toEqual(PARENT_ALONE)
  },
)

test.each<[string, number, TranscriptSources]>([
  ["is left", Number.POSITIVE_INFINITY, NAMED],
  ["is over", 0, PARENT_ALONE],
])(
  "a Codex fork is proven only while the hook's time to read %s",
  async (_time, readUntil, says) => {
    const stated = await statedAtStart(
      "fork",
      (rollout, header) => writeRows(rollout, [changed(header, FORKED), TURN]),
      { prepare: beginParent, readUntil },
    )
    expect(stated).toEqual(says)
  },
)

test("a Codex fork goes on with the list beside its parent's first rollout, also after the parent went back", async () => {
  const stated = await statedAtStart(
    "fork",
    (rollout, header) => writeRows(rollout, [changed(header, FORKED), TURN]),
    {
      prepare: async (home, header) => {
        await beginParent(home, header)
        const back = `rollout-2026-12-28T01-00-00-${PARENT}_01a2beba-523f-7280-8ed9-00000000000b.jsonl`
        const base = { thread_id: PARENT, end_ordinal_exclusive: 1, end_byte_offset: 1 }
        const own = changed(header, { id: PARENT, history_base: base })
        await writeRows(join(home, "sessions", back), [own, TURN])
      },
    },
  )
  expect(stated).toEqual(NAMED)
})

test("a Codex fork cannot tell where the file of its parent holds another thread", async () => {
  const stated = await statedAtStart(
    "fork",
    (rollout, header) => writeRows(rollout, [changed(header, FORKED), TURN]),
    {
      prepare: (home, header) =>
        beginParent(home, header, { id: "01a2beba-523f-7280-8ed9-000000000000" }),
    },
  )
  expect(stated).toEqual(PARENT_ALONE)
})

test.each<[string, string | null | undefined, object, TranscriptSources]>([
  ["startup in 0.155.0", "startup", { cli_version: "0.155.0" }, NONE],
  [
    "startup and a parent that is no id",
    "startup",
    { forked_from_id: null },
    UNKNOWN_TRANSCRIPT_SOURCES,
  ],
  ["fork and no parent", "fork", {}, UNKNOWN_TRANSCRIPT_SOURCES],
  ["a null source", null, {}, UNKNOWN_TRANSCRIPT_SOURCES],
  ["no source", undefined, {}, UNKNOWN_TRANSCRIPT_SOURCES],
])(
  "a Codex thread that starts with %s says that it began there only where that proves it",
  async (_start, source, change, sources) => {
    const stated = await statedAtStart(source, (rollout, header) =>
      writeRows(rollout, [changed(header, change), TURN]),
    )
    expect(stated).toEqual(sources)
  },
)

test.each<[string, TranscriptSources, (rollout: string, header: CodexRow) => Promise<unknown>]>([
  ["begins with its first turn", NONE, (file, head) => writeRows(file, [head, TURN])],
  ["has its settings first", NONE, (file, head) => writeRows(file, [head, SETTINGS, TURN])],
  [
    "holds words of its client before its first turn",
    UNKNOWN_TRANSCRIPT_SOURCES,
    (file, head) => writeRows(file, [head, CLIENT_WORDS, TURN]),
  ],
  ["holds no turn", UNKNOWN_TRANSCRIPT_SOURCES, (file, head) => writeRows(file, [head])],
  ["is not written yet", UNKNOWN_TRANSCRIPT_SOURCES, async () => {}],
  ["is empty", UNKNOWN_TRANSCRIPT_SOURCES, (file) => writeFile(file, "")],
  [
    "ends inside its header",
    UNKNOWN_TRANSCRIPT_SOURCES,
    (file, head) => writeFile(file, JSON.stringify(head).slice(0, -2)),
  ],
  [
    "does not begin with its header",
    UNKNOWN_TRANSCRIPT_SOURCES,
    (file, head) => writeRows(file, [{ ...head, type: "event_msg" }, TURN]),
  ],
  ["cannot be read", UNKNOWN_TRANSCRIPT_SOURCES, (file) => mkdir(file)],
])("a new Codex thread whose rollout %s says what that proves", async (_state, sources, write) => {
  expect(await statedAtStart("startup", write)).toEqual(sources)
})

test("a Codex fork whose parent cannot tell, or to which its client gave words before its first turn, cannot tell", async () => {
  const { home, rolloutOf, rollouts, starts } = await codexHome("0.180.0")
  const [first, fork] = starts
  if (!first || !fork) throw new Error("the recording lacks a start")
  const begun = async (start: CodexStart, rows: readonly CodexRow[]) => {
    const rollout = rolloutOf(start)
    await writeRows(rollout, rows)
    const { session_id, source } = start
    return stated(rollout, session_id, (kept) =>
      codexSources({
        home,
        kept,
        readUntil: Number.POSITIVE_INFINITY,
        rollout,
        source,
        thread: session_id,
      }),
    )
  }
  expect(await begun(first, rollouts[first.rollout] ?? [])).toEqual(NONE)
  const [head, ...rows] = rollouts[fork.rollout] ?? []
  if (head === undefined) throw new Error("the recording lacks the fork's rollout")
  const named = { kind: "incomplete", sessions: [first.session_id] } as const
  expect(await begun(fork, [head, CLIENT_WORDS, ...rows])).toEqual(named)

  await rm(keptOf(rolloutOf(first)))
  await rm(keptOf(rolloutOf(fork)))
  const unseen = { ...first, source: "resume" }
  expect(await begun(unseen, rollouts[first.rollout] ?? [])).toEqual(UNKNOWN_TRANSCRIPT_SOURCES)
  expect(await begun(fork, [head, ...rows])).toEqual(named)
})

test("a Codex pod speaks for the rollout that its live view follows, also where a new thread comes as the server starts", async () => {
  const { begin, home, rolloutOf, rollouts, starts } = await codexHome("0.180.0")
  const [first] = starts
  const [header] = (first && rollouts[first.rollout]) ?? []
  if (!first || !header) throw new Error("the recording lacks a start")
  const pod = "pod-session"
  const env = { AGENT_SESSION_OMP_ID: pod }
  const id = `${first.session_id.slice(0, -4)}ffff`
  const next = { ...first, rollout: first.rollout.replace(first.session_id, id), session_id: id }
  const observed = join(home, "next-thread-observed")
  const installed = join(home, "record-watcher-installed")
  const preload = join(home, "observe-record.ts")
  const wrapper = join(home, "observed-record.ts")
  const recordModule = resolve(import.meta.dir, "../src/codex/codex-session-record.ts")
  await writeFile(
    wrapper,
    `import { writeFileSync } from "node:fs"
import { watchRecord as realWatchRecord } from ${JSON.stringify(recordModule)}
export * from ${JSON.stringify(recordModule)}
export function watchRecord(file, started, ended, changed, intervalMs) {
  const stop = realWatchRecord(file, started, ended, (record, finished) => {
    changed(record, finished)
    if (record.session_id === ${JSON.stringify(id)}) {
      writeFileSync(${JSON.stringify(observed)}, record.session_id)
    }
  }, intervalMs)
  writeFileSync(${JSON.stringify(installed)}, file)
  return stop
}
`,
  )
  await writeFile(
    preload,
    `import { readFileSync } from "node:fs"
import { plugin } from "bun"
plugin({
  name: "observe-codex-record",
  setup(build) {
    build.onLoad({ filter: /\\/codex-server\\.ts$/ }, ({ path }) => {
      const source = readFileSync(path, "utf8")
      const specifier = 'from "./codex-session-record"'
      if (source.split(specifier).length !== 2) {
        throw new Error("the Codex server must import its session-record module once")
      }
      return {
        loader: "ts",
        contents: source.replace(specifier, ${JSON.stringify(`from ${JSON.stringify(wrapper)}`)}),
      }
    })
  },
})
`,
  )
  if (/\s/.test(preload)) throw new Error("the record observer's preload path has whitespace")
  await writeRows(rolloutOf(first), [header, TURN])
  await writeRows(rolloutOf(next), [changed(header, { id }), TURN])
  const control = agentStreamControlSubject(pod)
  const answers: TranscriptSources[] = []
  const completed = Promise.withResolvers<void>()
  void completed.promise.catch(() => undefined)
  let failed: { readonly error: unknown } | undefined
  let asked = false
  let stateOf = (): string => ""
  const run = await startReopenServer({
    args: ["--host", "codex"],
    env: (stateDirectory) => ({
      ...env,
      CODEX_ENVOY_POD_REGISTRATION_PID: String(process.pid),
      CODEX_HOME: home,
      BUN_OPTIONS: `--preload=${preload}`,
      PLUGIN_DATA: stateDirectory,
    }),
    waitForStart: (what, probe) =>
      waitFor(async () => {
        if (failed !== undefined) throw failed.error
        return probe()
      }, what),
    onRequest: async (_method, path, broker) => {
      if (path !== "/v1/interests/subscribe") return
      if (asked) return completed.promise
      asked = true
      try {
        await waitFor(
          async () => Bun.file(installed).exists(),
          "the server to install its real record watcher",
          () => "",
        )
        await waitFor(
          async () => broker.subscribed.includes(control),
          "the live view's control subject",
          () => "",
        )
        for (const phase of ["before", "after"] as const) {
          if (phase === "after") {
            await begin(next, stateOf(), env)
            await waitFor(
              async () => Bun.file(observed).size > 0,
              "the record watcher to finish taking the next thread while registration is held",
              () => "",
            )
            expect(await Bun.file(observed).text()).toBe(id)
          }
          const reply = `_INBOX.starting-${phase}`
          const request = JSON.stringify({ type: "replay", v: AGENT_STREAM_PROTOCOL })
          broker.deliver(control, request, reply)
          await waitFor(
            async () => broker.published.some(({ subject }) => subject === reply),
            `the starting thread's replay on ${reply}`,
            () => "",
          )
          const answer = broker.published.find(({ subject }) => subject === reply)
          if (answer === undefined) throw new Error(`the replay on ${reply} disappeared`)
          answers.push(JSON.parse(answer.payload).transcriptSources)
        }
        completed.resolve()
      } catch (error) {
        failed = { error }
        completed.reject(error)
        throw error
      }
    },
    prepare: async (stateDirectory) => {
      stateOf = () => stateDirectory
      await begin({ ...first, source: "resume" }, stateDirectory, env)
    },
    releases,
    sessionId: pod,
  })
  await settled("both source replays while the startup registration is held", completed.promise)
  expect(readKeptSourcesSync(rolloutOf(next))?.complete).toBe(true)
  expect(answers).toEqual([
    { kind: "incomplete", sessions: [] },
    { kind: "incomplete", sessions: [] },
  ])
  await waitFor(
    async () => {
      const reply = "_INBOX.started"
      const request = JSON.stringify({ type: "replay", v: AGENT_STREAM_PROTOCOL })
      run.broker.deliver(control, request, reply)
      const answer = run.broker.published.findLast(({ subject }) => subject === reply)
      return JSON.parse(answer?.payload ?? "{}").transcriptSources?.kind === "none"
    },
    "the statement of the new thread, once the live view follows it",
    run.state,
  )
})
