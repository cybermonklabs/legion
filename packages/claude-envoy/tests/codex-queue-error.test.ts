import { expect, test } from "bun:test"
import { writeFileSync } from "node:fs"
import { join } from "node:path"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories"
import { codexQueueReader } from "../src/codex/codex-cli"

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
