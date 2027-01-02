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

export const fakeBrokerTokenPrefix = "fake-broker-token.";

export function fakeBrokerToken(answer: FakeIntrospection): string {
  return fakeBrokerTokenPrefix + Buffer.from(JSON.stringify(answer)).toString("base64url");
}

export async function jwkThumbprint(jwk: JsonWebKey): Promise<string> {
  const members = JSON.stringify({ crv: jwk.crv, kty: jwk.kty, x: jwk.x, y: jwk.y });
  const digest = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(members));
  return Buffer.from(new Uint8Array(digest)).toString("base64url");
}

export interface FakeDpopRequest {
  readonly accessToken: string;
  readonly method: string;
  readonly url: string;
}

const dpopCurve = { name: "ECDSA", namedCurve: "P-256" } as const;

function base64url(bytes: ArrayBuffer | string): string {
  return Buffer.from(typeof bytes === "string" ? bytes : new Uint8Array(bytes)).toString(
    "base64url"
  );
}

export async function newFakeDpopJwk(): Promise<JsonWebKey> {
  const { privateKey } = await crypto.subtle.generateKey(dpopCurve, true, ["sign", "verify"]);
  return crypto.subtle.exportKey("jwk", privateKey);
}

export async function fakeDpopProof(
  privateJwk: JsonWebKey,
  request: FakeDpopRequest
): Promise<string> {
  const target = new URL(request.url);
  target.search = "";
  target.hash = "";
  const { crv, kty, x, y } = privateJwk;
  const header = { alg: "ES256", jwk: { crv, kty, x, y }, typ: "dpop+jwt" };
  const ath = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(request.accessToken));
  const claims = {
    ath: base64url(ath),
    htm: request.method.toUpperCase(),
    htu: target.toString(),
    iat: Math.floor(Date.now() / 1000),
    jti: crypto.randomUUID(),
  };
  const signingInput = `${base64url(JSON.stringify(header))}.${base64url(JSON.stringify(claims))}`;
  const signer = await crypto.subtle.importKey("jwk", privateJwk, dpopCurve, false, ["sign"]);
  const signature = await crypto.subtle.sign(
    { hash: "SHA-256", name: "ECDSA" },
    signer,
    new TextEncoder().encode(signingInput)
  );
  return `${signingInput}.${base64url(signature)}`;
}

export function fakeBrokerAnswer(token: string): FakeIntrospection {
  if (!token.startsWith(fakeBrokerTokenPrefix)) return { active: false };
  try {
    const answer: unknown = JSON.parse(
      Buffer.from(token.slice(fakeBrokerTokenPrefix.length), "base64url").toString("utf8")
    );
    if (typeof answer === "object" && answer !== null && !Array.isArray(answer)) {
      return answer as FakeIntrospection;
    }
  } catch {}
  return { active: false };
}
