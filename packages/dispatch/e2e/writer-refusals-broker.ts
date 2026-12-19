/** `bun writer-refusals-broker.ts KEY PROJECT PERSON`: mints the broker token a Legion daemon
 *  writes its project's issues with, for the harness's fake broker (e2e/fake-broker.ts), using
 *  writer-refusals-token.ts: issued to the exchange, scoped by an operator's entry to
 *  the one project PROJECT (the project scope named), naming PERSON as that entry's person, proving
 *  session legion-daemon:PROJECT and holding the scope legion-status, which Dispatch reads as a
 *  daemon's own token (isIssueDaemon, packages/envoy/internal/dispatch/api/issue_role_holders.go).
 *  `writer-refusals-session.ts mint` cannot make it: it mints a token acting as its person, the
 *  project scope person, with no scope.
 *
 *  It makes a P-256 key, writes it to the file KEY as `writer-refusals-session.ts mint` writes its
 *  own, readable by its owner alone, and prints the token bound to that key, so
 *  `writer-refusals-session.ts send KEY TOKEN ...` signs each request's proof with it. It prints
 *  nothing else: no byte of the key, and the token only on standard output. */
import { writeFileSync } from "node:fs";

import { fakeBrokerToken } from "./writer-refusals-token";

/** The one curve every proof is made with: ES256, the only one Dispatch accepts. */
const curve = { name: "ECDSA", namedCurve: "P-256" } as const;

/** The client every token issued for acting as a session is issued to (oauthwire's
 *  ExchangeClientID): Dispatch refuses a token issued to any other. */
const exchangeClientID = "dispatch-token-exchange";

/** The scope the broker grants a Legion daemon's own token alone (oauthwire's
 *  ScopeLegionStatus). */
const daemonTokenScope = "legion-status";

/** What starts the session a Legion daemon writes its project's issues under (oauthwire's
 *  LegionDaemonSessionPrefix). */
const legionDaemonSessionPrefix = "legion-daemon:";

/** RFC 7638's thumbprint of a P-256 key, which is what a token's `jkt` binds it to: the SHA-256 of
 *  the key's required public members, in lexicographic order. */
async function thumbprint(jwk: JsonWebKey): Promise<string> {
  const members = JSON.stringify({ crv: jwk.crv, kty: jwk.kty, x: jwk.x, y: jwk.y });
  const digest = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(members));
  return Buffer.from(new Uint8Array(digest)).toString("base64url");
}

/** Writes a fresh key to keyFile and prints the daemon token of project, bound to that key. */
async function mint(keyFile: string, project: string, person: string) {
  const { privateKey } = await crypto.subtle.generateKey(curve, true, ["sign", "verify"]);
  const key = await crypto.subtle.exportKey("jwk", privateKey);
  writeFileSync(keyFile, JSON.stringify(key), { mode: 0o600 });
  process.stdout.write(
    fakeBrokerToken({
      active: true,
      client_id: exchangeClientID,
      exp: Math.floor(Date.now() / 1000) + 3600,
      jkt: await thumbprint(key),
      person,
      project_scope: "named",
      projects: [project],
      scope: daemonTokenScope,
      session: `${legionDaemonSessionPrefix}${project}`,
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
