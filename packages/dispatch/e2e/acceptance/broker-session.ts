/** `bun e2e/acceptance/broker-session.ts`: the credential graph-store.sh writes with as a session
 *  the secrets broker proved a person's. Dispatch records such a session as that person's (an
 *  alias_of tuple, graphstore's aliases) only for an access token the broker scoped to the person,
 *  presented under RFC 9449's DPoP scheme with a fresh ES256 proof on every request
 *  (packages/envoy/internal/ciphertoken). The harness's broker is e2e/fake-broker.ts, which calls
 *  a token minted by e2e/fake-broker-token.ts live with the answer it carries, so this mints one
 *  bound to a key of its own and signs each request's proof with that key (`dpopProof`, as
 *  packages/cipher-client/src/dpop.ts signs a real session's).
 *
 *    mint KEY SESSION PERSON PROJECT
 *        makes a P-256 key and writes it to the file KEY, readable by its owner alone, and prints
 *        a token naming SESSION, acting for PERSON with PROJECT in its list, bound to that key.
 *    send KEY TOKEN METHOD URL OUT [JSON]
 *        sends METHOD URL with JSON as its body, presenting the token in the file TOKEN with a
 *        proof the key in KEY signed for this one request, writes the answer's body to the file
 *        OUT and prints its status.
 *
 *  Neither prints the key or, beyond what mint answers on standard output, the token. */
import { readFileSync, writeFileSync } from "node:fs";

import { dpopKey, dpopProof, dpopThumbprint, fakeBrokerToken } from "../fake-broker-token";

/** The client every token issued for acting as a session is issued to (oauthwire's
 *  ExchangeClientID): Dispatch refuses a token issued to any other. */
const exchangeClientID = "dispatch-token-exchange";

async function mint(keyFile: string, session: string, person: string, project: string) {
  const key = await dpopKey();
  writeFileSync(keyFile, JSON.stringify(key), { mode: 0o600 });
  const token = fakeBrokerToken({
    active: true,
    client_id: exchangeClientID,
    exp: Math.floor(Date.now() / 1000) + 3600,
    jkt: await dpopThumbprint(key),
    person,
    project_scope: "person",
    projects: [project],
    session,
  });
  process.stdout.write(token);
}

async function send(
  keyFile: string,
  tokenFile: string,
  method: string,
  url: string,
  out: string,
  body: string | undefined
) {
  // The file is mint's own export of the key, and importKey refuses any JWK that is not one.
  const key = JSON.parse(readFileSync(keyFile, "utf8")) as JsonWebKey;
  const token = readFileSync(tokenFile, "utf8").trim();
  const response = await fetch(url, {
    body,
    headers: {
      Authorization: `DPoP ${token}`,
      DPoP: await dpopProof(key, method, url, token),
      ...(body === undefined ? {} : { "Content-Type": "application/json" }),
    },
    method,
  });
  writeFileSync(out, new Uint8Array(await response.arrayBuffer()));
  process.stdout.write(String(response.status));
}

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
