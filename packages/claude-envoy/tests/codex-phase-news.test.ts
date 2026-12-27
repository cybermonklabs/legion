import { Database } from "bun:sqlite"
import { expect, test } from "bun:test"
import { join } from "node:path"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import {
  attemptManagedCodexAdmission,
  codexPhaseNewsDirectory,
  prepareManagedCodexHandoff,
  readManagedCodexHandoffByMessage,
} from "../src/legion/codex-phase-news"

const makeHome = temporaryDirectories("codex-phase-news")

test("a queue attempt leaves the thread to the connection that has to give up the lock", async () => {
  const home = await makeHome()
  const source = {
    home,
    sessionID: Bun.randomUUIDv7(),
    claimToken: "legion-fixture-managed-codex-implementer",
    generation: 1,
  }
  const messageId = crypto.randomUUID()
  const { clientId } = await prepareManagedCodexHandoff(
    source,
    join(home, "inbox"),
    "000000000000001-aaaaaaaa.json",
    { content: "Recheck the artifact.", dispatchMessageId: messageId },
  )
  const journal = join(codexPhaseNewsDirectory(home, source.sessionID), "phase-inputs.sqlite")
  using holder = new Database(journal)
  holder.exec("BEGIN IMMEDIATE")
  let asked = false

  await attemptManagedCodexAdmission(
    source,
    clientId,
    () => {
      if (!asked) setTimeout(() => holder.exec("ROLLBACK"), 0)
      asked = true
    },
    () => undefined,
  )

  expect((await readManagedCodexHandoffByMessage(source, messageId))?.admission).toBe("attempted")
})
