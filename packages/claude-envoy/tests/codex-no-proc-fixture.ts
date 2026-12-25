import { beforeAll } from "bun:test"
import { chmodSync, writeFileSync } from "node:fs"
import { basename, join, resolve } from "node:path"
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root"
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories"
import { settled } from "@legion/test-fixtures/wait"
import { shellWord } from "../src/send-arguments"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

export const packageRoot = resolve(import.meta.dir, "..")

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
  const hookHanging = join(root, "ps-hangs-hook")
  const startOnly = join(root, "ps-start-only")
  const slow = join(root, "ps-slow")
  const own = join(root, "ps-own")

  beforeAll(() => {
    standInPs(
      "ps-answers",
      'case "$2" in lstart=) echo "Sat Nov 21 22:00:00 2026" ;; args=) echo "codex app-server --listen x" ;; esac',
    )
    standInPs("ps-hangs", "exec sleep 60")
    standInPs("ps-hangs-hook", "exec sleep 60")
    standInPs(
      "ps-start-only",
      'case "$2" in lstart=) echo "Sat Nov 21 22:00:00 2026" ;; *) exec sleep 60 ;; esac',
    )
    standInPs(
      "ps-slow",
      'sleep 0.7\ncase "$2" in lstart=) echo "Sat Nov 21 22:00:00 2026" ;; args=) echo "codex app-server --listen x" ;; esac',
    )
    standInPs(
      "ps-own",
      'case "$2" in lstart=) echo "Sat Nov 21 22:00:00 2026" ;; args=) echo "codex" ;; esac',
    )
  })

  function noProcPreload(ps: string): string {
    const preload = join(moduleRoot, `no-proc-preload-${basename(ps)}.ts`)
    writeFileSync(
      preload,
      `import { processReads } from ${JSON.stringify(join(packageRoot, "src", "session-identity.ts"))}\n` +
        `import { psReads } from ${JSON.stringify(join(packageRoot, "src", "codex", "codex-process-reads.ts"))}\n` +
        `processReads.hasProc = false\nprocessReads.proc = ${JSON.stringify(join(root, "no-proc"))}\n` +
        `psReads.ps = ${JSON.stringify(ps)}\n`,
    )
    return preload
  }

  async function runCodexHook(
    event: "session-start" | "session-end",
    input: Readonly<Record<string, unknown>>,
    ps: string,
    data: string,
    env: Readonly<Record<string, string>> = {},
  ): Promise<{ exitCode: number; stdout: string; stderr: string }> {
    const preload = noProcPreload(ps)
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
    const [exitCode, stdout, stderr] = await settled(
      "the hook's exit and everything it printed",
      Promise.all([
        hook.exited,
        new Response(hook.stdout).text(),
        new Response(hook.stderr).text(),
      ]),
    )
    return { exitCode, stdout, stderr }
  }

  return {
    root,
    moduleRoot,
    standInPs,
    answering,
    hanging,
    hookHanging,
    startOnly,
    slow,
    own,
    noProcPreload,
    runCodexHook,
  }
}
