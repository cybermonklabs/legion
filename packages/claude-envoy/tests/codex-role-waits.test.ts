import { test } from "bun:test"
import { codexRoleFixture } from "./codex-role-fixture"

const { checkNativePhaseWait } = codexRoleFixture()

test("Codex joint phase ordering reports an authenticated native update before the next owed read", () =>
  checkNativePhaseWait("update"),
)

test("Codex joint phase ordering retries pre-read ordinary native news on the resumed thread", () =>
  checkNativePhaseWait("ordinary"),
)

test("Codex joint phase ordering reports an accepted Dispatch message taken through PostToolUse as ordinary wait news", () =>
  checkNativePhaseWait("hook"),
)

test("Codex interrupted PostToolUse preserves the original wait through retry", () =>
  checkNativePhaseWait("interrupted hook"),
)

test("Codex reconciles a wait committed before the declaring role process was killed", () =>
  checkNativePhaseWait("interrupted declaration"),
)

test("Codex recovers the original relay wait after a phase-state write failure and restart", () =>
  checkNativePhaseWait("interrupted relay"),
)

test("Codex reports the reserved hook news for the original wait when the pending replacement never commits", () =>
  checkNativePhaseWait("uncommitted replacement"),
)

test("Codex preserves a committed replacement when earlier reserved hook news cannot resolve its wait", () =>
  checkNativePhaseWait("committed replacement"),
)

test("Codex restores an unacknowledged hook handoff before the resumed lifecycle is ready", () =>
  checkNativePhaseWait("crashed hook"),
)

test("Codex keeps the first confirmed wait active after a structured refusal of its replacement", () =>
  checkNativePhaseWait("refused replacement"),
)

test("Codex restores hook delivery after a crash before private host confirmation", () =>
  checkNativePhaseWait("crashed hook confirmation"),
)

test("Codex recovers consumed native relay news across restart without reporting a deleted queue item", () =>
  checkNativePhaseWait("consumed relay"),
)

test("Codex retains the live relay target of a legacy wait learned through owed across restart", () =>
  checkNativePhaseWait("legacy relay"),
)

test("Codex keeps the live wait when Go sends a zero declaration sequence", () =>
  checkNativePhaseWait("relay with zero declaration sequence"),
)

test("Codex ignores the consumed relay update marker even when a probe handles it before duplicate ingress", () =>
  checkNativePhaseWait("relay update mark"),
)

test("Codex honors a newer update marker when a probe handles the consumed relay before duplicate ingress", () =>
  checkNativePhaseWait("newer relay update mark"),
)
