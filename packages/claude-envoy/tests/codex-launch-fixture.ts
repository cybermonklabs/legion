import { mkdirSync, mkdtempSync, rmSync, symlinkSync, writeFileSync } from "node:fs"
import { join } from "node:path"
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
