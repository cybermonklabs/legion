// The native session library's public surface, `@legion/envoy-client/native`: its clock and
// periods, its random ids, the frame-acceptance decision of a live subscription, the verified
// origin of an accepted copy, the contract it asks of its host, the context inbox and the
// catch-up client on it, the position and presence records, the role adapter and its receipts,
// a context's sends, the session that runs them on one NATS connection, and the one operation
// that ends a session. The end operation's hold of a context (`NATIVE_CONTEXT_ENDING`) stays
// inside the library, so only `endNativeSession` drives it.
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
export * from "./native/session";
export {
  type ContextRetirement,
  endNativeSession,
  type NativeSessionEndReport,
  type RetirementAttempt,
} from "./native/session-end";
