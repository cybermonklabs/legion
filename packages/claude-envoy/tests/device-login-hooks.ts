// A hook's read with this machine's device login, as the hook rows meet it: a login whose first
// refresh is never answered in time, so only a process still running when the refresh is sent
// again keeps the login; a record of the broker requests a hook's own process makes; and the row
// that ends a hook while it waits on the detached reader, as its host would.

import { expect } from "bun:test"
import { existsSync, readdirSync, readFileSync } from "node:fs"
import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises"
import { join } from "node:path"
import {
  type DeviceLoginBroker,
  stubDeviceLoginBroker,
  writeDeviceLoginFile,
} from "@legion/cipher-client/test/device-logins"
import { TRADE_ATTEMPT_VARIABLE } from "@legion/cipher-client/token-client"
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root"
import { settled, until } from "@legion/test-fixtures/wait"
import { READER_LOCK, READER_OUTCOME } from "../hooks/detached-reader"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

/**
 * A device login at `login`, with no access token kept, so its first trade refreshes it, made at a
 * stand-in broker that holds each refresh's answer until it has been sent two
 * (`refreshesBeforeAnswer`): the first answer stands for one that never reached its client. The
 * refresh's own bound (`BROKER_REQUEST_MS`, half the trade attempt, which `env` names as
 * `attemptMs`) then sends it again with the same refresh token, and that answer is kept. A process
 * that exits before that bound has spent the refresh token and kept nothing, and its lock stays.
 */
export async function loginRefreshedOnSecondSend(
  login: string,
  attemptMs: number,
): Promise<{
  readonly broker: DeviceLoginBroker
  readonly refreshToken: string
  readonly env: Readonly<Record<string, string>>
}> {
  const broker = stubDeviceLoginBroker({ refreshesBeforeAnswer: 2 })
  const { refreshToken } = await writeDeviceLoginFile(login, broker.url)
  return {
    broker,
    refreshToken,
    env: {
      AGENT_SECRETS_URL: broker.url,
      AGENT_SECRETS_MACHINE_IDENTITY: "device-login",
      AGENT_SECRETS_DEVICE_LOGIN_FILE: login,
      [TRADE_ATTEMPT_VARIABLE]: String(attemptMs),
    },
  }
}

/** What became of the login at `login` that `loginRefreshedOnSecondSend` made: how many refreshes
 *  `broker` was sent and minted, whether the file now holds the second's answer in place of the
 *  refresh token it was made with, and whether a lock is left beside it. */
export async function keptLogin(
  login: string,
  broker: DeviceLoginBroker,
  refreshToken: string,
): Promise<{
  readonly refreshesSent: number
  readonly minted: number
  readonly secondAnswerKept: boolean
  readonly lockLeft: boolean
}> {
  const kept = JSON.parse(await readFile(login, "utf8")) as Record<string, unknown>
  return {
    refreshesSent: broker.refreshes.length,
    minted: broker.loginTokens.length,
    secondAnswerKept:
      kept["refresh_token"] !== refreshToken &&
      broker.loginTokens[1] !== undefined &&
      kept["access_token"] === broker.loginTokens[1],
    lockLeft: existsSync(`${login}.lock`),
  }
}

/** What `keptLogin` reads of a process that kept the refreshed login and let go of its lock. */
export const KEPT_ON_SECOND_SEND = {
  refreshesSent: 2,
  minted: 2,
  secondAnswerKept: true,
  lockLeft: false,
} as const

/** Settles once the session's detached reader under `state` has written what it read and let go
 *  of the session's reader lock, so a row removes nothing it still writes to. */
export async function readerDone(state: string, session: string): Promise<void> {
  const directory = join(state, "sessions", session)
  await until(
    "the reader's outcome written and its lock let go",
    () => existsSync(join(directory, READER_OUTCOME)) && !existsSync(join(directory, READER_LOCK)),
  )
}

/**
 * A `--preload` that records each request a process makes to the broker its environment names
 * (`AGENT_SECRETS_URL`), one `<pid> <url>` line in the file `HOOK_BROKER_FETCHES` names, and the
 * file it records to. Only the process given the preload records: a process it starts runs without
 * it. Bun loads a preload as a module, so it is written where Bun can load one from
 * (`bunModuleRoot`). `remove` deletes both.
 */
export async function brokerRequestRecorder(): Promise<{
  readonly preload: string
  readonly env: Readonly<Record<string, string>>
  requests(): Promise<string[]>
  remove(): Promise<void>
}> {
  const directory = await mkdtemp(join(bunModuleRoot(), "claude-envoy-broker-requests-"))
  const preload = join(directory, "record-broker-requests.ts")
  const record = join(directory, "requests.txt")
  await writeFile(
    preload,
    [
      `import { appendFileSync } from "node:fs"`,
      `const broker = process.env["AGENT_SECRETS_URL"] ?? ""`,
      `const record = process.env["HOOK_BROKER_FETCHES"] ?? ""`,
      `const original = globalThis.fetch`,
      `const recording = (input: string | URL | Request, init?: RequestInit) => {`,
      `  const url = typeof input === "string" ? input : input instanceof URL ? input.href : input.url`,
      `  if (broker !== "" && record !== "" && url.startsWith(broker)) appendFileSync(record, process.pid + " " + url + "\\n")`,
      `  return original(input, init)`,
      `}`,
      `globalThis.fetch = Object.assign(recording, original)`,
      "",
    ].join("\n"),
  )
  return {
    preload,
    env: { HOOK_BROKER_FETCHES: record },
    requests: async () =>
      (await readFile(record, "utf8").catch(() => "")).split("\n").filter((line) => line !== ""),
    remove: () => rm(directory, { recursive: true, force: true }),
  }
}

/** Process `pid`'s parent pid and whether it still runs (no zombie), from `/proc/<pid>/stat`;
 *  undefined once no process has that pid. */
function procStat(pid: number): { readonly parent: number; readonly running: boolean } | undefined {
  let stat: string
  try {
    stat = readFileSync(`/proc/${pid}/stat`, "utf8")
  } catch {
    return undefined
  }
  const fields = stat.slice(stat.lastIndexOf(")") + 2).split(" ")
  const state = fields[0] ?? ""
  return { parent: Number(fields[1]), running: !state.startsWith("Z") && !state.startsWith("X") }
}

/**
 * `root` and each process whose parent chain leads to it, read from every `/proc/<pid>/stat`: the
 * processes runs of Claude Code 2.1.332, 2.1.336, 2.1.339, 2.1.347, 2.1.351 and 2.1.352 sent
 * SIGTERM at a hook's timeout, a child in a session of its own included. A scan of /proc, since
 * that walk by parent pid is the host's own rule this row holds a hook to.
 */
export function processTree(root: number): number[] {
  const parents = new Map<number, number>()
  for (const entry of readdirSync("/proc")) {
    if (!/^\d+$/.test(entry)) continue
    const stat = procStat(Number(entry))
    if (stat !== undefined) parents.set(Number(entry), stat.parent)
  }
  const tree = [root]
  for (let at = 0; at < tree.length; at++) {
    for (const [pid, parent] of parents) {
      if (parent === tree[at] && !tree.includes(pid)) tree.push(pid)
    }
  }
  return tree
}

/**
 * The row for a hook whose read uses the device login, ended by its host while it still waits on
 * the session's detached reader: `tree`, SIGTERM to every process whose parent chain leads to the
 * hook, as the runs of Claude Code named at `processTree` did at a hook's timeout; `group`,
 * SIGKILL to the hook's process group, as Codex's source does at a timeout or a cancel
 * (codex-rs/hooks/src/engine/command_runner.rs, `ProcessTreeGuard`). The hook (`args`, after
 * `bun`, with `input` on stdin) runs in a group of its own, as both hosts start one. Once the
 * reader holds the session's lock and the hook still runs, the reader must be no process of the
 * hook's tree; after the kill, the hook's own process must have sent the broker nothing, and the
 * reader must send the refresh again (6 s on), keep its answer and let go of the login's lock.
 */
export async function hostKillsWaitingHook(options: {
  readonly name: string
  readonly args: readonly string[]
  readonly input: Readonly<Record<string, unknown>>
  readonly scratch: string
  readonly dispatchUrl: string
  readonly session: string
  readonly kill: "tree" | "group"
}): Promise<void> {
  const state = join(options.scratch, "state")
  const login = join(options.scratch, "legion", "device-login.json")
  const { broker, refreshToken, env } = await loginRefreshedOnSecondSend(login, 12_000)
  const recorder = await brokerRequestRecorder()
  const waitForReader = join(import.meta.dir, "await-detached-reader.ts")
  let stopHook: (() => void) | undefined
  try {
    const args = ["--preload", waitForReader, "--preload", recorder.preload, ...options.args]
    const run = Bun.spawn([process.execPath, ...args], {
      env: {
        PATH: process.env["PATH"] ?? "",
        ...NO_TRANSPILER_CACHE,
        HOME: options.scratch,
        DISPATCH_STATE_DIR: state,
        DISPATCH_URL: options.dispatchUrl,
        ...env,
        ...recorder.env,
      },
      stdin: new TextEncoder().encode(JSON.stringify(options.input)),
      stdout: "ignore",
      stderr: "ignore",
      detached: true,
    })
    stopHook = () => run.kill("SIGKILL")
    const lock = join(state, "sessions", options.session, READER_LOCK)
    const reader = await until(`the reader's lock while ${options.name} still waits`, () => {
      if (procStat(run.pid)?.running !== true) {
        throw new Error(`${options.name} ended before the reader held the session's lock`)
      }
      return existsSync(lock) && Number(readFileSync(lock, "utf8"))
    })
    const tree = processTree(run.pid)
    expect(tree, `${options.name}'s process tree`).not.toContain(reader)
    if (options.kill === "group") {
      process.kill(-run.pid, "SIGKILL")
    } else {
      for (const pid of tree) {
        try {
          process.kill(pid, "SIGTERM")
        } catch {
          // The process ended before its signal.
        }
      }
    }
    await settled(`${options.name}'s end`, run.exited)
    expect(run.signalCode, `${options.name}'s end signal`).toBe(
      options.kill === "group" ? "SIGKILL" : "SIGTERM",
    )
    expect(await recorder.requests(), `broker requests of ${options.name}'s own process`).toEqual(
      [],
    )
    await until("the device login kept by the reader", async () => {
      const kept = JSON.parse(await readFile(login, "utf8")) as Record<string, unknown>
      return kept["refresh_token"] !== refreshToken && !existsSync(`${login}.lock`)
    })
    await readerDone(state, options.session)
    expect(await keptLogin(login, broker, refreshToken)).toEqual(KEPT_ON_SECOND_SEND)
  } finally {
    stopHook?.()
    broker.stop()
    await recorder.remove()
  }
}
