import { readFileSync, writeFileSync } from "node:fs";

import { brokerProof, newBrokerKey } from "../fake-broker-proof";
import { fakeBrokerToken, jwkThumbprint } from "../fake-broker-token";

const exchangeClientID = "dispatch-token-exchange";

async function mint(keyFile: string, session: string, person: string, project: string) {
  const key = await newBrokerKey();
  writeFileSync(keyFile, JSON.stringify(key), { mode: 0o600 });
  const token = fakeBrokerToken({
    active: true,
    client_id: exchangeClientID,
    exp: Math.floor(Date.now() / 1000) + 3600,
    valid_for: 8,
    jkt: await jwkThumbprint(key),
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
  const key = JSON.parse(readFileSync(keyFile, "utf8")) as JsonWebKey;
  const token = readFileSync(tokenFile, "utf8").trim();
  const response = await fetch(url, {
    body,
    headers: {
      Authorization: `DPoP ${token}`,
      DPoP: await brokerProof(key, method, url, token),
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
