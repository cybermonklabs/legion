interface FakeIntrospection {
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

export function fakeBrokerToken(answer: FakeIntrospection): string {
  return `fake-broker-token.${Buffer.from(JSON.stringify(answer)).toString("base64url")}`;
}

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
