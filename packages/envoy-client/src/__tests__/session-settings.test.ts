import { describe, expect, setDefaultTimeout, test } from "bun:test";
import { existsSync, mkdirSync, renameSync, writeFileSync } from "node:fs";
import * as path from "node:path";
import { signedIn, writeSignIn } from "@legion/cipher-client/test/sign-ins";
import { SUBJECT_TOKEN_TYPE_JWT, SUBJECT_TOKEN_TYPE_KUBERNETES } from "@legion/cipher-client/wire";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { HANG_GUARD_MS } from "@legion/test-fixtures/hang-guard";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { span } from "@legion/test-fixtures/wait";
import { CODEX_ROLE_IDENTITY_REFUSAL } from "../codex-pane";
import { runDispatchCli } from "../dispatch-cli";
import type { ActiveDispatchConfig, DispatchConfigResolution } from "../dispatch-config";
import type { SectionOff } from "../envoy-config";
import type { EnabledEnvoySettings, EnvoySettings } from "../envoy-settings";
import {
  handedConfigFile,
  sessionConfigFile,
  sessionDispatchSettings,
  sessionEnvoySettings,
  sessionSettings,
} from "../session-settings";
import { shellQuote } from "../shell-quote";
import { createEnvoyClient } from "../transport";
import { brokerStandIns } from "./broker-stand-ins";

setDefaultTimeout(HANG_GUARD_MS);

type DispatchWithToken =
  | SectionOff
  | (Omit<ActiveDispatchConfig, "credential"> & { readonly token: string });

type EnvoyWithToken =
  | SectionOff
  | (Omit<EnabledEnvoySettings, "credential"> & { readonly token: string | undefined });

function withToken(resolution: DispatchConfigResolution): DispatchWithToken;
function withToken(resolution: EnvoySettings): EnvoyWithToken;
function withToken(
  resolution: DispatchConfigResolution | EnvoySettings
): DispatchWithToken | EnvoyWithToken {
  if (!resolution.enabled) return resolution;
  const { credential, ...rest } = resolution;
  return { ...rest, token: credential?.secret() } as DispatchWithToken | EnvoyWithToken;
}

const tempDir = temporaryDirectories("session-settings");

function writeFile(file: string, contents: unknown): string {
  mkdirSync(path.dirname(file), { recursive: true });
  writeFileSync(file, typeof contents === "string" ? contents : JSON.stringify(contents));
  return file;
}

const FILE_TOKEN = fixtureSecret("file");

const dispatchOn = {
  enabled: true,
  serverUrl: "https://dispatch.example",
  token: FILE_TOKEN,
};
const envoyOn = {
  enabled: true,
  url: "http://listener.internal.example:9020",
  natsUrls: ["nats://nats.internal.example:4222"],
};

describe("sessionConfigFile", () => {
  test("names the file the harness reads", () => {
    expect(
      sessionConfigFile("omp", {
        HOME: "/home/someone",
        OMP_PROFILE: "work",
        PI_CODING_AGENT_DIR: "/agent",
      })
    ).toEqual({ path: "/agent/envoy.json", error: null });
  });

  test("turns a location that cannot be worked out into an error instead of a throw", () => {
    expect(sessionConfigFile("claude", { HOME: "/home/someone", XDG_CONFIG_HOME: "rel" })).toEqual({
      path: null,
      error: "XDG_CONFIG_HOME is rel, which is not an absolute path",
    });
  });
});

test("only the current Codex pane thread can use the pane registration for Dispatch and Envoy", async () => {
  const home = tempDir();
  const receipt = path.join(home, "pane-receipt.json");
  const chosen = {
    path: writeFile(path.join(home, "envoy.json"), {
      dispatch: dispatchOn,
      envoy: { ...envoyOn, token: FILE_TOKEN },
    }),
    error: null,
  } as const;
  const env = {
    HOME: home,
    LEGION_GENERATION: "5",
    LEGION_CODEX_PANE_RECEIPT: receipt,
    AGENT_SECRETS_URL: "https://broker.example",
    AGENT_SECRETS_MACHINE_IDENTITY: "pane",
    AGENT_SECRETS_KEY_DIR: home,
    ENVOY_TOKEN: FILE_TOKEN,
    DISPATCH_TOKEN: FILE_TOKEN,
  };
  const parent = "01900000-0000-7000-b000-000000000001";
  const child = "01900000-0000-7000-b000-000000000002";
  const settings = (session: string) => sessionSettings(chosen, env, { cwd: home, session });
  expect((await settings(parent)).dispatch.enabled).toBe(false);
  expect((await sessionEnvoySettings(chosen, env, { cwd: home, session: parent })).enabled).toBe(
    false
  );
  writeFile(receipt, { registrar: "account:fixture", generation: 4, session: parent });
  expect((await settings(parent)).dispatch.enabled).toBe(false);
  const cancelled = new AbortController();
  cancelled.abort();
  await expect(
    sessionSettings(chosen, env, { cwd: home, session: parent, codexPaneWait: cancelled.signal })
  ).rejects.toThrow();
  writeFile(receipt, { registrar: "account:fixture", generation: 5, session: parent });
  const denied = await settings(child);
  expect(denied.dispatch.enabled).toBe(false);
  expect(denied.envoy.enabled).toBe(false);
  expect((await sessionEnvoySettings(chosen, env, { cwd: home, session: child })).enabled).toBe(
    false
  );
  expect(
    (await sessionDispatchSettings(chosen, env, { cwd: home, session: child })).dispatch.enabled
  ).toBe(false);
  const parentSettings = await settings(parent);
  expect(parentSettings.dispatch).toMatchObject({ enabled: true, credential: { scheme: "DPoP" } });
  expect(parentSettings.envoy).toMatchObject({
    enabled: true,
    credential: { scheme: "DPoP" },
    inbound: { natsCredential: { kind: "broker" } },
  });
  expect(await sessionEnvoySettings(chosen, env, { cwd: home, session: parent })).toMatchObject({
    enabled: true,
    credential: { scheme: "DPoP" },
  });
});

const nativeBroker = brokerStandIns("native-codex-session-settings");
const nativeThread = "01900000-0000-7000-b000-000000000001";
const foreignThread = "01900000-0000-7000-b000-000000000002";

async function nativePod() {
  const broker = nativeBroker.stubBroker(600);
  const dispatch = nativeBroker.stubDispatch();
  const home = tempDir();
  const marker = path.join(home, "thread-5.json");
  const transcriptPath = path.join(home, "sessions", "rollout-example.jsonl");
  writeFileSync(marker, JSON.stringify({ threadId: nativeThread, transcriptPath }), {
    mode: 0o600,
  });
  const receipt = `${marker}.role`;
  writeFileSync(
    receipt,
    JSON.stringify({ threadId: nativeThread, claimToken: "legion-example-implementer" }),
    { mode: 0o600 }
  );
  const person = await signedIn("fixture@example.com");
  const signins = path.join(home, "signins");
  await writeSignIn(signins, person);
  writeFileSync(path.join(home, "key.pem"), person.box_key, { mode: 0o600 });
  const env = {
    ...nativeBroker.podEnvironment(broker.url, dispatch.url),
    HOME: home,
    CODEX_HOME: home,
    LEGION_GENERATION: "5",
    LEGION_CODEX_THREAD_FILE: marker,
    DISPATCH_TOKEN_BROKER: "1",
    AGENT_SECRETS_KEY_DIR: home,
    AGENT_SECRETS_SIGNIN_DIR: signins,
    AGENT_SECRETS_PERSON: person.person,
    ENVOY_TOKEN: fixtureSecret("listener"),
    NATS_AUTH: "none",
    NATS_NKEY_SEED: fixtureSecret("nats"),
    DISPATCH_TOKEN: fixtureSecret("dispatch"),
    DISPATCH_BROKER_DPOP_KEY_FILE: path.join(home, "rogue-dpop"),
    DISPATCH_BROKER_TOKEN_FILE: path.join(home, "rogue-token"),
    CIPHER_TOKEN_FILE: path.join(home, "rogue-cipher"),
  };
  const file = {
    path: writeFile(path.join(home, "envoy.json"), {
      dispatch: dispatchOn,
      envoy: { ...envoyOn, token: FILE_TOKEN },
    }),
    error: null,
  };
  return { broker, dispatch, env, home, file, receipt };
}

test.each([
  ["kubernetes", SUBJECT_TOKEN_TYPE_KUBERNETES],
  ["oidc", SUBJECT_TOKEN_TYPE_JWT],
])("the native %s Codex thread trades its token file, sending %s", async (identity, tokenType) => {
  const pod = await nativePod();
  const { broker, home, file } = pod;
  const env = { ...pod.env, AGENT_SECRETS_MACHINE_IDENTITY: identity };
  const options = { cwd: home, session: nativeThread };
  const settings = await sessionSettings(file, env, options);
  const { dispatch } = await sessionDispatchSettings(file, env, { ...options, tokenFiles: true });
  const envoy = await sessionEnvoySettings(file, env, options);
  for (const result of [settings.dispatch, settings.envoy, dispatch, envoy]) {
    if (!result.enabled || result.credential === undefined)
      throw new Error("expected a credential");
    expect(result.credential.scheme).toBe("DPoP");
    const headers = await result.credential.headers("GET", result.url);
    expect(headers["Authorization"]).toStartWith("DPoP ");
  }
  if (
    !envoy.enabled ||
    !("natsCredential" in envoy.inbound) ||
    envoy.inbound.natsCredential.kind !== "broker"
  ) {
    throw new Error("expected a brokered NATS connection");
  }
  await envoy.inbound.natsCredential.broker.ready();
  expect(broker.trades.length).toBeGreaterThan(0);
  for (const { form } of broker.trades) {
    expect(form.get("session")).toBe(nativeThread);
    expect(form.get("subject_token_type")).toBe(tokenType);
    expect(form.get("subject_token")).toBe(nativeBroker.projectedToken);
  }
  if (!dispatch.enabled) throw new Error("expected Dispatch");
  const count = broker.trades.length;
  await expect(
    Promise.resolve().then(() => dispatch.credential.headers("GET", dispatch.url, foreignThread))
  ).rejects.toThrow("different Codex thread");
  expect(broker.trades).toHaveLength(count);

  const workload = await sessionEnvoySettings(
    file,
    { ...env, LEGION_CODEX_THREAD_FILE: undefined },
    options
  );
  expect(workload).toMatchObject({
    enabled: true,
    credential: { scheme: "Bearer" },
    inbound: { natsCredential: { kind: "seed" } },
  });
});

test("the native Kubernetes Codex paths refuse unbound sessions and unsupported broker settings", async () => {
  const { broker, env, home, file, receipt } = await nativePod();
  for (const row of [
    { session: undefined, env },
    { session: "not-a-native-uuid", env },
    { session: foreignThread, env },
    { session: nativeThread, env: { ...env, DISPATCH_TOKEN_BROKER: "0" } },
    { session: nativeThread, env: { ...env, AGENT_SECRETS_MACHINE_TOKEN_FILE: undefined } },
    { session: nativeThread, env: { ...env, AGENT_SECRETS_MACHINE_IDENTITY: "token-file" } },
    { session: nativeThread, env: { ...env, AGENT_SECRETS_MACHINE_IDENTITY: "telepathy" } },
    {
      session: nativeThread,
      env: { ...env, AGENT_SECRETS_MACHINE_IDENTITY: "oidc", AGENT_SECRETS_KEY_DIR: undefined },
    },
  ]) {
    const options = { cwd: home, session: row.session };
    const settings = await sessionSettings(file, row.env, options);
    expect(settings.dispatch.enabled).toBe(false);
    expect(settings.envoy.enabled).toBe(false);
    expect((await sessionDispatchSettings(file, row.env, options)).dispatch.enabled).toBe(false);
    expect((await sessionEnvoySettings(file, row.env, options)).enabled).toBe(false);
  }
  for (const identity of ["telepathy", "metadata", undefined]) {
    const settings = await sessionSettings(
      file,
      { ...env, AGENT_SECRETS_MACHINE_IDENTITY: identity },
      { cwd: home, session: nativeThread }
    );
    expect(settings.notice).toBe(CODEX_ROLE_IDENTITY_REFUSAL);
  }
  expect(CODEX_ROLE_IDENTITY_REFUSAL).toBe(
    "the Codex role requires a kubernetes or oidc machine identity with its token file and key directory, and Dispatch broker settings"
  );
  writeFileSync(
    receipt,
    JSON.stringify({ threadId: foreignThread, claimToken: "different-claim" })
  );
  expect(
    (await sessionSettings(file, env, { cwd: home, session: nativeThread })).envoy.enabled
  ).toBe(false);
  expect(broker.trades).toHaveLength(0);
});

test("native Kubernetes Codex waits for the daemon role receipt without blocking its startup hook", async () => {
  const { env, home, file, receipt } = await nativePod();
  const pendingReceipt = `${receipt}.pending`;
  renameSync(receipt, pendingReceipt);
  const options = { cwd: home, session: nativeThread };
  let resolved = false;
  const waiting = sessionSettings(file, env, {
    ...options,
    codexPaneWait: AbortSignal.timeout(5_000),
  }).then((result) => {
    resolved = true;
    return result;
  });
  expect((await sessionDispatchSettings(file, env, options)).dispatch.enabled).toBe(false);
  await span(25, "leave the Envoy startup read pending before the daemon writes the role receipt");
  expect(resolved).toBe(false);
  renameSync(pendingReceipt, receipt);
  expect((await waiting).envoy).toMatchObject({ enabled: true, credential: { scheme: "DPoP" } });
});

test("a native Kubernetes Codex worker sends no anonymous request when its projected exchange cannot mint", async () => {
  const { broker, env, home, file } = await nativePod();
  const settings = await sessionEnvoySettings(
    file,
    { ...env, AGENT_SECRETS_MACHINE_TOKEN_FILE: path.join(home, "missing-projection") },
    { cwd: home, session: nativeThread, nats: false }
  );
  if (!settings.enabled || settings.credential === undefined) throw new Error("expected Envoy");
  const requests: Request[] = [];
  const client = createEnvoyClient({
    baseUrl: settings.url,
    credential: settings.credential,
    retry: false,
    fetch: (async (input, init) => {
      requests.push(new Request(input, init));
      return Response.json({ topics: [] });
    }) as typeof fetch,
  });
  await expect(client.getInterest(nativeThread)).rejects.toThrow();
  expect(requests).toHaveLength(0);
  expect(broker.trades).toHaveLength(0);
});

test("the direct Dispatch CLI cannot run hostless from a managed native Codex worker", async () => {
  const { broker, dispatch, env, home } = await nativePod();
  for (const inheritedHost of [undefined, "omp", "claude"]) {
    const output: string[] = [];
    const code = await runDispatchCli(
      ["api", "--method", "GET", "--path", "/api/v1/projects"],
      {
        ...env,
        DISPATCH_HOST: inheritedHost,
        DISPATCH_SESSION_ID: "unrelated-workload",
        DISPATCH_BROKER_DPOP_KEY_FILE: undefined,
        DISPATCH_BROKER_TOKEN_FILE: undefined,
      },
      {
        cwd: home,
        stdout: (text) => output.push(text),
        stderr: (text) => output.push(text),
        readText: () => "",
      }
    );
    expect(code).toBe(2);
    expect(output.join("")).toContain("CODEX_THREAD_ID is not set");
  }
  expect(dispatch.asked).toHaveLength(0);
  expect(broker.trades).toHaveLength(0);
});

describe("sessionSettings", () => {
  test("reads Dispatch and Envoy at once, each section's `!` command running beside the other's", async () => {
    const home = tempDir();
    const dispatchStarted = path.join(home, "dispatch-started");
    const envoyStarted = path.join(home, "envoy-started");
    const dispatchToken = fixtureSecret("dsp");
    const listenerToken = fixtureSecret("listener");
    const waitFor = (file: string) => `while [ ! -e ${shellQuote(file)} ]; do sleep 0.02; done`;
    const file = writeFile(path.join(home, "envoy.json"), {
      dispatch: {
        ...dispatchOn,
        token: `!touch ${shellQuote(dispatchStarted)}; ${waitFor(envoyStarted)}; echo ${dispatchToken}`,
      },
      envoy: {
        ...envoyOn,
        token: `!touch ${shellQuote(envoyStarted)}; ${waitFor(dispatchStarted)}; echo ${listenerToken}`,
      },
    });
    const settings = await sessionSettings(
      { path: file, error: null },
      { HOME: home, PATH: process.env["PATH"] },
      { cwd: tempDir() }
    );
    expect(withToken(settings.dispatch)).toMatchObject({ enabled: true, token: dispatchToken });
    expect(withToken(settings.envoy)).toMatchObject({ enabled: true, token: listenerToken });
  }, 30_000);

  // If this test fails because it is brittle, delete it.
  test("a missing file turns both sections off with its notice", async () => {
    const file = path.join(tempDir(), "envoy.json");
    expect(await sessionSettings({ path: file, error: null }, {}, { cwd: tempDir() })).toEqual({
      dispatch: {
        enabled: false,
        notice: `no envoy.json at ${file}: Dispatch is off`,
        error: null,
      },
      envoy: {
        enabled: false,
        notice: `no envoy.json at ${file}: Envoy is off`,
        error: null,
      },
      notice: `no envoy.json at ${file}: Dispatch and Envoy are off`,
    });
  });

  // If this test fails because it is brittle, delete it.
  test("a missing file beside a checkout that enables Dispatch: Dispatch on, Envoy off", async () => {
    const cwd = tempDir();
    const repoToken = fixtureSecret("repo");
    writeFile(path.join(cwd, ".envoy", "envoy.json"), {
      dispatch: { enabled: true, serverUrl: "https://repo.internal.example", token: repoToken },
    });
    const missing = path.join(tempDir(), "envoy.json");
    const settings = await sessionSettings(
      { path: missing, error: null },
      { HOME: tempDir() },
      { cwd }
    );
    expect(withToken(settings.dispatch)).toEqual({
      enabled: true,
      url: "https://repo.internal.example",
      token: repoToken,
    });
    expect(settings.notice).toBe(`no envoy.json at ${missing}: Envoy is off`);
  });

  // If this test fails because it is brittle, delete it.
  test("with a missing file and a variable that turns Envoy on, the notice names Dispatch alone", async () => {
    const file = path.join(tempDir(), "envoy.json");
    const settings = await sessionSettings(
      { path: file, error: null },
      { ENVOY_URL: "http://listener.internal.example:9020", ENVOY_NATS_URL: "nats://n:4222" },
      { cwd: tempDir() }
    );
    expect(settings.envoy.enabled).toBe(true);
    expect(settings.notice).toBe(`no envoy.json at ${file}: Dispatch is off`);
  });

  // If this test fails because it is brittle, delete it.
  test("DISPATCH_TOKEN_FILE with no DISPATCH_URL: the start notice names the lost DISPATCH_URL", async () => {
    const lost =
      "DISPATCH_TOKEN_FILE is set and DISPATCH_URL is not, so Dispatch is off: this shell lost the DISPATCH_URL it started with. Export DISPATCH_URL again, set to the Dispatch server that token is for";
    const tokenFile = writeFile(
      path.join(tempDir(), "DISPATCH_TOKEN"),
      `${fixtureSecret("pointer")}\n`
    );
    const missing = path.join(tempDir(), "envoy.json");
    const settings = await sessionSettings(
      { path: missing, error: null },
      { HOME: tempDir(), DISPATCH_TOKEN_FILE: tokenFile },
      { cwd: tempDir() }
    );
    expect(settings.dispatch).toEqual({ enabled: false, notice: lost, error: null });
    expect(settings.notice).toBe(`${lost}; no envoy.json at ${missing}: Envoy is off`);
    const envoyFile = writeFile(path.join(tempDir(), "envoy.json"), { envoy: envoyOn });
    expect(
      (
        await sessionSettings(
          { path: envoyFile, error: null },
          { HOME: tempDir(), DISPATCH_TOKEN_FILE: tokenFile },
          { cwd: tempDir(), nats: false }
        )
      ).notice
    ).toBe(lost);
  });

  // If this test fails because it is brittle, delete it.
  test("a section's error is the notice, beside a section that is on", async () => {
    const file = path.join(tempDir(), "envoy.json");
    const settings = await sessionSettings(
      { path: file, error: null },
      {
        DISPATCH_URL: "https://dispatch.example",
        ENVOY_URL: "http://listener.internal.example:9020",
        ENVOY_NATS_URL: "nats://n:4222",
      },
      { cwd: tempDir() }
    );
    expect(settings.notice).toBe(
      `Dispatch is off: DISPATCH_URL is set and no token is: set DISPATCH_TOKEN or DISPATCH_TOKEN_FILE, or dispatch.token in ${file}`
    );

    const envoyError = await sessionSettings(
      {
        path: writeFile(path.join(tempDir(), "envoy.json"), { dispatch: dispatchOn }),
        error: null,
      },
      { ENVOY_TOKEN_FILE: path.join(tempDir(), "missing"), ENVOY_URL: "http://l:9020" },
      { cwd: tempDir() }
    );
    expect(envoyError.dispatch.enabled).toBe(true);
    expect(envoyError.notice).toStartWith("Envoy is off: ENVOY_TOKEN_FILE");
  });

  // If this test fails because it is brittle, delete it.
  test("a checkout's envoy section is said, and neither section is touched by it", async () => {
    const file = writeFile(path.join(tempDir(), "envoy.json"), {
      dispatch: dispatchOn,
      envoy: envoyOn,
    });
    const cwd = tempDir();
    const checkout = writeFile(path.join(cwd, ".envoy", "envoy.json"), {
      envoy: { natsUrls: ["nats://repo.internal.example:4222"] },
    });
    const settings = await sessionSettings({ path: file, error: null }, {}, { cwd });
    expect(settings.dispatch).toMatchObject({ enabled: true, url: "https://dispatch.example" });
    expect(settings.envoy).toMatchObject({
      enabled: true,
      inbound: { natsUrls: envoyOn.natsUrls },
    });
    expect(settings.notice).toBe(
      `${checkout}: envoy is not read from a checkout's envoy.json; put it in ${file}`
    );
  });

  // If this test fails because it is brittle, delete it.
  test("a checkout's askNudge section is said only in the startup notice", async () => {
    const file = writeFile(path.join(tempDir(), "envoy.json"), {
      dispatch: dispatchOn,
      envoy: envoyOn,
    });
    const cwd = tempDir();
    const checkout = path.join(cwd, ".envoy", "envoy.json");
    const chosen = { path: file, error: null } as const;
    for (const askNudge of [{ enabled: false }, { enabled: "no" }, { on: false }, false]) {
      writeFile(checkout, { askNudge });
      const settings = await sessionSettings(chosen, {}, { cwd });
      expect(withToken(settings.dispatch)).toEqual({
        enabled: true,
        url: "https://dispatch.example",
        token: FILE_TOKEN,
      });
      expect(settings.envoy.enabled).toBe(true);
      expect(settings.notice).toBe(`askNudge in ${checkout} is not read; set it in ${file}`);
      for (let call = 0; call < 2; call += 1) {
        const read = await sessionDispatchSettings(chosen, {}, { cwd });
        expect(withToken(read.dispatch)).toEqual(withToken(settings.dispatch));
        expect(read.warnings).toEqual([]);
        expect(read.missing).toBeNull();
      }
    }
  });

  // If this test fails because it is brittle, delete it.
  test("a checkout's file that cannot be used is Dispatch's error, or said as not read while DISPATCH_URL replaces it", async () => {
    const file = writeFile(path.join(tempDir(), "envoy.json"), {
      dispatch: dispatchOn,
      envoy: envoyOn,
    });
    const cwd = tempDir();
    const checkout = writeFile(path.join(cwd, ".envoy", "envoy.json"), "{");
    const quiet = await sessionSettings({ path: file, error: null }, {}, { cwd });
    expect(quiet.envoy.enabled).toBe(true);
    expect(quiet.notice).toBe(`Dispatch is off: ${checkout}: invalid JSON at line 1, column 2`);

    const pane = await sessionSettings(
      { path: file, error: null },
      { DISPATCH_URL: "https://dispatch.example" },
      { cwd }
    );
    expect(pane.dispatch).toMatchObject({ enabled: true, url: "https://dispatch.example" });
    expect(pane.notice).toBe(
      `${checkout}: invalid JSON at line 1, column 2; not read while DISPATCH_URL is set`
    );
  });

  test("a file that turns a section off, or holds none for it, says nothing", async () => {
    const file = writeFile(path.join(tempDir(), "envoy.json"), {
      dispatch: { enabled: false },
      envoy: envoyOn,
    });
    const settings = await sessionSettings({ path: file, error: null }, {}, { cwd: tempDir() });
    expect(settings.dispatch.enabled).toBe(false);
    expect(settings.envoy.enabled).toBe(true);
    expect(settings.notice).toBeNull();

    const empty = writeFile(path.join(tempDir(), "envoy.json"), {});
    expect(
      (await sessionSettings({ path: empty, error: null }, {}, { cwd: tempDir() })).notice
    ).toBeNull();
  });

  // If this test fails because it is brittle, delete it.
  test("says once at the start which setting makes links print as references", async () => {
    const file = writeFile(path.join(tempDir(), "envoy.json"), { envoy: envoyOn });
    const secret = "pw-4c7e19";
    const at = async (url: string) =>
      (
        await sessionSettings(
          { path: file, error: null },
          { DISPATCH_URL: url, DISPATCH_TOKEN: "token" },
          { cwd: tempDir() }
        )
      ).notice;
    expect(await at("https://dispatch.example")).toBeNull();
    const notice = await at(`https://user:${secret}@dispatch.example`);
    expect(notice).toBe(
      "DISPATCH_URL is not a plain http(s) URL (it carries user info, a query, a fragment, '%' or '\\'), so the links Dispatch commands print are dispatch:// references; set DISPATCH_PUBLIC_URL to a plain https URL for dashboard links"
    );
    expect(notice).not.toContain(secret);
  });

  test("a file that cannot be read turns both off with one error", async () => {
    const file = writeFile(path.join(tempDir(), "envoy.json"), "{");
    const settings = await sessionSettings({ path: file, error: null }, {}, { cwd: tempDir() });
    const error = `${file}: invalid JSON at line 1, column 2`;
    expect(settings).toEqual({
      dispatch: { enabled: false, notice: null, error },
      envoy: { enabled: false, notice: null, error },
      notice: `${error}: Dispatch and Envoy are off`,
    });
  });

  // If this test fails because it is brittle, delete it.
  test("an Envoy with no NATS server says inbound messages are off, unless the caller opens no NATS connection", async () => {
    const file = writeFile(path.join(tempDir(), "envoy.json"), {
      dispatch: dispatchOn,
      envoy: { url: envoyOn.url },
    });
    const settings = await sessionSettings({ path: file, error: null }, {}, { cwd: tempDir() });
    expect(settings.envoy).toMatchObject({
      enabled: true,
      inbound: { off: "Envoy has no NATS server (envoy.natsUrls, ENVOY_NATS_URL)" },
    });
    expect(settings.notice).toBe(
      "Envoy's inbound messages are off: Envoy has no NATS server (envoy.natsUrls, ENVOY_NATS_URL); the Envoy tools still work"
    );
    const noNats = await sessionSettings(
      { path: file, error: null },
      {},
      { cwd: tempDir(), nats: false }
    );
    expect(noNats.notice).toBeNull();
  });

  test("inbound messages that Envoy's program receives are no fault to tell of", async () => {
    const file = writeFile(path.join(tempDir(), "envoy.json"), {
      dispatch: dispatchOn,
      envoy: { url: envoyOn.url },
    });
    const at = (inbound: string) =>
      sessionSettings({ path: file, error: null }, { ENVOY_INBOUND: inbound }, { cwd: tempDir() });
    const off = await at("off");
    expect(off.envoy).toMatchObject({ enabled: true, inbound: { chosen: true } });
    expect(off.notice).toBeNull();
    expect((await at("of")).notice).toBe(
      "Envoy's inbound messages are off: ENVOY_INBOUND is none of nats, listener and off; the Envoy tools still work"
    );
  });

  // If this test fails because it is brittle, delete it.
  test("a refused NATS seed turns off inbound messages alone, and the notice says why", async () => {
    const listenerToken = fixtureSecret("listener");
    const file = writeFile(path.join(tempDir(), "envoy.json"), {
      dispatch: dispatchOn,
      envoy: { ...envoyOn, token: listenerToken, natsSeed: "SUFILESEED" },
    });
    const settings = await sessionSettings(
      { path: file, error: null },
      { ENVOY_NATS_URL: "nats://elsewhere.internal.example:4222" },
      { cwd: tempDir() }
    );
    expect(withToken(settings.envoy)).toMatchObject({
      enabled: true,
      url: envoyOn.url,
      token: listenerToken,
      inbound: {
        off: `ENVOY_NATS_URL names other servers than ${file}'s envoy.natsUrls; set NATS_NKEY_SEED_FILE for them`,
      },
    });
    expect(settings.notice).toBe(
      `Envoy's inbound messages are off: ENVOY_NATS_URL names other servers than ${file}'s envoy.natsUrls; set NATS_NKEY_SEED_FILE for them; the Envoy tools still work`
    );
  });

  // If this test fails because it is brittle, delete it.
  test("an ENVOY_PASS_DEADLINE_MS raised to the heartbeat is said, naming both values", async () => {
    const file = writeFile(path.join(tempDir(), "envoy.json"), { envoy: envoyOn });
    const settings = await sessionSettings(
      { path: file, error: null },
      { ENVOY_HEARTBEAT_MS: "5000", ENVOY_PASS_DEADLINE_MS: "1500" },
      { cwd: tempDir() }
    );
    expect(settings.envoy).toMatchObject({ heartbeatMs: 5000, passDeadlineMs: 5000 });
    expect(settings.notice).toBe(
      "Envoy's pass deadline is 5000 ms, not the 1500 ms ENVOY_PASS_DEADLINE_MS names: a deadline inside one 5000 ms heartbeat interval would abandon every pass before the next tick, so the registration refresh the heartbeat posts for a stalled pass would never run"
    );
  });

  // If this test fails because it is brittle, delete it.
  test("a pass deadline at or above the heartbeat, unusable, or unset says nothing", async () => {
    const file = writeFile(path.join(tempDir(), "envoy.json"), { envoy: envoyOn });
    const noticeFor = async (env: Record<string, string>): Promise<string | null> =>
      (await sessionSettings({ path: file, error: null }, env, { cwd: tempDir() })).notice;
    expect(
      await noticeFor({ ENVOY_HEARTBEAT_MS: "5000", ENVOY_PASS_DEADLINE_MS: "5000" })
    ).toBeNull();
    expect(
      await noticeFor({ ENVOY_HEARTBEAT_MS: "5000", ENVOY_PASS_DEADLINE_MS: "7500" })
    ).toBeNull();
    for (const unusable of ["soon", "0", "-5000", ""]) {
      expect(
        await noticeFor({ ENVOY_HEARTBEAT_MS: "5000", ENVOY_PASS_DEADLINE_MS: unusable })
      ).toBeNull();
    }
    expect(await noticeFor({ ENVOY_HEARTBEAT_MS: "5000" })).toBeNull();
  });

  test("a location that cannot be worked out turns both off with that error", async () => {
    const error = "XDG_CONFIG_HOME is rel, which is not an absolute path";
    expect(await sessionSettings({ path: null, error }, {}, { cwd: tempDir() })).toEqual({
      dispatch: { enabled: false, notice: null, error },
      envoy: { enabled: false, notice: null, error },
      notice: `${error}: Dispatch and Envoy are off`,
    });
  });
});

describe("sessionDispatchSettings", () => {
  test("reads the chosen file again on every call", async () => {
    const file = writeFile(path.join(tempDir(), "envoy.json"), { dispatch: dispatchOn });
    const chosen = { path: file, error: null } as const;
    expect((await sessionDispatchSettings(chosen, {}, { cwd: tempDir() })).dispatch).toMatchObject({
      enabled: true,
      url: "https://dispatch.example",
    });
    writeFile(file, { dispatch: { ...dispatchOn, serverUrl: "https://moved.dispatch.example" } });
    expect((await sessionDispatchSettings(chosen, {}, { cwd: tempDir() })).dispatch).toMatchObject({
      enabled: true,
      url: "https://moved.dispatch.example",
    });
  });

  test("a location that cannot be worked out is an error", async () => {
    expect(
      await sessionDispatchSettings({ path: null, error: "no location" }, {}, { cwd: "/" })
    ).toEqual({
      dispatch: { enabled: false, notice: null, error: "no location" },
      warnings: [],
      missing: null,
    });
  });

  // If this test fails because it is brittle, delete it.
  test("returns what the read found beside Dispatch: the files it did not read, and a missing file", async () => {
    const cwd = tempDir();
    const old = writeFile(path.join(cwd, ".opencode", "envoy.json"), { dispatch: dispatchOn });
    const file = writeFile(path.join(tempDir(), "envoy.json"), { dispatch: dispatchOn });
    const read = await sessionDispatchSettings({ path: file, error: null }, {}, { cwd });
    expect({ ...read, dispatch: withToken(read.dispatch) }).toEqual({
      dispatch: { enabled: true, url: "https://dispatch.example", token: FILE_TOKEN },
      warnings: [
        `${old} is not read: mkdir -p ${shellQuote(path.join(cwd, ".envoy"))} && mv ${shellQuote(old)} ${shellQuote(path.join(cwd, ".envoy", "envoy.json"))}`,
      ],
      missing: null,
    });
    const absent = path.join(tempDir(), "envoy.json");
    expect(
      await sessionDispatchSettings(
        { path: absent, error: null },
        { HOME: tempDir() },
        { cwd: tempDir() }
      )
    ).toEqual({
      dispatch: {
        enabled: false,
        notice: `no envoy.json at ${absent}: Dispatch is off`,
        error: null,
      },
      warnings: [],
      missing: { link: null },
    });
  });

  test("commands: kept never runs a token command, and takes the value a run kept", async () => {
    const home = tempDir();
    const runs = path.join(home, "runs");
    const keptToken = fixtureSecret("kept");
    const file = writeFile(path.join(home, "envoy.json"), {
      dispatch: { ...dispatchOn, token: `!echo run >> ${shellQuote(runs)}; echo ${keptToken}` },
    });
    const chosen = { path: file, error: null } as const;
    const env = { HOME: home, PATH: process.env["PATH"] };
    expect(
      (await sessionDispatchSettings(chosen, env, { cwd: tempDir(), commands: "kept" })).dispatch
    ).toEqual({
      enabled: false,
      notice: null,
      error: `${file}: dispatch.token's command has not run in this process yet, and this read does not run it`,
    });
    expect(existsSync(runs)).toBe(false);
    expect(
      withToken((await sessionDispatchSettings(chosen, env, { cwd: tempDir() })).dispatch)
    ).toMatchObject({
      token: keptToken,
    });
    expect(existsSync(runs)).toBe(true);
    expect(
      withToken(
        (await sessionDispatchSettings(chosen, env, { cwd: tempDir(), commands: "kept" })).dispatch
      )
    ).toMatchObject({ enabled: true, token: keptToken });
  });
});

describe("handedConfigFile", () => {
  test("names the file ENVOY_CONFIG_FILE names, refuses a relative one, and is null when it is unset or empty", () => {
    expect(handedConfigFile({ ENVOY_CONFIG_FILE: "/handed/envoy.json" })).toEqual({
      path: "/handed/envoy.json",
      error: null,
    });
    expect(handedConfigFile({ ENVOY_CONFIG_FILE: "envoy.json" })).toEqual({
      path: null,
      error: "ENVOY_CONFIG_FILE is envoy.json, which is not an absolute path",
    });
    expect(handedConfigFile({})).toBeNull();
    expect(handedConfigFile({ ENVOY_CONFIG_FILE: "" })).toBeNull();
  });
});

describe("sessionEnvoySettings", () => {
  test("is Envoy from the file, and a location that cannot be worked out is an error", async () => {
    const file = writeFile(path.join(tempDir(), "envoy.json"), { envoy: envoyOn });
    expect(
      await sessionEnvoySettings({ path: file, error: null }, {}, { cwd: tempDir(), nats: false })
    ).toMatchObject({
      enabled: true,
      url: envoyOn.url,
      inbound: { off: "this session opens no NATS connection" },
    });
    expect(
      await sessionEnvoySettings({ path: null, error: "no location" }, {}, { cwd: "/" })
    ).toEqual({
      enabled: false,
      notice: null,
      error: "no location",
    });
  });
});

describe("the OpenCode-era file", () => {
  // If this test fails because it is brittle, delete it.
  test("is not read in place of a missing neutral file: each section still off names the move", async () => {
    const home = tempDir();
    const marker = path.join(home, "old-token-ran");
    const old = writeFile(path.join(home, ".config", "opencode", "envoy.json"), {
      dispatch: {
        enabled: true,
        serverUrl: "https://dispatch.example",
        token: `!touch ${shellQuote(marker)}; echo old-token`,
      },
    });
    const neutral = path.join(home, ".config", "legion", "envoy.json");
    const move = `${old} is not read: mkdir -p ~/.config/legion && mv ~/.config/opencode/envoy.json ~/.config/legion/`;
    const chosen = { path: neutral, error: null } as const;

    const settings = await sessionSettings(chosen, { HOME: home }, { cwd: tempDir() });
    expect(settings.dispatch).toEqual({
      enabled: false,
      notice: `no envoy.json at ${neutral}: Dispatch is off; ${move}`,
      error: null,
    });
    expect(settings.envoy).toMatchObject({ enabled: false, error: null });
    expect(settings.notice).toBe(
      `no envoy.json at ${neutral}: Dispatch and Envoy are off; ${move}`
    );
    const envoyOn = { HOME: home, ENVOY_NATS_URL: "nats://nats.internal.example:4222" };
    expect((await sessionSettings(chosen, envoyOn, { cwd: tempDir() })).notice).toBe(
      `no envoy.json at ${neutral}: Dispatch is off; ${move}`
    );
    const environmentToken = fixtureSecret("dsp");
    const dispatchOn = {
      HOME: home,
      DISPATCH_URL: "https://dispatch.example",
      DISPATCH_TOKEN: environmentToken,
    };
    expect((await sessionSettings(chosen, dispatchOn, { cwd: tempDir() })).notice).toBe(
      `no envoy.json at ${neutral}: Envoy is off; ${move}`
    );
    expect(existsSync(marker)).toBe(false);

    writeFile(neutral, { dispatch: { enabled: true, token: "new-token" } });
    const read = await sessionSettings(chosen, { HOME: home }, { cwd: tempDir() });
    expect({ ...read, dispatch: withToken(read.dispatch) }).toMatchObject({
      dispatch: { token: "new-token" },
      notice: null,
    });
  });

  // If this test fails because it is brittle, delete it.
  test("a checkout's .opencode/envoy.json is named in the start notice, and nothing of it is used", async () => {
    const cwd = tempDir();
    const old = writeFile(path.join(cwd, ".opencode", "envoy.json"), {
      dispatch: { enabled: true, serverUrl: "https://old.internal.example", token: "t" },
    });
    const file = writeFile(path.join(tempDir(), "envoy.json"), {
      dispatch: dispatchOn,
      envoy: envoyOn,
    });
    const settings = await sessionSettings({ path: file, error: null }, {}, { cwd });
    expect(withToken(settings.dispatch)).toEqual({
      enabled: true,
      url: "https://dispatch.example",
      token: FILE_TOKEN,
    });
    expect(settings.notice).toBe(
      `${old} is not read: mkdir -p ${shellQuote(path.join(cwd, ".envoy"))} && mv ${shellQuote(old)} ${shellQuote(path.join(cwd, ".envoy", "envoy.json"))}`
    );
  });

  test("is not read when XDG_CONFIG_HOME puts the neutral file in another directory", async () => {
    const home = tempDir();
    const old = writeFile(path.join(home, ".config", "opencode", "envoy.json"), {
      dispatch: { enabled: true, token: "old-token" },
    });
    const pane = { HOME: home, XDG_CONFIG_HOME: "/var/lib/legion/home/.config" };
    const chosen = sessionConfigFile("omp", pane);
    expect(chosen).toEqual({ path: "/var/lib/legion/home/.config/legion/envoy.json", error: null });
    expect((await sessionSettings(chosen, pane, { cwd: tempDir() })).notice).toBe(
      `no envoy.json at /var/lib/legion/home/.config/legion/envoy.json: Dispatch and Envoy are off; ${old} is not read under XDG_CONFIG_HOME=${pane.XDG_CONFIG_HOME}`
    );
  });
});

describe("old user file notices", () => {
  // If this test fails because it is brittle, delete it.
  test("a profile's missing file stays off, tells every harness where the old file belongs, and never runs its token", async () => {
    const home = tempDir();
    const marker = path.join(home, "old-token-ran");
    const old = writeFile(path.join(home, ".config", "opencode", "envoy.json"), {
      dispatch: {
        enabled: true,
        serverUrl: "https://old.dispatch.example",
        token: `!touch ${shellQuote(marker)}; echo old-token`,
      },
    });
    const profiles = [
      ["omp", { OMP_PROFILE: "work", PI_CODING_AGENT_DIR: path.join(home, "omp") }],
      ["claude", { CLAUDE_CONFIG_DIR: path.join(home, "claude") }],
    ] as const;

    for (const [harness, profile] of profiles) {
      const env = { HOME: home, ...profile };
      const chosen = sessionConfigFile(harness, env);
      if (chosen.path === null) throw new Error(chosen.error);
      const settings = await sessionSettings(chosen, env, { cwd: tempDir() });
      expect(settings.dispatch).toEqual({
        enabled: false,
        notice: `no envoy.json at ${chosen.path}: Dispatch is off; ${old} is not read for this profile; copy or link it to ${chosen.path}, or write that file`,
        error: null,
      });
      expect(settings.envoy).toEqual({
        enabled: false,
        notice: `no envoy.json at ${chosen.path}: Envoy is off; ${old} is not read for this profile; copy or link it to ${chosen.path}, or write that file`,
        error: null,
      });
      expect(settings.notice).toBe(
        `no envoy.json at ${chosen.path}: Dispatch and Envoy are off; ${old} is not read for this profile; copy or link it to ${chosen.path}, or write that file`
      );
      expect(existsSync(marker)).toBe(false);
    }
  });

  test("a relocated XDG neutral file stays off, without reading or asking to move the old file", async () => {
    const home = tempDir();
    const marker = path.join(home, "old-token-ran");
    const old = writeFile(path.join(home, ".config", "opencode", "envoy.json"), {
      dispatch: {
        enabled: true,
        serverUrl: "https://old.dispatch.example",
        token: `!touch ${shellQuote(marker)}; echo old-token`,
      },
    });
    const configHome = path.join(home, "relocated-config");
    const env = { HOME: home, XDG_CONFIG_HOME: configHome };
    const chosen = sessionConfigFile("omp", env);
    if (chosen.path === null) throw new Error(chosen.error);

    const settings = await sessionSettings(chosen, env, { cwd: tempDir() });
    expect(settings.notice).toBe(
      `no envoy.json at ${chosen.path}: Dispatch and Envoy are off; ${old} is not read under XDG_CONFIG_HOME=${configHome}`
    );
    expect(settings.notice).not.toContain("move");
    expect(existsSync(marker)).toBe(false);
  });
});
