/** The access tokens e2e/fake-broker.ts answers at the secrets broker's RFC 7662 introspection
 *  route (`POST /v1/oauth/introspect`), which Dispatch asks about every token a caller presents
 *  under the DPoP scheme (packages/envoy/internal/ciphertoken). A real broker's tokens are opaque
 *  and its answer comes from the row each is stored in; a token of the fake carries its answer
 *  itself, as base64url JSON after `fakeBrokerTokenPrefix`, so a caller that holds no address of
 *  the fake - e2e/acceptance/graph-store.sh reaches the harness through the server and the fake
 *  Envoy alone - can still mint a token the fake calls live. The fake verifies no caller, so this
 *  gives a test nothing its fixture routes do not: every token of any other shape is not live.
 *
 *  A caller presents such a token bound to a key of its own (`jkt`, `dpopThumbprint`) with a
 *  fresh proof of that key on every request (`dpopProof`, RFC 9449), as
 *  packages/cipher-client/src/dpop.ts signs a real session's. */
import { randomUUID } from "node:crypto";

/** The one curve and signature every proof is made with: ES256, the only one Dispatch accepts. */
const DPOP_CURVE = { name: "ECDSA", namedCurve: "P-256" } as const;

function base64url(bytes: ArrayBuffer | Uint8Array | string): string {
  return Buffer.from(typeof bytes === "string" ? bytes : new Uint8Array(bytes)).toString(
    "base64url"
  );
}

async function sha256(text: string): Promise<string> {
  return base64url(await crypto.subtle.digest("SHA-256", new TextEncoder().encode(text)));
}

/** The public half of a key: RFC 7638's required members of a P-256 key, in its lexicographic
 *  order, which is both what a proof's header carries and what the key's thumbprint hashes. */
function publicHalf(jwk: JsonWebKey): JsonWebKey {
  return { crv: jwk.crv, kty: jwk.kty, x: jwk.x, y: jwk.y };
}

/** A fresh P-256 key a token is bound to and its proofs are signed with, as its JWK export. */
export async function dpopKey(): Promise<JsonWebKey> {
  const { privateKey } = await crypto.subtle.generateKey(DPOP_CURVE, true, ["sign", "verify"]);
  return crypto.subtle.exportKey("jwk", privateKey);
}

/** RFC 7638's thumbprint of `key`, which is what a token's `jkt` binds it to. */
export function dpopThumbprint(key: JsonWebKey): Promise<string> {
  return sha256(JSON.stringify(publicHalf(key)));
}

/** One proof for `method url` beside `token`: RFC 9449 Section 4.2's header and claims, the
 *  target URI without its query, and `ath` the token's own hash, so the proof is good for this
 *  one request under this one token. */
export async function dpopProof(
  key: JsonWebKey,
  method: string,
  url: string | URL,
  token: string
): Promise<string> {
  const target = new URL(url);
  target.search = "";
  target.hash = "";
  const header = { alg: "ES256", jwk: publicHalf(key), typ: "dpop+jwt" };
  const claims = {
    ath: await sha256(token),
    htm: method.toUpperCase(),
    htu: target.toString(),
    iat: Math.floor(Date.now() / 1000),
    jti: randomUUID(),
  };
  const signingInput = `${base64url(JSON.stringify(header))}.${base64url(JSON.stringify(claims))}`;
  const signer = await crypto.subtle.importKey("jwk", key, DPOP_CURVE, false, ["sign"]);
  const signature = await crypto.subtle.sign(
    { hash: "SHA-256", name: "ECDSA" },
    signer,
    new TextEncoder().encode(signingInput)
  );
  return `${signingInput}.${base64url(signature)}`;
}

/** What a fake token says of itself: the fields of the broker's own answer
 *  (packages/envoy/internal/cipher/oauthwire, Introspection) that Dispatch reads. */
export interface FakeIntrospection {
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
export const fakeBrokerTokenPrefix = "fake-broker-token.";

/** A token the fake answers `answer` for. */
export function fakeBrokerToken(answer: FakeIntrospection): string {
  return fakeBrokerTokenPrefix + Buffer.from(JSON.stringify(answer)).toString("base64url");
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
