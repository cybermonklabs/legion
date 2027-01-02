import { readFileSync } from "node:fs";
import { createServer } from "node:http";
import type { AddressInfo } from "node:net";
import { chromium } from "@playwright/test";

type Issuer = { issuer: string; client_id: string; client_secret_file: string };
type Person = { login: string; password_file: string };

const [issuerFile, personFile] = process.argv.slice(2);
if (!issuerFile || !personFile) {
  console.error("usage: bun issuer-probe.ts <issuer.json> <person.json>");
  process.exit(2);
}
const issuer: Issuer = JSON.parse(readFileSync(issuerFile, "utf8"));
const person: Person = JSON.parse(readFileSync(personFile, "utf8"));
const secret = readFileSync(issuer.client_secret_file, "utf8").trim();

function claimsOf(token: string): Record<string, unknown> {
  const payload = token.split(".")[1] ?? "";
  return JSON.parse(Buffer.from(payload, "base64url").toString("utf8"));
}

const discovery = await (await fetch(`${issuer.issuer}/.well-known/openid-configuration`)).json();
const keys = await (await fetch(discovery.jwks_uri)).json();
const callback = createServer((_, res) => res.end("ok"));
const listening = Promise.withResolvers<void>();
callback.listen(0, "127.0.0.1", listening.resolve);
await listening.promise;
const redirect = `http://127.0.0.1:${(callback.address() as AddressInfo).port}/auth/callback`;
const state = crypto.randomUUID();
const nonce = crypto.randomUUID();
const start = new URL(discovery.authorization_endpoint);
start.search = new URLSearchParams({
  client_id: issuer.client_id,
  nonce,
  redirect_uri: redirect,
  response_type: "code",
  scope: "openid email profile",
  state,
}).toString();

const browser = await chromium.launch({
  executablePath: process.env.TEST_PERSON_CHROMIUM || undefined,
});
try {
  const page = await browser.newPage();
  await page.goto(start.toString());
  await page.locator("#username").fill(person.login);
  await page.locator("#password").fill(readFileSync(person.password_file, "utf8"));
  const [landed] = await Promise.all([
    page.waitForURL((url) => url.toString().startsWith(redirect)),
    page.locator("#kc-login").click(),
  ]);
  void landed;
  const back = new URL(page.url());
  const code = back.searchParams.get("code");
  if (!code || back.searchParams.get("state") !== state) throw new Error(`no code in ${back}`);
  const answer = await fetch(discovery.token_endpoint, {
    body: new URLSearchParams({ code, grant_type: "authorization_code", redirect_uri: redirect }),
    headers: {
      Authorization: `Basic ${Buffer.from(`${encodeURIComponent(issuer.client_id)}:${encodeURIComponent(secret)}`).toString("base64")}`,
      "Content-Type": "application/x-www-form-urlencoded",
    },
    method: "POST",
  });
  const tokens = await answer.json();
  if (!answer.ok)
    throw new Error(`token endpoint answered ${answer.status}: ${JSON.stringify(tokens)}`);
  const header = JSON.parse(
    Buffer.from(String(tokens.id_token).split(".")[0] ?? "", "base64url").toString("utf8")
  );
  console.log(
    JSON.stringify({
      discovery: {
        issuer: discovery.issuer,
        authorization_endpoint: discovery.authorization_endpoint,
        token_endpoint: discovery.token_endpoint,
        jwks_uri: discovery.jwks_uri,
        revocation_endpoint: discovery.revocation_endpoint,
        token_endpoint_auth_methods_supported: discovery.token_endpoint_auth_methods_supported,
        id_token_signing_alg_values_supported: discovery.id_token_signing_alg_values_supported,
      },
      keys: (keys.keys as Array<Record<string, unknown>>).map(({ alg, kid, kty, use }) => ({
        alg,
        kid,
        kty,
        use,
      })),
      id_token_header: header,
      id_token_claims: claimsOf(tokens.id_token),
      nonce_matches: claimsOf(tokens.id_token).nonce === nonce,
      refresh_token: typeof tokens.refresh_token === "string" && tokens.refresh_token.length > 0,
      token_type: tokens.token_type,
    })
  );
} finally {
  await browser.close();
  callback.close();
}
