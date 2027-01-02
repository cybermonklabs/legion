import { randomUUID } from "node:crypto";

import { fakeBrokerToken, jwkThumbprint } from "./fake-broker-token";

const curve = { name: "ECDSA", namedCurve: "P-256" } as const;

function base64url(bytes: ArrayBuffer | string): string {
  return Buffer.from(typeof bytes === "string" ? bytes : new Uint8Array(bytes)).toString(
    "base64url"
  );
}

export async function newBrokerKey(): Promise<JsonWebKey> {
  const { privateKey } = await crypto.subtle.generateKey(curve, true, ["sign", "verify"]);
  return await crypto.subtle.exportKey("jwk", privateKey);
}

export async function brokerProof(key: JsonWebKey, method: string, url: string, token: string) {
  const target = new URL(url);
  target.search = "";
  target.hash = "";
  const header = {
    alg: "ES256",
    jwk: { crv: key.crv, kty: key.kty, x: key.x, y: key.y },
    typ: "dpop+jwt",
  };
  const claims = {
    ath: base64url(await crypto.subtle.digest("SHA-256", new TextEncoder().encode(token))),
    htm: method.toUpperCase(),
    htu: target.toString(),
    iat: Math.floor(Date.now() / 1000),
    jti: randomUUID(),
  };
  const signingInput = `${base64url(JSON.stringify(header))}.${base64url(JSON.stringify(claims))}`;
  const signer = await crypto.subtle.importKey("jwk", key, curve, false, ["sign"]);
  const signature = await crypto.subtle.sign(
    { hash: "SHA-256", name: "ECDSA" },
    signer,
    new TextEncoder().encode(signingInput)
  );
  return `${signingInput}.${base64url(signature)}`;
}

export async function projectDaemonToken(
  key: JsonWebKey,
  project: string,
  person: string
): Promise<string> {
  return fakeBrokerToken({
    active: true,
    client_id: "dispatch-token-exchange",
    exp: Math.floor(Date.now() / 1000) + 3600,
    jkt: await jwkThumbprint(key),
    person,
    project_scope: "named",
    projects: [project],
    scope: "legion-status",
    session: `legion-daemon:${project}`,
    valid_for: 8,
  });
}
