import { mkdirSync, mkdtempSync, rmSync, symlinkSync, writeFileSync } from "node:fs"
import { join, resolve } from "node:path"
import { fileURLToPath } from "node:url"
import {
  CODEX_PROCESS_MARKER,
  captureCodexLaunch,
  codexLaunchDirectory,
  setCodexThreadAdmission,
} from "@legion/envoy-client/codex-dispatch"
import { readStandinBody } from "@legion/test-fixtures/standin-body"
import { shellWord } from "../src/send-arguments"

export const FIXTURE_CODEX_THREAD = "11111111-1111-7111-8111-111111111111"
export const FIXTURE_OTHER_CODEX_THREAD = "22222222-2222-7222-8222-222222222222"

export function codexFixtureCommand(
  root: string,
  argv: readonly string[],
  env: Readonly<Record<string, string>>,
  threads = [FIXTURE_CODEX_THREAD],
) {
  const directory = mkdtempSync(join(root, "launch-"))
  const command = join(directory, "codex")
  symlinkSync(process.execPath, command)
  return {
    command,
    args: [fileURLToPath(import.meta.url), directory, JSON.stringify(threads), ...argv],
    env: { ...env, [CODEX_PROCESS_MARKER]: crypto.randomUUID() },
  }
}

// The shell must keep its PID while the hooks, channels and detached
// standbys come and go. Record that shell before it starts the first child.
export function codexShellFixture(root: string, threads: string[] = []) {
  const directory = mkdtempSync(join(root, "launch-"))
  const command = join(directory, "codex")
  symlinkSync("/bin/sh", command)
  const setup = [
    process.execPath,
    fileURLToPath(import.meta.url),
    directory,
    JSON.stringify(threads),
    "--parent",
  ]
  return {
    command,
    directory,
    env: { [CODEX_PROCESS_MARKER]: crypto.randomUUID() },
    script: (body: string) => `${setup.map(shellWord).join(" ")} || exit 1; ${body}`,
  }
}

// The fault tests use the test runner as their simulated app server.
// Scope launch discovery to that process and use real thread admission files.
export function simulatedCodexLaunch(directory: string, pid: number, threads: string[]) {
  const launch = captureCodexLaunch(pid, crypto.randomUUID(), directory)
  for (const thread of threads) setCodexThreadAdmission(directory, thread, true)
  return `
    import * as dispatchLaunch from ${JSON.stringify(resolve(import.meta.dir, "../../envoy-client/src/codex-dispatch.ts"))}
    const fixtureLaunch = ${JSON.stringify(launch)}
    spyOn(dispatchLaunch, "nearestCodexLaunch").mockReturnValue({ launch: fixtureLaunch })
    spyOn(dispatchLaunch, "codexLaunchForPid").mockImplementation((pid) =>
      pid === fixtureLaunch.pid ? fixtureLaunch : undefined)
  `
}

export function codexFixtureRelay(directory: string, executable: string) {
  const server = Bun.serve({
    unix: join(directory, "relay.sock"),
    async fetch(request) {
      const { pathname } = new URL(request.url)
      const read = await readStandinBody(request)
      if (read.refusal !== undefined) return read.refusal
      const { thread, text, messageId } = read.body
      if (typeof thread !== "string") return new Response(null, { status: 400 })
      if (pathname === "/inbox") return new Response(null, { status: 204 })
      if (pathname !== "/queue" || typeof text !== "string" || typeof messageId !== "string") {
        return new Response(null, { status: 400 })
      }
      const packet = {
        id: 1,
        method: "thread/queue/add",
        params: { threadId: thread, input: [{ text }], clientUserMessageId: messageId },
      }
      const app = Bun.spawn([executable, "app-server"], {
        stdin: new TextEncoder().encode(`${JSON.stringify(packet)}\n`),
        stdout: "pipe",
      })
      const reply = (await new Response(app.stdout).json()) as { id?: number }
      return new Response(null, { status: (await app.exited) === 0 && reply.id === 1 ? 204 : 500 })
    },
  })
  return async () => {
    await server.stop(true)
  }
}

if (import.meta.main) {
  const [directory, ids, executable, ...args] = process.argv.slice(2)
  const marker = process.env[CODEX_PROCESS_MARKER]
  if (
    directory === undefined ||
    ids === undefined ||
    marker === undefined ||
    executable === undefined
  ) {
    throw new Error("the Codex process fixture has no launch arguments")
  }
  const launches = codexLaunchDirectory(process.env)
  mkdirSync(launches, { recursive: true, mode: 0o700 })
  const pid = executable === "--parent" ? process.ppid : process.pid
  const record = join(launches, `${pid}.json`)
  const launch = captureCodexLaunch(pid, marker, directory)
  writeFileSync(record, JSON.stringify(launch), { mode: 0o600 })
  for (const id of JSON.parse(ids) as string[]) setCodexThreadAdmission(directory, id, true)
  if (executable === "--parent") process.exit(0)
  const child = Bun.spawn([executable, ...args], {
    stdin: "inherit",
    stdout: "inherit",
    stderr: "inherit",
  })
  try {
    process.exitCode = await child.exited
  } finally {
    rmSync(record, { force: true })
  }
}
