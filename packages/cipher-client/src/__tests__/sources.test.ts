import { afterAll, expect, test } from "bun:test";
import { randomBytes } from "node:crypto";
import { writeFile } from "node:fs/promises";
import type { LookupFunction } from "node:net";
import { join } from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  IDENTITY_KUBERNETES,
  IDENTITY_OIDC,
  IDENTITY_VAR,
  MACHINE_TOKEN_FILE_VAR,
  machineIdentity,
} from "../environment";
import { MACHINE_AUDIENCE_VAR } from "../machine-audience";
import { METADATA_HOST_VAR, metadataIdentity } from "../metadata-identity";
import { projectedToken } from "../projected-token";
import type { TokenSource } from "../source";
import {
  SUBJECT_TOKEN_TYPE_GOOGLE,
  SUBJECT_TOKEN_TYPE_JWT,
  SUBJECT_TOKEN_TYPE_KUBERNETES,
} from "../wire";

const makeDirectory = temporaryDirectories("broker-client");

const servers: { stop: (closeActive?: boolean) => void }[] = [];
afterAll(() => {
  for (const server of servers) server.stop(true);
});

async function tokenFile(contents: string): Promise<string> {
  const path = join(makeDirectory(), "token");
  await writeFile(path, contents, { mode: 0o600 });
  return path;
}

interface MetadataRequest {
  readonly path: string;
  readonly query: string;
  readonly flavor: string | null;
}

function stubMetadata(token: string): { host: string; asked: MetadataRequest[] } {
  const asked: MetadataRequest[] = [];
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: (request) => {
      const url = new URL(request.url);
      asked.push({
        path: url.pathname,
        query: url.search,
        flavor: request.headers.get("Metadata-Flavor"),
      });
      return new Response(`${token}\n`);
    },
  });
  servers.push(server);
  return { host: `127.0.0.1:${server.port}`, asked };
}

const MACHINE_IDENTITY_TOKEN = fixtureSecret("machine");

test("a projected token is read from its file at every read, trimmed", async () => {
  const first = fixtureSecret("first");
  const second = fixtureSecret("second");
  const path = await tokenFile(`${first}\n`);
  const source = projectedToken(path, "AGENT_SECRETS_MACHINE_TOKEN_FILE");
  expect(await source.read()).toEqual({
    token: first,
    tokenType: SUBJECT_TOKEN_TYPE_KUBERNETES,
  });
  await writeFile(path, `${second}\n`);
  expect((await source.read()).token).toBe(second);
  expect(source.describe()).toBe(
    "the projected service-account token AGENT_SECRETS_MACHINE_TOKEN_FILE names"
  );
});

test("a projected token file that is missing or empty is an error naming its variable, never an empty token", async () => {
  const missing = join(makeDirectory(), "absent");
  const variable = "AGENT_SECRETS_MACHINE_TOKEN_FILE";
  await expect(projectedToken(missing, variable).read()).rejects.toThrow(
    `read the projected service-account token ${variable} names: ENOENT`
  );
  const blank = await tokenFile("  \n");
  await expect(projectedToken(blank, variable).read()).rejects.toThrow(
    `the projected service-account token ${variable} names is empty`
  );
});

function fileIdentity(kind: string, path: string): TokenSource {
  const source = machineIdentity({ [IDENTITY_VAR]: kind, [MACHINE_TOKEN_FILE_VAR]: path });
  if (source === undefined) throw new Error(`${IDENTITY_VAR}=${kind} built no source`);
  return source;
}

// The assertion a pod's token has always met: the source answers the Kubernetes token type.
async function kubernetesTypeRefusal(source: TokenSource): Promise<string | undefined> {
  const { tokenType } = await source.read();
  return tokenType === SUBJECT_TOKEN_TYPE_KUBERNETES
    ? undefined
    : `answered ${tokenType}, not the Kubernetes type`;
}

test("each token-file identity reads its file at every read and sends its own type", async () => {
  const read = async (kind: string, tokenType: string, named: string): Promise<TokenSource> => {
    const first = fixtureSecret("first");
    const second = fixtureSecret("second");
    const path = await tokenFile(`${first}\n`);
    const source = fileIdentity(kind, path);
    expect(await source.read()).toEqual({ token: first, tokenType });
    await writeFile(path, `${second}\n`);
    expect(await source.read()).toEqual({ token: second, tokenType });
    expect(source.describe()).toBe(named);
    return source;
  };
  const kubernetes = await read(
    IDENTITY_KUBERNETES,
    SUBJECT_TOKEN_TYPE_KUBERNETES,
    `the projected service-account token ${MACHINE_TOKEN_FILE_VAR} names`
  );
  const oidc = await read(
    IDENTITY_OIDC,
    SUBJECT_TOKEN_TYPE_JWT,
    `the OIDC token ${MACHINE_TOKEN_FILE_VAR} names`
  );
  expect(await kubernetesTypeRefusal(kubernetes)).toBeUndefined();
  // The control: the same assertion refuses the oidc kind, so it tells the two types apart.
  expect(await kubernetesTypeRefusal(oidc)).toBe(
    `answered ${SUBJECT_TOKEN_TYPE_JWT}, not the Kubernetes type`
  );
});

test("an oidc token file that is missing or empty is an error naming its variable, never a service-account token", async () => {
  const missing = fileIdentity(IDENTITY_OIDC, join(makeDirectory(), "absent"));
  const blank = fileIdentity(IDENTITY_OIDC, await tokenFile("  \n"));
  await expect(missing.read()).rejects.toThrow(
    `read the OIDC token ${MACHINE_TOKEN_FILE_VAR} names: ENOENT`
  );
  await expect(blank.read()).rejects.toThrow(
    `the OIDC token ${MACHINE_TOKEN_FILE_VAR} names is empty`
  );
  for (const source of [missing, blank]) {
    const refusal = await source.read().then(
      () => "",
      (error: unknown) => (error instanceof Error ? error.message : String(error))
    );
    expect(refusal).not.toContain("service-account");
    expect(source.describe()).not.toContain("service-account");
  }
});

// If this test fails because it is brittle, delete it.
test("a token pasted into the token file's variable is named in no error", async () => {
  const pasted = `eyJhbGciOiJSUzI1NiJ9.${randomBytes(12).toString("hex")}.sig`;
  const source = projectedToken(pasted, "AGENT_SECRETS_MACHINE_TOKEN_FILE");
  const refusal = await source.read().then(
    () => undefined,
    (error: unknown) => (error instanceof Error ? error.message : String(error))
  );
  expect(refusal).toBe(
    "read the projected service-account token AGENT_SECRETS_MACHINE_TOKEN_FILE names: ENOENT"
  );
  expect(source.describe()).not.toContain(pasted);
});

test("a machine's identity token is asked for with format=full, the audience and the header", async () => {
  const metadata = stubMetadata(MACHINE_IDENTITY_TOKEN);
  const source = metadataIdentity("example-audience", {
    [METADATA_HOST_VAR]: metadata.host,
  } as NodeJS.ProcessEnv);
  expect(await source.read()).toEqual({
    token: MACHINE_IDENTITY_TOKEN,
    tokenType: SUBJECT_TOKEN_TYPE_GOOGLE,
  });
  expect(metadata.asked).toEqual([
    {
      path: "/computeMetadata/v1/instance/service-accounts/default/identity",
      query: "?audience=example-audience&format=full",
      flavor: "Google",
    },
  ]);
});

test("a metadata server that refuses is an error naming the variable that names it", async () => {
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: () => new Response("no identity here", { status: 403 }),
  });
  servers.push(server);
  const source = metadataIdentity("example-audience", {
    [METADATA_HOST_VAR]: `127.0.0.1:${server.port}`,
  } as NodeJS.ProcessEnv);
  await expect(source.read()).rejects.toThrow(
    `the metadata server ${METADATA_HOST_VAR} names answered HTTP 403`
  );
});

// If this test fails because it is brittle, delete it.
test.each([
  ["a host that resolves nowhere", `${randomBytes(9).toString("hex")}.invalid`, 1],
  ["a host with a user part", `operator:${randomBytes(9).toString("hex")}@127.0.0.1:1`, 0],
] as const)("a metadata host, %s, is named in no error", async (_case, pasted, lookups) => {
  const asked: string[] = [];
  const lookup: LookupFunction = (hostname, _options, callback) => {
    asked.push(hostname);
    const unresolved = Object.assign(new Error(`getaddrinfo ENOTFOUND ${hostname}`), {
      name: "DNSException",
      code: "ENOTFOUND",
      syscall: "getaddrinfo",
      hostname,
      errno: 4,
    });
    process.nextTick(() => callback(unresolved, "", 0));
  };
  const source = metadataIdentity(
    "example-audience",
    { [METADATA_HOST_VAR]: pasted } as NodeJS.ProcessEnv,
    { lookup }
  );
  const refusal = await source.read().then(
    () => undefined,
    (error: unknown) => error
  );
  if (!(refusal instanceof Error)) throw new Error("the metadata server answered");
  expect(asked).toHaveLength(lookups);
  expect(refusal.message).toStartWith(
    `the metadata server ${METADATA_HOST_VAR} names could not be reached: `
  );
  expect(Bun.inspect(refusal)).not.toContain(pasted);
  expect(Bun.inspect(refusal).toLowerCase()).not.toContain(pasted.split(/[.@]/)[0]?.toLowerCase());
});

test("no proxy variable can take the identity token", async () => {
  const taken: string[] = [];
  const proxy = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: (request) => {
      taken.push(request.url);
      return new Response("the.proxy.took.it");
    },
  });
  servers.push(proxy);
  const metadata = stubMetadata(MACHINE_IDENTITY_TOKEN);
  const proxyUrl = `http://127.0.0.1:${proxy.port}`;
  const source = metadataIdentity("example-audience", {
    [METADATA_HOST_VAR]: metadata.host,
    HTTP_PROXY: proxyUrl,
    http_proxy: proxyUrl,
    HTTPS_PROXY: proxyUrl,
    ALL_PROXY: proxyUrl,
    NODE_USE_ENV_PROXY: "1",
  } as NodeJS.ProcessEnv);

  const before = { ...process.env };
  process.env.HTTP_PROXY = proxyUrl;
  process.env.http_proxy = proxyUrl;
  process.env.HTTPS_PROXY = proxyUrl;
  process.env.ALL_PROXY = proxyUrl;
  process.env.NODE_USE_ENV_PROXY = "1";
  try {
    expect((await source.read()).token).toBe(MACHINE_IDENTITY_TOKEN);
  } finally {
    for (const name of [
      "HTTP_PROXY",
      "http_proxy",
      "HTTPS_PROXY",
      "ALL_PROXY",
      "NODE_USE_ENV_PROXY",
    ]) {
      if (before[name] === undefined) delete process.env[name];
      else process.env[name] = before[name];
    }
  }
  expect(taken).toEqual([]);
  expect(metadata.asked.length).toBe(1);
});

// If this test fails because it is brittle, delete it.
test("a machine's identity names GCE_METADATA_HOST only while it is set", () => {
  expect(metadataIdentity("https://audience.example", {} as NodeJS.ProcessEnv).describe()).toBe(
    "this machine's Google identity token for https://audience.example"
  );
  expect(
    metadataIdentity("https://audience.example", {
      [METADATA_HOST_VAR]: "127.0.0.1:9",
    } as NodeJS.ProcessEnv).describe()
  ).toBe(
    `this machine's Google identity token for https://audience.example (${METADATA_HOST_VAR} names the metadata server)`
  );
});

test("a machine's identity names an audience that is no clean URL by its variable, never its value", () => {
  // The token client prints `describe()` whole while it retries a trade (`TradeRetryingError`), and
  // a value that is no URL may be a secret pasted into the variable.
  const pasted = fixtureSecret("audience");
  for (const env of [{}, { [METADATA_HOST_VAR]: "127.0.0.1:9" }]) {
    const named = metadataIdentity(pasted, env as NodeJS.ProcessEnv).describe();
    expect(named.toLowerCase(), "describe quotes the audience").not.toContain(pasted.toLowerCase());
    expect(named).toStartWith(
      `this machine's Google identity token for the audience ${MACHINE_AUDIENCE_VAR} names`
    );
  }
});
