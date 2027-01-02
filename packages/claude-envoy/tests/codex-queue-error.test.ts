import { expect, test } from "bun:test"
import { writeFileSync } from "node:fs"
import { join } from "node:path"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories"
import {
  codexQueueReader,
  fitArgument,
  readSpilledEnding,
  readSpilledText,
  runQueue,
  saysRepeat,
} from "../src/codex/codex-cli"

useRowGuard(15_000)
const home = temporaryDirectory("codex-queue-error")

for (const length of [1998, 1999]) {
  test(`the queue error keeps whole characters before ${length} trailing units`, async () => {
    const executable = join(home, `server-${length}`)
    const suffix = "x".repeat(length)
    const pair = "\u{10437}"
    writeFileSync(
      executable,
      `#!/bin/sh\nread -r request\nprintf '%s' 'prefix${pair}${suffix}' >&2\nexit 7\n`,
      {
        mode: 0o755,
      },
    )
    const reader = codexQueueReader({ executable, codexHome: home, env: {} })
    try {
      const expected = length === 1998 ? pair + suffix : suffix
      await expect(reader.list("thread")).rejects.toThrow(`exited 7 before answering: ${expected}`)
    } finally {
      reader.end()
    }
  })
}

test("the text of a queue command keeps a character that comes in two pieces", async () => {
  const script = join(home, "two-pieces.ts")
  const firstRead = join(home, "first-read")
  const text = "refused \u{1F680} by the queue"
  const cut = Buffer.from(text).indexOf(Buffer.from("\u{1F680}")) + 2
  writeFileSync(
    script,
    `import { existsSync, writeSync } from "node:fs"
const bytes = Buffer.from(${JSON.stringify(text)})
writeSync(2, bytes.subarray(0, ${cut}))
while (!existsSync(${JSON.stringify(firstRead)})) await Bun.sleep(5)
writeSync(2, bytes.subarray(${cut}))
process.exit(7)
`,
  )
  let told = ""
  const run = runQueue(
    "the queue",
    process.execPath,
    ["--no-env-file", "--config=/dev/null", script],
    {},
    (said) => {
      told += said
      writeFileSync(firstRead, "")
    },
  )
  await expect(run).rejects.toThrow(`the queue exited 7: ${text}`)
  expect(told).toBe(text)
})

test("a queue preview keeps a whole character and the repeat line from an earlier release", () => {
  const repeat =
    "\nThis may be a repeat: the session ended before it could tell whether you had this message."
  const prefix = "x".repeat(7_999)
  const text = `${prefix}\u{10437}${"y".repeat(110_000)}${repeat}`
  const queued = fitArgument(text, join(home, "spill"))
  const ending = readSpilledEnding(queued)
  if (ending === undefined) throw new Error("the queue preview names no file")
  expect(ending.start).toBe(prefix.length)
  expect(queued.slice(0, ending.start)).toBe(prefix)
  expect(queued.slice(ending.start)).toStartWith(`${repeat}\n\n`)
  expect(saysRepeat(queued)).toBe(true)
  expect(readSpilledText(ending, prefix)).toBe(text)
})
