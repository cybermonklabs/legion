import { afterEach } from "bun:test"
import { join } from "node:path"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import type { Subprocess } from "bun"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const PARTS = 4

/** Walks the orders in Bun processes of their own, since the walk replaces modules for its whole process. */
export function orderChildren() {
  const temporary = temporaryDirectories("order-children-")
  const children: Subprocess[] = []
  afterEach(() => {
    for (const child of children.splice(0)) child.kill("SIGKILL")
  })

  const walkPart = async (
    walk: string,
    part: number,
    env: Readonly<Record<string, string>>,
  ): Promise<string> => {
    const home = temporary()
    const command = ["test", "--timeout=50000", "--preload", "./tests/order-io.ts", walk]
    const child = Bun.spawn([process.execPath, ...command], {
      cwd: join(import.meta.dir, ".."),
      env: {
        PATH: process.env["PATH"] ?? "",
        HOME: home,
        TMPDIR: home,
        HOST_ORDER_PART: `${part}/${PARTS}`,
        ...NO_TRANSPILER_CACHE,
        ...env,
      },
      stderr: "pipe",
      stdout: "pipe",
    })
    children.push(child)
    const [printed, failed, code] = await Promise.all([
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
      child.exited,
    ])
    return code === 0 ? "" : `${printed}${failed}`
  }

  /** What each child that failed has printed. */
  return async (
    walk: string,
    env: Readonly<Record<string, string>> = {},
  ): Promise<readonly string[]> => {
    const parts = Array.from({ length: PARTS }, (_, part) => walkPart(walk, part, env))
    return (await Promise.all(parts)).filter((said) => said !== "")
  }
}
