import { expect, test } from "bun:test"
import { mkdir, rm, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { codexPhaseNewsDirectory } from "../src/legion/codex-phase-news"
import { databaseIn, startLifecycle } from "./codex-lifecycle-fixture"
import { codexRoleFixture, registration, threadId } from "./codex-role-fixture"

const { scratch } = codexRoleFixture()
const stopped = "legion: The Codex phase reminder stopped: "

test("a lifecycle that a broken phase database ends names SQLite's error", async () => {
  const home = scratch()
  await using role = await startLifecycle(home)
  await role.handled()
  await writeFile(databaseIn(home), "this is no database\n".repeat(256))
  await role.send({ event: "probe" })
  expect(await role.finish()).toEqual({ code: 1, stderr: `${stopped}file is not a database\n` })
})

test("a lifecycle that ends on a refused turn outcome names the daemon's answer and withholds its secret", async () => {
  await using role = await startLifecycle(scratch(), {
    "turn-outcome": () =>
      Response.json(
        { code: "INVALID_SECRET", error: `claim is stale: ${registration.secret}` },
        { status: 403 },
      ),
  })
  await role.send({ event: "turn-started" }, { event: "turn-ended", outcome: { sequence: 1 } })
  const { code, stderr } = await role.finish()
  expect(code).toBe(1)
  expect(stderr).toStartWith(`${stopped}The Codex turn outcome did not reach the daemon: `)
  expect(stderr).toEndWith("403 INVALID_SECRET: claim is stale: <withheld>\n")
})

test("a lifecycle that ends on an event it does not know names each fault on one line and withholds a secret in it", async () => {
  await using role = await startLifecycle(scratch())
  await role.send({ event: "turn-input", [registration.secret]: 1 })
  expect(await role.finish()).toEqual({
    code: 1,
    stderr: `${stopped}the bridge sent an event that this program does not know: text: Invalid input: expected string, received undefined; Unrecognized key: "<withheld>"\n`,
  })
})

test("a lifecycle that ends on a line that is not JSON repeats none of it", async () => {
  await using role = await startLifecycle(scratch())
  await role.sendLine('{"event":"turn-input","text":a_token_a_person_typed}')
  expect(await role.finish()).toEqual({
    code: 1,
    stderr: `${stopped}the bridge sent a line that is not JSON\n`,
  })
})

test("a lifecycle that a damaged receipt ends names the receipt and repeats none of it", async () => {
  const home = scratch()
  await using role = await startLifecycle(home)
  await role.handled()
  await writeFile(
    join(codexPhaseNewsDirectory(home, threadId), `${Bun.randomUUIDv7()}.json`),
    '{"threadId":a_damaged_thread',
    { mode: 0o600 },
  )
  await role.send({ event: "probe" })
  expect(await role.finish()).toEqual({
    code: 1,
    stderr: `${stopped}Codex relay delivery receipt is not JSON\n`,
  })
})

test("a lifecycle that a damaged state file ends names the file and repeats none of it", async () => {
  const home = scratch()
  const state = join(home, `phase-${threadId}.json`)
  await writeFile(state, '{"state":a_damaged_state', { mode: 0o600 })
  await using role = await startLifecycle(home)
  expect(await role.finish()).toEqual({
    code: 1,
    stderr: `legion: The Codex phase reminder could not read ${state}: Codex phase state is not JSON\n`,
  })
})

test("a lifecycle that ends because its state was not saved names the write's error", async () => {
  const home = scratch()
  await using role = await startLifecycle(home)
  await role.handled()
  const state = join(home, `phase-${threadId}.json`)
  await rm(state, { force: true })
  await mkdir(state, { mode: 0o700 })
  await role.send(
    { event: "turn-started", text: "Implement the change." },
    { event: "turn-ended", lastAssistantText: "The change is ready." },
  )
  const { code, stderr } = await role.finish()
  expect(code).toBe(1)
  expect(stderr).toContain("legion: could not persist the Codex phase reminder state: EISDIR")
  expect(stderr).toEndWith(`${stopped}The Codex phase state was not saved\n`)
})
