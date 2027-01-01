import { mkdirSync, writeFileSync } from "node:fs"
import { join, resolve } from "node:path"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import type { Subprocess } from "bun"
import { processStartedLater } from "../src/codex/codex-process-reads"
import { codexSessionRecordFile, writeCodexSessionRecord } from "../src/codex/codex-session-record"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const channelEntry = resolve(import.meta.dir, "..", "bin", "envoy-channel.ts")
const makeToolSockets = temporaryDirectories("codex-server-tools-", {
  root: socketRoot("the Codex plugin server's tool socket", (root) =>
    socketPathRefusal(
      join(root, "codex-server-tools-XXXXXX", "codex-envoy-tools-XXXXXX", "tools.sock"),
    ),
  ),
})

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
  const child = Bun.spawn([process.execPath, channelEntry, "--host", "codex"], {
    cwd: pluginRoot,
    env: {
      PATH: process.env["PATH"] ?? "",
      TMPDIR: makeToolSockets(),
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
    transcript_path: "/rollout.jsonl",
  })
}
