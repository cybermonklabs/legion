import { settled } from "@legion/test-fixtures/wait"
import { collected } from "./row-deadline"

/**
 * One `claude -p --output-format json` run of `claude` (the binary and its flags) to its exit; a
 * failed run throws with what Claude Code printed. It waits for the exit as a fact, until the row's
 * deadline (`settled`: the command's guard, or the row's own by `useRowGuard`): the one process is
 * Claude Code's start-up, its SessionStart hooks, the turn, its Stop hook and its exit, and on a
 * loaded host that took more than a minute while Claude Code did what it was asked, so a bound on
 * the process of its own would fail the row on the host's load rather than on what the row checks.
 * A run the deadline ends is killed, and the row fails naming it, with what Claude Code had printed
 * by then.
 */
export async function printToExit(
  claude: readonly string[],
  setup: { readonly work: string; readonly env: Record<string, string> },
  args: readonly string[],
): Promise<void> {
  const run = Bun.spawn([...claude, "-p", "--output-format", "json", ...args], {
    cwd: setup.work,
    env: setup.env,
    stdin: "ignore",
    stdout: "pipe",
    stderr: "pipe",
  })
  const stdout = collected(run.stdout)
  const stderr = collected(run.stderr)
  let exitCode: number
  try {
    exitCode = await settled(`claude ${args.join(" ")}`, run.exited)
  } catch (error) {
    run.kill("SIGKILL")
    throw new Error(
      `${error instanceof Error ? error.message : String(error)}\nstdout: ${stdout.text()}\nstderr: ${stderr.text()}`,
      { cause: error },
    )
  }
  const [out, err] = await settled(
    "claude stdout and stderr",
    Promise.all([stdout.ended, stderr.ended]),
  )
  if (exitCode !== 0) {
    throw new Error(`claude ${args.join(" ")} exited ${exitCode}\nstdout: ${out}\nstderr: ${err}`)
  }
}
