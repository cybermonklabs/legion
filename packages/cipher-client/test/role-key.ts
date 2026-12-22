// packages/cipher-client/test/role-key.ts
//
// The key `agent-secrets keygen` writes into a session's agent-secrets directory, for the suites
// that hold a machine trade to it: a pod role's key and an agent box's enrolled key.

import { createPublicKey, generateKeyPairSync } from "node:crypto";
import { writeFile } from "node:fs/promises";
import { join } from "node:path";
import { calculateJwkThumbprint, type JWK } from "jose";
import { ROLE_KEY_FILE } from "../src/environment";

/** Writes a fresh P-256 key into `dir` as `agent-secrets keygen` does (PKCS#8 PEM, 0600) and
 *  answers its RFC 7638 thumbprint, the one a trade proving it embeds. */
export async function writeRoleKey(dir: string): Promise<string> {
  const { privateKey } = generateKeyPairSync("ec", { namedCurve: "P-256" });
  const pem = privateKey.export({ format: "pem", type: "pkcs8" }).toString();
  await writeFile(join(dir, ROLE_KEY_FILE), pem, { mode: 0o600 });
  const { kty, crv, x, y } = createPublicKey(pem).export({ format: "jwk" });
  return await calculateJwkThumbprint({ kty, crv, x, y } as JWK);
}
