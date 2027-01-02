import { test } from "bun:test"
import { codexRoleFixture } from "./codex-role-fixture"

const { checkNativePhaseWait } = codexRoleFixture()

test("Codex joint phase ordering reports an authenticated native update before the next owed read", () =>
  checkNativePhaseWait("update"))

test("Codex joint phase ordering retries pre-read ordinary native news on the resumed thread", () =>
  checkNativePhaseWait("ordinary"))

test("Codex queues a program's message under the claim's own update ask key during a turn, and it ends the declared wait", () =>
  checkNativePhaseWait("program mail"))
