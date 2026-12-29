import { expect, spyOn, test } from "bun:test"
import { existsSync } from "node:fs"
import * as fs from "node:fs/promises"
import { mkdir, readFile, rename, rm, stat, utimes, writeFile } from "node:fs/promises"
import { dirname, join, resolve } from "node:path"
import { type TranscriptSources, UNKNOWN_TRANSCRIPT_SOURCES } from "@legion/contracts"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { settled } from "@legion/test-fixtures/wait"
import pane from "../../contracts/fixtures/claude-pane/argv.json"
import { claudeSources, claudeTranscriptSources } from "../src/claude-transcript-sources"
import {
  readSessionHandoff,
  type ServedBefore,
  sessionHandoffFile,
  writeSessionHandoff,
} from "../src/session-identity"
import {
  keepTranscriptSources,
  readKeptSourcesSync,
  reportUnkeptSources,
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
const SESSION_HOOK = resolve(import.meta.dir, "..", "hooks", "session-hook.ts")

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
  readonly bridged?: string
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
    { argv, bridged, pluginData = join(home, "data"), pod }: Launch = {},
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
        ...(bridged === undefined ? {} : { LEGION_CLAUDE_BRIDGE_SESSION: bridged }),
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

test("the session that Legion's bridge started is known, and one that its agent starts there is not", async () => {
  const { begin, starts, transcriptOf } = await claudeHome("claude/forks-2.1.358.json")
  const [first, other] = starts
  const statedOf = (session: string) =>
    statedSources(readKeptSourcesSync(transcriptOf(session)), session)
  const own = { argv: pane.fresh.slice(1), bridged: first.session_id }

  await begin(first, own)
  expect(statedOf(first.session_id)).toEqual(NONE)

  await begin({ ...first, source: "resume" }, { ...own, argv: pane.resumed.slice(1) })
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

const OTHER = "0c5b1d0e-52a5-4d7c-9d0a-7f0c2f4f5a11"
const NEW = "5a1f0d0c-93a4-4f0e-8a55-2d1f0b7c6e22"
const NAMED: TranscriptSources = { kind: "sessions", sessions: [OTHER] }
const NAMED_AT_LEAST: TranscriptSources = { kind: "incomplete", sessions: [OTHER] }

const OWN_ROW = { uuid: "own", sessionId: NEW }
const BRANCHED_ROW = { uuid: "branched", sessionId: NEW, forkedFrom: { sessionId: OTHER } }
const CLOUD_ROW = { uuid: "cloud", sessionId: NEW, remoteSourced: true }

const HOOKS = "code.claude.com/docs/en/hooks.md, SessionStart"
const SHIPPED = "the text of the shipped program"

interface ClaudePlace {
  readonly place: string
  readonly read: string
  readonly hook?: false
  readonly source?: string
  readonly options?: readonly string[]
  readonly served?: string
  readonly rows?: readonly object[]
  readonly rowsOfTheOther?: readonly object[]
  readonly rowsAfterTheHook?: readonly object[]
  readonly later?: true
  readonly says: TranscriptSources
}

const CLAUDE_PLACES: readonly ClaudePlace[] = [
  { place: "claude", read: `2.1.311, 2.1.358: ${HOOKS}`, source: "startup", says: NONE },
  {
    place: "claude with options that open no conversation, and a first prompt",
    read: "2.1.311, 2.1.358: --help",
    source: "startup",
    options: ["-p", "--model", "opus", "Go on"],
    says: NONE,
  },
  {
    place: "--session-id with an id that another process served before",
    read: "2.1.311, 2.1.358: recorded",
    source: "startup",
    options: ["--session-id", NEW],
    served: NEW,
    says: NONE,
  },
  {
    place: "an option that nobody has judged, such as those of an agent team's panes",
    read: "2.1.358: code.claude.com/docs/en/agent-teams.md",
    source: "startup",
    options: ["--carry-over"],
    says: UNKNOWN_TRANSCRIPT_SOURCES,
  },
  {
    place: "--teleport and --from-pr",
    read: "2.1.358: code.claude.com/docs/en/cli-reference.md",
    source: "startup",
    options: ["--teleport"],
    says: UNKNOWN_TRANSCRIPT_SOURCES,
  },
  {
    place: "--continue where no conversation is found",
    read: `2.1.311: ${SHIPPED}, print mode`,
    source: "startup",
    options: ["--continue"],
    says: UNKNOWN_TRANSCRIPT_SOURCES,
  },
  {
    place: "the Agent SDK, VS Code, Claude Desktop, Remote Control and a cloud session",
    read: "2.1.358: code.claude.com/docs/en/cli-reference.md, --input-format",
    source: "startup",
    options: ["-p", "--input-format", "stream-json"],
    says: UNKNOWN_TRANSCRIPT_SOURCES,
  },
  {
    place: "a start over rows that stand there already",
    read: "no release does this",
    source: "startup",
    rows: [OWN_ROW],
    says: UNKNOWN_TRANSCRIPT_SOURCES,
  },
  {
    place: "a session that a running process opens as a new one",
    read: "no release is known to do this",
    source: "startup",
    served: OTHER,
    says: UNKNOWN_TRANSCRIPT_SOURCES,
  },
  {
    place: "--resume, --continue, the session picker and /resume of a session not seen before",
    read: `2.1.311, 2.1.358: ${HOOKS}`,
    source: "resume",
    options: ["--resume", NEW],
    rows: [OWN_ROW],
    says: UNKNOWN_TRANSCRIPT_SOURCES,
  },
  {
    place: "a copy that VS Code or the Agent SDK makes without a hook, as it is resumed",
    read: "2.1.358: code.claude.com/docs/en/checkpointing.md, and forkSession in sdk.d.ts 0.3.358",
    source: "resume",
    rows: [BRANCHED_ROW],
    says: NAMED_AT_LEAST,
  },
  {
    place: "--resume <id> --fork-session",
    read: `2.1.311, 2.1.358: ${HOOKS}, recorded`,
    source: "fork",
    options: ["--resume", OTHER, "--fork-session"],
    says: NAMED,
  },
  {
    place: "--continue --fork-session, the picker with --fork-session, and --resume with --bg",
    read: `2.1.311, 2.1.358: ${HOOKS}, and agent-view.md`,
    source: "fork",
    options: ["--continue", "--fork-session"],
    says: UNKNOWN_TRANSCRIPT_SOURCES,
  },
  {
    place: "/fork, /background and the left arrow, whose background process names no session",
    read: "2.1.358: agent-view.md, recorded",
    source: "fork",
    says: UNKNOWN_TRANSCRIPT_SOURCES,
  },
  {
    place: "/branch",
    read: `2.1.311, 2.1.358: ${HOOKS}, recorded`,
    source: "fork",
    served: OTHER,
    rows: [BRANCHED_ROW],
    says: NAMED,
  },
  {
    place: "a fork inside a running process that has written no row, whatever its launch names",
    read: "2.1.358: session.load in mods/types/claude-code.d.ts, for /btw and a mod",
    source: "fork",
    options: ["--resume", NEW, "--fork-session"],
    served: OTHER,
    says: NAMED_AT_LEAST,
  },
  {
    place: "/clear, /new, /reset, and a new conversation from the resume dialog",
    read: `2.1.311: ${SHIPPED}, 2.1.358: ${HOOKS}`,
    source: "clear",
    served: OTHER,
    says: NAMED,
  },
  {
    place: "a plan accepted with a cleared context",
    read: `2.1.336: ${SHIPPED}, clearConversation`,
    source: "clear",
    served: OTHER,
    rowsAfterTheHook: [{ ...OWN_ROW, message: { content: "Implement the following plan" } }],
    says: NAMED,
  },
  {
    place: "a cleared session whose transcript has rows already",
    read: "no release does this",
    source: "clear",
    served: OTHER,
    rows: [OWN_ROW],
    says: NAMED_AT_LEAST,
  },
  {
    place: "/clear in a process whose session before it nothing names",
    read: "every release, after a hook that did not run",
    source: "clear",
    says: UNKNOWN_TRANSCRIPT_SOURCES,
  },
  {
    place: "/teleport over a conversation, which clears it first",
    read: `2.1.329, 2.1.336: ${SHIPPED}, teleport_pull_new_session`,
    source: "clear",
    served: OTHER,
    rowsAfterTheHook: [CLOUD_ROW],
    says: NAMED_AT_LEAST,
  },
  {
    place: "/teleport in a session without a message, which runs no hook",
    read: `2.1.311, 2.1.336: ${SHIPPED}, teleport_resume_history`,
    source: "startup",
    rowsAfterTheHook: [CLOUD_ROW],
    says: UNKNOWN_TRANSCRIPT_SOURCES,
  },
  {
    place: "/teleport over an open conversation, which runs no hook",
    read: `2.1.311: ${SHIPPED}, teleport_resume_history`,
    source: "startup",
    rowsAfterTheHook: [OWN_ROW, CLOUD_ROW],
    says: UNKNOWN_TRANSCRIPT_SOURCES,
  },
  {
    place: "--fork-session of a session that /teleport filled",
    read: `2.1.311, 2.1.336: ${SHIPPED}, remoteSourced`,
    source: "fork",
    options: ["--resume", OTHER, "--fork-session"],
    rowsOfTheOther: [CLOUD_ROW],
    says: NAMED_AT_LEAST,
  },
  {
    place: "/clear after /teleport",
    read: `2.1.311, 2.1.336: ${SHIPPED}, remoteSourced`,
    source: "clear",
    served: OTHER,
    rowsOfTheOther: [CLOUD_ROW],
    says: NAMED_AT_LEAST,
  },
  {
    place: "--resume, --continue, /resume, and /rewind past a /clear, of a whole session",
    read: `2.1.311: ${SHIPPED}, 2.1.358: ${HOOKS}`,
    source: "resume",
    options: ["--continue"],
    later: true,
    says: NONE,
  },
  {
    place: "a compaction",
    read: `2.1.311, 2.1.358: ${HOOKS}`,
    source: "compact",
    options: ["--resume", OTHER, "--fork-session"],
    later: true,
    says: NONE,
  },
  {
    place: "--resume <file.jsonl>, which goes on under the id that the file's rows name",
    read: "2.1.311, 2.1.358: recorded",
    source: "resume",
    options: ["--resume", "/work/copy.jsonl"],
    later: true,
    says: UNKNOWN_TRANSCRIPT_SOURCES,
  },
  {
    place: "a start of a later release",
    read: "0.3.358: SessionStartHookInput in sdk.d.ts has no other source",
    source: "import",
    later: true,
    says: UNKNOWN_TRANSCRIPT_SOURCES,
  },
  {
    place: "no source",
    read: "0.3.358: SessionStartHookInput in sdk.d.ts has no other source",
    says: UNKNOWN_TRANSCRIPT_SOURCES,
  },
  {
    place: "a subagent and an in-process teammate, for which no hook of this kind runs",
    read: "2.1.358: hooks.md, SubagentStart, and agent-teams.md",
    hook: false,
    says: UNKNOWN_TRANSCRIPT_SOURCES,
  },
  {
    place: "a message of another session, of Envoy or of a mod, which is written anew",
    read: "2.1.358: code.claude.com/docs/en/cross-session-messaging.md",
    source: "startup",
    rowsAfterTheHook: [{ ...OWN_ROW, message: { content: "words for you" } }],
    says: NONE,
  },
]

const servedAs = (id: string | undefined): ServedBefore =>
  id === undefined ? { kind: "nothing" } : { id, kind: "session" }

async function claudePlace(place: ClaudePlace): Promise<TranscriptSources> {
  const configDir = join(temporary(), "claude")
  const transcriptOf = (session: string) => join(configDir, "projects", "-work", `${session}.jsonl`)
  const transcript = transcriptOf(NEW)
  const start = async (session: string, source: string | undefined, launch = claude()) => {
    const at = transcriptOf(session)
    await stated(at, session, (kept) =>
      claudeSources({
        claudeSession: session,
        configDir,
        inPane: false,
        kept,
        launch: () => launch,
        previous: servedAs(session === NEW ? place.served : undefined),
        readUntil: Number.POSITIVE_INFINITY,
        source,
        transcript: at,
      }),
    )
  }
  const server = claudeTranscriptSources(configDir)
  await start(OTHER, "startup")
  await writeRows(transcriptOf(OTHER), [
    { uuid: "other", sessionId: OTHER },
    ...(place.rowsOfTheOther ?? []),
  ])
  if (place.later) await start(NEW, "startup")
  const rows = place.later ? [OWN_ROW] : (place.rows ?? [])
  if (rows.length > 0) await writeRows(transcript, rows)
  if (place.hook !== false) await start(NEW, place.source, claude(...(place.options ?? [])))
  server(NEW, NEW)
  await writeRows(transcript, [...rows, ...(place.rowsAfterTheHook ?? [])])
  return server(NEW, NEW)
}

const claude = (...options: readonly string[]) => ({ argv: ["claude", ...options] })

test.each(CLAUDE_PLACES)(
  "Claude Code, $place: the session says where its words come from as far as that is proven ($read)",
  async (place) => {
    expect(await claudePlace(place)).toEqual(place.says)
  },
)

test("where only `ps` shows the arguments, a new Claude Code session is known and a fork is not", async () => {
  const { config, starts, transcriptOf } = await claudeHome("claude/forks-2.1.358.json")
  const [first, fork] = starts
  const shown = (source: string, line: string) =>
    claudeSources({
      claudeSession: fork.session_id,
      configDir: config,
      kept: undefined,
      launch: () => ({ line }),
      inPane: false,
      previous: { kind: "nothing" },
      readUntil: Number.POSITIVE_INFINITY,
      source,
      transcript: transcriptOf(fork.session_id),
    })
  await stated(transcriptOf(first.session_id), first.session_id, async () => ({
    complete: true,
    sessions: [],
  }))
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
    await rm(transcriptOf(start.session_id), { force: true })
    await rm(keptOf(transcriptOf(start.session_id)), { force: true })
    await begin({ ...start, rows: 0, source: "clear" })
    return statedSources(readKeptSourcesSync(transcriptOf(start.session_id)), start.session_id)
  }
  expect(await cleared(second)).toEqual(UNKNOWN_TRANSCRIPT_SOURCES)

  const handoff = sessionHandoffFile(join(home, "data"), process.pid)
  await begin(first, { argv: first.argv.slice(1) })
  await writeSessionHandoff(handoff, first.session_id)
  expect(await cleared(second)).toEqual({ kind: "sessions", sessions: [first.session_id] })
  expect(await cleared(third)).toEqual({
    kind: "sessions",
    sessions: [second.session_id, first.session_id],
  })

  const before = new Date(Date.now() - 24 * 60 * 60 * 1_000)
  await utimes(handoff, before, before)
  expect((await cleared(second)).kind).toBe("incomplete")

  await rm(keptOf(transcriptOf(first.session_id)))
  await begin({ ...first, source: "resume" }, { argv: ["--resume", first.session_id] })
  await writeSessionHandoff(handoff, first.session_id)
  expect(await cleared(second)).toEqual({ kind: "incomplete", sessions: [first.session_id] })
})

test("a session after /clear names the one that a hook was reading as it was cut off", async () => {
  const { begin, config, home, starts, transcriptOf } = await claudeHome(
    "claude/forks-2.1.358.json",
  )
  const [first, second, third] = starts
  const pluginData = join(home, "data")
  await begin(first)
  const transcript = transcriptOf(second.session_id)
  await rm(transcript, { force: true })
  expect(Bun.spawnSync(["mkfifo", transcript]).exitCode).toBe(0)
  const hook = Bun.spawn([process.execPath, SESSION_HOOK, "open-asks"], {
    env: { ...process.env, CLAUDE_CONFIG_DIR: config, CLAUDE_PLUGIN_DATA: pluginData, HOME: home },
    stderr: "ignore",
    stdin: new TextEncoder().encode(
      JSON.stringify({
        cwd: home,
        session_id: second.session_id,
        source: "resume",
        transcript_path: transcript,
      }),
    ),
    stdout: "ignore",
  })
  releases.push(async () => {
    hook.kill("SIGKILL")
    await hook.exited
  })
  await waitFor(
    async () =>
      (await readSessionHandoff(sessionHandoffFile(pluginData, process.pid))) === second.session_id,
    "the hook to name the session that it starts to read",
    () => "",
  )
  hook.kill("SIGKILL")
  await hook.exited
  await rm(transcript)

  await rm(transcriptOf(third.session_id), { force: true })
  await begin({ ...third, rows: 0, source: "clear" })
  expect(claudeTranscriptSources(config)(third.session_id, third.session_id)).toEqual({
    kind: "incomplete",
    sessions: [second.session_id],
  })
})

test("the hook touches the handoff once the list stands, so that the server registers again", async () => {
  const { begin, home, starts, transcriptOf } = await claudeHome("claude/forks-2.1.358.json")
  const [first] = starts
  await begin(first)
  const list = await stat(keptOf(transcriptOf(first.session_id)))
  const handoff = await stat(sessionHandoffFile(join(home, "data"), process.pid))
  expect(handoff.mtimeMs).toBeGreaterThanOrEqual(Math.floor(list.mtimeMs))
})

test("a start that begins a transcript is judged anew, whatever list an earlier start with its id left", async () => {
  const { begin, config, starts, transcriptOf } = await claudeHome("claude/forks-2.1.358.json")
  const [first, fork] = starts
  const id = fork.session_id
  const says = () => claudeTranscriptSources(config)(id, id)
  await begin(first, { argv: first.argv.slice(1) })
  await begin({ ...first, session_id: id }, { argv: ["--session-id", id] })
  await rm(transcriptOf(id))
  expect(says()).toEqual(NONE)

  await begin(fork, { argv: [...fork.argv.slice(1), "--session-id", id] })
  expect(says()).toEqual({ kind: "sessions", sessions: [first.session_id] })
})

test("the server searches for a list until the transcript stands beside it, and not after that", async () => {
  const configDir = temporary()
  const [one, two, three] = ["-one", "-two", "-three"].map((project) =>
    join(configDir, "projects", project, `${NEW}.jsonl`),
  )
  if (one === undefined || two === undefined || three === undefined) throw new Error("no place")
  const keep = (transcript: string, complete: boolean, sessions: readonly string[]) =>
    stated(transcript, NEW, async () => ({ complete, sessions }))
  await keep(one, true, [])
  const server = claudeTranscriptSources(configDir)
  expect(server(NEW, NEW)).toEqual(NONE)

  await keep(two, false, [OTHER])
  expect(server(NEW, NEW)).toEqual(UNKNOWN_TRANSCRIPT_SOURCES)
  await writeRows(two, [OWN_ROW])
  expect(server(NEW, NEW)).toEqual(NAMED_AT_LEAST)
  await writeRows(three, [OWN_ROW])
  expect(server(NEW, NEW)).toEqual(NAMED_AT_LEAST)
  expect(claudeTranscriptSources(configDir)(NEW, NEW)).toEqual(UNKNOWN_TRANSCRIPT_SOURCES)
})

test("a row of a cloud session counts in a file that took the transcript's place, and after the transcript is lost", async () => {
  const configDir = temporary()
  const transcript = join(configDir, "projects", "-work", `${NEW}.jsonl`)
  await stated(transcript, NEW, async () => ({ complete: true, sessions: [] }))
  await writeRows(transcript, Array(10).fill(OWN_ROW))
  const server = claudeTranscriptSources(configDir)
  expect(server(NEW, NEW)).toEqual(NONE)

  await writeRows(`${transcript}.new`, [CLOUD_ROW, ...Array(10).fill(OWN_ROW)])
  await rename(`${transcript}.new`, transcript)
  expect(server(NEW, NEW)).toEqual(UNKNOWN_TRANSCRIPT_SOURCES)
  await rm(transcript)
  expect(server(NEW, NEW)).toEqual(UNKNOWN_TRANSCRIPT_SOURCES)
  await writeRows(transcript, [OWN_ROW])
  expect(server(NEW, NEW)).toEqual(UNKNOWN_TRANSCRIPT_SOURCES)
})

test("the server finds a row of a cloud session wherever its reads of the transcript end", async () => {
  const configDir = temporary()
  const transcript = join(configDir, "projects", "-work", `${NEW}.jsonl`)
  await stated(transcript, NEW, async () => ({ complete: true, sessions: [] }))
  const mark = '"remoteSourced":true'
  const chunk = 1024 * 1024
  const row = (before: number) =>
    `{"uuid":"${"x".repeat(before - '{"uuid":"",'.length)}",${mark}}\n`
  for (const cut of [1, mark.length - 1, mark.length]) {
    const text = row(4_096)
    await writeFile(transcript, text.slice(0, 4_096 + cut))
    const server = claudeTranscriptSources(configDir)
    server(NEW, NEW)
    await writeFile(transcript, text)
    expect(server(NEW, NEW)).toEqual(UNKNOWN_TRANSCRIPT_SOURCES)

    await writeFile(transcript, row(chunk - cut))
    expect(claudeTranscriptSources(configDir)(NEW, NEW)).toEqual(UNKNOWN_TRANSCRIPT_SOURCES)
  }
  await writeFile(transcript, `${JSON.stringify({ ...OWN_ROW, message: { content: mark } })}\n`)
  expect(claudeTranscriptSources(configDir)(NEW, NEW)).toEqual(NONE)
})

test.each<[string, string, ServedBefore, readonly string[], readonly object[], readonly string[]]>([
  ["the copy that /branch wrote", "fork", { kind: "nothing" }, [], [BRANCHED_ROW], []],
  ["the session before a /clear", "clear", { id: OTHER, kind: "session" }, [], [], [OTHER]],
  [
    "the session that a fork copies",
    "fork",
    { kind: "nothing" },
    ["--resume", OTHER, "--fork-session"],
    [],
    [OTHER],
  ],
])(
  "a start proves nothing once the hook's time to read %s is over",
  async (_transcript, source, previous, options, rows, named) => {
    const configDir = temporary()
    const transcriptOf = (id: string) => join(configDir, "projects", "-work", `${id}.jsonl`)
    await stated(transcriptOf(OTHER), OTHER, async () => ({
      complete: true,
      sessions: [],
    }))
    await writeRows(transcriptOf(OTHER), [{ uuid: "other", sessionId: OTHER }])
    if (rows.length > 0) await writeRows(transcriptOf(NEW), rows)
    const judged = (readUntil: number) =>
      claudeSources({
        claudeSession: NEW,
        configDir,
        inPane: false,
        kept: undefined,
        launch: () => claude(...options),
        previous,
        readUntil,
        source,
        transcript: transcriptOf(NEW),
      })
    expect(await judged(Number.POSITIVE_INFINITY)).toEqual({ complete: true, sessions: [OTHER] })
    expect(await judged(performance.now())).toEqual({ complete: false, sessions: named })
  },
)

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

test.each<[string, readonly string[], boolean]>([
  ["--resume", ["--resume", "ID"], true],
  ["--continue", ["-c", "--model", "opus"], true],
  [
    "the arguments of its fork, as a compaction shows them",
    ["-r", "OTHER", "--fork-session"],
    true,
  ],
  ["no option, as /resume shows it", [], true],
  ["messages of its client", ["-p", "--resume", "ID", "--input-format", "stream-json"], false],
  ["an option that nobody knows", ["--resume", "ID", "--new-thing"], false],
])(
  "a whole list stays whole at a later start with %s only where that can bring nothing",
  async (_form, words, whole) => {
    const { begin, starts, transcriptOf } = await claudeHome("claude/forks-2.1.358.json")
    const [first, other] = starts
    const argv = words.map((word) =>
      word === "ID" ? first.session_id : word === "OTHER" ? other.session_id : word,
    )
    const statedAs = (session: string) =>
      statedSources(readKeptSourcesSync(transcriptOf(first.session_id)), session)
    const later = { ...first, source: "resume" }

    await begin(first, { argv: first.argv.slice(1) })
    expect(statedAs(first.session_id)).toEqual(NONE)
    await begin(later, { argv })
    expect(statedAs(first.session_id)).toEqual(whole ? NONE : UNKNOWN_TRANSCRIPT_SOURCES)
    await begin(later, { argv: ["--resume", first.session_id], pod: "pod-after" })
    expect(statedAs("pod-after")).toEqual({
      kind: whole ? "sessions" : "incomplete",
      sessions: [first.session_id],
    })
  },
)

test("two hooks on one transcript at one moment both keep their session", async () => {
  const transcript = join(temporary(), "one.jsonl")
  const keep = (session: string) =>
    stated(transcript, session, async () => ({ complete: true, sessions: [] }))
  await keep("pod-0")
  for (let round = 1; round <= 50; round += 1) {
    await Promise.all([keep(`pod-a${round}`), keep(`pod-b${round}`)])
    const kept = readKeptSourcesSync(transcript)
    expect(kept?.complete).toBe(true)
    expect(kept?.sessions).toHaveLength(2 * round + 1)
  }
})

test.each(["complete", "incomplete"] as const)(
  "a start waits for its %s source entry to reach datasync before transcript words can be written",
  async (kind) => {
    const transcript = join(temporary(), "one.jsonl")
    const entry = keptOf(transcript)
    const syncing = Promise.withResolvers<void>()
    const release = Promise.withResolvers<void>()
    const synced = Promise.withResolvers<void>()
    let durable = false
    let closedBeforeSync = false
    const realOpen = fs.open
    const opens = spyOn(fs, "open").mockImplementation(async (...args) => {
      const handle = await realOpen(...args)
      if (args[0] !== entry) return handle
      const datasync = handle.datasync.bind(handle)
      const close = handle.close.bind(handle)
      handle.datasync = async () => {
        syncing.resolve()
        await release.promise
        await datasync()
        durable = true
        synced.resolve()
      }
      handle.close = async () => {
        closedBeforeSync ||= !durable
        await close()
      }
      return handle
    })
    const failure = new Error("the parent cannot be read")
    const started = reportUnkeptSources(() =>
      keepTranscriptSources({
        session: "one",
        sources: async () => {
          if (kind === "incomplete") throw failure
          return { complete: true, sessions: [] }
        },
        transcript,
      }),
    ).then(() => writeRows(transcript, [OWN_ROW]))
    void started.catch(() => undefined)
    const warnings: string[] = []
    const write = spyOn(process.stderr, "write").mockImplementation((text) => {
      warnings.push(String(text))
      return true
    })
    try {
      await settled("the source entry to reach the real file's datasync", syncing.promise)
      expect(readKeptSourcesSync(transcript)).toEqual({
        complete: kind === "complete",
        sessions: ["one"],
      })
      expect(existsSync(transcript)).toBe(false)
      expect(warnings).toEqual([])
      release.resolve()
      await settled("the real source-file datasync to finish", synced.promise)
      await settled("the start and its first transcript words", started)
      expect(closedBeforeSync).toBe(false)
      expect(await readFile(transcript, "utf8")).toContain('"uuid":"own"')
      expect(warnings.length).toBe(kind === "complete" ? 0 : 1)
      if (kind === "incomplete") expect(warnings[0]).toContain(failure.message)
    } finally {
      release.resolve()
      await started.catch(() => undefined)
      write.mockRestore()
      opens.mockRestore()
    }
  },
)

test("an equal start syncs an entry that another hook has not made durable yet", async () => {
  const transcript = join(temporary(), "one.jsonl")
  const entry = keptOf(transcript)
  const syncing = Promise.withResolvers<void>()
  const secondSyncing = Promise.withResolvers<void>()
  const release = Promise.withResolvers<void>()
  let syncs = 0
  const realOpen = fs.open
  const opens = spyOn(fs, "open").mockImplementation(async (...args) => {
    const handle = await realOpen(...args)
    if (args[0] !== entry) return handle
    const datasync = handle.datasync.bind(handle)
    handle.datasync = async () => {
      syncs += 1
      if (syncs === 1) syncing.resolve()
      else secondSyncing.resolve()
      await release.promise
      await datasync()
    }
    return handle
  })
  const start = () =>
    keepTranscriptSources({
      session: "one",
      sources: async () => ({ complete: true, sessions: [] }),
      transcript,
    })
  const first = start()
  let second: Promise<void> | undefined
  try {
    await settled("the first hook to append its entry and reach datasync", syncing.promise)
    second = start().then(() => writeRows(transcript, [OWN_ROW]))
    await settled(
      "the equal hook to reach datasync or return",
      Promise.race([secondSyncing.promise, second]),
    )
    expect(existsSync(transcript)).toBe(false)
    release.resolve()
    await settled("both hooks to finish with the first words", Promise.all([first, second]))
    expect(syncs).toBe(2)
    expect(readKeptSourcesSync(transcript)).toEqual({ complete: true, sessions: ["one"] })
    expect(await readFile(transcript, "utf8")).toContain('"uuid":"own"')
  } finally {
    release.resolve()
    await Promise.allSettled([first, second])
    opens.mockRestore()
  }
})

test("a source-file datasync failure reaches the hook's existing warning path", async () => {
  const transcript = join(temporary(), "one.jsonl")
  const entry = keptOf(transcript)
  const failure = new Error("source-file datasync failed")
  let closed = false
  const realOpen = fs.open
  const opens = spyOn(fs, "open").mockImplementation(async (...args) => {
    const handle = await realOpen(...args)
    if (args[0] === entry) {
      const close = handle.close.bind(handle)
      handle.datasync = async () => {
        throw failure
      }
      handle.close = async () => {
        closed = true
        await close()
      }
    }
    return handle
  })
  const warnings: string[] = []
  const write = spyOn(process.stderr, "write").mockImplementation((text) => {
    warnings.push(String(text))
    return true
  })
  try {
    await expect(
      keepTranscriptSources({
        session: "first",
        sources: async () => ({ complete: true, sessions: [] }),
        transcript,
      }),
    ).rejects.toBe(failure)
    expect(closed).toBe(true)
    closed = false
    await reportUnkeptSources(() =>
      keepTranscriptSources({
        session: "second",
        sources: async () => ({ complete: false, sessions: [] }),
        transcript,
      }),
    )
    expect(closed).toBe(true)
    expect(warnings).toHaveLength(1)
    expect(warnings[0]).toContain(failure.message)
  } finally {
    write.mockRestore()
    opens.mockRestore()
  }
})

test("a start whose sources cannot be read leaves no whole list behind", async () => {
  const transcript = join(temporary(), "one.jsonl")
  await stated(transcript, "one", async () => ({ complete: true, sessions: [] }))
  const unread = stated(transcript, "one", async () => {
    throw new Error("the parent cannot be read")
  })
  await expect(unread).rejects.toThrow("the parent cannot be read")
  expect(statedSources(readKeptSourcesSync(transcript), "one")).toEqual(UNKNOWN_TRANSCRIPT_SOURCES)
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
    await stated(transcript, session, async () => ({ complete: true, sessions: [] }))
  }
  const text = await readFile(keptOf(transcript), "utf8")
  await writeFile(keptOf(transcript), text.slice(0, -5))
  expect(statedSources(readKeptSourcesSync(transcript), "after")).toEqual({
    kind: "incomplete",
    sessions: ["before"],
  })
})

test.each([{ sessions: [] }, { sessions: ["3f1d6a52-8c47-4e0b-9d35-71c2b8a4e6f0"] }])(
  "a source list keeps its known sessions through two keeper takeovers: %j",
  async ({ sessions }) => {
    const { begin, config, starts, transcriptOf } = await claudeHome("claude/forks-2.1.358.json")
    const [first] = starts
    const id = first.session_id
    await begin(first, { argv: first.argv.slice(1) })
    const file = keptOf(transcriptOf(id))
    await writeFile(file, `${JSON.stringify({ session: id, complete: true, sources: sessions })}\n`)
    const stated = () => claudeTranscriptSources(config)(id, id)
    const want = sessions.length === 0 ? NONE : { kind: "sessions", sessions }
    expect(stated()).toEqual(want)

    for (let owner = 0; owner < 2; owner += 1) {
      await writeFile(file, `\n${await readFile(file, "utf8")}\n\n`)
      expect(stated()).toEqual(want)
      await begin({ ...first, source: "resume" }, { argv: pane.resumed.slice(1), bridged: id })
      expect(stated()).toEqual(want)
    }

    await writeFile(
      file,
      `\n${JSON.stringify({ session: id, complete: false, sources: sessions })}\n\n`,
    )
    expect(stated()).toEqual({ kind: "incomplete", sessions })
  },
)

test("a list that a pod's launcher marked is not whole, whatever a later start proves", async () => {
  const { begin, config, starts, transcriptOf } = await claudeHome("claude/forks-2.1.358.json")
  const [first] = starts
  const id = first.session_id
  await begin(first, { argv: first.argv.slice(1) })
  const fixture = resolve(
    import.meta.dir,
    "../../contracts/fixtures/claude-pane/moved-sources.ndjson",
  )
  const marked = (await readFile(fixture, "utf8")).replaceAll(
    "0b9c2f4e-2d3a-4c55-9a1e-6f7d8e9a0b1c",
    id,
  )
  const sessions = ["3f1d6a52-8c47-4e0b-9d35-71c2b8a4e6f0"]
  const stated = () => claudeTranscriptSources(config)(id, id)

  const whole = marked.split("\n").slice(0, 2)
  await writeFile(keptOf(transcriptOf(id)), `${whole.join("\n")}\n`)
  expect(stated()).toEqual({ kind: "sessions", sessions })

  await writeFile(keptOf(transcriptOf(id)), marked)
  expect(stated()).toEqual({ kind: "incomplete", sessions })

  await begin({ ...first, source: "resume" }, { argv: pane.resumed.slice(1), bridged: id })
  expect(stated()).toEqual({ kind: "incomplete", sessions })
})

test("a kept list that is empty or cannot be read is no statement that nothing is missing", async () => {
  const { begin, config, starts, transcriptOf } = await claudeHome("claude/forks-2.1.358.json")
  const [{ argv, ...first }] = starts
  await begin({ argv, ...first }, { argv: argv.slice(1) })
  const stated = () => claudeTranscriptSources(config)(first.session_id, first.session_id)
  expect(stated()).toEqual({ kind: "none" })

  for (const text of ['{"complete":true,"sess', "", "\n\n\n"]) {
    await writeFile(keptOf(transcriptOf(first.session_id)), text)
    expect(stated()).toEqual({ kind: "incomplete", sessions: [] })
  }

  await begin({ ...first, argv, source: "resume" }, { argv: ["--resume", first.session_id] })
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

  const resumed = { argv: ["--resume", first.session_id], pod: "pod-after" }
  await begin({ ...first, source: "resume" }, resumed)
  await expectStated(await serve(first.session_id, "pod-after"), "pod-after", {
    kind: "sessions",
    sessions: ["pod-before"],
  })
})
