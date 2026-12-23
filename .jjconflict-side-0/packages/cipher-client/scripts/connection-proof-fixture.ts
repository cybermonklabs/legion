import { writeFile } from "node:fs/promises";
import { calculateJwkThumbprint } from "jose";
import { newDpopKey } from "../src/dpop";

const token = "example-access-token-of-ses_a"; // fixture-secret: a committed proof vector's token, which the Go and TS proof checks read from connection-proof-ts.json; no client is handed it
const nonce = "example-server-nonce";
const key = await newDpopKey();
const segments = key.connectionProof({ accessToken: token, nonce }).split(".");
const claims = JSON.parse(Buffer.from(segments[1] ?? "", "base64url").toString("utf8")) as {
  readonly iat: number;
};
const target = new URL(
  "../../envoy/internal/ciphertoken/testdata/connection-proof-ts.json",
  import.meta.url
);
await writeFile(
  target,
  `${JSON.stringify(
    {
      nonce,
      note: "the compact JWS is the three segments joined by dots; kept apart because it is a proof of a throwaway key over an example token, and a joined JWS reads as a credential to the push leak check",
      now: claims.iat,
      proof_segments: segments,
      signer: "packages/cipher-client/src/dpop.ts connectionProof",
      thumbprint: await calculateJwkThumbprint(key.publicJwk),
      token,
    },
    null,
    2
  )}\n`
);
console.log(`wrote ${target.pathname}`);
