import { expect, test } from "bun:test"
import { mkdir, rm, writeFile } from "node:fs/promises"
import { dirname, join } from "node:path"
import {
  AGENT_STREAM_PROTOCOL,
  agentStreamControlSubject,
  type TranscriptSources,
  UNKNOWN_TRANSCRIPT_SOURCES,
} from "@legion/contracts"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { codexSources } from "../src/codex/codex-transcript-sources"
import { readKeptSourcesSync } from "../src/transcript-sources"
import { waitFor } from "./channel-session-harness"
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
  readonly payload: Readonly<Record<string, unknown>>
}

interface CodexRecording {
  readonly starts: readonly CodexStart[]
  readonly rollouts: Readonly<Record<string, readonly CodexRow[]>>
}

async function codexHome(version: string) {
  const { rollouts, starts } = await recording<CodexRecording>(`codex/forks-${version}.json`)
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
    const { rolloutOf, serve, starts } = await codexHome(version)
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

    await rm(keptOf(rolloutOf(second)))
    await rm(keptOf(rolloutOf(fork)))
    await rm(rolloutOf(first))
    await expectStated(await serve(second), second.session_id, {
      kind: "incomplete",
      sessions: [fork.session_id, first.session_id],
    })
  },
)

test.each<[string, number, readonly number[]]>([
  ["a new session", 0, []],
  ["a fork", 1, [0]],
  ["a thread resumed with a history of its client's own", 2, []],
])("Codex 0.154.0 starts %s as `startup`, so it cannot tell", async (_start, at, named) => {
  const { serve, starts } = await codexHome("0.154.0")
  const start = starts[at]
  if (start === undefined) throw new Error("the recording lacks a start")
  expect(start.source).toBe("startup")

  await expectStated(await serve(start), start.session_id, {
    kind: "incomplete",
    sessions: named.flatMap((parent) => starts[parent]?.session_id ?? []),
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

async function statedAtStart(
  source: string | null | undefined,
  write: (rollout: string, header: CodexRow) => Promise<unknown>,
): Promise<TranscriptSources> {
  const { home, rolloutOf, rollouts, starts } = await codexHome("0.180.0")
  const [first] = starts
  const [header] = (first && rollouts[first.rollout]) ?? []
  if (!first || !header) throw new Error("the recording lacks a start")
  const rollout = rolloutOf(first)
  await mkdir(dirname(rollout), { recursive: true })
  await write(rollout, header)
  return stated(rollout, first.session_id, () => codexSources({ home, rollout, source }))
}

test.each<[string, string | null | undefined, object, TranscriptSources]>([
  ["startup", "startup", {}, NONE],
  ["clear", "clear", {}, UNKNOWN_TRANSCRIPT_SOURCES],
  ["startup in 0.155.0", "startup", { cli_version: "0.155.0" }, NONE],
  ["startup in 0.154.0", "startup", { cli_version: "0.154.0" }, UNKNOWN_TRANSCRIPT_SOURCES],
  [
    "startup in a pre-release",
    "startup",
    { cli_version: "0.155.0-alpha.1" },
    UNKNOWN_TRANSCRIPT_SOURCES,
  ],
  ["startup in no version", "startup", { cli_version: undefined }, UNKNOWN_TRANSCRIPT_SOURCES],
  [
    "startup in a version that is no text",
    "startup",
    { cli_version: 180 },
    UNKNOWN_TRANSCRIPT_SOURCES,
  ],
  [
    "startup in a version that is a word",
    "startup",
    { cli_version: "latest" },
    UNKNOWN_TRANSCRIPT_SOURCES,
  ],
  ["startup and a parent", "startup", { forked_from_id: PARENT }, PARENT_ALONE],
  ["clear and a parent", "clear", { forked_from_id: PARENT }, PARENT_ALONE],
  [
    "startup and a parent that is no id",
    "startup",
    { forked_from_id: null },
    UNKNOWN_TRANSCRIPT_SOURCES,
  ],
  ["fork and no parent", "fork", {}, UNKNOWN_TRANSCRIPT_SOURCES],
  ["resume", "resume", {}, UNKNOWN_TRANSCRIPT_SOURCES],
  ["compact", "compact", {}, UNKNOWN_TRANSCRIPT_SOURCES],
  ["a source of a later release", "import", {}, UNKNOWN_TRANSCRIPT_SOURCES],
  ["a null source", null, {}, UNKNOWN_TRANSCRIPT_SOURCES],
  ["no source", undefined, {}, UNKNOWN_TRANSCRIPT_SOURCES],
])(
  "a Codex thread that starts with %s says that it began there only where that proves it",
  async (_start, source, change, sources) => {
    const stated = await statedAtStart(source, (rollout, header) =>
      writeRows(rollout, [{ ...header, payload: { ...header.payload, ...change } }, TURN]),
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
    return stated(rollout, session_id, () => codexSources({ home, rollout, source }))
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
  await writeRows(rolloutOf(first), [header, TURN])
  await writeRows(rolloutOf(next), [header, TURN])
  const control = agentStreamControlSubject(pod)
  const answers: TranscriptSources[] = []
  let asked = false
  let stateOf = (): string => ""
  const run = await startReopenServer({
    args: ["--host", "codex"],
    env: (stateDirectory) => ({
      ...env,
      CODEX_ENVOY_POD_REGISTRATION_PID: String(process.pid),
      CODEX_HOME: home,
      PLUGIN_DATA: stateDirectory,
    }),
    onRequest: async (_method, path, broker) => {
      if (path !== "/v1/interests/subscribe" || asked) return
      asked = true
      await begin(next, stateOf(), env)
      const taken = () => broker.subscribed.includes(control)
      await waitFor(
        async () => taken(),
        "the live view's control subject",
        () => "",
      )
      for (let ask = 0; ask < 15; ask += 1) {
        const reply = `_INBOX.starting-${ask}`
        const request = JSON.stringify({ type: "replay", v: AGENT_STREAM_PROTOCOL })
        broker.deliver(control, request, reply)
        await Bun.sleep(100)
        const [answer] = broker.published.filter(({ subject }) => subject === reply)
        if (answer !== undefined) answers.push(JSON.parse(answer.payload).transcriptSources)
      }
    },
    prepare: async (stateDirectory) => {
      stateOf = () => stateDirectory
      await begin({ ...first, source: "resume" }, stateDirectory, env)
    },
    releases,
    sessionId: pod,
  })
  expect(readKeptSourcesSync(rolloutOf(next))?.complete).toBe(true)
  expect(answers.length).toBeGreaterThan(10)
  expect(new Set(answers.map((answer) => JSON.stringify(answer)))).toEqual(
    new Set([JSON.stringify({ kind: "incomplete", sessions: [] })]),
  )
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
