/** `bun writer-refusals-dpop-pem.ts <jwk key file> <pem key file>`: writes the P-256 private key
 *  that `writer-refusals-session.ts mint` wrote as a JWK to the second file as one PKCS#8 PEM
 *  block, readable by its owner alone. It is the form the `dispatch` command reads from
 *  DISPATCH_BROKER_DPOP_KEY_FILE (packages/envoy-client/src/file-token-credential.ts), so
 *  writer-refusals.sh runs the real command on the broker token that file's key is bound to. It
 *  prints nothing, so no byte of the key reaches the driver's output. */
import { createPrivateKey } from "node:crypto";
import { readFileSync, writeFileSync } from "node:fs";

const [jwkFile, pemFile] = Bun.argv.slice(2);
if (jwkFile === undefined || pemFile === undefined) {
  console.error("usage: bun writer-refusals-dpop-pem.ts <jwk key file> <pem key file>");
  process.exit(2);
}

const key = createPrivateKey({ format: "jwk", key: JSON.parse(readFileSync(jwkFile, "utf8")) });
writeFileSync(pemFile, key.export({ format: "pem", type: "pkcs8" }), { mode: 0o600 });
