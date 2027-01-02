import { randomUUID } from "node:crypto";
import { readFileSync, writeFileSync } from "node:fs";

import { fakeBrokerToken } from "../fake-broker-token";

const curve = { name: "ECDSA", namedCurve: "P-256" } as const;

const exchangeClientID = "dispatch-token-exchange";

function base64url(bytes: ArrayBuffer | Uint8Array | string): string {
  return Buffer.from(typeof bytes === "string" ? bytes : new Uint8Array(bytes)).toString(
    "base64url"
  );
}

async function sha256(text: string): Promise<string> {
  return base64url(await crypto.subtle.digest("SHA-256", new TextEncoder().encode(text)));
}

function publicHalf(jwk: JsonWebKey): JsonWebKey {
  return { crv: jwk.crv, kty: jwk.kty, x: jwk.x, y: jwk.y };
}

async function mintSession(session: string, person: string, project: string) {
  const { privateKey } = await crypto.subtle.generateKey(curve, true, ["sign", "verify"]);
  const key = await crypto.subtle.exportKey("jwk", privateKey);
  const token = fakeBrokerToken({
    active: true,
    client_id: exchangeClientID,
    exp: Math.floor(Date.now() / 1000) + 3600,
    valid_for: 8,
    jkt: await sha256(JSON.stringify(publicHalf(key))),
    person,
    project_scope: "person",
    projects: [project],
    session,
  });
  return { key, token };
}

async function mint(keyFile: string, session: string, person: string, project: string) {
  const { key, token } = await mintSession(session, person, project);
  writeFileSync(keyFile, JSON.stringify(key), { mode: 0o600 });
  process.stdout.write(token);
}

async function proof(key: JsonWebKey, method: string, url: string, token: string) {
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
  const signer = await crypto.subtle.importKey("jwk", key, curve, false, ["sign"]);
  const signature = await crypto.subtle.sign(
    { hash: "SHA-256", name: "ECDSA" },
    signer,
    new TextEncoder().encode(signingInput)
  );
  return `${signingInput}.${base64url(signature)}`;
}

function sessionHeaders(key: JsonWebKey, token: string) {
  return async (method: string, url: string) => ({
    Authorization: `DPoP ${token}`,
    DPoP: await proof(key, method, url, token),
  });
}

export async function fakeBrokerSessionHeaders(session: string, person: string, project: string) {
  const { key, token } = await mintSession(session, person, project);
  return sessionHeaders(key, token);
}

async function send(
  keyFile: string,
  tokenFile: string,
  method: string,
  url: string,
  out: string,
  body: string | undefined
) {
  const key = JSON.parse(readFileSync(keyFile, "utf8")) as JsonWebKey;
  const token = readFileSync(tokenFile, "utf8").trim();
  const response = await fetch(url, {
    body,
    headers: {
      ...(await sessionHeaders(key, token)(method, url)),
      ...(body === undefined ? {} : { "Content-Type": "application/json" }),
    },
    method,
  });
  writeFileSync(out, new Uint8Array(await response.arrayBuffer()));
  process.stdout.write(String(response.status));
}

if (import.meta.main) {
  const [command, ...args] = process.argv.slice(2);
  if (command === "mint" && args.length === 4) {
    await mint(args[0], args[1], args[2], args[3]);
  } else if (command === "send" && (args.length === 5 || args.length === 6)) {
    await send(args[0], args[1], args[2], args[3], args[4], args[5]);
  } else {
    process.stderr.write(
      "usage: broker-session.ts mint KEY SESSION PERSON PROJECT\n" +
        "       broker-session.ts send KEY TOKEN METHOD URL OUT [JSON]\n"
    );
    process.exit(2);
  }
}
