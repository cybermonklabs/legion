import { test } from "bun:test"
import { type ManagedCase, nativeRelayFixture } from "./codex-native-relay-fixture"

const { nativeBinary, runManagedCase } = nativeRelayFixture()

const managedCases = [
  "ordinary fallback remains unbound when the hook loses the inbox move",
  "ordinary fallback recovers the server-owned item after the losing hook dies",
  "ordinary fallback preserves the observed wait from a returned zero-fence hook",
  "ordinary idle delivery",
  "ordinary native input keeps a submitted replacement uncertain until exact confirmation",
  "ordinary native input keeps the confirmed wait when a replacement dies before fence publication",
  "ordinary native input keeps its accepted wait when the native fence advances",
] as const satisfies readonly ManagedCase[]

for (const variant of managedCases) {
  test.skipIf(nativeBinary === undefined)(
    `managed Codex worker lifecycle boundary: ${variant}`,
    () => runManagedCase(variant),
    60_000,
  )
}
