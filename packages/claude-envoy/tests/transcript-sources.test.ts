import { expect, test } from "bun:test"
import { existsSync } from "node:fs"
import { mkdir, readFile, rename, rm, utimes, writeFile } from "node:fs/promises"
import { dirname, join } from "node:path"
import { type TranscriptSources, UNKNOWN_TRANSCRIPT_SOURCES } from "@legion/contracts"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import paneArgv from "../../contracts/fixtures/launcher/claude-pane-argv.json"
import { claudeSources, claudeTranscriptSources } from "../src/claude-transcript-sources"
import {
  keepTranscriptSources,
  readKeptSourcesSync,
  statedSources,
} from "../src/transcript-sources"
import { waitFor } from "./channel-session-harness"
import { type ReopenServer, startReopenServer, startSessionMod } from "./reopen-server"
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
const temporary = temporaryDirectories("transcript-sources")

interface ClaudeStart {
  readonly session_id: string
  readonly source: string | undefined
  readonly argv: readonly string[]
  readonly rows: number
}

interface ClaudeRecording {
  readonly starts: readonly [ClaudeStart, ClaudeStart, ClaudeStart]
  readonly transcripts: Readonly<Record<string, readonly unknown[]>>
}

interface Launch {
  readonly argv?: readonly string[]
  /** The session that `legion claude-bridge` started in this pane. */
  readonly pane?: string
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
    { argv, pane, pluginData = join(home, "data"), pod }: Launch = {},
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
        ...(pane === undefined ? {} : { LEGION_CLAUDE_SESSION_ID: pane }),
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

test.each(["2.1.311", "2.1.358"])(
  "a Claude Code %s session names every session that its transcript comes from, in its registration and in each answer",
  async (version) => {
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
)

test("the session that a Legion pane started is known, and one that its agent starts there is not", async () => {
  const { begin, starts, transcriptOf } = await claudeHome("claude/forks-2.1.358.json")
  const [first, other] = starts
  const statedOf = (session: string) =>
    statedSources(readKeptSourcesSync(transcriptOf(session)), session)
  const own = { argv: paneArgv.slice(1), pane: first.session_id }

  await begin(first, own)
  expect(statedOf(first.session_id)).toEqual(NONE)

  await begin({ ...other, rows: 0, source: "startup" }, own)
  expect(statedOf(other.session_id)).toEqual(UNKNOWN_TRANSCRIPT_SOURCES)
})

test("a Claude Code fork whose parent nothing names, or whose parent this plugin did not see begin, cannot tell", async () => {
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
})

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
    expect(claudeTranscriptSources(config)(fork.session_id, fork.session_id)).toEqual(
      named
        ? { kind: "sessions", sessions: [first.session_id] }
        : { kind: "incomplete", sessions: [] },
    )
  },
)

test.each<[string, string | undefined, readonly string[], number, TranscriptSources]>([
  ["no option", "startup", [], 0, NONE],
  ["options that open no conversation", "startup", ["-p", "--model", "opus", "Go on"], 0, NONE],
  ["an option that nobody knows", "startup", ["--carry-over"], 0, UNKNOWN_TRANSCRIPT_SOURCES],
  ["--resume", "startup", ["--resume", "a title"], 0, UNKNOWN_TRANSCRIPT_SOURCES],
  [
    "messages of its client",
    "startup",
    ["--input-format", "stream-json"],
    0,
    UNKNOWN_TRANSCRIPT_SOURCES,
  ],
  ["rows that stand there already", "startup", [], 1, UNKNOWN_TRANSCRIPT_SOURCES],
  ["the source `resume`", "resume", [], 0, UNKNOWN_TRANSCRIPT_SOURCES],
  ["the source `clear`", "clear", [], 0, UNKNOWN_TRANSCRIPT_SOURCES],
  ["a source of a later release", "import", [], 0, UNKNOWN_TRANSCRIPT_SOURCES],
  ["no source", undefined, [], 0, UNKNOWN_TRANSCRIPT_SOURCES],
])(
  "a Claude Code session that starts with %s says that it began there only where that proves it",
  async (_start, source, argv, rows, sources) => {
    const { config, starts, transcriptOf, transcripts } = await claudeHome(
      "claude/forks-2.1.358.json",
    )
    const [{ session_id: session }] = starts
    const transcript = transcriptOf(session)
    if (rows > 0) await writeRows(transcript, (transcripts[session] ?? []).slice(0, rows))
    const start = {
      configDir: config,
      launch: () => ({ argv: ["claude", ...argv] }),
      inPane: false,
      previous: async () => undefined,
      source,
      transcript,
    }
    expect(await stated(transcript, session, () => claudeSources(start))).toEqual(sources)
  },
)

test("where only `ps` shows the arguments, a new Claude Code session is known and a fork is not", async () => {
  const { config, starts, transcriptOf } = await claudeHome("claude/forks-2.1.358.json")
  const [first, fork] = starts
  const shown = (source: string, line: string) =>
    claudeSources({
      configDir: config,
      launch: () => ({ line }),
      inPane: false,
      previous: async () => undefined,
      source,
      transcript: transcriptOf(fork.session_id),
    })
  await keepTranscriptSources({
    session: first.session_id,
    sources: async () => ({ complete: true, sessions: [] }),
    transcript: transcriptOf(first.session_id),
  })
  await writeRows(transcriptOf(first.session_id), [{ uuid: "1", sessionId: first.session_id }])

  expect(await shown("startup", "claude --model opus Go on")).toEqual({
    complete: true,
    sessions: [],
  })
  expect(await shown("fork", `claude --resume ${first.session_id} --fork-session`)).toEqual({
    complete: false,
    sessions: [],
  })
})

test("a copy that /branch made names its session only where each of its rows does", async () => {
  const { begin, starts, transcriptOf, transcripts } = await claudeHome("claude/forks-2.1.358.json")
  const [first, fork, branch] = starts
  await begin(first, { argv: first.argv.slice(1) })
  await begin(fork, { argv: fork.argv.slice(1) })
  const rows = transcripts[branch.session_id] ?? []
  const transcript = transcriptOf(branch.session_id)
  const copied = async (copy: readonly unknown[]) => {
    await rm(keptOf(transcript), { force: true })
    await writeRows(transcript, copy)
    await begin({ ...branch, rows: 0 })
    return statedSources(readKeptSourcesSync(transcript), branch.session_id)
  }
  const stamped = rows.slice(0, branch.rows)
  expect(await copied(stamped)).toEqual({
    kind: "sessions",
    sessions: [fork.session_id, first.session_id],
  })
  const own = { uuid: "own", sessionId: fork.session_id }
  for (const mixed of [
    [own, ...stamped],
    [...stamped, own],
  ]) {
    expect(await copied(mixed)).toEqual({
      kind: "incomplete",
      sessions: [fork.session_id, first.session_id],
    })
  }
})

test("a session after /clear names the one that the process served before it, as far as that one was proven", async () => {
  const { begin, home, starts, transcriptOf } = await claudeHome("claude/forks-2.1.358.json")
  const [first, second, third] = starts
  const cleared = async (start: ClaudeStart) => {
    await rm(keptOf(transcriptOf(start.session_id)), { force: true })
    await begin({ ...start, rows: 0, source: "clear" })
    return statedSources(readKeptSourcesSync(transcriptOf(start.session_id)), start.session_id)
  }
  expect(await cleared(second)).toEqual(UNKNOWN_TRANSCRIPT_SOURCES)

  await begin(first, { argv: first.argv.slice(1) })
  await begin({ ...first, source: "resume" })
  expect(await cleared(second)).toEqual({ kind: "sessions", sessions: [first.session_id] })
  expect(await cleared(third)).toEqual({
    kind: "sessions",
    sessions: [second.session_id, first.session_id],
  })

  const handoff = join(home, "data", "sessions", String(process.pid), "session-id")
  const before = new Date(Date.now() - 24 * 60 * 60 * 1_000)
  await utimes(handoff, before, before)
  expect((await cleared(second)).kind).toBe("incomplete")

  await rm(keptOf(transcriptOf(first.session_id)))
  await begin({ ...first, source: "resume" })
  expect(await cleared(second)).toEqual({ kind: "incomplete", sessions: [first.session_id] })
})

test("a transcript that moved to another folder is read beside its new place, and a copy of it nowhere", async () => {
  const { begin, config, starts, transcriptOf } = await claudeHome("claude/forks-2.1.358.json")
  const [first] = starts
  await begin(first, { argv: first.argv.slice(1) })
  const there = transcriptOf(first.session_id)
  const moved = join(config, "projects", "-moved", `${first.session_id}.jsonl`)
  const served = claudeTranscriptSources(config)
  expect(served(first.session_id, first.session_id)).toEqual(NONE)

  await mkdir(dirname(moved), { recursive: true })
  await rename(there, moved)
  expect(served(first.session_id, first.session_id)).toEqual(UNKNOWN_TRANSCRIPT_SOURCES)
  await writeFile(there, await readFile(moved, "utf8"))
  expect(claudeTranscriptSources(config)(first.session_id, first.session_id)).toEqual(
    UNKNOWN_TRANSCRIPT_SOURCES,
  )
})

test("a fork cannot tell where its parent's transcript stands in two folders", async () => {
  const { begin, config, starts, transcriptOf } = await claudeHome("claude/forks-2.1.358.json")
  const [first, fork] = starts
  await begin(first, { argv: first.argv.slice(1) })
  const copy = join(config, "projects", "-copy", `${first.session_id}.jsonl`)
  await mkdir(dirname(copy), { recursive: true })
  await writeFile(copy, await readFile(transcriptOf(first.session_id), "utf8"))
  await begin(fork, { argv: fork.argv.slice(1) })
  expect(
    statedSources(readKeptSourcesSync(transcriptOf(fork.session_id)), fork.session_id),
  ).toEqual({ kind: "incomplete", sessions: [first.session_id] })
})

test("two hooks on one transcript at one moment both keep their session", async () => {
  const transcript = join(temporary(), "one.jsonl")
  const keep = (session: string) =>
    keepTranscriptSources({
      session,
      sources: async () => ({ complete: true, sessions: [] }),
      transcript,
    })
  await keep("pod-0")
  for (let round = 1; round <= 50; round += 1) {
    await Promise.all([keep(`pod-a${round}`), keep(`pod-b${round}`)])
    const kept = readKeptSourcesSync(transcript)
    expect(kept?.complete).toBe(true)
    expect(kept?.sessions).toHaveLength(2 * round + 1)
  }
})

test("a list that was not whole once stays so, whatever a later start proves", async () => {
  const transcript = join(temporary(), "one.jsonl")
  const start = (session: string, complete: boolean) =>
    stated(transcript, session, async () => ({ complete, sessions: [] }))
  expect(await start("before", false)).toEqual(UNKNOWN_TRANSCRIPT_SOURCES)
  expect(await start("after", true)).toEqual({ kind: "incomplete", sessions: ["before"] })
})

test("a list whose last line was cut off names what it holds, and is not whole", async () => {
  const transcript = join(temporary(), "one.jsonl")
  for (const session of ["before", "after"]) {
    await keepTranscriptSources({
      session,
      sources: async () => ({ complete: true, sessions: [] }),
      transcript,
    })
  }
  const text = await readFile(keptOf(transcript), "utf8")
  await writeFile(keptOf(transcript), text.slice(0, -5))
  expect(statedSources(readKeptSourcesSync(transcript), "after")).toEqual({
    kind: "incomplete",
    sessions: ["before"],
  })
})

test("a kept list that cannot be read is no statement that nothing is missing", async () => {
  const { begin, config, starts, transcriptOf } = await claudeHome("claude/forks-2.1.358.json")
  const [{ argv, ...first }] = starts
  await begin({ argv, ...first }, { argv: argv.slice(1) })
  const stated = () => claudeTranscriptSources(config)(first.session_id, first.session_id)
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

test("a Claude Code transcript that goes on under another Envoy session names the one it was served as", async () => {
  const { begin, serve, starts } = await claudeHome("claude/forks-2.1.358.json")
  const [first] = starts

  await begin(first, { argv: first.argv.slice(1), pod: "pod-before" })
  await expectStated(await serve(first.session_id, "pod-before"), "pod-before", { kind: "none" })

  await begin({ ...first, source: "resume" }, { pod: "pod-after" })
  await expectStated(await serve(first.session_id, "pod-after"), "pod-after", {
    kind: "sessions",
    sessions: ["pod-before"],
  })
})
