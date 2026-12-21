/** The access tokens e2e/fake-broker.ts answers at the secrets broker's RFC 7662 introspection
 *  route (`POST /v1/oauth/introspect`), which Dispatch asks about every token a caller presents
 *  under the DPoP scheme (packages/envoy/internal/ciphertoken). A real broker's tokens are opaque
 *  and its answer comes from the row each is stored in; a token of the fake carries its answer
 *  itself, as base64url JSON after `fakeBrokerTokenPrefix`, so a caller that holds no address of
 *  the fake - e2e/acceptance/graph-store.sh reaches the harness through the server and the fake
 *  Envoy alone - can still mint a token the fake calls live. The fake verifies no caller, so this
 *  gives a test nothing its fixture routes do not: every token of any other shape is not live. */

/** What a fake token says of itself: the fields of the broker's own answer
 *  (packages/envoy/internal/cipher/oauthwire, Introspection) that Dispatch reads. A live answer
 *  says how long it holds, `valid_for`, in whole seconds from 0 to 8, which Dispatch counts from
 *  its own introspection's send and without which it admits nobody: a token carries the count its
 *  every introspection answers. */
export interface FakeIntrospection {
  readonly active: boolean;
  readonly session?: string;
  readonly person?: string;
  readonly service?: string;
  readonly project_scope?: "named" | "person" | "none";
  readonly projects?: readonly string[];
  readonly scope?: string;
  readonly exp?: number;
  readonly valid_for?: number;
  readonly client_id?: string;
  readonly jkt?: string;
}

/** What starts every token the fake answers live. */
export const fakeBrokerTokenPrefix = "fake-broker-token.";

/** A token the fake answers `answer` for. */
export function fakeBrokerToken(answer: FakeIntrospection): string {
  return fakeBrokerTokenPrefix + Buffer.from(JSON.stringify(answer)).toString("base64url");
}

/** RFC 7638's thumbprint of a P-256 key, which is what a token's `jkt` binds it to: the SHA-256 of
 *  the key's required public members, in lexicographic order. */
export async function jwkThumbprint(jwk: JsonWebKey): Promise<string> {
  const members = JSON.stringify({ crv: jwk.crv, kty: jwk.kty, x: jwk.x, y: jwk.y });
  const digest = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(members));
  return Buffer.from(new Uint8Array(digest)).toString("base64url");
}

/** What the fake answers for `token`: the answer it carries, or not live for a token of any other
 *  shape, as a token the broker never issued is. */
export function fakeBrokerAnswer(token: string): FakeIntrospection {
  if (!token.startsWith(fakeBrokerTokenPrefix)) return { active: false };
  try {
    const answer: unknown = JSON.parse(
      Buffer.from(token.slice(fakeBrokerTokenPrefix.length), "base64url").toString("utf8")
    );
    if (typeof answer === "object" && answer !== null && !Array.isArray(answer)) {
      return answer as FakeIntrospection;
    }
  } catch {
    // A token that does not decode was never one of the fake's.
  }
  return { active: false };
}
