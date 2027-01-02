import { Database } from "bun:sqlite"
import { expect, mock, spyOn, test } from "bun:test"
import { join } from "node:path"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import {
  attemptManagedCodexAdmission,
  codexPhaseNewsDirectory,
  prepareManagedCodexHandoff,
  readManagedCodexHandoffsOf,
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
      (await readManagedCodexHandoffsOf(source, { messageId, eventId: undefined }))[0]?.admission,
  }
}

function beforeExec(look: (database: Database, sql: string) => void) {
  const exec = Database.prototype.exec
  return spyOn(Database.prototype, "exec").mockImplementation(function (
    this: Database,
    ...args: Parameters<Database["exec"]>
  ) {
    look(this, args[0])
    return exec.apply(this, args)
  })
}

test("a queue attempt leaves the thread to the connection that has to give up the lock", async () => {
  const { source, clientId, journal, admission } = await preparedHandoff()
  using holder = new Database(journal)
  holder.exec("BEGIN IMMEDIATE")
  let asked = false
  const waits: unknown[] = []
  using _ = beforeExec((database, sql) => {
    if (sql === "BEGIN EXCLUSIVE")
      waits.push(database.query("PRAGMA busy_timeout").values()[0]?.[0])
  })

  await attemptManagedCodexAdmission(
    source,
    clientId,
    () => {
      if (!asked) setTimeout(() => holder.exec("ROLLBACK"), 0)
      asked = true
    },
    () => undefined,
  )

  expect(new Set(waits), "how long each try may hold the thread").toEqual(new Set([0]))
  expect(await admission()).toBe("attempted")
})

test("a queue that closes while the journal opens leaves the message to be sent", async () => {
  const { source, clientId, admission } = await preparedHandoff()
  let open = true
  const place = mock(() => undefined)
  using _ = beforeExec((_database, sql) => {
    if (sql.includes("CREATE TABLE IF NOT EXISTS phase_input")) setTimeout(() => (open = false), 0)
  })

  const attempt = attemptManagedCodexAdmission(
    source,
    clientId,
    () => {
      if (!open) throw new Error("the queue closed")
    },
    place,
  )

  await expect(attempt).rejects.toThrow("the queue closed")
  expect(place).not.toHaveBeenCalled()
  expect(await admission()).toBe("prepared")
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

test("a kept handoff is a candidate for each copy that shares its message or its event", async () => {
  const home = await makeHome()
  const source = {
    home,
    sessionID: Bun.randomUUIDv7(),
    claimToken: "claim",
    generation: 1,
    retryLockedUntil: new AbortController().signal,
  }
  const made = await prepareManagedCodexHandoff(source, join(home, "inbox"), "1.json", {
    dispatchMessageId: "message-1",
    dispatchAttempt: 1,
    content: "Ship it.",
    eventId: "evt-agent-topic",
  })
  const keptFor = (messageId: string | undefined, eventId: string | undefined) =>
    readManagedCodexHandoffsOf(source, { messageId, eventId })
  expect(await keptFor("message-1", "evt-issue-topic")).toEqual([made])
  expect(await keptFor(undefined, "evt-agent-topic")).toEqual([made])
  expect(await keptFor("message-2", "evt-other")).toEqual([])
  expect(await keptFor(undefined, undefined)).toEqual([])
})
