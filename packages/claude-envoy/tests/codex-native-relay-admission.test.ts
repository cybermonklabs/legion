import type { registeredGroup as accept } from "./codex-native-relay-accept.test"
import type { registeredGroup as admissionRestart } from "./codex-native-relay-admission-restart.test"
import type { registeredGroup as fallbackRecovery } from "./codex-native-relay-fallback-recovery.test"
import { type ManagedRelayGroup, nativeRelayFixture } from "./codex-native-relay-fixture"
import type { registeredGroup as recovery } from "./codex-native-relay-recovery.test"
import type { registeredGroup as refusalRecovery } from "./codex-native-relay-refusal-recovery.test"
import type { registeredGroup as waitRecovery } from "./codex-native-relay-wait-recovery.test"

const admission = nativeRelayFixture().registerManagedTests("admission")

type RegisteredRelayGroup =
  | typeof accept
  | typeof admission
  | typeof admissionRestart
  | typeof fallbackRecovery
  | typeof recovery
  | typeof refusalRecovery
  | typeof waitRecovery

type RequireEveryGroup<T extends never> = T
export type UnregisteredRelayGroup = RequireEveryGroup<
  Exclude<ManagedRelayGroup, RegisteredRelayGroup>
>
