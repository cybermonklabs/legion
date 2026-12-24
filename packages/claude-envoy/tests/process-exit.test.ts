import { expect, test } from "bun:test"
import { existsSync } from "node:fs"
import { join, resolve } from "node:path"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { LONGEST_TIMER_MS, settled, timeLeft, until } from "@legion/test-fixtures/wait"

const helper = resolve(import.meta.dir, "..", "src", "process-exit.ts")
const MIB = 1024 * 1024
const makeDirectory = temporaryDirectories("claude-envoy-process-exit")

// If this test fails because it is brittle, delete it.
test("a process ended by exitProcess first writes out everything queued on stdout and stderr", async () => {
  const exiting = join(makeDirectory(), "exiting")
  // A second past the row's deadline, as a timer can take it: how long the child's idle handle
  // below lives.
  const idleMs = Math.min(LONGEST_TIMER_MS, Math.ceil(timeLeft()) + 1_000)
  const script = `
    import { writeFileSync } from "node:fs"
    import { exitProcess } from ${JSON.stringify(helper)}
    process.stdout.write("o".repeat(${MIB}))
    process.stderr.write("e".repeat(${MIB}))
    // A handle nothing will use, as a dial a stop ended is: the exit must not wait it out. It
    // outlasts the row's deadline, so an exit that waits for it fails there.
    setTimeout(() => undefined, ${idleMs})
    const exited = exitProcess(0)
    writeFileSync(${JSON.stringify(exiting)}, "")
    await exited
  `
  const child = Bun.spawn([process.execPath, "-e", script], { stdout: "pipe", stderr: "pipe" })
  await until(
    "the child to write its exiting mark, or to exit",
    () => existsSync(exiting) || child.exitCode !== null || child.signalCode !== null,
  )
  const [out, err, code] = await settled(
    "the child's exit and everything it wrote",
    Promise.all([
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
      child.exited,
    ]),
  )
  expect(code).toBe(0)
  expect(out.length).toBe(MIB)
  expect(err.length).toBe(MIB)
})
