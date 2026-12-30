import { test } from "bun:test"
import { codexRoleFixture } from "./codex-role-fixture"

const { checkNativePhaseWait } = codexRoleFixture()

test("Codex joint phase ordering reports an accepted Dispatch message taken through PostToolUse as ordinary wait news", () =>
  checkNativePhaseWait("hook"))

test("Codex interrupted PostToolUse preserves the original wait through retry", () =>
  checkNativePhaseWait("interrupted hook"))

test("Codex restores an unacknowledged hook handoff before the resumed lifecycle is ready", () =>
  checkNativePhaseWait("crashed hook"))

test("Codex restores hook delivery after a crash before private host confirmation", () =>
  checkNativePhaseWait("crashed hook confirmation"))
