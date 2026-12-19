// packages/envoy-client/src/__tests__/credential-less-requests.test.ts
//
// A request this client sends to the listener with no credential says so once per session, and a
// shell command can ask for the headers the session would present.
//
// A listener that asks for no credential answers a request without one exactly as it answers one
// with a token (`apiauth.go`), and its record counts the request as `credential=none`. So a
// machine whose trade fails, or that has no broker route at all, sends credential-less requests
// for as long as it runs, and only `withoutCredential`'s line says why on the machine.
// `dispatch envoy-credential` hands the same credential to a caller with no Envoy client of its
// own, such as a systemd timer's curl.
//
// Each row drives a real broker credential against a stand-in broker, or a stand-in credential
// whose mint fails, so nothing here asserts on a mocked transport.

import { afterEach, expect, mock, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import * as path from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { refusingOrigin } from "@legion/test-fixtures/refused-port";
import { brokerCredential, brokerTokenFor } from "../broker-credential";
import { runDispatchCli } from "../dispatch-cli";
import { NO_CREDENTIAL } from "../dispatch-envoy-credential-command";
import { DispatchClient } from "../dispatch-http";
import { readEnvoyConfig } from "../envoy-config";
import { type EnvoyEnvironment, envoySettings } from "../envoy-settings";
import { LoggableError } from "../errors";
import { createEnvoyClient, withoutCredentialOncePerSession } from "../transport";
import { brokerStandIns } from "./broker-stand-ins";

const { podEnvironment, servers, stubBroker, tempDir } = brokerStandIns("credential-less");

afterEach(() => {
  mock.restore();
});

/** The session a row's calls act for. */
const SESSION = "implementer-g1";

/** A listener that answers every call as a listener asking for no credential does, and keeps
 *  each request's `Authorization` header, "" where it carried none. */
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

/** A credential whose mint always fails with `why`, in this package's own words
 *  (`LoggableError`), as a broker that refuses this machine's trade leaves one. */
function unmintable(why: string) {
  return {
    scheme: "DPoP" as const,
    headers: (): Promise<Readonly<Record<string, string>>> =>
      Promise.reject(new LoggableError(why)),
    stale: () => {},
    secret: () => "",
  };
}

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
  // The request went, as a listener that asks for no credential takes it.
  expect(listener.authorizations).toEqual([""]);

  // The same session's later calls add no line, so a broker that stays down writes one line, not
  // one per call; a session this process moves to writes its own.
  await client.getRole("implementer");
  expect(lines).toHaveLength(1);
  session = "implementer-g2";
  await client.getRole("implementer");
  expect(lines).toHaveLength(2);
  expect(lines[1]).toContain("session implementer-g2");

  // A call that names the session it acts for is counted to that session, not to the one the host
  // is on now: a third session, which neither line names yet.
  const asked = listener.authorizations.length;
  await client
    .send({ sourceSessionID: "implementer-g3", targetSessionID: "ses_receiver", message: "hello" })
    .catch(() => undefined);
  expect(listener.authorizations.length).toBe(asked + 1);
  expect(lines).toHaveLength(3);
  expect(lines[2]).toContain("session implementer-g3");
});

// A request that reached nothing (a connection nobody took) sent nothing without a credential,
// so it says nothing and leaves the session's one line for a request that does.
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

// A host can move to another session while a request waits for its answer: the request is counted
// to the session it was sent for, and the session the host moved to keeps its own line.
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

// The control: nothing is said for a request that carries a credential, so a line in a log means
// a credential-less request and not merely a request.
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

  // A broker named with no identity says the identity is the gap, so a line written from it names
  // the variable to set.
  const noIdentity = await envoySettings(
    { ...env, AGENT_SECRETS_URL: "http://broker.test" },
    config,
    { nats: false }
  );
  expect(noIdentity.enabled === true && noIdentity.noCredential).toBe(
    "ENVOY_TOKEN, ENVOY_TOKEN_FILE and envoy.token name no bearer, and AGENT_SECRETS_MACHINE_IDENTITY names no identity this machine proves"
  );

  // The control: a machine with a route presents a credential and names no gap.
  const broker = stubBroker(600);
  const routed = await envoySettings(
    { ...podEnvironment(broker.url, "http://dispatch.test"), ENVOY_URL: listener.url },
    config,
    { nats: false }
  );
  expect(routed.enabled === true && routed.credential?.scheme).toBe("DPoP");
  expect(routed.enabled === true && routed.noCredential).toBeUndefined();
});

// A failure of the credential that quotes what a setting holds (a secret pasted into the wrong
// setting, which nothing holds) is named as every line naming a failed trade names it: by its
// class, its message withheld. The log line, the 401's error, a Dispatch call's error and the
// refusals of `dispatch envoy-credential` and `dispatch proxy` print none of it; a timer's journal
// keeps the command's refusal.
test("a credential whose failure quotes a setting's value names it withheld, in every line that names it", async () => {
  const broker = stubBroker(600);
  const listener = stubListener();
  const pasted = fixtureSecret("pasted");
  // A sign-in directory named by the pasted value, holding a sign-in that is no JSON: the
  // client's refusal of it quotes its path, so it is withheld.
  const signIns = path.join(tempDir(), pasted);
  mkdirSync(signIns, { mode: 0o700 });
  writeFileSync(path.join(signIns, "broken.json"), fixtureSecret("signin"), { mode: 0o600 });
  const env = {
    ...podEnvironment(broker.url, "http://dispatch.test"),
    AGENT_SECRETS_SIGNIN_DIR: signIns,
  };
  const lines: string[] = [];
  const client = createEnvoyClient({
    baseUrl: listener.url,
    retry: false,
    fetch: globalThis.fetch,
    credential: brokerCredential(env, SESSION),
    withoutCredential: withoutCredentialOncePerSession(
      (line) => lines.push(line),
      () => SESSION
    ),
  });
  await client.getRole("implementer");
  expect(lines.join("\n"), "the log line quotes the pasted value").not.toContain(pasted);
  expect(lines).toEqual([
    `session ${SESSION} sent a request to the listener with no credential (said once per session): this machine's Envoy credential could not be minted: Error (message withheld)`,
  ]);
  expect(listener.authorizations).toEqual([""]);
  // A listener that wants the credential answers 401, and the call's error names why the
  // credential could not be minted the same way, with no cause: Bun prints a cause with the error.
  const wanting = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: () => Response.json({ error: "this listener wants a credential" }, { status: 401 }),
  });
  servers.push(wanting);
  const answered401 = await createEnvoyClient({
    baseUrl: `http://127.0.0.1:${wanting.port}`,
    retry: false,
    fetch: globalThis.fetch,
    credential: brokerCredential(env, SESSION),
  })
    .getRole("implementer")
    .then(
      () => undefined,
      (error: unknown) => error
    );
  expect(answered401).toBeInstanceOf(Error);
  expect(Bun.inspect(answered401), "the 401 error quotes the pasted value").not.toContain(pasted);
  expect((answered401 as Error).message).toEndWith(
    "answered 401, and this machine's Envoy credential could not be minted: Error (message withheld)"
  );
  expect((answered401 as Error).cause).toBeUndefined();
  const refused = await envoyCredential(
    ["--method", "GET", "--url", `${listener.url}/v1/sessions`, "--session", SESSION],
    { ...env, ENVOY_URL: listener.url, ENVOY_CONFIG_FILE: path.join(tempDir(), "envoy.json") }
  );
  expect(refused.stderr, "the refusal quotes the pasted value").not.toContain(pasted);
  expect(refused.code).toBe(1);
  expect(refused.stderr).toBe(
    "dispatch envoy-credential: this machine's Envoy credential could not be minted: Error (message withheld)\n"
  );
  const dispatchFailure = await new DispatchClient(
    "http://dispatch.test",
    brokerCredential(env, SESSION)
  )
    .listProjects()
    .then(
      () => undefined,
      (error: unknown) => error
    );
  expect(
    Bun.inspect(dispatchFailure),
    "the Dispatch call's error quotes the pasted value"
  ).not.toContain(pasted);
  // The credential's own error, which names the failure as every line does: a Dispatch printer
  // puts its own words before it.
  expect(dispatchFailure).toBeInstanceOf(LoggableError);
  expect((dispatchFailure as Error).message).toBe("Error (message withheld)");
  let proxyErr = "";
  const proxied = await runDispatchCli(
    ["proxy", "--socket", path.join(tempDir(), "d.sock"), "--", "true"],
    {
      ...env,
      PATH: process.env.PATH,
      DISPATCH_HOST: "omp",
      DISPATCH_SESSION_ID: SESSION,
      ENVOY_CONFIG_FILE: path.join(tempDir(), "envoy.json"),
      DISPATCH_TOKEN_BROKER: "1",
      DISPATCH_STATE_DIR: tempDir(),
    },
    {
      stdout: () => {},
      readText: () => "",
      cwd: tempDir(),
      stderr: (text) => {
        proxyErr += text;
      },
    }
  );
  expect(proxyErr, "the proxy's refusal quotes the pasted value").not.toContain(pasted);
  expect(proxyErr).toStartWith(
    `dispatch proxy: the secrets broker gave session ${SESSION} no Dispatch token, so the proxy starts no command: Error (message withheld)\n`
  );
  expect(proxied).toBe(2);
  // A review's approval route trades through the same client, and names its failure the same way.
  const approving = await brokerCredential(env, `${SESSION}-approve`)
    .approveRoute?.()
    .then(
      () => undefined,
      (error: unknown) => error
    );
  expect(
    Bun.inspect(approving),
    "the approval route's error quotes the pasted value"
  ).not.toContain(pasted);
  expect((approving as Error).message).toBe("Error (message withheld)");
  // A trade whose signal has ended already answers the signal's reason, and the client's own
  // failure, which comes later, is handled rather than printed by the runtime as unhandled.
  const unhandled: unknown[] = [];
  const onUnhandled = (reason: unknown) => {
    unhandled.push(reason);
  };
  process.on("unhandledRejection", onUnhandled);
  try {
    const stopped = new Error("the caller stopped waiting");
    const trade = brokerTokenFor(env, `${SESSION}-ended`);
    const ended = await trade(AbortSignal.abort(stopped)).then(
      () => undefined,
      (error: unknown) => error
    );
    expect(ended).toBe(stopped);
    // The same session's next call waits on the same client, so its failure means the client's
    // making has failed; one turn of the event loop then lets the runtime report it if unhandled.
    await trade().then(
      () => undefined,
      () => undefined
    );
    const turn = Promise.withResolvers<void>();
    setImmediate(turn.resolve);
    await turn.promise;
  } finally {
    process.off("unhandledRejection", onUnhandled);
  }
  expect(unhandled.map((reason) => Bun.inspect(reason).includes(pasted))).toEqual([]);
  expect(broker.trades).toEqual([]);
});

/** Runs `dispatch envoy-credential` with `argv` in `env`, and answers its exit and its streams. */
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
  // The trade names the session the caller gave, which the listener holds a write to.
  expect(broker.trades.at(-1)?.form.get("session")).toBe(SESSION);
  // The proof names the request it was asked for: the method upper-cased, and the URL.
  const proof = JSON.parse(
    Buffer.from((headers.get("DPoP") ?? "").split(".")[1] ?? "", "base64url").toString("utf8")
  ) as { htm?: string; htu?: string };
  expect(proof.htm).toBe("POST");
  expect(proof.htu).toBe(url);
  // The listener takes those headers, which is what a curl caller does with them.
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

  // The control: the same machine with a bearer prints it, so exit 3 means no credential and not
  // a command that can never answer.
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

// `URL` reads a backslash as a path separator, and curl reads the bytes before an `@` as user
// information: the same string names two hosts. Each such URL is refused before any trade.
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
