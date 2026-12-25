import { chmodSync, writeFileSync } from "node:fs"
import { basename, join, resolve } from "node:path"
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root"
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories"
import { settled } from "@legion/test-fixtures/wait"
import { shellWord } from "../src/send-arguments"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const packageRoot = resolve(import.meta.dir, "..")

/**
 * Each SessionStart test that holds the hook for seconds is a test file of its own: three hold it
 * for its whole ps budget (12.5 s), and one until the test's own config writer has slept 8 s. The
 * four workers of bun_test_codex then run those waits side by side inside the label's 60 s.
 */
export function noProcFixture() {
  const root = temporaryDirectory("codex-no-proc")
  const moduleRoot = temporaryDirectory("codex-no-proc-preload", { root: bunModuleRoot() })

  function standInPs(name: string, body: string): string {
    const path = join(root, name)
    writeFileSync(path, `#!/bin/sh\necho "$*" >> ${shellWord(`${path}.calls`)}\n${body}\n`)
    chmodSync(path, 0o755)
    return path
  }

  function noProcPreload(ps: string, more = ""): string {
    const preload = join(moduleRoot, `no-proc-preload-${basename(ps)}.ts`)
    writeFileSync(
      preload,
      `import { processReads } from ${JSON.stringify(join(packageRoot, "src", "session-identity.ts"))}\n` +
        `import { psReads } from ${JSON.stringify(join(packageRoot, "src", "codex", "codex-process-reads.ts"))}\n` +
        `processReads.hasProc = false\nprocessReads.proc = ${JSON.stringify(join(root, "no-proc"))}\n` +
        `psReads.ps = ${JSON.stringify(ps)}\n${more}`,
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

  return { root, moduleRoot, standInPs, noProcPreload, runCodexHook }
}
