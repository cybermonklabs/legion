import { describe, expect, test } from "bun:test"
import { existsSync } from "node:fs"
import { join } from "node:path"
import { codexServersDirectory, registerServer } from "../src/codex/codex-owner"
import { sharedCodexRecordFile } from "../src/codex/codex-session-record"
import { codexStandbyLogFile } from "../src/codex/codex-standby"
import { noProcFixture } from "./codex-no-proc-fixture"

const { root, answering, runCodexHook } = noProcFixture()

describe("the SessionStart hook with no /proc in a shared app server", () => {
  test("takes no owner whose pid answers but whose recorded start is not the one ps gives, and starts the standby", async () => {
    const data = join(root, "owner-pid-reused")
    const session = "s-owner-pid-reused"
    const servers = codexServersDirectory(data, process.pid)
    await registerServer(servers, process.pid, "ps:Fri Nov 20 21:00:00 2026")
    const { exitCode, stderr } = await runCodexHook(
      "session-start",
      { cwd: root, session_id: session, source: "startup", transcript_path: join(root, "t.jsonl") },
      answering,
      data,
    )
    expect(exitCode).toBe(0)
    expect(stderr).not.toContain("was not recorded")
    expect(existsSync(sharedCodexRecordFile(data, process.pid, session))).toBe(true)
    expect(existsSync(codexStandbyLogFile(servers))).toBe(true)
  })
})
