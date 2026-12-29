import { writeFileSync } from "node:fs";

import { fakeBrokerToken, jwkThumbprint } from "../fake-broker-token";

const curve = { name: "ECDSA", namedCurve: "P-256" } as const;

const exchangeClientID = "dispatch-token-exchange";

const daemonTokenScope = "legion-status";

const legionDaemonSessionPrefix = "legion-daemon:";

async function mint(keyFile: string, project: string, person: string) {
  const { privateKey } = await crypto.subtle.generateKey(curve, true, ["sign", "verify"]);
  const key = await crypto.subtle.exportKey("jwk", privateKey);
  writeFileSync(keyFile, JSON.stringify(key), { mode: 0o600 });
  process.stdout.write(
    fakeBrokerToken({
      active: true,
      client_id: exchangeClientID,
      exp: Math.floor(Date.now() / 1000) + 3600,
      jkt: await jwkThumbprint(key),
      person,
      project_scope: "named",
      projects: [project],
      scope: daemonTokenScope,
      session: `${legionDaemonSessionPrefix}${project}`,
      valid_for: 8,
    })
  );
}

const [keyFile, project, person, ...rest] = Bun.argv.slice(2);
if (keyFile === undefined || project === undefined || person === undefined || rest.length > 0) {
  console.error("usage: bun writer-refusals-broker.ts KEY PROJECT PERSON");
  process.exit(2);
}
mint(keyFile, project, person).catch((error: unknown) => {
  console.error(error);
  process.exit(1);
});
