import { afterEach, beforeAll, describe, expect, test } from "bun:test"
import {
  closeSync,
  constants,
  existsSync,
  mkdirSync,
  openSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs"
import { basename, join, resolve } from "node:path"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import { processRunning } from "@legion/test-fixtures/process-end"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { settled, until } from "@legion/test-fixtures/wait"
import {
  codexServersDirectory,
  markCodexServerStopping,
  registerServer,
  serverAlive,
} from "../src/codex/codex-owner"
import { processStarted, processStartedLater, psReads } from "../src/codex/codex-process-reads"
import {
  codexEndedFile,
  codexSessionRecordFile,
  markSessionEnded,
  sharedAppServer,
  sharedAppServerLater,
  sharedCodexEndedFile,
  sharedCodexRecordFile,
  writeCodexSessionRecord,
  writeSharedCodexRecord,
} from "../src/codex/codex-session-record"
import { codexStandbyLogFile } from "../src/codex/codex-standby"
import { shellWord } from "../src/send-arguments"
import {
  processReads,
  readForkedFrom,
  readSessionHandoff,
  sessionHandoffFile,
} from "../src/session-identity"
import { noProcFixture } from "./codex-no-proc-fixture"
import { type Rollout, writeRollout } from "./codex-record-fixture"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const packageRoot = resolve(import.meta.dir, "..")

const PS_ARGS: {
  readonly captures: Readonly<
    Record<"sharedAppServer" | "ownProcess", { readonly argv: string[]; readonly stdout: string }>
  >
} = JSON.parse(
  readFileSync(join(import.meta.dir, "fixtures", "ps", "procps-ng-4.0.4-args.json"), "utf8"),
)
const { root, moduleRoot, standInPs, noProcPreload, runCodexHook } = noProcFixture()
const socketDirectory = temporaryDirectories("codex-stop-sock", {
  root: socketRoot("codex-no-proc.test.ts's shared-owner socket", (parent) =>
    socketPathRefusal(
      join(parent, "codex-stop-sock-XXXXXX", "codex-envoy-tools-XXXXXX", "tools.sock"),
    ),
  ),
})
const saved = { ...processReads }
const savedPs = { ...psReads }

const answering = join(root, "ps-answers")
const hanging = join(root, "ps-hangs")
const slow = join(root, "ps-slow")
const own = join(root, "ps-own")

beforeAll(() => {
  standInPs(
    "ps-answers",
    'case "$2" in lstart=) echo "Sat Nov 21 22:00:00 2026" ;; args=) echo "codex app-server --listen x" ;; esac',
  )
  standInPs("ps-hangs", "exec sleep 60")
  standInPs(
    "ps-slow",
    'sleep 0.7\ncase "$2" in lstart=) echo "Sat Nov 21 22:00:00 2026" ;; args=) echo "codex app-server --listen x" ;; esac',
  )
  standInPs(
    "ps-own",
    'case "$2" in lstart=) echo "Sat Nov 21 22:00:00 2026" ;; args=) echo "codex" ;; esac',
  )
})

function noProc(ps: string): void {
  processReads.hasProc = false
  processReads.proc = join(root, "no-proc")
  psReads.ps = ps
}

afterEach(() => {
  Object.assign(processReads, saved)
  Object.assign(psReads, savedPs)
})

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
      expect(serverAlive(entry)).toBe(true)
      psReads.spawn = savedPs.spawn
      await until("the owner probe to read the start ps gives now", () => !serverAlive(entry))
      expect(serverAlive(entry)).toBe(false)
    } finally {
      holder.kill()
      await holder.exited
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

  test("is asked for whole, whatever width the terminal has", async () => {
    noProc(
      standInPs(
        "ps-cuts",
        'case "$*" in *" -ww"*) echo "codex app-server --listen x" ;; *) echo "codex" ;; esac',
      ),
    )
    expect(sharedAppServer(process.pid, 60_000)).toBe(true)
    expect(await sharedAppServerLater(process.pid)).toBe(true)
  })
})

describe("the SessionEnd hook with no /proc", () => {
  test("with a ps that takes 0.7 s a call, marks the end of a shared app server's thread", async () => {
    const data = join(root, "end-slow-ps")
    const session = "s-end-slow-ps"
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

  test("marks no end when the live codex process's start cannot be read", async () => {
    const data = join(root, "end-unread-start")
    const session = "s-end-unread-start"
    const file = sharedCodexRecordFile(data, process.pid, session)
    const ps = standInPs("ps-end-unread-start", "exec sleep 60")
    await writeSharedCodexRecord(file, {
      codex_executable: null,
      codex_home: join(data, "home", ".codex"),
      codex_started: "ps:Sat Nov 21 22:00:00 2026",
      cwd: root,
      generation: "load-1",
      session_id: session,
      source: "startup",
      transcript_path: "/rollout.jsonl",
    })
    const result = await runCodexHook("session-end", { session_id: session }, ps, data)
    expect(result.exitCode).toBe(0)
    expect(result.stderr).toContain("was not marked")
    expect(existsSync(sharedCodexEndedFile(file, "load-1"))).toBe(false)
    expect(readFileSync(`${ps}.calls`, "utf8")).toContain(`-o lstart= -p ${process.pid}`)
    const valid = await runCodexHook("session-end", { session_id: session }, answering, data)
    expect(valid.exitCode).toBe(0)
    expect(existsSync(sharedCodexEndedFile(file, "load-1"))).toBe(true)
  })
})

describe("the SessionStart hook with no /proc in a shared app server", () => {
  test("takes no owner whose pid answers but whose recorded start is not the one ps gives, and starts the standby", async () => {
    const data = join(root, "owner-pid-reused")
    const session = "s-owner-pid-reused"
    const servers = codexServersDirectory(data, process.pid)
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
    expect(existsSync(codexStandbyLogFile(servers))).toBe(true)
  })
})

describe("the SessionStart hook with no /proc in a Codex that no other process shares", () => {
  const opened: Rollout[] = []
  afterEach(() => {
    for (const rollout of opened.splice(0)) rollout.close()
  })

  function ownCodex(name: string) {
    const data = join(root, name)
    const home = join(data, "home", ".codex")
    const file = sessionHandoffFile(data, process.pid)
    return {
      rollout(from?: Rollout): Rollout {
        const made = opened.length + 1
        const thread = `019c0000-1234-7000-8000-00000000000${made}`
        const source = from === undefined ? {} : { base: from.here(), forkedFrom: from.thread }
        const rollout = writeRollout(home, { made, thread, ...source })
        opened.push(rollout)
        return rollout
      },
      async start({ path, thread: session_id }: Rollout, source: string) {
        const input = { cwd: root, session_id, source, transcript_path: path }
        const { exitCode, stderr } = await runCodexHook("session-start", input, own, data)
        expect(exitCode).toBe(0)
        expect(await readSessionHandoff(file)).toBe(session_id)
        return { from: await readForkedFrom(file, session_id), stderr }
      },
    }
  }

  test("hands a fork over with the sessions its rollouts name, and a session after /clear without one", async () => {
    const codex = ownCodex("own-fork")
    const source = codex.rollout()
    const fork = codex.rollout(source)
    const later = codex.rollout(codex.rollout(fork))

    expect((await codex.start(source, "startup")).from).toEqual([])
    expect((await codex.start(fork, "fork")).from).toEqual([source.thread])
    expect((await codex.start(later, "fork")).from).toEqual([fork.thread, source.thread])
    expect((await codex.start(codex.rollout(), "clear")).from).toEqual([])
  })

  test("hands a fork of a session that only stood on the screen over without the session it served", async () => {
    const codex = ownCodex("foreign-fork")
    expect((await codex.start(codex.rollout(), "startup")).from).toEqual([])
    expect((await codex.start(codex.rollout(codex.rollout()), "fork")).from).toEqual([])
  })

  test("hands a fork over without a source where its rollout cannot be read, and says so", async () => {
    const codex = ownCodex("unread-fork")
    const source = codex.rollout()
    await codex.start(source, "startup")
    const fork = codex.rollout(source)
    writeFileSync(fork.path, "{ torn\n")
    const { from, stderr } = await codex.start(fork, "fork")
    expect(from).toEqual([])
    expect(stderr).toContain("could not read which session this fork came from")
  })
})

const ANSWERS =
  'case "$2" in lstart=) echo "Sat Nov 21 22:00:00 2026" ;; args=) echo "codex app-server --listen x" ;; esac'

function recordsCall(pids: string): string {
  return `echo "$4 $$" >> ${shellWord(pids)}; exec sleep 60`
}

function recordingPs(
  name: string,
  answered: number,
): { readonly ps: string; readonly pids: string } {
  const pids = join(root, `${name}.pids`)
  const ps = standInPs(
    name,
    `case "$4" in\n${answered}) ${ANSWERS} ;;\n*) ${recordsCall(pids)} ;;\nesac`,
  )
  return { ps, pids }
}

function psHangingOn(name: string, hung: number): { readonly ps: string; readonly pids: string } {
  const pids = join(root, `${name}.pids`)
  const ps = standInPs(
    name,
    `case "$4" in\n${hung}) ${recordsCall(pids)} ;;\n*) ${ANSWERS} ;;\nesac`,
  )
  return { ps, pids }
}

function unanswered(pids: string): { readonly asked: number; readonly ps: number }[] {
  if (!existsSync(pids)) return []
  return readFileSync(pids, "utf8")
    .split("\n")
    .filter((line) => line !== "")
    .map((line) => {
      const [asked, ps] = line.split(" ")
      return { asked: Number(asked), ps: Number(ps) }
    })
}

function startEnvoyChannel(
  args: readonly string[],
  ps: string,
  data: string,
  preloaded = "",
): Bun.Subprocess<"pipe", "pipe", "pipe"> {
  return Bun.spawn(
    [
      process.execPath,
      "--preload",
      noProcPreload(ps, preloaded),
      join(packageRoot, "bin", "envoy-channel.ts"),
      ...args,
    ],
    {
      cwd: root,
      env: {
        HOME: join(data, "home"),
        PATH: process.env["PATH"] ?? "",
        PLUGIN_DATA: data,
        TMPDIR: socketDirectory(),
        ...NO_TRANSPILER_CACHE,
      },
      stderr: "pipe",
      stdin: "pipe",
      stdout: "pipe",
    },
  )
}

function killUnanswered(pids: string): void {
  for (const call of unanswered(pids)) {
    if (processRunning(call.ps)) process.kill(call.ps, "SIGKILL")
  }
}

describe("with no /proc and a ps that never answers, a stop", () => {
  test("of the server ends every ps it started", async () => {
    const { ps, pids } = recordingPs("ps-hangs-server", 0)
    const server = startEnvoyChannel(["--host", "codex"], ps, join(root, "server-stop"))
    try {
      await until("the server's ps reads of the codex process", () =>
        unanswered(pids).some((call) => call.asked === process.pid),
      )
      server.stdin.end()
      await settled("the server's exit once its stdin ended", server.exited)
      expect(unanswered(pids).filter((call) => processRunning(call.ps))).toEqual([])
    } finally {
      server.kill("SIGKILL")
      killUnanswered(pids)
    }
  })

  test("of the standby ends every ps it started", async () => {
    const data = join(root, "standby-stop")
    const started = "ps:Sat Nov 21 22:00:00 2026"
    const session = "s-standby-stop"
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
      expect(unanswered(pids).filter((call) => processRunning(call.ps))).toEqual([])
    } finally {
      standby?.kill("SIGKILL")
      owner.kill("SIGKILL")
      killUnanswered(pids)
    }
  })
})

const STOP_EXIT_MS = 30_000

const LATER_SIGNAL_EXIT_MS = 5_000

const SLOWEST_GOOD_PS_MS = 800
const LONGEST_PS_LIMIT_MS = STOP_EXIT_MS / 2

function codexModule(name: string): string {
  return JSON.stringify(join(packageRoot, "src", "codex", `${name}.ts`))
}

function runModule(name: string, body: string, ps: string): Bun.Subprocess<"pipe", "pipe", "pipe"> {
  const file = join(moduleRoot, `${name}.ts`)
  writeFileSync(file, body)
  return Bun.spawn([process.execPath, "--preload", noProcPreload(ps), file], {
    env: { HOME: join(root, "home"), PATH: process.env["PATH"] ?? "", ...NO_TRANSPILER_CACHE },
    stderr: "pipe",
    stdin: "pipe",
    stdout: "pipe",
  })
}

async function exitAfter(
  child: Bun.Subprocess<"pipe", "pipe", "pipe">,
  signal: NodeJS.Signals,
): Promise<number> {
  child.kill(signal)
  const signalled = performance.now()
  await settled(`the process's exit once it was sent ${signal}`, child.exited)
  return performance.now() - signalled
}

describe("with no /proc and a ps that never answers, a ps read once the stop has begun", () => {
  test("starts no ps", async () => {
    const { ps, pids } = recordingPs("ps-after-stop", 0)
    const reader = runModule(
      "read-after-stop",
      `import { psLater, stopPsReads } from ${codexModule("codex-process-reads")}\n` +
        "await stopPsReads()\n" +
        `process.stdout.write(JSON.stringify(await psLater("lstart", ${process.pid})))\n`,
      ps,
    )
    let ended = false
    void reader.exited.then(() => {
      ended = true
    })
    try {
      await until("the read's answer, or a ps the stand-in recorded", () => {
        return ended || unanswered(pids).length > 0
      })
      expect(unanswered(pids)).toEqual([])
      expect(await new Response(reader.stdout).text()).toBe(
        JSON.stringify({ failure: "the process is stopping" }),
      )
    } finally {
      reader.kill("SIGKILL")
      killUnanswered(pids)
    }
  })

  test("keeps the owner and standby and rejects a record without a verified start", async () => {
    const data = join(root, "scan-after-stop")
    const servers = codexServersDirectory(data, process.pid)
    const session = "s-scan-after-stop"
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
    const owner = Bun.spawn(["sleep", "300"])
    const standby = Bun.spawn(["sleep", "300"])
    const ps = standInPs("ps-scan-after-stop", ANSWERS)
    let scan: Bun.Subprocess<"pipe", "pipe", "pipe"> | undefined
    try {
      await registerServer(servers, owner.pid, "ps:Fri Nov 20 21:00:00 2026")
      await registerServer(
        servers,
        standby.pid,
        "ps:Fri Nov 20 21:00:00 2026",
        undefined,
        undefined,
        true,
      )
      scan = runModule(
        "scan-after-stop",
        `import { currentOwner, hasSeparateStandby, registerServer } from ${codexModule("codex-owner")}\n` +
          `import { processStartedLater, psLater, stopPsReads } from ${codexModule("codex-process-reads")}\n` +
          `import { readCodexSessionRecord, recordOfProcess } from ${codexModule("codex-session-record")}\n` +
          "await stopPsReads()\n" +
          `const servers = ${JSON.stringify(servers)}\n` +
          "const self = await registerServer(servers, process.pid, null)\n" +
          "const first = await currentOwner(servers)\n" +
          `const read = await psLater("lstart", ${owner.pid})\n` +
          "const second = await currentOwner(servers)\n" +
          `const record = await readCodexSessionRecord(${JSON.stringify(file)})\n` +
          `const started = await processStartedLater(${process.pid})\n` +
          "process.stdout.write(JSON.stringify({\n" +
          "  read,\n" +
          "  owners: [first?.pid, second?.pid],\n" +
          "  standby: await hasSeparateStandby(servers, self),\n" +
          "  recordTaken: record !== undefined && recordOfProcess(record, started),\n" +
          "}))\n",
        ps,
      )
      const [exitCode, stdout] = await settled(
        "the scan's exit and its answer",
        Promise.all([scan.exited, new Response(scan.stdout).text()]),
      )
      expect(exitCode).toBe(0)
      expect(JSON.parse(stdout)).toEqual({
        read: { failure: "the process is stopping" },
        owners: [owner.pid, owner.pid],
        standby: true,
        recordTaken: false,
      })
      expect(existsSync(`${ps}.calls`)).toBe(false)
    } finally {
      scan?.kill("SIGKILL")
      owner.kill("SIGKILL")
      standby.kill("SIGKILL")
    }
  })

  test("lets the shutdown handoff use a live standby without starting another", async () => {
    const data = join(root, "standby-after-stop")
    const proc = join(data, "proc", String(process.pid))
    const sockets = socketDirectory()
    const marker = join(data, "spawned")
    const file = sharedCodexRecordFile(data, process.pid, "s-standby-after-stop")
    mkdirSync(proc, { recursive: true })
    writeFileSync(join(proc, "stat"), `${process.pid} (codex) ${"0 ".repeat(19)}app-start`)
    writeFileSync(join(proc, "cmdline"), "codex\0app-server\0")
    await writeSharedCodexRecord(file, {
      codex_executable: null,
      codex_home: join(data, "home", ".codex"),
      codex_started: "app-start",
      cwd: root,
      generation: "load-1",
      session_id: "s-standby-after-stop",
      source: "startup",
      transcript_path: "/rollout.jsonl",
    })
    const standby = Bun.spawn(["sleep", "300"])
    const ps = standInPs("ps-standby-after-stop", ANSWERS)
    let server: Bun.Subprocess<"pipe", "pipe", "pipe"> | undefined
    try {
      server = runModule(
        "standby-after-stop",
        `import { spyOn } from "bun:test"
import { appendFileSync, existsSync } from "node:fs"
import * as owners from ${codexModule("codex-owner")}
import * as records from ${codexModule("codex-session-record")}
import * as standbys from ${codexModule("codex-standby")}
import { beginStop, processStartedLater, stopPsReads } from ${codexModule("codex-process-reads")}
import { runCodexEnvoyServer } from ${codexModule("codex-server")}
import { processReads } from ${JSON.stringify(join(packageRoot, "src", "session-identity.ts"))}
import { exitProcess } from ${JSON.stringify(join(packageRoot, "src", "process-exit.ts"))}
if (process.argv[2] === "--codex-standby") {
  appendFileSync(${JSON.stringify(marker)}, String(process.pid) + "\\n")
  process.exit(0)
}
process.env.PLUGIN_DATA = ${JSON.stringify(data)}
processReads.proc = ${JSON.stringify(join(data, "proc"))}
process.env.TMPDIR = ${JSON.stringify(sockets)}
const elect = owners.waitForOwnership
spyOn(owners, "waitForOwnership").mockImplementation(async (...args) => {
  const owner = await elect(...args)
  await owners.registerServer(args[0], ${standby.pid}, "ps:another start", undefined, undefined, true)
  await stopPsReads()
  await owners.hasSeparateStandby(args[0], owner)
  await processStartedLater(${standby.pid})
  return owner
})
const read = records.readSharedCodexState
spyOn(records, "readSharedCodexState").mockImplementation(async (...args) => {
  const state = await read(...args)
  queueMicrotask(() => void beginStop())
  return state
})
const children = []
const spawn = standbys.spawnCodexEnvoyStandby
spyOn(standbys, "spawnCodexEnvoyStandby").mockImplementation((...args) => {
  const child = spawn(...args)
  appendFileSync(${JSON.stringify(marker)}, String(child.pid) + "\\n")
  const exited = Promise.withResolvers()
  child.once("exit", exited.resolve)
  children.push(exited.promise)
  return child
})
await runCodexEnvoyServer()
await Promise.all(children)
process.stdout.write(JSON.stringify({ spawned: existsSync(${JSON.stringify(marker)}), record: existsSync(${JSON.stringify(file)}) }))
await exitProcess(0)
`,
        ps,
      )
      const [code, stdout, stderr] = await settled(
        "the shutdown handoff's exit and output",
        Promise.all([
          server.exited,
          new Response(server.stdout).text(),
          new Response(server.stderr).text(),
        ]),
      )
      expect({ code, stderr }).toEqual({ code: 0, stderr: "" })
      expect(JSON.parse(stdout)).toEqual({ spawned: false, record: true })
      expect(existsSync(`${ps}.calls`)).toBe(true)
    } finally {
      server?.kill("SIGKILL")
      standby.kill("SIGKILL")
      if (existsSync(marker)) {
        for (const pid of readFileSync(marker, "utf8").trim().split("\n").map(Number)) {
          if (processRunning(pid)) process.kill(pid, "SIGKILL")
        }
      }
      await standby.exited
    }
  })
})

interface HeldServer {
  readonly server: Bun.Subprocess<"pipe", "pipe", "pipe">
  readonly ps: string
  readonly pids: string
  readonly entry: string
  writer: number | undefined
}

function heldServer(name: string): HeldServer {
  const { ps, pids } = psHangingOn(`ps-${name}`, process.pid)
  const data = join(root, name)
  const server = startEnvoyChannel(["--host", "codex"], ps, data)
  const entry = join(codexServersDirectory(data, process.pid), "1.json")
  return { server, ps, pids, entry, writer: undefined }
}

async function entryMadeFifo(held: HeldServer): Promise<void> {
  const ownStart = `-o lstart= -p ${held.server.pid} -ww`
  await until("the server's ownership, and its ps reads of the codex process", () => {
    if (!existsSync(held.entry)) return false
    if (!unanswered(held.pids).some((call) => call.asked === process.pid)) return false
    const calls = readFileSync(`${held.ps}.calls`, "utf8").split("\n")
    return calls.filter((call) => call === ownStart).length >= 2
  })
  rmSync(held.entry)
  expect(Bun.spawnSync(["mkfifo", held.entry]).exitCode).toBe(0)
}

function fifoWriter(fifo: string): number | false {
  try {
    return openSync(fifo, constants.O_WRONLY | constants.O_NONBLOCK)
  } catch (error) {
    if (hasErrnoCode(error, "ENXIO")) return false
    throw error
  }
}

async function teardownHeld(held: HeldServer): Promise<void> {
  held.writer = await until("the teardown's read of the server's entry", () => {
    return fifoWriter(held.entry)
  })
}

function release(held: HeldServer): void {
  if (held.writer !== undefined) closeSync(held.writer)
  held.server.kill("SIGKILL")
  killUnanswered(held.pids)
}

interface HeldTeardownState {
  owned: boolean
  argsSettled: boolean
  recordTaken: boolean
  teardown: boolean
}

async function writeTeardownRecords(data: string, thread: string): Promise<void> {
  const record = {
    codex_executable: null,
    codex_home: join(data, "home", ".codex"),
    codex_started: "ps:Sat Nov 21 22:00:00 2026",
    cwd: root,
    session_id: thread,
    source: "startup",
    transcript_path: "/rollout.jsonl",
  }
  await writeCodexSessionRecord(codexSessionRecordFile(data, process.pid), {
    ...record,
    codex_home: join(data, "process-wide-home"),
  })
  await writeSharedCodexRecord(sharedCodexRecordFile(data, process.pid, thread), {
    ...record,
    generation: "load-1",
  })
}

async function dispatchDuringHeldTeardown(
  data: string,
  ps: string,
  thread: string,
  ready: (state: HeldTeardownState) => boolean,
): Promise<{ answer: unknown; records: string; ran: unknown }> {
  const plugin = join(data, "plugin")
  const runs = join(data, "dispatch-runs")
  const recordsRead = join(data, "records-read")
  const watched = [
    codexSessionRecordFile(data, process.pid),
    sharedCodexRecordFile(data, process.pid, thread),
  ]
  mkdirSync(join(plugin, "dist"), { recursive: true })
  writeFileSync(
    join(plugin, "dist", "dispatch.js"),
    `import { appendFileSync } from "node:fs"\nappendFileSync(${JSON.stringify(runs)}, JSON.stringify({ home: process.env.CODEX_HOME, thread: process.env.CODEX_THREAD_ID }) + "\\n")\nconsole.log("dispatch completed")\n`,
  )
  const entry = join(moduleRoot, `${basename(data)}.ts`)
  writeFileSync(
    entry,
    `import { spyOn } from "bun:test"
import { appendFileSync } from "node:fs"
import * as fs from "node:fs/promises"
import * as owners from ${codexModule("codex-owner")}
import * as records from ${codexModule("codex-session-record")}
import { stopOnSignals } from ${codexModule("codex-process-reads")}
import { runCodexEnvoyServer } from ${codexModule("codex-server")}
const sharedness = records.sharedAppServerLater
spyOn(records, "sharedAppServerLater").mockImplementation(async (...args) => {
  const value = await sharedness(...args)
  process.send({ argsSettled: true })
  return value
})
const ended = records.sessionEnded
spyOn(records, "sessionEnded").mockImplementation(async (...args) => {
  process.send({ recordTaken: true })
  return ended(...args)
})
const elect = owners.waitForOwnership
spyOn(owners, "waitForOwnership").mockImplementation(async (...args) => {
  const owner = await elect(...args)
  process.send({ owned: owner !== undefined })
  return owner
})
const watched = new Set(${JSON.stringify(watched)})
const readFile = fs.readFile
spyOn(fs, "readFile").mockImplementation(async (file, ...args) => {
  if (watched.has(String(file))) appendFileSync(${JSON.stringify(recordsRead)}, String(file) + "\\n")
  return readFile(file, ...args)
})
spyOn(owners, "unregisterServer").mockImplementation(async () => {
  process.send({ teardown: true })
  await Promise.withResolvers().promise
})
stopOnSignals()
await runCodexEnvoyServer()
`,
  )
  const state: HeldTeardownState = {
    owned: false,
    argsSettled: false,
    recordTaken: false,
    teardown: false,
  }
  const server = Bun.spawn([process.execPath, "--preload", noProcPreload(ps), entry], {
    cwd: plugin,
    env: {
      HOME: join(data, "home"),
      PATH: process.env["PATH"] ?? "",
      PLUGIN_DATA: data,
      TMPDIR: socketDirectory(),
      ...NO_TRANSPILER_CACHE,
    },
    stdin: "pipe",
    stdout: "pipe",
    stderr: "pipe",
    ipc: (message) => Object.assign(state, message),
  })
  const replies = new Map<number, unknown>()
  let outputFailed = false
  let outputFailure: unknown
  const output = (async () => {
    let pending = ""
    for await (const chunk of server.stdout.pipeThrough(new TextDecoderStream())) {
      pending += chunk
      let end = pending.indexOf("\n")
      while (end !== -1) {
        const reply = JSON.parse(pending.slice(0, end)) as { id?: number }
        if (reply.id !== undefined) replies.set(reply.id, reply)
        pending = pending.slice(end + 1)
        end = pending.indexOf("\n")
      }
    }
  })().catch((error: unknown) => {
    outputFailed = true
    outputFailure = error
  })
  let errors = ""
  const stderr = (async () => {
    for await (const chunk of server.stderr.pipeThrough(new TextDecoderStream())) errors += chunk
  })()
  const request = async (id: number, method: string, params: unknown) => {
    server.stdin.write(`${JSON.stringify({ jsonrpc: "2.0", id, method, params })}\n`)
    await server.stdin.flush()
    return until(`the MCP answer to ${method}`, () => {
      if (outputFailed) throw outputFailure
      if (server.exitCode !== null) {
        throw new Error(`the MCP server exited ${server.exitCode}; its stderr: ${errors}`)
      }
      return replies.get(id)
    })
  }
  try {
    await request(1, "initialize", {
      protocolVersion: "2024-11-05",
      capabilities: {},
      clientInfo: { name: basename(data), version: "1" },
    })
    server.stdin.write('{"jsonrpc":"2.0","method":"notifications/initialized"}\n')
    await until("the server's state before the stop", () => ready(state))
    server.kill("SIGTERM")
    await until("the held teardown, with the arguments read settled", () => {
      return state.teardown && state.argsSettled
    })
    writeFileSync(recordsRead, "")
    const answer = await request(2, "tools/call", {
      name: "dispatch",
      arguments: { args: ["whoami"] },
      _meta: { threadId: thread },
    })
    return {
      answer,
      records: readFileSync(recordsRead, "utf8"),
      ran: JSON.parse(readFileSync(runs, "utf8")),
    }
  } finally {
    server.kill("SIGKILL")
    await Promise.allSettled([server.exited, output, stderr])
  }
}

describe("a Codex MCP request during held teardown", () => {
  test("does not use arguments settled by shutdown as a process-wide record fact", async () => {
    const data = join(root, "stopped-args-request")
    const thread = "s-stopped-args"
    const pids = `${data}.pids`
    const ps = standInPs(
      "ps-stopped-args",
      `if [ "$2" = args= ] && [ "$4" = ${process.pid} ]; then ${recordsCall(pids)}; fi\n${ANSWERS}`,
    )
    await writeTeardownRecords(data, thread)
    try {
      const ready = (state: HeldTeardownState): boolean =>
        state.owned && unanswered(pids).some((call) => call.asked === process.pid)
      const { answer, records, ran } = await dispatchDuringHeldTeardown(data, ps, thread, ready)
      expect(answer).toMatchObject({
        result: { content: [{ type: "text", text: "dispatch completed\n[exit 0]" }] },
      })
      expect(records).toBe(`${sharedCodexRecordFile(data, process.pid, thread)}\n`)
      expect(ran).toEqual({ home: join(data, "home", ".codex"), thread })
    } finally {
      killUnanswered(pids)
    }
  })

  test("uses process facts known before the stop for the process-wide record", async () => {
    const data = join(root, "known-facts-request")
    const thread = "s-known-facts"
    await writeTeardownRecords(data, thread)
    await markSessionEnded(data, process.pid, thread)
    const ready = (state: HeldTeardownState): boolean =>
      state.owned && state.argsSettled && state.recordTaken
    const { answer, records, ran } = await dispatchDuringHeldTeardown(data, own, thread, ready)
    expect(answer).toMatchObject({
      result: { content: [{ type: "text", text: "dispatch completed\n[exit 0]" }] },
    })
    expect(ran).toEqual({ home: join(data, "process-wide-home"), thread })
    expect(records).toBe(`${codexSessionRecordFile(data, process.pid)}\n`)
  })
})

describe("with no /proc and a ps that never answers, a SIGTERM to the server during its teardown", () => {
  test("that the end of stdin began leaves no ps it started running", async () => {
    const held = heldServer("held-stdin-end")
    try {
      await entryMadeFifo(held)
      held.server.stdin.end()
      await teardownHeld(held)
      const tookMs = await exitAfter(held.server, "SIGTERM")
      expect(unanswered(held.pids).filter((call) => processRunning(call.ps))).toEqual([])
      expect(tookMs).toBeLessThan(STOP_EXIT_MS)
    } finally {
      release(held)
    }
  })

  test("that a first SIGTERM began leaves no ps it started running", async () => {
    const held = heldServer("held-second-signal")
    try {
      await entryMadeFifo(held)
      held.server.kill("SIGTERM")
      await teardownHeld(held)
      const tookMs = await exitAfter(held.server, "SIGTERM")
      expect(unanswered(held.pids).filter((call) => processRunning(call.ps))).toEqual([])
      expect(tookMs).toBeLessThan(STOP_EXIT_MS)
    } finally {
      release(held)
    }
  })

  test("once every ps it started has ended ends it at once, by that signal", async () => {
    const held = heldServer("held-ps-ended")
    try {
      await entryMadeFifo(held)
      held.server.stdin.end()
      await teardownHeld(held)
      await until("every ps the server started to end", () => {
        return unanswered(held.pids).every((call) => !processRunning(call.ps))
      })
      const tookMs = await exitAfter(held.server, "SIGTERM")
      expect(held.server.signalCode).toBe("SIGTERM")
      expect(tookMs).toBeLessThan(LATER_SIGNAL_EXIT_MS)
    } finally {
      release(held)
    }
  })
})

describe("with no /proc and a ps that never answers, a SIGTERM to a standby the hook started", () => {
  test("before its election leaves no ps it started running, and it exits 0", async () => {
    const data = join(root, "standby-early-signal")
    const liveThread = "s-standby-early"
    const started = "ps:Sat Nov 21 22:00:00 2026"
    const servers = codexServersDirectory(data, process.pid)
    const owner = Bun.spawn(["sleep", "300"])
    const pids = join(root, "ps-standby-early.pids")
    const ownerAsked = join(root, "standby-early-owner-asked")
    const signalled = join(root, "standby-early-signalled")
    const limits = join(root, "standby-early-limits")
    const ps = standInPs(
      "ps-standby-early",
      `if [ "$4" = ${owner.pid} ]; then ${recordsCall(pids)}; fi\n` +
        `while [ -e ${shellWord(ownerAsked)} ] && [ ! -e ${shellWord(signalled)} ]; do sleep 0.01; done\n` +
        `if [ "$4" != ${process.pid} ]; then exit; fi\n` +
        ANSWERS,
    )
    const standbyReads =
      'import { appendFileSync, writeFileSync } from "node:fs"\n' +
      "const { spawn, spawnSync } = psReads\n" +
      "psReads.spawn = (argv) => {\n" +
      `  writeFileSync(${JSON.stringify(ownerAsked)}, "")\n` +
      "  return spawn(argv)\n" +
      "}\n" +
      "psReads.spawnSync = (file, args, options) => {\n" +
      `  appendFileSync(${JSON.stringify(limits)}, \`\${options.timeout}\\n\`)\n` +
      "  return spawnSync(file, args, { ...options, timeout: undefined })\n" +
      "}\n"
    let standby: Bun.Subprocess<"pipe", "pipe", "pipe"> | undefined
    try {
      await writeTeardownRecords(data, liveThread)
      await markCodexServerStopping(servers, await registerServer(servers, owner.pid, started))
      standby = startEnvoyChannel(
        ["--codex-standby", String(process.pid), started, "--from-hook"],
        ps,
        data,
        standbyReads,
      )
      await until("the standby's ps read of the owner's start", () =>
        unanswered(pids).some((call) => call.asked === owner.pid),
      )
      standby.kill("SIGTERM")
      const sentAt = performance.now()
      writeFileSync(signalled, "")
      await settled("the standby's exit once it was sent SIGTERM", standby.exited)
      const tookMs = performance.now() - sentAt
      expect(unanswered(pids).filter((call) => processRunning(call.ps))).toEqual([])
      expect(tookMs).toBeLessThan(STOP_EXIT_MS)
      expect(standby.exitCode).toBe(0)
      const asked = readFileSync(limits, "utf8").trimEnd().split("\n").map(Number)
      const wrong = asked.filter((ms) => !(ms > SLOWEST_GOOD_PS_MS && ms < LONGEST_PS_LIMIT_MS))
      expect(wrong).toEqual([])
    } finally {
      standby?.kill("SIGKILL")
      owner.kill("SIGKILL")
      killUnanswered(pids)
      writeFileSync(signalled, "")
    }
  })
})
