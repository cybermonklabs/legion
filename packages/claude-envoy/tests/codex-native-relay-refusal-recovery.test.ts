import { test } from "bun:test"
import { type ManagedCase, nativeRelayFixture } from "./codex-native-relay-fixture"

const { nativeBinary, runManagedCase } = nativeRelayFixture()

const managedCases = [
  "ordinary native input follows the published predecessor after definitive refusal",
  "ordinary native input sees the replacement after exact owed reconciliation",
  "ordinary native input reports a replacement confirmed before its delivery",
  "ordinary hook-deferred delivery",
  "ordinary consumption binds a wait declared after queueing",
  "zero declaration fence recovers a wait observed by the consuming generation",
  "zero declaration fence does not reuse a stale observation from another generation",
] as const satisfies readonly ManagedCase[]

for (const variant of managedCases) {
  test.skipIf(nativeBinary === undefined)(
    `managed Codex worker lifecycle boundary: ${variant}`,
    () => runManagedCase(variant),
    60_000,
  )
}
