// The native session library's public surface, `@legion/envoy-client/native`: its clock and
// periods, its random ids, the frame-acceptance decision of a live subscription and the activation
// rule it keeps, the verified origin of an accepted copy, the contract it asks of its host, the
// context inbox and the catch-up client on it, the position and presence records, the role
// adapter and its receipts, a context's sends, the session that runs them on one NATS connection,
// the change of scope and the return to the legacy path, and the one operation that ends a
// session. The holds of a context those operations take (`NATIVE_CONTEXT_ENDING`,
// `NATIVE_CONTEXT_HANDOVER`), the start of a change of scope's new context and the test seam of
// the `restored_through` read stay inside the library.
export {
  isActivationPoint,
  type RegistrationInForce,
  type StreamRestore,
} from "./native/activation";
export * from "./native/catchup-client";
export * from "./native/clock";
export * from "./native/frame-acceptance";
export * from "./native/host";
export * from "./native/ids";
export * from "./native/inbox";
export * from "./native/origin";
export * from "./native/positions";
export * from "./native/presence";
export * from "./native/publish";
export * from "./native/receipts";
export * from "./native/roles";
export { changeNativeScope, type NativeScopeChange, returnToLegacy } from "./native/scope";
export {
  AGENT_STREAM_CONTROL_DROP_REASONS,
  type AgentStreamControl,
  type AgentStreamControlDropReason,
  type NativeAdmissionProfile,
  NativeChangeRefused,
  type NativeChangeVerb,
  type NativeSession,
  type NativeSessionCounters,
  type NativeSessionEnd,
  type NativeSessionOptions,
  startNativeSession,
} from "./native/session";
export {
  type ContextRetirement,
  endNativeSession,
  type NativeSessionEndReport,
  type RetirementAttempt,
} from "./native/session-end";
