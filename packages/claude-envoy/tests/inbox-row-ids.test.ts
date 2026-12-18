import { expect, test } from "bun:test"
import { readFileSync, writeFileSync } from "node:fs"
import { resolve } from "node:path"
import { ATTEMPT_MAX, attemptOfInboxRow, inboxAttemptUUID, inboxUserUUID } from "../src/inbox-uuid"

// The daemon's Claude Code bridge copies these row ids into Go (heldTag and heldAttemptOf in
// packages/daemon/internal/claudebridge/heldreport.go, familyOf in native_writes.go), and its
// TestInboxRowIDsReadTheContractsFixture reads the same fixture: a change to how a row id is made
// that the other side does not follow is red on the side that did not move. `UPDATE_FIXTURES=1`
// writes each row's tag and row again from this plugin's code.

interface RowIDs {
  readonly attempt_max: number
  readonly rows: readonly {
    readonly name: string
    readonly message: string
    readonly attempt: number
    readonly tag: string
    readonly row: string
  }[]
  readonly uppercase: readonly {
    readonly name: string
    readonly message: string
    readonly attempt: number
    readonly row: string
  }[]
  readonly refused: readonly {
    readonly name: string
    readonly message: string
    readonly row: string
  }[]
}

const FIXTURE = resolve(import.meta.dir, "../../contracts/fixtures/inbox-row-ids.json")
const fixture = JSON.parse(readFileSync(FIXTURE, "utf8")) as RowIDs

test("each row's tag and row are what this plugin makes of its message and attempt", () => {
  const rows = fixture.rows.map(({ name, message, attempt }) => ({
    name,
    message,
    attempt,
    tag: inboxUserUUID(message),
    row: inboxAttemptUUID({ messageId: message, attempt }),
  }))
  if (process.env["UPDATE_FIXTURES"] === "1") {
    writeFileSync(
      FIXTURE,
      `${JSON.stringify({ ...fixture, attempt_max: ATTEMPT_MAX, rows }, null, 2)}\n`,
    )
  }
  expect<unknown>({ attempt_max: ATTEMPT_MAX, rows }).toEqual({
    attempt_max: fixture.attempt_max,
    rows: fixture.rows,
  })
})

for (const { name, message, attempt, row } of fixture.rows) {
  test(`the row of ${name} reads back as its attempt`, () => {
    expect(attemptOfInboxRow(message, row)).toEqual({ messageId: message, attempt })
  })
}

for (const { name, message, attempt, row } of fixture.uppercase) {
  test(`${name} reads as its attempt`, () => {
    expect(attemptOfInboxRow(message, row)).toEqual({ messageId: message, attempt })
  })
}

for (const { name, message, row } of fixture.refused) {
  test(`${name} reads as no attempt`, () => {
    expect(attemptOfInboxRow(message, row)).toBeUndefined()
  })
}
