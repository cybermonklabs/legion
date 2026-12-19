// The Codex plugin's reads of a process on a host with no /proc (macOS), run on any host by
// pointing `processReads` at a directory that is no /proc and `psReads` at a stand-in `ps`: the
// start and the arguments `ps` gives, the line a real `ps` printed of arguments one of which holds
// blanks, a `ps` that does not answer in the time a hook has, one that cannot run, a spawn that
// fails (`ENOENT`, `EAGAIN`, `EMFILE`) where the server reads without a deadline, the owner probe,
// the hooks' budgets against Codex's timeouts, and the `ps` a stop of the server or the standby
// leaves running.

import { afterEach, beforeAll, describe, expect, test } from "bun:test"
import { chmodSync, existsSync, readFileSync, writeFileSync } from "node:fs"
import { basename, join, resolve } from "node:path"
import { COMMAND_TIMEOUT_MS } from "@legion/envoy-client/envoy-config"
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root"
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories"
import { settled, until } from "@legion/test-fixtures/wait"
import {
  AFTER_READS_MS,
  hookDeadline,
  OPEN_ASKS_TIMEOUT_MS,
  SESSION_START_HOOK_TIMEOUT_MS,
} from "../hooks/codex-hook-bounds"
import { codexServersDirectory, registerServer, serverAlive } from "../src/codex/codex-owner"
import { processStarted, processStartedLater, psReads } from "../src/codex/codex-process-reads"
import {
  codexEndedFile,
  codexSessionRecordFile,
  sharedAppServer,
  sharedAppServerLater,
  sharedCodexEndedFile,
  sharedCodexRecordFile,
  writeCodexSessionRecord,
  writeSharedCodexRecord,
} from "../src/codex/codex-session-record"
import { codexStandbyLogFile } from "../src/codex/codex-standby"
import { shellWord } from "../src/send-arguments"
import { processReads } from "../src/session-identity"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const packageRoot = resolve(import.meta.dir, "..")

/**
 * What `ps -o args=` printed for the two processes of codex-session.test.ts's row "Codex's shared
 * app server is told apart from a codex process of its own", in a gVisor pod whose `/usr/bin/ps` is
 * procps-ng 4.0.4. Each process was started with the row's arguments, read from that file, and its
 * line read with `LC_ALL=C TZ=UTC /usr/bin/ps -o args= -p <pid>` (the environment `ps` runs in
 * here) once `/proc/<pid>/cmdline` listed those arguments.
 */
const PS_ARGS: {
  readonly captures: Readonly<
    Record<"sharedAppServer" | "ownProcess", { readonly argv: string[]; readonly stdout: string }>
  >
} = JSON.parse(
  readFileSync(join(import.meta.dir, "fixtures", "ps", "procps-ng-4.0.4-args.json"), "utf8"),
)
const root = temporaryDirectory("codex-no-proc")
/** Where the hook's preload goes: Bun loads it as a module. */
const moduleRoot = temporaryDirectory("codex-no-proc-preload", { root: bunModuleRoot() })
const saved = { ...processReads }
const savedPs = { ...psReads }

/** A stand-in `ps` at `name` running `body` (sh), which logs each call to `<name>.calls`. */
function standInPs(name: string, body: string): string {
  const path = join(root, name)
  writeFileSync(path, `#!/bin/sh\necho "$*" >> ${shellWord(`${path}.calls`)}\n${body}\n`)
  chmodSync(path, 0o755)
  return path
}

/** Answers `-o lstart=` with a fixed start and `-o args=` with a shared app server's arguments. */
const answering = join(root, "ps-answers")
/** Never answers. */
const hanging = join(root, "ps-hangs")
/** Never answers; the hook's own, so its calls are counted alone. */
const hookHanging = join(root, "ps-hangs-hook")
/** Answers `-o lstart=` with `answering`'s start and never answers `-o args=`. */
const startOnly = join(root, "ps-start-only")
/** Takes 0.7 s on each call, then answers as `answering` does. */
const slow = join(root, "ps-slow")
/** Answers `-o lstart=` with `answering`'s start and `-o args=` with a codex process of its own. */
const own = join(root, "ps-own")

// After `root`'s own beforeAll, which makes the directory.
beforeAll(() => {
  standInPs(
    "ps-answers",
    'case "$2" in lstart=) echo "Sat Nov 21 22:00:00 2026" ;; args=) echo "codex app-server --listen x" ;; esac',
  )
  standInPs("ps-hangs", "exec sleep 60")
  standInPs("ps-hangs-hook", "exec sleep 60")
  standInPs(
    "ps-start-only",
    'case "$2" in lstart=) echo "Sat Nov 21 22:00:00 2026" ;; *) exec sleep 60 ;; esac',
  )
  standInPs(
    "ps-slow",
    'sleep 0.7\ncase "$2" in lstart=) echo "Sat Nov 21 22:00:00 2026" ;; args=) echo "codex app-server --listen x" ;; esac',
  )
  standInPs(
    "ps-own",
    'case "$2" in lstart=) echo "Sat Nov 21 22:00:00 2026" ;; args=) echo "codex" ;; esac',
  )
})

/** Points the reads at no /proc and at `ps`. */
function noProc(ps: string): void {
  processReads.hasProc = false
  processReads.proc = join(root, "no-proc")
  psReads.ps = ps
}

afterEach(() => {
  Object.assign(processReads, saved)
  Object.assign(psReads, savedPs)
})

/** A spawn that fails as Bun's does when it cannot start a process, with errno `code`. */
function failingSpawn(code: string): () => never {
  return () => {
    throw Object.assign(new Error(`spawn ps ${code}`), { code })
  }
}

describe("with no /proc, a hook's read of a process", () => {
  test("is the start ps gives, prefixed ps:", () => {
    noProc(answering)
    expect(processStarted(process.pid, 60_000)).toBe("ps:Sat Nov 21 22:00:00 2026")
    expect(sharedAppServer(process.pid, 60_000)).toBe(true)
  })

  test("names a ps that does not answer within the time given, and reads no start", () => {
    noProc(hanging)
    let failure = ""
    expect(processStarted(process.pid, 300, (why) => (failure = why))).toBeUndefined()
    expect(failure).toBe("ps did not answer within 300 ms")
  })

  test("runs no ps when no time is left, and says so", () => {
    const quiet = standInPs("ps-unused", "exit 0")
    noProc(quiet)
    let failure = ""
    expect(processStarted(process.pid, 0, (why) => (failure = why))).toBeUndefined()
    expect(failure).toBe("no time was left to run ps")
    expect(sharedAppServer(process.pid, 0)).toBeUndefined()
    expect(existsSync(`${quiet}.calls`)).toBe(false)
  })

  test("names a ps that cannot run", () => {
    noProc(join(root, "no-such-ps"))
    let failure = ""
    expect(processStarted(process.pid, 60_000, (why) => (failure = why))).toBeUndefined()
    expect(failure).toStartWith("ps could not run: ")
    expect(sharedAppServer(process.pid, 60_000)).toBeUndefined()
  })
})

describe("with no /proc, the server's read of a process", () => {
  test("is the start and the arguments ps gives", async () => {
    noProc(answering)
    expect(await processStartedLater(process.pid)).toBe("ps:Sat Nov 21 22:00:00 2026")
    expect(await sharedAppServerLater(process.pid)).toBe(true)
  })

  test("reads as unknown, never a rejection, when ps is missing (ENOENT)", async () => {
    noProc(join(root, "no-such-ps"))
    expect(await processStartedLater(process.pid)).toBeUndefined()
    expect(await sharedAppServerLater(process.pid)).toBe(false)
  })

  for (const code of ["ENOENT", "EAGAIN", "EMFILE"]) {
    test(`reads as unknown, never a rejection, when the spawn fails with ${code}`, async () => {
      noProc(answering)
      psReads.spawn = failingSpawn(code)
      expect(await processStartedLater(process.pid)).toBeUndefined()
      expect(await sharedAppServerLater(process.pid)).toBe(false)
    })
  }

  test("in the owner probe, a start not read says nothing, is not kept, and is read again", async () => {
    noProc(answering)
    psReads.spawn = failingSpawn("EAGAIN")
    const holder = Bun.spawn(["sh", "-c", "read line"], { stdin: "pipe" })
    const entry = { pid: holder.pid, seq: 1, started: "ps:another start" }
    try {
      // The read fails: the start says nothing either way, so the server is alive.
      expect(serverAlive(entry)).toBe(true)
      // With ps working again, the probe reads anew rather than keeping the failure, and the start
      // it reads is not the entry's: the pid was used again.
      psReads.spawn = savedPs.spawn
      await until("the owner probe to read the start ps gives now", () => !serverAlive(entry))
      expect(serverAlive(entry)).toBe(false)
    } finally {
      holder.kill()
      await holder.exited
      // ESRCH clears this owned pid's cached start without affecting another file's process.
      serverAlive({ pid: holder.pid, started: null })
    }
  })
})

describe("with no /proc, the line ps printed of a process's arguments", () => {
  test("tells the shared app server from a process of its own where an argument before app-server holds blanks", async () => {
    const { sharedAppServer: shared, ownProcess: own } = PS_ARGS.captures
    for (const [capture, isShared] of [
      [shared, true],
      [own, false],
    ] as const) {
      const printed = join(root, `ps-args-${isShared}`)
      writeFileSync(printed, capture.stdout)
      noProc(
        standInPs(`ps-prints-${isShared}`, `case "$2" in args=) cat ${shellWord(printed)} ;; esac`),
      )
      expect(sharedAppServer(process.pid, 60_000)).toBe(isShared)
      expect(await sharedAppServerLater(process.pid)).toBe(isShared)
    }
  })
})

describe("the SessionStart hook with no /proc and a ps that never answers", () => {
  test("gives ps only what leaves its later steps their time, skips the token command by name, and records nothing", async () => {
    const data = join(root, "hook-data")
    const marker = join(root, "token-command-ran")
    const config = join(root, "envoy.json")
    writeFileSync(
      config,
      JSON.stringify({
        dispatch: {
          enabled: true,
          serverUrl: "http://127.0.0.1:9",
          token: `!touch ${shellWord(marker)}; sleep 30; printf token`,
        },
      }),
    )
    const { exitCode, stdout, stderr } = await runCodexHook(
      "session-start",
      {
        cwd: root,
        session_id: "s-budget",
        source: "startup",
        transcript_path: join(root, "t.jsonl"),
      },
      hookHanging,
      data,
      { ENVOY_CONFIG_FILE: config },
    )
    expect(exitCode).toBe(0)
    // ps got what was left after the steps that follow it (the writes, the shared record's 3 s gate
    // and the 3 s asks read), well inside Codex's 20 s, or none when Bun's own start took that
    // much. Either way the reason is named, and ps ran at most once.
    const waited = /\((ps did not answer within (\d+) ms|no time was left to run ps)\)/.exec(stderr)
    expect(waited).not.toBeNull()
    expect(Number(waited?.[2] ?? 0)).toBeLessThanOrEqual(
      hookDeadline(SESSION_START_HOOK_TIMEOUT_MS) - AFTER_READS_MS,
    )
    expect(stderr).toContain("this session was not recorded")
    expect(existsSync(codexSessionRecordFile(data, process.pid))).toBe(false)
    // With less left than the command's 10 s, the token command does not run, and the hook says so.
    expect(stdout).toContain(
      "Dispatch authored-ask summary unavailable (too little of this hook's time was left to run a command)",
    )
    expect(existsSync(marker)).toBe(false)
    const calls = existsSync(`${hookHanging}.calls`)
      ? readFileSync(`${hookHanging}.calls`, "utf8").trim().split("\n").length
      : 0
    expect(calls).toBeLessThanOrEqual(1)
  })
})

/** A preload that points `processReads` at no /proc and `psReads` at the stand-in `ps` at `ps`, for
 *  a process this file starts. */
function noProcPreload(ps: string): string {
  const preload = join(moduleRoot, `no-proc-preload-${basename(ps)}.ts`)
  writeFileSync(
    preload,
    `import { processReads } from ${JSON.stringify(join(packageRoot, "src", "session-identity.ts"))}\n` +
      `import { psReads } from ${JSON.stringify(join(packageRoot, "src", "codex", "codex-process-reads.ts"))}\n` +
      `processReads.hasProc = false\nprocessReads.proc = ${JSON.stringify(join(root, "no-proc"))}\n` +
      `psReads.ps = ${JSON.stringify(ps)}\n`,
  )
  return preload
}

/** Runs the Codex hook's `event` as Codex does, with `input` on its stdin, `data` as its
 *  PLUGIN_DATA and `env` beside it, in a process whose reads see no /proc and run the stand-in `ps`
 *  at `ps` (a preload sets `processReads` and `psReads` there); answers its exit and what it
 *  printed. Its parent, this process, is the codex process it reads (`codexProcessId`). */
async function runCodexHook(
  event: "session-start" | "session-end",
  input: Readonly<Record<string, unknown>>,
  ps: string,
  data: string,
  env: Readonly<Record<string, string>> = {},
): Promise<{ exitCode: number; stdout: string; stderr: string }> {
  const preload = noProcPreload(ps)
  const home = join(data, "home")
  const hook = Bun.spawn(
    [process.execPath, "--preload", preload, join(packageRoot, "hooks", "codex-hook.ts"), event],
    {
      env: {
        CODEX_HOME: join(home, ".codex"),
        HOME: home,
        PATH: process.env["PATH"] ?? "",
        PLUGIN_DATA: data,
        ...NO_TRANSPILER_CACHE,
        ...env,
      },
      stdin: new TextEncoder().encode(JSON.stringify(input)),
      stderr: "pipe",
      stdout: "pipe",
    },
  )
  const [exitCode, stdout, stderr] = await settled(
    "the hook's exit and everything it printed",
    Promise.all([hook.exited, new Response(hook.stdout).text(), new Response(hook.stderr).text()]),
  )
  return { exitCode, stdout, stderr }
}

describe("the SessionStart hook with no /proc and a ps that answers the start but never the arguments", () => {
  test("records nothing and says why", async () => {
    const data = join(root, "args-unread-start")
    const session = "s-args-unread-start"
    const { exitCode, stderr } = await runCodexHook(
      "session-start",
      { cwd: root, session_id: session, source: "startup", transcript_path: join(root, "t.jsonl") },
      startOnly,
      data,
    )
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(
      /envoy: this session was not recorded, because the arguments of codex process \d+ cannot be read \(ps did not answer within \d+ ms\); it gets no Envoy messages/,
    )
    expect(existsSync(codexSessionRecordFile(data, process.pid))).toBe(false)
    expect(existsSync(sharedCodexRecordFile(data, process.pid, session))).toBe(false)
  })
})

describe("the SessionStart hook's Dispatch error with no /proc and a ps that never answers", () => {
  test("adds the command budget's note to no Dispatch error but a command it did not run", async () => {
    const data = join(root, "note-not-command")
    const config = join(root, "envoy-blank-token.json")
    writeFileSync(
      config,
      JSON.stringify({
        dispatch: { enabled: true, serverUrl: "http://127.0.0.1:9", token: "a b" },
      }),
    )
    const { exitCode, stdout } = await runCodexHook(
      "session-start",
      {
        cwd: root,
        session_id: "s-note",
        source: "startup",
        transcript_path: join(root, "t.jsonl"),
      },
      hanging,
      data,
      { ENVOY_CONFIG_FILE: config },
    )
    expect(exitCode).toBe(0)
    // The start read left too little time to run a command, but this token runs none.
    expect(stdout).toContain("Dispatch authored-ask summary unavailable: ")
    expect(stdout).not.toContain("too little of this hook's time was left to run a command")
  })
})

describe("the SessionStart hook with no /proc and a config read slower than the hook's margin", () => {
  test("starts no token command once the read has left less than the command's bound and the asks read, and names the budget", async () => {
    const data = join(root, "slow-config-read")
    const marker = join(root, "slow-read-token-command-ran")
    const fifo = join(root, "envoy-slow-read.json")
    expect(Bun.spawnSync(["mkfifo", fifo]).exitCode).toBe(0)
    const config = JSON.stringify({
      dispatch: {
        enabled: true,
        serverUrl: "http://127.0.0.1:9",
        token: `!touch ${shellWord(marker)}; printf token`,
      },
    })
    // The hook's read of its config ends 2 s after the command and the asks read stopped fitting
    // in its time: the ps reads before it are quick, so the read alone spends that time.
    const commandAndAsksMs = COMMAND_TIMEOUT_MS + OPEN_ASKS_TIMEOUT_MS
    const readMs = hookDeadline(SESSION_START_HOOK_TIMEOUT_MS) - commandAndAsksMs + 2_000
    const writer = Bun.spawn([
      "sh",
      "-c",
      'sleep "$1" && printf %s "$2" > "$3"',
      "sh",
      String(readMs / 1_000),
      config,
      fifo,
    ])
    try {
      const { exitCode, stdout } = await runCodexHook(
        "session-start",
        {
          cwd: root,
          session_id: "s-slow-read",
          source: "startup",
          transcript_path: join(root, "t.jsonl"),
        },
        own,
        data,
        { ENVOY_CONFIG_FILE: fifo },
      )
      expect(exitCode).toBe(0)
      expect(existsSync(marker)).toBe(false)
      expect(stdout).toContain(
        "Dispatch authored-ask summary unavailable (too little of this hook's time was left to run a command)",
      )
    } finally {
      writer.kill("SIGKILL")
      await settled("the config writer's exit", writer.exited)
    }
  })
})

describe("the SessionEnd hook with no /proc", () => {
  test("with a ps that takes 0.7 s a call, marks the end of a shared app server's thread", async () => {
    const data = join(root, "end-slow-ps")
    const session = "s-end-slow-ps"
    // The thread's record, as SessionStart wrote it in the shared app server this process stands
    // for, under the start the stand-in ps gives.
    const file = sharedCodexRecordFile(data, process.pid, session)
    await writeSharedCodexRecord(file, {
      codex_executable: null,
      codex_home: join(data, "home", ".codex"),
      codex_started: "ps:Sat Nov 21 22:00:00 2026",
      cwd: root,
      generation: "load-1",
      session_id: session,
      source: "startup",
      transcript_path: join(root, "t.jsonl"),
    })
    const { exitCode, stderr } = await runCodexHook(
      "session-end",
      { session_id: session },
      slow,
      data,
    )
    expect(exitCode).toBe(0)
    expect(existsSync(sharedCodexEndedFile(file, "load-1"))).toBe(true)
    expect(stderr).toBe("")
  })

  test("marks no end of a record whose start is not the codex process's", async () => {
    const data = join(root, "end-other-start")
    const session = "s-end-other-start"
    // Records that an earlier process with this pid left, both files naming the session under a
    // start other than the one the stand-in ps gives.
    const record = {
      codex_executable: null,
      codex_home: join(data, "home", ".codex"),
      codex_started: "ps:Fri Nov 20 21:00:00 2026",
      cwd: root,
      session_id: session,
      source: "startup",
      transcript_path: join(root, "t.jsonl"),
    }
    await writeCodexSessionRecord(codexSessionRecordFile(data, process.pid), record)
    const file = sharedCodexRecordFile(data, process.pid, session)
    await writeSharedCodexRecord(file, { ...record, generation: "load-1" })
    const { exitCode, stderr } = await runCodexHook(
      "session-end",
      { session_id: session },
      answering,
      data,
    )
    expect(exitCode).toBe(0)
    expect(existsSync(codexEndedFile(data, process.pid, session))).toBe(false)
    expect(existsSync(sharedCodexEndedFile(file, "load-1"))).toBe(false)
    expect(stderr).toBe("")
  })
})

describe("the SessionStart hook with no /proc in a shared app server", () => {
  test("takes no owner whose pid answers but whose recorded start is not the one ps gives, and starts the standby", async () => {
    const data = join(root, "owner-pid-reused")
    const session = "s-owner-pid-reused"
    const servers = codexServersDirectory(data, process.pid)
    // An owner SIGKILLed, whose pid another process reused: this process answers `kill(pid, 0)`,
    // and the stand-in ps gives it a start other than the one the owner registered.
    await registerServer(servers, process.pid, "ps:Fri Nov 20 21:00:00 2026")
    const { exitCode, stderr } = await runCodexHook(
      "session-start",
      { cwd: root, session_id: session, source: "startup", transcript_path: join(root, "t.jsonl") },
      answering,
      data,
    )
    expect(exitCode).toBe(0)
    expect(stderr).not.toContain("was not recorded")
    expect(existsSync(sharedCodexRecordFile(data, process.pid, session))).toBe(true)
    // The standby's log is opened when, and only when, the hook starts it.
    expect(existsSync(codexStandbyLogFile(servers))).toBe(true)
  })
})

/** A stand-in `ps` at `name` that answers `-p <answered>` as `answering` does and never answers a
 *  call about any other pid: it appends the pid asked about and its own pid, one call a line, to
 *  `<name>.pids`, and runs on until something kills it. */
function recordingPs(
  name: string,
  answered: number,
): { readonly ps: string; readonly pids: string } {
  const pids = join(root, `${name}.pids`)
  const ps = standInPs(
    name,
    `case "$4" in\n` +
      `${answered}) case "$2" in lstart=) echo "Sat Nov 21 22:00:00 2026" ;; args=) echo "codex app-server --listen x" ;; esac ;;\n` +
      `*) echo "$4 $$" >> ${shellWord(pids)}; exec sleep 60 ;;\n` +
      "esac",
  )
  return { ps, pids }
}

/** The calls the stand-in writing `pids` never answered: the pid each asked about, and its own. */
function unanswered(pids: string): { readonly asked: number; readonly ps: number }[] {
  if (!existsSync(pids)) return []
  return readFileSync(pids, "utf8")
    .split("\n")
    .filter((line) => line !== "")
    .map((line) => {
      const [asked, ps] = line.split(" ").map(Number)
      return { asked: asked ?? 0, ps: ps ?? 0 }
    })
}

/** Whether process `pid` still runs: it answers `kill(pid, 0)`, and /proc, where it can say, shows
 *  no zombie. */
function stillRuns(pid: number): boolean {
  try {
    process.kill(pid, 0)
  } catch {
    return false
  }
  try {
    const stat = readFileSync(`/proc/${pid}/stat`, "utf8")
    return stat[stat.lastIndexOf(")") + 2] !== "Z"
  } catch {
    return true
  }
}

/** Starts `bin/envoy-channel.ts` with `args`, as Codex does, with `data` as its PLUGIN_DATA, in a
 *  process whose reads see no /proc and run the stand-in `ps` at `ps`. Its parent, this process, is
 *  the codex process a server reads. */
function startEnvoyChannel(
  args: readonly string[],
  ps: string,
  data: string,
): Bun.Subprocess<"pipe", "pipe", "pipe"> {
  return Bun.spawn(
    [
      process.execPath,
      "--preload",
      noProcPreload(ps),
      join(packageRoot, "bin", "envoy-channel.ts"),
      ...args,
    ],
    {
      cwd: root,
      env: {
        HOME: join(data, "home"),
        PATH: process.env["PATH"] ?? "",
        PLUGIN_DATA: data,
        ...NO_TRANSPILER_CACHE,
      },
      stderr: "pipe",
      stdin: "pipe",
      stdout: "pipe",
    },
  )
}

/** Kills each `ps` the stand-in that writes `pids` left running, so a failed row leaves none. */
function killUnanswered(pids: string): void {
  for (const call of unanswered(pids)) if (stillRuns(call.ps)) process.kill(call.ps, "SIGKILL")
}

describe("with no /proc and a ps that never answers, a stop", () => {
  test("of the server ends every ps it started", async () => {
    const { ps, pids } = recordingPs("ps-hangs-server", 0)
    const server = startEnvoyChannel(["--host", "codex"], ps, join(root, "server-stop"))
    try {
      // Its reads of the codex process, this one: whether it is the shared app server, and its
      // start.
      await until("the server's ps reads of the codex process", () =>
        unanswered(pids).some((call) => call.asked === process.pid),
      )
      server.stdin.end()
      await settled("the server's exit once its stdin ended", server.exited)
      expect(unanswered(pids).filter((call) => stillRuns(call.ps))).toEqual([])
    } finally {
      server.kill("SIGKILL")
      killUnanswered(pids)
    }
  })

  test("of the standby ends every ps it started", async () => {
    const data = join(root, "standby-stop")
    const started = "ps:Sat Nov 21 22:00:00 2026"
    const session = "s-standby-stop"
    // A thread the app server, this process, still has loaded, so the standby keeps standing by.
    await writeSharedCodexRecord(sharedCodexRecordFile(data, process.pid, session), {
      codex_executable: null,
      codex_home: join(data, "home", ".codex"),
      codex_started: started,
      cwd: root,
      generation: "load-1",
      session_id: session,
      source: "startup",
      transcript_path: join(root, "t.jsonl"),
    })
    // An owner older than the standby, alive, whose start only a ps in the background reads: the
    // standby's look at it starts that ps.
    const owner = Bun.spawn(["sleep", "300"])
    const { ps, pids } = recordingPs("ps-hangs-standby", process.pid)
    let standby: Bun.Subprocess<"pipe", "pipe", "pipe"> | undefined
    try {
      await registerServer(codexServersDirectory(data, process.pid), owner.pid, started)
      standby = startEnvoyChannel(["--codex-standby", String(process.pid), started], ps, data)
      await until("the standby's ps read of the owner's start", () =>
        unanswered(pids).some((call) => call.asked === owner.pid),
      )
      standby.kill("SIGTERM")
      await settled("the standby's exit once it was asked to stop", standby.exited)
      expect(unanswered(pids).filter((call) => stillRuns(call.ps))).toEqual([])
    } finally {
      standby?.kill("SIGKILL")
      owner.kill("SIGKILL")
      killUnanswered(pids)
    }
  })
})
