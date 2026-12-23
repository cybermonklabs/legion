import { expect, test } from "bun:test"
import { resolve } from "node:path"
import { settled } from "@legion/test-fixtures/wait"

const helper = resolve(import.meta.dir, "..", "src", "process-exit.ts")
const MIB = 1024 * 1024

test("a process ended by exitProcess first writes out everything queued on stdout and stderr", async () => {
  const script = `
    import { exitProcess } from ${JSON.stringify(helper)}
    process.stdout.write("o".repeat(${MIB}))
    process.stderr.write("e".repeat(${MIB}))
    // A handle nothing will use, as a dial a stop ended is: the exit must not wait it out. It
    // outlasts the row's timeout, so an exit that waits for it fails there.
    setTimeout(() => undefined, 60_000)
    const exited = exitProcess(0)
    if (!process.send) throw new Error("the IPC channel is missing")
    process.send("queued")
    await exited
  `
  const queued = Promise.withResolvers<void>()
  const child = Bun.spawn([process.execPath, "-e", script], {
    stdout: "pipe",
    stderr: "pipe",
    ipc(message) {
      if (message === "queued") queued.resolve()
    },
  })
  try {
    await settled(
      "the child to queue both writes before the pipes drain",
      Promise.race([
        queued.promise,
        child.exited.then((code) => {
          throw new Error(`the child exited ${code} before reporting the queued writes`)
        }),
      ]),
    )
    const [out, err, code] = await Promise.all([
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
      child.exited,
    ])
    expect(code).toBe(0)
    expect(out.length).toBe(MIB)
    expect(err.length).toBe(MIB)
  } finally {
    if (child.exitCode === null && child.signalCode === null) child.kill("SIGKILL")
    await child.exited
  }
}, 30_000)
