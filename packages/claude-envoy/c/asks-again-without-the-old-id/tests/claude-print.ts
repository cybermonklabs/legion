import { settled } from "@legion/test-fixtures/wait"
import { collected } from "./row-deadline"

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
