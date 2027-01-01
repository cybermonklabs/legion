import { afterEach, expect, test } from "bun:test"
import { existsSync, readFileSync, writeFileSync } from "node:fs"
import { join } from "node:path"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { withStagedStateFile, writeAtomicStateFile } from "../src/session-state"

const makeDirectory = temporaryDirectories("session-state")
const randomUUID = crypto.randomUUID.bind(crypto)

afterEach(() => {
  crypto.randomUUID = randomUUID
})

function stagedByAnother(): { file: string; staged: string } {
  const uuid = randomUUID()
  crypto.randomUUID = () => uuid
  const file = join(makeDirectory(), "state")
  const staged = `${file}.${process.pid}.${uuid}.tmp`
  writeFileSync(staged, "first writer")
  return { file, staged }
}

test("a state write whose staged name another write holds fails and leaves that write's staged file as it was", async () => {
  const { file, staged } = stagedByAnother()
  await expect(writeAtomicStateFile(file, "second writer")).rejects.toThrow("EEXIST")
  expect(readFileSync(staged, "utf8")).toBe("first writer")
  expect(existsSync(file)).toBe(false)
})

test("a staged state file whose name another write holds fails and leaves that write's staged file as it was", async () => {
  const { file, staged } = stagedByAnother()
  let used = false
  await expect(
    withStagedStateFile(file, "second writer", () => {
      used = true
    }),
  ).rejects.toThrow("EEXIST")
  expect(used).toBe(false)
  expect(readFileSync(staged, "utf8")).toBe("first writer")
  expect(existsSync(file)).toBe(false)
})
