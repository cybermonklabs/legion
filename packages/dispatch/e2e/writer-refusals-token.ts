/** The access tokens writer-refusals' broker credentials present: tokens the harness's fake broker
 *  answers live at the secrets broker's RFC 7662 introspection route (`POST /v1/oauth/introspect`),
 *  which Dispatch asks about every token a caller presents under the DPoP scheme
 *  (packages/envoy/internal/ciphertoken). A real broker's tokens are opaque and its answer comes
 *  from the row each is stored in; a fixture token carries its answer itself, as base64url JSON
 *  after `fakeBrokerTokenPrefix`, so the driver mints one without reaching the fake. The fake,
 *  e2e/fake-broker.ts, decodes this same format at that route, and answers every token of any
 *  other shape not live. */

/** What a fixture token says of itself: the fields of the broker's own answer
 *  (packages/envoy/internal/broker/oauthwire, Introspection) that Dispatch reads. */
interface FakeIntrospection {
  readonly active: boolean;
  readonly session?: string;
  readonly person?: string;
  readonly service?: string;
  readonly project_scope?: "named" | "person" | "none";
  readonly projects?: readonly string[];
  readonly scope?: string;
  readonly exp?: number;
  readonly client_id?: string;
  readonly jkt?: string;
}

/** What starts every token the fake answers live. */
const fakeBrokerTokenPrefix = "fake-broker-token.";

/** A token the fake answers `answer` for. */
export function fakeBrokerToken(answer: FakeIntrospection): string {
  return fakeBrokerTokenPrefix + Buffer.from(JSON.stringify(answer)).toString("base64url");
}
