import { test } from "bun:test"
import { type ManagedCase, nativeRelayFixture } from "./codex-native-relay-fixture"

const { nativeBinary, runManagedCase } = nativeRelayFixture()

const managedCases = [
  "ordinary native input accepted after A settled binds the later wait at consumption",
  "ordinary native input stamped with retired A never selects B during cold recovery",
  "ordinary native input accepted after A expiry is learned from owed binds the later wait",
  "ordinary native input respects A absence despite refusal publishing during owed",
  "ordinary native input respects A absence before a pending successor is refused",
  "ordinary native input respects A absence learned by historical receipt reconciliation",
  "ordinary native input respects A absence with a pending successor before owed",
  "ordinary native input keeps A after an empty terminal owed reply",
] as const satisfies readonly ManagedCase[]

for (const variant of managedCases) {
  test.skipIf(nativeBinary === undefined)(
    `managed Codex worker lifecycle boundary: ${variant}`,
    () => runManagedCase(variant),
    60_000,
  )
}
