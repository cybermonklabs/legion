import { expect, test } from "bun:test"
import { existsSync } from "node:fs"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { untilProcessesEnded } from "./directory-processes"

const makeDirectory = temporaryDirectories("claude-envoy-directory-processes")

for (const [names, how] of [
  ["environment", (directory: string) => ({ env: { HOME: directory }, cwd: "/", args: [] })],
  ["working directory", (directory: string) => ({ env: {}, cwd: directory, args: [] })],
  ["command line", (directory: string) => ({ env: {}, cwd: "/", args: ["sh", directory] })],
] as const) {
  test.skipIf(!existsSync("/proc/self/environ"))(
    `the wait for the processes of a directory lasts until one whose ${names} names it has ended`,
    async () => {
      const used = makeDirectory()
      const { args, cwd, env } = how(used)
      const child = Bun.spawn(["/bin/sh", "-c", "echo started; read -r _", ...args], {
        cwd,
        env,
        stdin: "pipe",
        stdout: "pipe",
      })
      const happened: string[] = []
      try {
        await child.stdout.getReader().read()
        const wait = untilProcessesEnded(used).then(() => happened.push("the wait is over"))
        await untilProcessesEnded(makeDirectory())
        happened.push("the process may end")
        await child.stdin.end()
        await wait
      } finally {
        child.kill("SIGKILL")
        await child.exited
      }
      expect(happened).toEqual(["the process may end", "the wait is over"])
    },
  )
}
