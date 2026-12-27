import { test } from "bun:test"
import { codexRoleFixture } from "./codex-role-fixture"

const { checkNativePhaseWait } = codexRoleFixture()

test("Codex recovers the original relay wait after a phase-state write failure and restart", () =>
  checkNativePhaseWait("interrupted relay"))

test("Codex recovers consumed native relay news across restart without reporting a deleted queue item", () =>
  checkNativePhaseWait("consumed relay"))

test("Codex retains the live relay target of a legacy wait learned through owed across restart", () =>
  checkNativePhaseWait("legacy relay"))

test("Codex keeps the live wait when Go sends a zero declaration sequence", () =>
  checkNativePhaseWait("relay with zero declaration sequence"))
