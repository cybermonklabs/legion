import { beforeAll, expect } from "bun:test"
import { chmodSync, existsSync, readFileSync, writeFileSync } from "node:fs"
import { basename, join, resolve } from "node:path"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root"
import { processEnded, processRunning } from "@legion/test-fixtures/process-end"
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories"
import { settled } from "@legion/test-fixtures/wait"
import { shellWord } from "../src/send-arguments"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

export const packageRoot = resolve(import.meta.dir, "..")

// The stand-in never answers, and exec leaves no grandchild. Even if the controller
// loses its timeout, the stand-in exits at the hook's published limit, not the Bun guard.
export const UNANSWERED_PS = 'printf "%s\\n" "$$" >> "$0.unanswered"\nexec sleep 20'

const SHORT_PS_TIMEOUT_MS = 300

interface HookOptions {
  readonly preload?: string
  readonly whileRunning?: (hook: Pick<Bun.Subprocess, "exitCode" | "signalCode">) => Promise<void>
}

type HookInput = Readonly<Record<string, unknown>>
type HookEnv = Readonly<Record<string, string>>

interface PsRead {
  readonly field: string
  readonly pid?: number
  readonly requestedMs?: number
  readonly reaped?: boolean
}

function psReadReport(path: string, allowIncomplete = false): PsRead[] {
  let text: string
  try {
    text = readFileSync(path, "utf8").trimEnd()
  } catch (error) {
    if (allowIncomplete || hasErrnoCode(error, "ENOENT")) return []
    throw error
  }
  const reads: PsRead[] = []
  if (text === "") return reads
  for (const line of text.split("\n")) {
    try {
      reads.push(JSON.parse(line))
    } catch (error) {
      if (!allowIncomplete) throw error
    }
  }
  return reads
}

/** Run the real hook against a process table without /proc. Only tests that opt in move its clock. */
export function noProcFixture() {
  const root = temporaryDirectory("codex-no-proc")
  const moduleRoot = temporaryDirectory("codex-no-proc-preload", { root: bunModuleRoot() })

  function standInPs(name: string, body: string): string {
    const path = join(root, name)
    writeFileSync(path, `#!/bin/sh\necho "$*" >> ${shellWord(`${path}.calls`)}\n${body}\n`)
    chmodSync(path, 0o755)
    return path
  }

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

  function noProcPreload(ps: string, more = ""): string {
    const preload = join(moduleRoot, `no-proc-preload-${basename(ps)}.ts`)
    writeFileSync(
      preload,
      `import { processReads } from ${JSON.stringify(join(packageRoot, "src", "session-identity.ts"))}\n` +
        `import { psReads } from ${JSON.stringify(join(packageRoot, "src", "codex", "codex-process-reads.ts"))}\n` +
        `processReads.hasProc = false\nprocessReads.proc = ${JSON.stringify(join(root, "no-proc"))}\n` +
        `psReads.ps = ${JSON.stringify(ps)}\n${more}`,
    )
    return preload
  }

  async function runCodexHook(
    event: "session-start" | "session-end",
    input: HookInput,
    ps: string,
    data: string,
    env: HookEnv = {},
    options: HookOptions = {},
  ): Promise<{ exitCode: number; stdout: string; stderr: string }> {
    const preload = noProcPreload(ps, options.preload)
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
    try {
      const output = Promise.all([
        hook.exited,
        new Response(hook.stdout).text(),
        new Response(hook.stderr).text(),
      ])
      await options.whileRunning?.(hook)
      const [exitCode, stdout, stderr] = await settled(
        "the hook's exit and everything it printed",
        output,
      )
      return { exitCode, stdout, stderr }
    } finally {
      if (hook.exitCode === null && hook.signalCode === null) hook.kill("SIGKILL")
      await hook.exited
    }
  }

  async function runTimedPsHook(
    input: HookInput,
    ps: string,
    data: string,
    unansweredField: "lstart" | "args",
    env: HookEnv = {},
  ) {
    const entered = `${ps}.unanswered`
    const report = `${ps}.reads`
    const preload = `
import { appendFileSync, existsSync, readFileSync } from "node:fs"
const entered = ${JSON.stringify(entered)}
const report = ${JSON.stringify(report)}
const record = (read) => appendFileSync(report, JSON.stringify(read) + "\\n")
// Unexpected asynchronous lookups still run for real, but cannot bypass the report or cleanup.
const spawn = psReads.spawn
psReads.spawn = (argv) => {
  const child = spawn(argv)
  record({ field: argv[2], pid: child.pid })
  return child
}
const spawnSync = psReads.spawnSync
let elapsed = 0
Object.defineProperty(performance, "now", { value: () => elapsed })
psReads.spawnSync = (command, argv, options) => {
  const field = argv[1]
  const requestedMs = options.timeout
  if (!Number.isSafeInteger(requestedMs) || requestedMs <= 0) {
    record({ field, requestedMs })
    throw new Error(\`ps requested an invalid timeout: \${requestedMs}\`)
  }
  const held = field === ${JSON.stringify(`${unansweredField}=`)}
  const result = spawnSync(command, argv, held
    ? { ...options, timeout: Math.min(requestedMs, ${SHORT_PS_TIMEOUT_MS}) }
    : options)
  const enteredUnanswered = held && existsSync(entered) &&
    result.pid > 0 && readFileSync(entered, "utf8").split("\\n").includes(String(result.pid))
  const error = result.error?.code ?? null
  let reaped = false
  if (result.pid > 0) {
    try {
      process.kill(result.pid, 0)
    } catch (failure) {
      if (failure.code !== "ESRCH") throw failure
      reaped = true
    }
    if (enteredUnanswered && error === "ETIMEDOUT" && reaped) elapsed += requestedMs
  }
  record({ field, requestedMs, pid: result.pid, status: result.status,
    stdout: result.stdout?.trim() ?? "", error, enteredUnanswered, reaped })
  return result
}
`
    let reads: PsRead[] | undefined
    try {
      const result = await runCodexHook("session-start", input, ps, data, env, { preload })
      reads = psReadReport(report)
      const fields = unansweredField === "args" ? ["lstart=", "args="] : ["lstart="]
      expect(reads.map(({ field, requestedMs }) => [field, requestedMs])).toEqual(
        fields.map((field) => [field, 12_500]),
      )
      if (unansweredField === "args") {
        expect(reads[0]).toMatchObject({
          status: 0,
          error: null,
          stdout: expect.stringMatching(/\S/),
        })
      }
      expect(reads.at(-1)).toMatchObject({
        status: null,
        error: "ETIMEDOUT",
        stdout: "",
        enteredUnanswered: true,
        reaped: true,
      })
      return result
    } finally {
      // The branch log also covers a synchronous call that did not return to the preload.
      const pids = new Set(
        existsSync(entered) ? readFileSync(entered, "utf8").trimEnd().split("\n").map(Number) : [],
      )
      // A killed hook can leave a partial final row. Clean up the PIDs already known.
      for (const { pid, reaped } of reads ?? psReadReport(report, true)) {
        if (pid === undefined) continue
        if (reaped) pids.delete(pid)
        else pids.add(pid)
      }
      for (const pid of pids) {
        if (!Number.isSafeInteger(pid) || pid <= 0 || !processRunning(pid)) continue
        await endUnansweredPs(pid)
      }
    }
  }

  return {
    root,
    moduleRoot,
    standInPs,
    answering,
    hanging,
    slow,
    own,
    noProcPreload,
    runCodexHook,
    runTimedPsHook,
  }
}

async function endUnansweredPs(pid: number): Promise<void> {
  try {
    process.kill(pid, "SIGKILL")
  } catch (error) {
    if (!hasErrnoCode(error, "ESRCH")) throw error
  }
  await processEnded(pid)
}
