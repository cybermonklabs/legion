import { copyFileSync, mkdirSync, writeFileSync } from "node:fs"
import { join, resolve } from "node:path"
import type { Subprocess } from "bun"
import { processStartedLater } from "../src/codex/codex-process-reads"
import { codexSessionRecordFile, writeCodexSessionRecord } from "../src/codex/codex-session-record"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const channelEntry = resolve(import.meta.dir, "..", "bin", "envoy-channel.ts")

export interface CodexServer {
  readonly process: Subprocess<"pipe", "pipe", "pipe">
  stderr(): string
  stop(): Promise<void>
}

export function codexHomes(root: string, envoy: Record<string, unknown>) {
  const home = join(root, "home")
  const pluginData = join(root, "plugin-data")
  const codexHome = join(root, "codex-home")
  const cwd = join(root, "cwd")
  for (const directory of [join(home, ".config", "legion"), pluginData, codexHome, cwd]) {
    mkdirSync(directory, { recursive: true })
  }
  writeFileSync(
    join(home, ".config", "legion", "envoy.json"),
    JSON.stringify({ envoy, dispatch: { enabled: false } }),
  )
  return { codexHome, cwd, home, pluginData }
}

export function codexHostExecutable(directory: string): string {
  mkdirSync(directory, { recursive: true })
  const executable = join(directory, "codex")
  copyFileSync("/bin/sh", executable)
  return executable
}

export function startCodexServer(
  env: Record<string, string>,
  pluginRoot: string,
  host?: string,
): CodexServer {
  let stderr = ""
  const command = [process.execPath, "--smol", channelEntry, "--host", "codex"]
  const child = Bun.spawn(
    host === undefined ? command : [host, "-c", '"$@"; exit $?', "codex", ...command],
    {
      cwd: pluginRoot,
      env: {
        PATH: process.env["PATH"] ?? "",
        ...NO_TRANSPILER_CACHE,
        ...env,
      },
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
    },
  )
  void (async () => {
    for await (const chunk of child.stderr.pipeThrough(new TextDecoderStream())) stderr += chunk
  })()
  void new Response(child.stdout).arrayBuffer()
  return {
    process: child,
    stderr: () => stderr,
    stop: async () => {
      if (host === undefined) child.kill("SIGTERM")
      else child.stdin.end()
      const exited = await Promise.race([child.exited.then(() => true), Bun.sleep(5_000)])
      if (exited !== true) child.kill("SIGKILL")
      await child.exited
    },
  }
}

export async function recordFor(
  pluginData: string,
  sessionId: string,
  homes: { readonly codexHome: string; readonly cwd: string },
): Promise<void> {
  const started = await processStartedLater(process.pid)
  if (started === undefined) throw new Error("this process's start cannot be read")
  await writeCodexSessionRecord(codexSessionRecordFile(pluginData, process.pid), {
    codex_executable: null,
    codex_home: homes.codexHome,
    codex_started: started,
    cwd: homes.cwd,
    session_id: sessionId,
    source: "startup",
    transcript_path: null,
  })
}

export async function until(
  condition: () => boolean,
  what: string,
  ms: number,
  state: () => string,
): Promise<void> {
  const deadline = performance.now() + ms
  while (!condition()) {
    if (performance.now() > deadline) throw new Error(`timed out waiting for ${what}: ${state()}`)
    await Bun.sleep(50)
  }
}
