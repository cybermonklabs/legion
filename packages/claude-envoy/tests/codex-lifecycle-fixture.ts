import { expect } from "bun:test"
import { readFile, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { until } from "@legion/test-fixtures/wait"
import { codexPhaseNewsDirectory, type PhaseSource } from "../src/legion/codex-phase-news"
import { neverEnds, registration, startPhaseFixture, threadId } from "./codex-role-fixture"
import { collected } from "./row-deadline"

export type Routes = Readonly<Record<string, (body: unknown) => Response | Promise<Response>>>

export const databaseIn = (home: string): string =>
  join(codexPhaseNewsDirectory(home, threadId), "phase-inputs.sqlite")

export const sourceIn = (home: string, generation = registration.generation): PhaseSource => ({
  home,
  sessionID: threadId,
  claimToken: registration.claimToken,
  generation,
  retryLockedUntil: neverEnds,
})

export async function markThread(directory: string): Promise<string> {
  const marker = join(directory, `thread-${registration.generation}.json`)
  const { claimToken } = registration
  const transcriptPath = join(directory, "sessions", `${threadId}.jsonl`)
  await writeFile(marker, JSON.stringify({ threadId, transcriptPath }), { mode: 0o600 })
  await writeFile(`${marker}.role`, JSON.stringify({ threadId, claimToken }), { mode: 0o600 })
  return marker
}

export async function startLifecycle(
  home: string,
  routes: Routes = {},
  options: { readonly env?: Record<string, string>; readonly lifecyclePreload?: string } = {},
) {
  const answers: Routes = {
    register: () => Response.json(registration),
    ready: () => new Response(null, { status: 204 }),
    owed: () => Response.json({ owes: true, work: "the implementation" }),
    task: () => Response.json({ task: "" }),
    "turn-ask": () => Response.json({ start: true }),
    ...routes,
  }
  const daemon = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    async fetch(request) {
      const answer = answers[new URL(request.url).pathname.replace("/legion/v1/claims/", "")]
      return answer?.(await request.json()) ?? new Response(null, { status: 404 })
    },
  })
  try {
    const role = await startPhaseFixture({
      home,
      daemon: daemon.url.origin,
      generation: registration.generation,
      ...options,
    })
    return {
      ...role,
      async [Symbol.asyncDispose]() {
        await role.kill()
        await daemon.stop(true)
      },
    }
  } catch (error) {
    await daemon.stop(true)
    throw error
  }
}

export interface HeldLock extends AsyncDisposable {
  release(): Promise<void>
}

export async function lockFromAnotherProgram(
  home: string,
  { begin = "BEGIN EXCLUSIVE", heldAfterReleaseMs = 0 } = {},
): Promise<HeldLock> {
  const holder = Bun.spawn(
    [
      process.execPath,
      "-e",
      `
const { Database } = require("bun:sqlite")
const database = new Database(${JSON.stringify(databaseIn(home))})
database.exec("PRAGMA busy_timeout = 5000; ${begin}")
process.stdout.write("held")
await Bun.stdin.text()
Bun.sleepSync(${heldAfterReleaseMs})
database.close()
`,
    ],
    { stdin: "pipe", stdout: "pipe", stderr: "inherit" },
  )
  const said = collected(holder.stdout)
  await until("another program to hold the phase database", () => said.text() === "held")
  return {
    async release() {
      await holder.stdin.end()
      expect(await holder.exited).toBe(0)
    },
    async [Symbol.asyncDispose]() {
      holder.kill()
      await holder.exited
    },
  }
}

export interface Refusals {
  readonly preload: string
  readonly count: () => Promise<number>
}

export async function recordRefusals(directory: string): Promise<Refusals> {
  const record = join(directory, "refusals")
  const preload = join(directory, "record-refusals.ts")
  await writeFile(record, "")
  await writeFile(
    preload,
    `
import { Database } from "bun:sqlite"
import { appendFileSync } from "node:fs"
const { exec } = Database.prototype
Database.prototype.exec = function (...args) {
  try {
    return exec.apply(this, args)
  } catch (error) {
    if (error.code === "SQLITE_BUSY") appendFileSync(${JSON.stringify(record)}, "refused\\n")
    throw error
  }
}
`,
  )
  return {
    preload,
    count: async () => (await readFile(record, "utf8")).split("\n").length - 1,
  }
}

export async function endsBeforeMoreTries(
  exited: Promise<unknown>,
  refused: Refusals,
): Promise<boolean> {
  let ended = false
  void exited.then(() => {
    ended = true
  })
  const before = await refused.count()
  await until(
    "the program to end or to go on trying",
    async () => ended || (await refused.count()) >= before + 4,
  )
  return ended
}
