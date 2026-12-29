import { expect, test } from "bun:test"
import { existsSync } from "node:fs"
import { mkdir, readFile, rm, utimes, writeFile } from "node:fs/promises"
import { dirname, join, resolve } from "node:path"
import {
  AGENT_STREAM_HISTORY_PROBE,
  AGENT_STREAM_PROTOCOL,
  agentStreamControlSubject,
  agentStreamFramesSubject,
  type TranscriptSources,
} from "@legion/contracts"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { settled } from "@legion/test-fixtures/wait"
import { claudeTranscriptSources } from "../src/claude-transcript-sources"
import { waitFor } from "./channel-session-harness"
import {
  type ReopenServer,
  ROW_TIMEOUT_MS,
  startReopenServer,
  startSessionMod,
} from "./reopen-server"
import { rowReleases } from "./row-release"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const releases = rowReleases()
const temporary = temporaryDirectories("transcript-sources")
const hooks = resolve(import.meta.dir, "..", "hooks")
const fixtures = join(import.meta.dir, "fixtures")

interface ClaudeStart {
  readonly session_id: string
  readonly source: string
  readonly argv: readonly string[]
  readonly rows: number
}

interface ClaudeRecording {
  readonly starts: readonly [ClaudeStart, ClaudeStart, ClaudeStart]
  readonly transcripts: Readonly<Record<string, readonly unknown[]>>
}

interface CodexStart {
  readonly session_id: string
  readonly source: string
  readonly rollout: string
}

interface CodexRecording {
  readonly starts: readonly CodexStart[]
  readonly rollouts: Readonly<Record<string, readonly unknown[]>>
}

async function recording<T>(file: string): Promise<T> {
  return JSON.parse(await readFile(join(fixtures, file), "utf8"))
}

async function writeRows(file: string, rows: readonly unknown[]): Promise<void> {
  await mkdir(dirname(file), { recursive: true })
  await writeFile(file, rows.map((row) => `${JSON.stringify(row)}\n`).join(""))
}

async function runHook(
  hook: readonly [string, ...string[]],
  input: object,
  env: Record<string, string>,
  argv?: readonly string[],
): Promise<void> {
  const [file, ...args] = hook
  const command = [process.execPath, join(hooks, file), ...args]
  const launched = [process.execPath, join(import.meta.dir, "hook-parent.ts"), ...(argv ?? [])]
  const run = Bun.spawn(argv === undefined ? command : launched, {
    env: {
      PATH: process.env["PATH"] ?? "",
      HOOK_COMMAND: JSON.stringify(command),
      ...NO_TRANSPILER_CACHE,
      ...env,
    },
    stderr: "pipe",
    stdin: new TextEncoder().encode(JSON.stringify(input)),
    stdout: "ignore",
  })
  const stderr = new Response(run.stderr).text()
  expect(await settled(`the exit of the ${file} hook`, run.exited)).toBe(0)
  expect(await stderr).toBe("")
}

async function expectStated(
  run: ReopenServer,
  session: string,
  sources: TranscriptSources,
): Promise<void> {
  const { broker, state } = run
  const control = agentStreamControlSubject(session)
  await waitFor(
    async () => broker.subscribed.includes(control),
    "the live view's control subject",
    state,
  )
  const frames = () =>
    broker.published
      .filter(({ subject }) => subject === agentStreamFramesSubject(session))
      .map(({ payload }) => JSON.parse(payload))
  const ask = async (request: object, reply: string) => {
    const answers = () => broker.published.filter(({ subject }) => subject === reply)
    await waitFor(
      async () => {
        broker.deliver(control, JSON.stringify({ v: AGENT_STREAM_PROTOCOL, ...request }), reply)
        return answers().length > 0
      },
      `the answer on ${reply}`,
      state,
    )
    return JSON.parse(answers()[0]?.payload ?? "null")
  }
  broker.deliver(control, JSON.stringify({ type: "watch", v: AGENT_STREAM_PROTOCOL }))
  const replay = await ask({ type: "replay" }, `_INBOX.replay-${session}`)
  const history = await ask(
    { before: AGENT_STREAM_HISTORY_PROBE, type: "history" },
    `_INBOX.history-${session}`,
  )
  await waitFor(async () => frames().length > 0, "a frame of the session's state", state)

  const registered = run.registrations.filter((body) => body["session_id"] === session)
  expect(registered.length).toBeGreaterThan(0)
  for (const body of registered) expect(body["transcript_sources"]).toEqual(sources)
  expect(replay.transcriptSources).toEqual(sources)
  expect(history.transcriptSources).toEqual(sources)
  for (const frame of frames()) expect(frame.transcriptSources).toEqual(sources)
}

interface Launch {
  readonly argv?: readonly string[]
  readonly pluginData?: string
  readonly pod?: string
}

async function claudeHome(name: string) {
  const { starts, transcripts } = await recording<ClaudeRecording>(name)
  const home = temporary()
  const config = join(home, "claude")
  const transcriptOf = (session: string) => join(config, "projects", "-work", `${session}.jsonl`)
  const env = { CLAUDE_CONFIG_DIR: config, HOME: home }

  const begin = async (
    start: ClaudeStart,
    { argv, pluginData = join(home, "data"), pod }: Launch = {},
  ): Promise<void> => {
    const transcript = transcriptOf(start.session_id)
    const rows = transcripts[start.session_id] ?? []
    if (start.rows > 0) await writeRows(transcript, rows.slice(0, start.rows))
    await runHook(
      ["session-hook.ts", "open-asks"],
      {
        cwd: home,
        hook_event_name: "SessionStart",
        session_id: start.session_id,
        source: start.source,
        transcript_path: transcript,
      },
      {
        ...env,
        CLAUDE_PLUGIN_DATA: pluginData,
        ...(pod === undefined ? {} : { ENVOY_SESSION_ID: pod }),
      },
      argv,
    )
    await writeRows(transcript, rows)
  }
  const serve = async (session: string, pod?: string): Promise<ReopenServer> => {
    const run = await startReopenServer({
      sessionId: pod ?? session,
      env: (stateDirectory) => ({
        CLAUDE_CODE_SESSION_ID: session,
        CLAUDE_CONFIG_DIR: config,
        CLAUDE_PLUGIN_DATA: stateDirectory,
        ...(pod === undefined ? {} : { ENVOY_SESSION_ID: pod }),
      }),
      releases,
    })
    const { mod } = await startSessionMod(run, session)
    releases.push(mod.stop)
    return run
  }
  return { begin, config, home, serve, starts, transcriptOf, transcripts }
}

const keptOf = (transcript: string): string => transcript.replace(/\.jsonl$/, ".envoy-sources.json")

test.each(["2.1.311", "2.1.358"])(
  "a Claude Code %s session names every session that its transcript comes from, in its registration and in each answer",
  async (version) => {
    useRowGuard(ROW_TIMEOUT_MS)
    const { begin, serve, starts } = await claudeHome(`claude/forks-${version}.json`)
    const [first, fork, branch] = starts

    await begin(first, { argv: first.argv.slice(1) })
    await expectStated(await serve(first.session_id), first.session_id, { kind: "none" })

    await begin(fork, { argv: fork.argv.slice(1) })
    const forked = await serve(fork.session_id)
    await expectStated(forked, fork.session_id, {
      kind: "sessions",
      sessions: [first.session_id],
    })

    const chain: TranscriptSources = {
      kind: "sessions",
      sessions: [fork.session_id, first.session_id],
    }
    await begin(branch, { pluginData: forked.stateDirectory })
    await waitFor(
      async () => forked.sessions.includes(branch.session_id),
      "the running server to take the session that /branch began",
      forked.state,
    )
    await expectStated(forked, branch.session_id, chain)

    await begin({ ...branch, source: "resume" }, { argv: ["--resume", branch.session_id] })
    await expectStated(await serve(branch.session_id), branch.session_id, chain)
  },
  ROW_TIMEOUT_MS,
)

test(
  "a Claude Code fork whose parent nothing names, or whose parent this plugin did not see begin, cannot tell",
  async () => {
    useRowGuard(ROW_TIMEOUT_MS)
    const { begin, serve, starts, transcriptOf } = await claudeHome("claude/forks-2.1.358.json")
    const [first, fork] = starts

    await begin(first, { argv: first.argv.slice(1) })
    await begin(fork, { argv: ["--continue", "--fork-session"] })
    await expectStated(await serve(fork.session_id), fork.session_id, {
      kind: "incomplete",
      sessions: [],
    })

    await rm(keptOf(transcriptOf(fork.session_id)))
    await rm(keptOf(transcriptOf(first.session_id)))
    await rm(transcriptOf(fork.session_id))
    await begin(fork, { argv: fork.argv.slice(1) })
    await expectStated(await serve(fork.session_id), fork.session_id, {
      kind: "incomplete",
      sessions: [first.session_id],
    })

    await rm(keptOf(transcriptOf(fork.session_id)))
    await expectStated(await serve(fork.session_id), fork.session_id, {
      kind: "incomplete",
      sessions: [],
    })
  },
  ROW_TIMEOUT_MS,
)

test.each([
  ["--resume=<id>", (id: string) => ["--fork-session", `--resume=${id}`], true],
  ["-r <id>", (id: string) => ["-r", id, "--fork-session"], true],
  ["the copy that /fork hands its background session", undefined, true],
  ["a session's title", () => ["--resume", "the first case", "--fork-session"], false],
  ["two sessions", (id: string) => ["--resume", id, "-r", id, "--fork-session"], false],
])(
  "a Claude Code fork launched with %s names its parent only where that names a session",
  async (_form, argv, named) => {
    const { begin, config, home, starts, transcripts } = await claudeHome(
      "claude/forks-2.1.311.json",
    )
    const [first, fork] = starts
    await begin(first, { argv: first.argv.slice(1) })
    const copy = join(home, "jobs", "parent-transcript.jsonl")
    await writeRows(copy, transcripts[first.session_id] ?? [])

    await begin(fork, {
      argv: argv?.(first.session_id) ?? ["--fork-session", "--resume", copy],
    })
    expect(claudeTranscriptSources(config, fork.session_id, fork.session_id)).toEqual(
      named
        ? { kind: "sessions", sessions: [first.session_id] }
        : { kind: "incomplete", sessions: [] },
    )
  },
)

test("a kept list that cannot be read is no statement that nothing is missing", async () => {
  const { begin, config, starts, transcriptOf } = await claudeHome("claude/forks-2.1.358.json")
  const [{ argv, ...first }] = starts
  await begin({ argv, ...first }, { argv: argv.slice(1) })
  const stated = () => claudeTranscriptSources(config, first.session_id, first.session_id)
  expect(stated()).toEqual({ kind: "none" })

  await writeFile(keptOf(transcriptOf(first.session_id)), '{"complete":true,"sess')
  expect(stated()).toEqual({ kind: "incomplete", sessions: [] })
})

test("the hook removes a kept list whose transcript is gone for 30 days, and no other", async () => {
  const { begin, starts, transcriptOf } = await claudeHome("claude/forks-2.1.358.json")
  const [first, fork, branch] = starts
  for (const start of [first, fork]) await begin(start, { argv: start.argv.slice(1) })
  const old = new Date(Date.now() - 31 * 24 * 60 * 60 * 1_000)
  const [gone, kept] = [first, fork].map(({ session_id }) => keptOf(transcriptOf(session_id)))
  if (gone === undefined || kept === undefined) throw new Error("the recording lacks a start")
  for (const file of [gone, kept]) await utimes(file, old, old)
  await rm(transcriptOf(first.session_id))

  await begin(branch)
  expect([gone, kept].map((file) => existsSync(file))).toEqual([false, true])
})

test(
  "a Claude Code transcript that goes on under another Envoy session names the one it was served as",
  async () => {
    useRowGuard(ROW_TIMEOUT_MS)
    const { begin, serve, starts } = await claudeHome("claude/forks-2.1.358.json")
    const [first] = starts

    await begin(first, { argv: first.argv.slice(1), pod: "pod-before" })
    await expectStated(await serve(first.session_id, "pod-before"), "pod-before", { kind: "none" })

    await begin({ ...first, source: "resume" }, { pod: "pod-after" })
    await expectStated(await serve(first.session_id, "pod-after"), "pod-after", {
      kind: "sessions",
      sessions: ["pod-before"],
    })
  },
  ROW_TIMEOUT_MS,
)

test.each(["0.171.0", "0.180.0"])(
  "a Codex %s session names every session that its transcript comes from, in its registration and in each answer",
  async (version) => {
    useRowGuard(ROW_TIMEOUT_MS)
    const { rollouts, starts } = await recording<CodexRecording>(`codex/forks-${version}.json`)
    const home = temporary()
    const rolloutOf = (name: string) => join(home, "sessions", name)
    const serve = async (start: CodexStart): Promise<ReopenServer> => {
      const rollout = rolloutOf(start.rollout)
      await writeRows(rollout, rollouts[start.rollout] ?? [])
      return startReopenServer({
        args: ["--host", "codex"],
        env: (stateDirectory) => ({ CODEX_HOME: home, PLUGIN_DATA: stateDirectory }),
        prepare: (stateDirectory) =>
          runHook(
            ["codex-hook.ts", "session-start"],
            {
              cwd: stateDirectory,
              hook_event_name: "SessionStart",
              session_id: start.session_id,
              source: start.source,
              transcript_path: rollout,
            },
            { CODEX_HOME: home, HOME: stateDirectory, PLUGIN_DATA: stateDirectory },
          ),
        releases,
        sessionId: start.session_id,
      })
    }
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

    await rm(keptOf(rolloutOf(second.rollout)))
    await rm(keptOf(rolloutOf(fork.rollout)))
    await rm(rolloutOf(first.rollout))
    await expectStated(await serve(second), second.session_id, {
      kind: "incomplete",
      sessions: [fork.session_id, first.session_id],
    })
  },
  ROW_TIMEOUT_MS,
)
