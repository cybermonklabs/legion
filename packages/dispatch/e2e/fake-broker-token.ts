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

// The members of an EC public key that its RFC 7638 thumbprint reads. A JsonWebKey is one; the
// structural type keeps this file free of the DOM lib, which pi-legion's typecheck (through
// api.ts) does not load.
interface ThumbprintKey {
  readonly crv?: string;
  readonly kty?: string;
  readonly x?: string;
  readonly y?: string;
}

export async function jwkThumbprint(jwk: ThumbprintKey): Promise<string> {
  const members = JSON.stringify({ crv: jwk.crv, kty: jwk.kty, x: jwk.x, y: jwk.y });
  const digest = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(members));
  return Buffer.from(new Uint8Array(digest)).toString("base64url");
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
