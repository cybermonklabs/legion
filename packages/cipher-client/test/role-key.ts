import { createPublicKey, generateKeyPairSync } from "node:crypto";
import { writeFile } from "node:fs/promises";
import { join } from "node:path";
import { calculateJwkThumbprint, type JWK } from "jose";
import { ROLE_KEY_FILE } from "../src/environment";

export async function writeRoleKey(dir: string): Promise<string> {
  const { privateKey } = generateKeyPairSync("ec", { namedCurve: "P-256" });
  const pem = privateKey.export({ format: "pem", type: "pkcs8" }).toString();
  await writeFile(join(dir, ROLE_KEY_FILE), pem, { mode: 0o600 });
  const { kty, crv, x, y } = createPublicKey(pem).export({ format: "jwk" });
  return await calculateJwkThumbprint({ kty, crv, x, y } as JWK);
}
