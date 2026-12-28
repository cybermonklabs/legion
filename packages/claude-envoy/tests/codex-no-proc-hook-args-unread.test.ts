import { beforeAll, describe, expect, test } from "bun:test"
import { existsSync } from "node:fs"
import { join } from "node:path"
import { codexSessionRecordFile, sharedCodexRecordFile } from "../src/codex/codex-session-record"
import { noProcFixture, UNANSWERED_PS } from "./codex-no-proc-fixture"

const { root, standInPs, runTimedPsHook } = noProcFixture()

const startOnly = join(root, "ps-start-only")

beforeAll(() => {
  standInPs(
    "ps-start-only",
    `case "$2" in lstart=) echo "Sat Nov 21 22:00:00 2026" ;; args=) ${UNANSWERED_PS} ;; esac`,
  )
})

describe("the SessionStart hook with no /proc and a ps that answers the start but never the arguments", () => {
  test("records nothing and says why", async () => {
    const data = join(root, "args-unread-start")
    const session = "s-args-unread-start"
    const { exitCode, stderr } = await runTimedPsHook(
      { cwd: root, session_id: session, source: "startup", transcript_path: join(root, "t.jsonl") },
      startOnly,
      data,
      "args",
    )
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(
      /envoy: this session was not recorded, because the arguments of codex process \d+ cannot be read \(ps did not answer within 11500 ms\); it gets no Envoy messages/,
    )
    expect(existsSync(codexSessionRecordFile(data, process.pid))).toBe(false)
    expect(existsSync(sharedCodexRecordFile(data, process.pid, session))).toBe(false)
  })
})
