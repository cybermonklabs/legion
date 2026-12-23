import { createPrivateKey } from "node:crypto";
import { readFileSync, writeFileSync } from "node:fs";

const [jwkFile, pemFile] = Bun.argv.slice(2);
if (jwkFile === undefined || pemFile === undefined) {
  console.error("usage: bun writer-refusals-dpop-pem.ts <jwk key file> <pem key file>");
  process.exit(2);
}

const key = createPrivateKey({ format: "jwk", key: JSON.parse(readFileSync(jwkFile, "utf8")) });
writeFileSync(pemFile, key.export({ format: "pem", type: "pkcs8" }), { mode: 0o600 });
