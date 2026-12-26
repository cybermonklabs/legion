import { test } from "bun:test"
import { type ManagedCase, nativeRelayFixture } from "./codex-native-relay-fixture"

const { nativeBinary, runManagedCase } = nativeRelayFixture()

const managedCases = [
  "no-wait handoff survives Envoy restart and interruption before add",
  "lost add reply does not resubmit the same ordinary handoff",
  "committed Dispatch accept recovers its retained body before handoff journaling",
  "definitely unsent receipt failure retries the same native ID",
  "pinned native pre-admission refusal retries the same native ID",
  "pinned native queue capacity refusal retries the same managed ID",
  "restart lifecycle before Envoy",
  "restart Envoy before lifecycle",
] as const satisfies readonly ManagedCase[]

for (const variant of managedCases) {
  test.skipIf(nativeBinary === undefined)(
    `managed Codex worker lifecycle boundary: ${variant}`,
    () => runManagedCase(variant),
    60_000,
  )
}
