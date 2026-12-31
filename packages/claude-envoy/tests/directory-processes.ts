import { readdirSync, readFileSync, readlinkSync, realpathSync } from "node:fs"
import { messageFor } from "@legion/envoy-client/errors"
import { until } from "@legion/test-fixtures/wait"

const UNREADABLE: readonly unknown[] = ["EACCES", "ENOENT", "EPERM", "ESRCH"]

function textOf(read: () => string): string {
  try {
    return read()
  } catch (error) {
    if (UNREADABLE.includes((error as NodeJS.ErrnoException).code)) return ""
    throw error
  }
}

function processesOf(paths: readonly string[]): readonly string[] {
  return readdirSync("/proc").flatMap((pid) => {
    if (!/^\d+$/.test(pid) || pid === String(process.pid)) return []
    const command = textOf(() => readFileSync(`/proc/${pid}/cmdline`, "utf8"))
    const environment = textOf(() => readFileSync(`/proc/${pid}/environ`, "utf8"))
    const cwd = textOf(() => readlinkSync(`/proc/${pid}/cwd`))
    const isOf = [command, environment, cwd].some((text) =>
      paths.some((path) => text.includes(path)),
    )
    return isOf ? [`${pid} (${command.replaceAll("\0", " ").trimEnd()})`] : []
  })
}

export async function untilProcessesEnded(directory: string): Promise<void> {
  if (process.env["LEGION_CONTROL"] === "waits_for_nobody") return
  const paths = [directory, realpathSync(directory)]
  let left: readonly string[] = []
  try {
    await until(`the end of every process of ${directory}`, () => {
      left = processesOf(paths)
      return left.length === 0
    })
  } catch (error) {
    throw new Error(`${messageFor(error)}; still there: ${left.join(", ")}`, { cause: error })
  }
}
