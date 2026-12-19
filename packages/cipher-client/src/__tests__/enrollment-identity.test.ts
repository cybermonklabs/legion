// packages/cipher-client/src/__tests__/enrollment-identity.test.ts
//
// A box's session trades its enrollment: an assertion signed with the key the box was enrolled
// with, proved by that same key, under the session the enrollment names.

import { expect, test } from "bun:test";
import { createPublicKey, generateKeyPairSync, verify } from "node:crypto";
import { rm, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { calculateJwkThumbprint, type JWK } from "jose";
import { ENROLLMENT_FILE, EnrollmentIdentity } from "../enrollment-identity";
import {
  BROKER_URL_VAR,
  brokerTokenClient,
  IDENTITY_ENROLLMENT,
  IDENTITY_VAR,
  KEY_DIR_VAR,
  ROLE_KEY_FILE,
} from "../environment";
import { PERSON_TRADE_VAR } from "../signins";
import {
  FORM_LAUNCHER_CREDENTIAL,
  FORM_LAUNCHER_CREDENTIAL_DECLINED,
  FORM_SESSION,
  SUBJECT_TOKEN_TYPE_ENROLLMENT,
  TOKEN_PATH,
} from "../wire";
import { accepted, refusalOf, stubBroker } from "./stub";

const makeDirectory = temporaryDirectories("broker-enrollment");

const SESSION = "4f1c2a8e-9b3d-4e7a-a5c6-0d8e7f6b5a43";
const ENROLLMENT = "a6979053-c84e-43b9-8c56-713dd740c70b";

/** A box's key directory as its launcher leaves it: the enrolled key, P-256 PKCS#8 PEM at 0600,
 *  and the enrollment id beside it. Answers the directory and the key's public JWK. */
async function enrolledBox(enrollment = `${ENROLLMENT}\n`): Promise<{ dir: string; jwk: JWK }> {
  const dir = makeDirectory();
  const { privateKey } = generateKeyPairSync("ec", { namedCurve: "P-256" });
  const pem = privateKey.export({ format: "pem", type: "pkcs8" }).toString();
  await writeFile(join(dir, ROLE_KEY_FILE), pem, { mode: 0o600 });
  await writeFile(join(dir, ENROLLMENT_FILE), enrollment);
  const { kty, crv, x, y } = createPublicKey(pem).export({ format: "jwk" });
  return { dir, jwk: { kty, crv, x, y } as JWK };
}

/** A box session's environment: the broker, the enrollment identity, its key directory, and a
 *  sign-in directory of its own that holds nobody. */
function boxSession(brokerUrl: string, dir: string): Record<string, string> {
  return {
    [BROKER_URL_VAR]: brokerUrl,
    [IDENTITY_VAR]: IDENTITY_ENROLLMENT,
    [KEY_DIR_VAR]: dir,
    AGENT_SECRETS_SIGNIN_DIR: join(makeDirectory(), "signins"),
  };
}

/** One part of a compact JWS, decoded. */
function part(compact: string, at: 0 | 1): Record<string, unknown> {
  return JSON.parse(Buffer.from(compact.split(".")[at] ?? "", "base64url").toString("utf8"));
}

test("a box session trades an assertion signed with its enrolled key, proved by that key, under its own session", async () => {
  const { dir, jwk } = await enrolledBox();
  const broker = stubBroker(() => ({ body: accepted("box-access-token", 600) }));
  try {
    const made = await brokerTokenClient(boxSession(`${broker.url}/`, dir), SESSION);
    if (made === undefined) throw new Error("the factory made no client for a box's enrollment");
    expect(made.signIn).toBeUndefined();
    await made.client.token();
    made.client.close();
    expect(broker.trades).toHaveLength(1);
    const trade = broker.trades[0];
    if (trade === undefined) throw new Error("no trade reached the broker");
    expect(trade.form.get("subject_token_type")).toBe(SUBJECT_TOKEN_TYPE_ENROLLMENT);
    expect(trade.form.get(FORM_SESSION)).toBe(SESSION);
    expect(trade.form.get(FORM_LAUNCHER_CREDENTIAL)).toBe(FORM_LAUNCHER_CREDENTIAL_DECLINED);
    // The proof is signed with the enrolled key, which the broker binds the token to.
    const enrolled = await calculateJwkThumbprint(jwk);
    expect(await calculateJwkThumbprint(trade.proofHeader.jwk as JWK)).toBe(enrolled);

    const assertion = trade.form.get("subject_token") ?? "";
    const header = part(assertion, 0);
    expect(header).toEqual({ typ: "enrollment+jwt", alg: "ES256", jwk });
    const claims = part(assertion, 1);
    expect(Object.keys(claims).sort()).toEqual(["aud", "exp", "iat", "iss", "jti", "sub"]);
    expect(claims.iss).toBe(ENROLLMENT);
    expect(claims.sub).toBe(ENROLLMENT);
    // Addressed to the token endpoint as the proof beside it names it, whatever trailing slash the
    // setting carried.
    expect(claims.aud).toBe(`${broker.url}${TOKEN_PATH}`);
    expect(claims.aud).toBe(trade.proofClaims.htu);
    expect(Number(claims.exp) - Number(claims.iat)).toBe(60);
    expect(Math.abs(Number(claims.iat) - Date.now() / 1000)).toBeLessThan(2);
    expect(typeof claims.jti).toBe("string");
    const [signedHeader, signedClaims, signature] = assertion.split(".");
    expect(
      verify(
        "sha256",
        Buffer.from(`${signedHeader}.${signedClaims}`),
        { key: createPublicKey({ key: jwk, format: "jwk" }), dsaEncoding: "ieee-p1363" },
        Buffer.from(signature ?? "", "base64url")
      )
    ).toBe(true);
  } finally {
    broker.stop();
  }
});

/** The identity of the key directory `keyDir`, at a broker whose URL is `brokerUrl`. */
function identityAt(keyDir: string, brokerUrl = "http://broker.test"): EnrollmentIdentity {
  return new EnrollmentIdentity({
    keyDir,
    brokerUrl,
    brokerUrlVar: BROKER_URL_VAR,
    keyDirVar: KEY_DIR_VAR,
  });
}

test("each assertion is new, and reads the enrollment id the launcher wrote last", async () => {
  const { dir } = await enrolledBox();
  const identity = identityAt(dir);
  const first = await identity.read();
  const second = await identity.read();
  expect(first.tokenType).toBe(SUBJECT_TOKEN_TYPE_ENROLLMENT);
  expect(part(first.token, 1).jti).not.toBe(part(second.token, 1).jti);
  // The launcher enrolled the same key again after the enrollment lapsed.
  const renewed = "1b709703-c4bd-4a93-98d9-2ad45f5f1f0c";
  await writeFile(join(dir, ENROLLMENT_FILE), `${renewed}\n`);
  expect(part((await identity.read()).token, 1).sub).toBe(renewed);
});

test("a box with no enrollment, or one whose files cannot be read, is refused naming AGENT_SECRETS_KEY_DIR and never the path or the file's bytes", async () => {
  const root = makeDirectory();
  const pasted = "madeUpKeyDirToken0123456789abcdef";
  const { dir: noKey } = await enrolledBox();
  await writeFile(join(noKey, ROLE_KEY_FILE), "not a key\n");
  const { dir: notAnId } = await enrolledBox(`${pasted}\n`);
  // A key with no enrollment id beside it: the launcher has not enrolled the box.
  const { dir: unenrolled } = await enrolledBox();
  await rm(join(unenrolled, ENROLLMENT_FILE));
  const named = `the agent-secrets enrollment in the directory ${KEY_DIR_VAR} names`;
  for (const [keyDir, want] of [
    [join(root, pasted), `read the key of ${named}: ENOENT`],
    [noKey, `read the key of ${named}: it does not parse as a PKCS#8 PEM private key`],
    [notAnId, `${named} holds no enrollment id`],
    [unenrolled, `read ${named}: ENOENT; the box's launcher writes it when it enrols the box`],
  ] as const) {
    const identity = identityAt(keyDir);
    // describe() names the setting, never the directory.
    expect(identity.describe()).toBe(named);
    const refusal = await refusalOf(() => identity.read());
    expect(refusal).toBeInstanceOf(Error);
    expect(refusal?.message).toBe(want);
    expect(refusal?.cause).toBeUndefined();
    const printed = Bun.inspect(refusal);
    for (const secret of [root, keyDir]) expect(printed).not.toContain(secret);
    for (let at = 0; at + 10 <= pasted.length; at += 1) {
      expect(printed).not.toContain(pasted.slice(at, at + 10));
    }
  }
});

// The identity addresses the broker by AGENT_SECRETS_URL, which every trade's error names; a value
// that is no http or https URL is refused naming the variable alone, before it is parsed, since it
// may be a token pasted there (environment.test.ts holds a pod's client to the same).
const CANARY_PW = "canary-pw-3b9d";
test.each([
  "canary-pasted-into-the-broker-url",
  "nats://broker.example:4222",
  `https://u:${CANARY_PW}@broker.example:99999`,
])("an AGENT_SECRETS_URL of %p is refused naming the variable alone", async (pasted) => {
  const { dir } = await enrolledBox();
  for (const refusal of [
    await refusalOf(async () => identityAt(dir, pasted)),
    await refusalOf(() => brokerTokenClient(boxSession(pasted, dir), SESSION)),
  ]) {
    if (!(refusal instanceof Error)) throw new Error("the identity was built");
    expect(refusal.message).toBe(`${BROKER_URL_VAR} is not an http or https URL`);
    expect(refusal.cause).toBeUndefined();
    expect(Bun.inspect(refusal)).not.toContain(pasted);
    expect(Bun.inspect(refusal)).not.toContain(CANARY_PW);
  }
});

test("a process that turns the person trade off is refused a box's enrollment, which trades as the person", async () => {
  const { dir } = await enrolledBox();
  const refusal = await refusalOf(() =>
    brokerTokenClient({ ...boxSession("http://broker.test", dir), [PERSON_TRADE_VAR]: "off" })
  );
  expect(refusal?.message).toBe(
    `${PERSON_TRADE_VAR}=off turns off every trade made as a person, and ${IDENTITY_VAR}=${IDENTITY_ENROLLMENT} trades this box's enrollment as the person whose launcher credential enrolled it; unset one of them`
  );
});
