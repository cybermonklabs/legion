// A hook's read with this machine's device login, as the hook rows meet it: a login whose first
// refresh is never answered in time, so only a process still running when the refresh is sent
// again keeps the login, and a record of the broker requests a hook's own process makes.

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

/** Settles once the login at `login` holds an answer in place of `refreshToken` and no lock is
 *  beside it: a detached process, which the row did not start and cannot await, saves it. The
 *  caller bounds the wait (`settled`). */
export async function loginSaved(login: string, refreshToken: string): Promise<void> {
  for (;;) {
    const kept = await readFile(login, "utf8").then(
      (text) => JSON.parse(text) as Record<string, unknown>,
      () => undefined,
    )
    if (
      kept !== undefined &&
      kept["refresh_token"] !== refreshToken &&
      !existsSync(`${login}.lock`)
    ) {
      return
    }
    await Bun.sleep(50)
  }
}

/** Settles once the session's detached reader under `state` has written what it read and let go
 *  of the session's reader lock, so a row removes nothing it still writes to. The caller bounds
 *  the wait (`settled`). */
export async function readerDone(state: string, session: string): Promise<void> {
  const directory = join(state, "sessions", session)
  while (
    !existsSync(join(directory, "answers-refresh.json")) ||
    existsSync(join(directory, "answers-refresh.lock"))
  ) {
    await Bun.sleep(50)
  }
}

/** Settles once `stream` has carried `text`, and fails once it ended without it. */
export async function printed(
  stream: { readonly text: () => string; readonly ended: Promise<string> },
  text: string,
): Promise<void> {
  let ended = false
  void stream.ended.then(() => {
    ended = true
  })
  while (!stream.text().includes(text)) {
    if (ended) throw new Error(`the stream ended without ${JSON.stringify(text)}`)
    await Bun.sleep(20)
  }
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
  readonly record: string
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
      '  if (broker !== "" && record !== "" && url.startsWith(broker)) appendFileSync(record, `${process.pid} ${url}\\n`)',
      `  return original(input, init)`,
      `}`,
      `globalThis.fetch = Object.assign(recording, original)`,
      "",
    ].join("\n"),
  )
  return {
    preload,
    record,
    env: { HOOK_BROKER_FETCHES: record },
    requests: async () =>
      (await readFile(record, "utf8").catch(() => "")).split("\n").filter((line) => line !== ""),
    remove: () => rm(directory, { recursive: true, force: true }),
  }
}

/**
 * `root` and each process whose parent chain leads to it, read from every `/proc/<pid>/stat`: the
 * processes a run of Claude Code 2.1.332 to 2.1.352 sent SIGTERM at a hook's timeout, a child in a
 * session of its own included. A scan of /proc, since that walk by parent pid is the host's own
 * rule this row holds a hook to.
 */
export function processTree(root: number): number[] {
  const parents = new Map<number, number>()
  for (const entry of readdirSync("/proc")) {
    if (!/^\d+$/.test(entry)) continue
    try {
      const stat = readFileSync(`/proc/${entry}/stat`, "utf8")
      parents.set(Number(entry), Number(stat.slice(stat.lastIndexOf(")") + 2).split(" ")[1]))
    } catch {
      // The process ended while the scan ran.
    }
  }
  const tree = [root]
  for (let at = 0; at < tree.length; at++) {
    for (const [pid, parent] of parents) {
      if (parent === tree[at] && !tree.includes(pid)) tree.push(pid)
    }
  }
  return tree
}
