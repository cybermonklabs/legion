import { test } from "bun:test"
import { codexOutcomeFixture } from "./codex-role-outcome-fixture"

const { checkQueuedOutcome } = codexOutcomeFixture()

test("the native lifecycle reports a failed queued task with its carried delivery", () =>
  checkQueuedOutcome("accepted"))

test("Codex queued outcome retries the same carried refusal before acknowledging the event", () =>
  checkQueuedOutcome("retry"))

test("Codex queued outcome exits without acknowledging a carried refusal after three rejected attempts", () =>
  checkQueuedOutcome("permanent"))

for (const { name, ...refusal } of [
  { name: "a wrong secret", status: 403, body: { error: "Invalid session secret" } },
  { name: "an absent route", status: 404, body: { error: "not found" } },
  { name: "a stale generation", status: 409, body: { error: "Stale generation" } },
] as const) {
  test(`Codex queued outcome stops on ${name}`, () => checkQueuedOutcome(refusal))
}
