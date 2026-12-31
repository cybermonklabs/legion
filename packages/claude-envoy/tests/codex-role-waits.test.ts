import { test } from "bun:test"
import { codexRoleFixture } from "./codex-role-fixture"

const { checkNativePhaseWait } = codexRoleFixture()

test("Codex joint phase ordering reports an authenticated native update before the next owed read", () =>
  checkNativePhaseWait("update"))

test("Codex joint phase ordering retries pre-read ordinary native news on the resumed thread", () =>
  checkNativePhaseWait("ordinary"))

test("Codex ignores the consumed relay update marker even when a probe handles it before duplicate ingress", () =>
  checkNativePhaseWait("relay update mark"))

test("Codex honors a newer update marker when a probe handles the consumed relay before duplicate ingress", () =>
  checkNativePhaseWait("newer relay update mark"))

test("Codex queues a program's message under the claim's own update ask key during a turn, and it ends the declared wait", () =>
  checkNativePhaseWait("program mail"))
