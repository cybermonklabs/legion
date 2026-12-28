import { test } from "bun:test"
import { codexRoleFixture } from "./codex-role-fixture"

const { checkNativePhaseWait } = codexRoleFixture()

test("Codex reconciles a wait committed before the declaring role process was killed", () =>
  checkNativePhaseWait("interrupted declaration"))

test("Codex reports the reserved hook news for the original wait when the pending replacement never commits", () =>
  checkNativePhaseWait("uncommitted replacement"))

test("Codex preserves a committed replacement when earlier reserved hook news cannot resolve its wait", () =>
  checkNativePhaseWait("committed replacement"))

test("Codex keeps the first confirmed wait active after a structured refusal of its replacement", () =>
  checkNativePhaseWait("refused replacement"))
