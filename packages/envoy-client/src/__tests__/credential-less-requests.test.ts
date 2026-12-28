import { afterEach, expect, mock, test } from "bun:test";
import { writeFileSync } from "node:fs";
import * as path from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { refusingOrigin } from "@legion/test-fixtures/refused-port";
import { brokerCredential } from "../broker-credential";
import { runDispatchCli } from "../dispatch-cli";
import { NO_CREDENTIAL } from "../dispatch-envoy-credential-command";
import { readEnvoyConfig } from "../envoy-config";
import { type EnvoyEnvironment, envoySettings } from "../envoy-settings";
import { createEnvoyClient, withoutCredentialOncePerSession } from "../transport";
import { brokerStandIns } from "./broker-stand-ins";

const { podEnvironment, servers, stubBroker, tempDir } = brokerStandIns("credential-less");

afterEach(() => {
  mock.restore();
});

const SESSION = "implementer-g1";

function stubListener(): { url: string; authorizations: string[] } {
  const authorizations: string[] = [];
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: (request) => {
      authorizations.push(request.headers.get("Authorization") ?? "");
      return Response.json({
        role: "implementer",
        holder: "ses_holder",
        last_seen: 1,
        state: "live",
      });
    },
  });
  servers.push(server);
  return { url: `http://127.0.0.1:${server.port}`, authorizations };
}

function unmintable(why: string) {
  return {
    scheme: "DPoP" as const,
    headers: (): Promise<Readonly<Record<string, string>>> => Promise.reject(new Error(why)),
    stale: () => false,
    secret: () => "",
  };
}

// If this test fails because it is brittle, delete it.
test("a send whose credential could not be minted says so once per session, naming why", async () => {
  const listener = stubListener();
  const lines: string[] = [];
  let session = SESSION;
  const client = createEnvoyClient({
    baseUrl: listener.url,
    retry: false,
    fetch: globalThis.fetch,
    credential: unmintable("the secrets broker did not answer"),
    withoutCredential: withoutCredentialOncePerSession(
      (line) => lines.push(line),
      () => session
    ),
  });

  await client.getRole("implementer");
  expect(lines).toEqual([
    `session ${SESSION} sent a request to the listener with no credential (said once per session): this machine's Envoy credential could not be minted: the secrets broker did not answer`,
  ]);
  expect(listener.authorizations).toEqual([""]);

  await client.getRole("implementer");
  expect(lines).toHaveLength(1);
  session = "implementer-g2";
  await client.getRole("implementer");
  expect(lines).toHaveLength(2);
  expect(lines[1]).toContain("session implementer-g2");

  const asked = listener.authorizations.length;
  await client
    .send({ sourceSessionID: "implementer-g3", targetSessionID: "ses_receiver", message: "hello" })
    .catch(() => undefined);
  expect(listener.authorizations.length).toBe(asked + 1);
  expect(lines).toHaveLength(3);
  expect(lines[2]).toContain("session implementer-g3");
});

test("a request that reaches no listener says nothing, and the session's next request does", async () => {
  const lines: string[] = [];
  const listener = stubListener();
  const notice = withoutCredentialOncePerSession(
    (line) => lines.push(line),
    () => SESSION
  );
  const options = {
    retry: false,
    fetch: globalThis.fetch,
    credential: unmintable("the secrets broker did not answer"),
    withoutCredential: notice,
  };
  const refused = await createEnvoyClient({ ...options, baseUrl: refusingOrigin() })
    .getRole("implementer")
    .then(
      () => undefined,
      (error: unknown) => error
    );
  expect(refused).toBeInstanceOf(Error);
  expect(lines).toEqual([]);
  await createEnvoyClient({ ...options, baseUrl: listener.url }).getRole("implementer");
  expect(lines).toHaveLength(1);
  expect(listener.authorizations).toEqual([""]);
});

test("a request answered after the host moved on is counted to the session it was sent for", async () => {
  const lines: string[] = [];
  const answer = Promise.withResolvers<void>();
  const asked = Promise.withResolvers<void>();
  let held = true;
  let session = SESSION;
  const client = createEnvoyClient({
    baseUrl: "http://listener.test",
    retry: false,
    fetch: async () => {
      if (held) {
        held = false;
        asked.resolve();
        await answer.promise;
      }
      return Response.json({ role: "implementer", holder: "h", last_seen: 1, state: "live" });
    },
    credential: unmintable("the secrets broker did not answer"),
    withoutCredential: withoutCredentialOncePerSession(
      (line) => lines.push(line),
      () => session
    ),
  });
  const first = client.getRole("implementer");
  await asked.promise;
  session = "implementer-g2";
  answer.resolve();
  await first;
  expect(lines).toHaveLength(1);
  expect(lines[0]).toContain(`session ${SESSION} `);
  await client.getRole("implementer");
  expect(lines).toHaveLength(2);
  expect(lines[1]).toContain("session implementer-g2 ");
});

test("a request that presents its broker token says nothing", async () => {
  const broker = stubBroker(600);
  const listener = stubListener();
  const lines: string[] = [];
  const client = createEnvoyClient({
    baseUrl: listener.url,
    retry: false,
    fetch: globalThis.fetch,
    credential: brokerCredential(podEnvironment(broker.url, "http://dispatch.test"), SESSION),
    withoutCredential: withoutCredentialOncePerSession(
      (line) => lines.push(line),
      () => SESSION
    ),
  });
  await client.getRole("implementer");
  expect(lines).toEqual([]);
  expect(listener.authorizations[0]).toStartWith("DPoP ");
});

// If this test fails because it is brittle, delete it.
test("a machine with no bearer and no broker route says which settings name neither", async () => {
  const listener = stubListener();
  const env: EnvoyEnvironment = { HOME: tempDir(), ENVOY_URL: listener.url };
  const config = await readEnvoyConfig(path.join(tempDir(), "envoy.json"), env, {
    cwd: tempDir(),
  });
  const settings = await envoySettings(env, config, { nats: false });
  if (!settings.enabled) throw new Error(`Envoy is off: ${settings.error ?? settings.notice}`);
  expect(settings.credential).toBeUndefined();
  expect(settings.noCredential).toBe(
    "ENVOY_TOKEN, ENVOY_TOKEN_FILE and envoy.token name no bearer, and AGENT_SECRETS_URL names no secrets broker to trade it at"
  );

  const noIdentity = await envoySettings(
    { ...env, AGENT_SECRETS_URL: "http://broker.test" },
    config,
    { nats: false }
  );
  expect(noIdentity.enabled === true && noIdentity.noCredential).toBe(
    "ENVOY_TOKEN, ENVOY_TOKEN_FILE and envoy.token name no bearer, and AGENT_SECRETS_MACHINE_IDENTITY names no identity this machine proves"
  );

  const broker = stubBroker(600);
  const routed = await envoySettings(
    { ...podEnvironment(broker.url, "http://dispatch.test"), ENVOY_URL: listener.url },
    config,
    { nats: false }
  );
  expect(routed.enabled === true && routed.credential?.scheme).toBe("DPoP");
  expect(routed.enabled === true && routed.noCredential).toBeUndefined();
});

async function envoyCredential(
  argv: readonly string[],
  env: Readonly<Record<string, string | undefined>>
): Promise<{ code: number; stdout: string; stderr: string }> {
  let stdout = "";
  let stderr = "";
  const code = await runDispatchCli(["envoy-credential", ...argv], env, {
    stdout: (text) => {
      stdout += text;
    },
    stderr: (text) => {
      stderr += text;
    },
    readText: () => "",
    cwd: tempDir(),
  });
  return { code, stdout, stderr };
}

test("dispatch envoy-credential prints the headers one request needs", async () => {
  const broker = stubBroker(600);
  const listener = stubListener();
  const env = {
    ...podEnvironment(broker.url, "http://dispatch.test"),
    ENVOY_URL: listener.url,
    ENVOY_CONFIG_FILE: path.join(tempDir(), "envoy.json"),
  };
  const url = `${listener.url}/v1/messages/send`;
  const printed = await envoyCredential(["--method", "post", "--url", url, "--session", SESSION], {
    ...env,
  });
  expect(printed.code).toBe(0);
  const headers = new Map(
    printed.stdout
      .split("\n")
      .filter((line) => line !== "")
      .map((line) => {
        const at = line.indexOf(": ");
        return [line.slice(0, at), line.slice(at + 2)] as const;
      })
  );
  expect([...headers.keys()]).toEqual(["Authorization", "DPoP"]);
  const token = broker.trades.at(-1)?.token;
  expect(headers.get("Authorization")).toBe(`DPoP ${token}`);
  expect(broker.trades.at(-1)?.form.get("session")).toBe(SESSION);
  const proof = JSON.parse(
    Buffer.from((headers.get("DPoP") ?? "").split(".")[1] ?? "", "base64url").toString("utf8")
  ) as { htm?: string; htu?: string };
  expect(proof.htm).toBe("POST");
  expect(proof.htu).toBe(url);
  await fetch(url, {
    method: "POST",
    headers: Object.fromEntries(headers),
    body: JSON.stringify({}),
  });
  expect(listener.authorizations.at(-1)).toBe(`DPoP ${token}`);
});

test("dispatch envoy-credential says a machine with no credential has none, and prints nothing", async () => {
  const listener = stubListener();
  const refused = await envoyCredential(
    ["--method", "GET", "--url", `${listener.url}/v1/sessions`],
    { HOME: tempDir(), ENVOY_URL: listener.url, ENVOY_CONFIG_FILE: path.join(tempDir(), "x.json") }
  );
  expect(refused.code).toBe(NO_CREDENTIAL);
  expect(refused.stdout).toBe("");
  expect(refused.stderr).toContain("AGENT_SECRETS_URL names no secrets broker to trade it at");

  const file = path.join(tempDir(), "envoy.json");
  const bearer = fixtureSecret("envoy");
  writeFileSync(file, JSON.stringify({ envoy: { enabled: true, url: listener.url } }));
  const held = await envoyCredential(["--method", "GET", "--url", `${listener.url}/v1/sessions`], {
    HOME: tempDir(),
    ENVOY_CONFIG_FILE: file,
    ENVOY_TOKEN: bearer,
  });
  expect(held.code).toBe(0);
  expect(held.stdout).toBe(`Authorization: Bearer ${bearer}\n`);
});

test("dispatch envoy-credential hands no credential to another origin", async () => {
  const broker = stubBroker(600);
  const listener = stubListener();
  const elsewhere = await envoyCredential(
    ["--method", "GET", "--url", "http://elsewhere.test/v1/sessions"],
    {
      ...podEnvironment(broker.url, "http://dispatch.test"),
      ENVOY_URL: listener.url,
      ENVOY_CONFIG_FILE: path.join(tempDir(), "envoy.json"),
    }
  );
  expect(elsewhere.code).toBe(2);
  expect(elsewhere.stdout).toBe("");
  expect(elsewhere.stderr).toContain("names another origin than the Envoy listener");
  expect(broker.trades).toEqual([]);
});

test("dispatch envoy-credential refuses a URL that curl could read to another host", async () => {
  const broker = stubBroker(600);
  const listener = stubListener();
  const host = new URL(listener.url).host;
  for (const url of [
    `http://${host}\\@elsewhere.test/v1/sessions`,
    `http://user@${host}/v1/sessions`,
    `http://${host}/v1/sessions\n`,
  ]) {
    const refused = await envoyCredential(["--method", "GET", "--url", url], {
      ...podEnvironment(broker.url, "http://dispatch.test"),
      ENVOY_URL: listener.url,
      ENVOY_CONFIG_FILE: path.join(tempDir(), "envoy.json"),
    });
    expect({ url, code: refused.code, stdout: refused.stdout }).toEqual({
      url,
      code: 2,
      stdout: "",
    });
  }
  expect(broker.trades).toEqual([]);
});
