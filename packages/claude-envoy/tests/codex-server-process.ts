import { mkdirSync, readFileSync, writeFileSync } from "node:fs"
import { join, resolve } from "node:path"
import { setCodexThreadAdmission } from "@legion/envoy-client/codex-dispatch"
import type { Subprocess } from "bun"
import { processStartedLater } from "../src/codex/codex-process-reads"
import { codexSessionRecordFile, writeCodexSessionRecord } from "../src/codex/codex-session-record"
import { writeWorkerPolicyFixture } from "./codex-launch-fixture"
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

export function startCodexServer(env: Record<string, string>, pluginRoot: string): CodexServer {
  let stderr = ""
  const state = env["PLUGIN_DATA"]
  if (state === undefined) throw new Error("the Codex fixture has no plugin data directory")
  const { session_id: thread } = JSON.parse(readFileSync(codexSessionRecordFile(state, process.pid), "utf8"))
  const preload = join(state, "test-policy.ts")
  if (env["LEGION_CODEX_THREAD_FILE"] !== undefined) {
    writeWorkerPolicyFixture(preload, thread)
  } else {
    const dispatch = resolve(import.meta.dir, "../../envoy-client/src/codex-dispatch.ts")
    setCodexThreadAdmission(state, thread, true)
    writeFileSync(preload, `
import { spyOn } from "bun:test"
import * as dispatch from ${JSON.stringify(dispatch)}
const launch = { pid: process.ppid, start: "1", device: "1", inode: "1", marker: crypto.randomUUID(), directory: ${JSON.stringify(state)} }
spyOn(dispatch, "nearestCodexLaunch").mockReturnValue({ launch })
spyOn(dispatch, "codexLaunchForPid").mockReturnValue(launch)
spyOn(dispatch, "codexRelayCall").mockResolvedValue(undefined)
`)
  }
  const child = Bun.spawn([process.execPath, "--preload", preload, channelEntry, "--host", "codex"], {
    cwd: pluginRoot,
    env: {
      PATH: process.env["PATH"] ?? "",
      ...NO_TRANSPILER_CACHE,
      ...env,
    },
    stdin: "pipe",
    stdout: "pipe",
    stderr: "pipe",
  })
  void (async () => {
    for await (const chunk of child.stderr.pipeThrough(new TextDecoderStream())) stderr += chunk
  })()
  void new Response(child.stdout).arrayBuffer()
  return {
    process: child,
    stderr: () => stderr,
    stop: async () => {
      child.kill("SIGTERM")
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
