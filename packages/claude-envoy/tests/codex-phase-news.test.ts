import { Database } from "bun:sqlite"
import { expect, mock, test } from "bun:test"
import { join } from "node:path"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import {
  attemptManagedCodexAdmission,
  codexPhaseNewsDirectory,
  prepareManagedCodexHandoff,
  readManagedCodexHandoffOfEvent,
} from "../src/legion/codex-phase-news"

const makeHome = temporaryDirectories("codex-phase-news")

async function preparedHandoff() {
  const home = await makeHome()
  const source = {
    home,
    sessionID: Bun.randomUUIDv7(),
    claimToken: "legion-fixture-managed-codex-implementer",
    generation: 1,
    retryLockedUntil: new AbortController().signal,
  }
  const messageId = crypto.randomUUID()
  const { clientId } = await prepareManagedCodexHandoff(
    source,
    join(home, "inbox"),
    "000000000000001-aaaaaaaa.json",
    { content: "Recheck the artifact.", dispatchMessageId: messageId },
  )
  return {
    source,
    clientId,
    journal: join(codexPhaseNewsDirectory(home, source.sessionID), "phase-inputs.sqlite"),
    admission: async () =>
      (await readManagedCodexHandoffOfEvent(source, messageId, undefined))?.admission,
  }
}

test("a queue attempt leaves the thread to the connection that has to give up the lock", async () => {
  const { source, clientId, journal, admission } = await preparedHandoff()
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

  expect(await admission()).toBe("attempted")
})

test("a queue that closes while the attempt waits for the lock leaves the message to be sent", async () => {
  const { source, clientId, journal, admission } = await preparedHandoff()
  using holder = new Database(journal)
  holder.exec("BEGIN IMMEDIATE")
  let checks = 0
  const place = mock(() => undefined)

  const attempt = attemptManagedCodexAdmission(
    source,
    clientId,
    () => {
      checks += 1
      if (checks > 1) throw new Error("the queue closed")
    },
    place,
  )

  await expect(attempt).rejects.toThrow("the queue closed")
  expect(place).not.toHaveBeenCalled()
  expect(await admission()).toBe("prepared")
})
