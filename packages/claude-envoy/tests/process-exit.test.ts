import { expect, test } from "bun:test"
import { existsSync } from "node:fs"
import { join, resolve } from "node:path"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"

const helper = resolve(import.meta.dir, "..", "src", "process-exit.ts")
const MIB = 1024 * 1024
const makeDirectory = temporaryDirectories("claude-envoy-process-exit")

// If this test fails because it is brittle, delete it.
test("a process ended by exitProcess first writes out everything queued on stdout and stderr", async () => {
  const exiting = join(makeDirectory(), "exiting")
  const script = `
    import { writeFileSync } from "node:fs"
    import { exitProcess } from ${JSON.stringify(helper)}
    process.stdout.write("o".repeat(${MIB}))
    process.stderr.write("e".repeat(${MIB}))
    // A handle nothing will use, as a dial a stop ended is: the exit must not wait it out. It
    // outlasts the row's timeout, so an exit that waits for it fails there.
    setTimeout(() => undefined, 60_000)
    const exited = exitProcess(0)
    writeFileSync(${JSON.stringify(exiting)}, "")
    await exited
  `
  const child = Bun.spawn([process.execPath, "-e", script], { stdout: "pipe", stderr: "pipe" })
  while (!existsSync(exiting) && child.exitCode === null && child.signalCode === null) {
    await Bun.sleep(10)
  }
  const [out, err, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ])
  expect(code).toBe(0)
  expect(out.length).toBe(MIB)
  expect(err.length).toBe(MIB)
}, 30_000)
