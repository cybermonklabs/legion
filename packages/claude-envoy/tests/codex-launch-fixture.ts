import { mkdirSync, mkdtempSync, rmSync, symlinkSync, writeFileSync } from "node:fs"
import { dirname, join, resolve } from "node:path"
import { fileURLToPath } from "node:url"
import {
  CODEX_PROCESS_MARKER,
  captureCodexLaunch,
  codexLaunchDirectory,
  setCodexThreadAdmission,
} from "@legion/envoy-client/codex-dispatch"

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

export function writeWorkerPolicyFixture(file: string, threadId: string): string {
  const dispatch = resolve(import.meta.dir, "../../envoy-client/src/codex-dispatch.ts")
  writeFileSync(file, `
import { spyOn } from "bun:test"
import * as dispatch from ${JSON.stringify(dispatch)}
const catalog = ${JSON.stringify(join(dirname(file), "models.json"))}
const forPid = (pid) => ({
  pid, start: "1", device: "1", inode: "1", catalog,
  generation: Number(process.env.LEGION_GENERATION), threadId: ${JSON.stringify(threadId)},
})
spyOn(dispatch, "codexWorkerForPid").mockImplementation(forPid)
spyOn(dispatch, "nearestCodexLaunch").mockImplementation(() => ({
  pid: process.ppid, worker: forPid(process.ppid),
}))
process.env.LEGION_CODEX_DISPATCH_PROOF = ${JSON.stringify(file)}
`)
  return file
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
  const record = join(launches, `${process.pid}.json`)
  const launch = captureCodexLaunch(process.pid, marker, directory)
  writeFileSync(record, JSON.stringify(launch), { mode: 0o600 })
  for (const id of JSON.parse(ids) as string[]) setCodexThreadAdmission(directory, id, true)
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
