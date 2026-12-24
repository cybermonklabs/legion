import { afterEach, expect, test } from "bun:test";
import { readdir, readFile, stat, writeFile } from "node:fs/promises";
import { createServer, type Server } from "node:http";
import { join } from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { calculateJwkThumbprint, type JWK } from "jose";
import { writeRoleKey } from "../../test/role-key";
import { CLIENT_ID, signedIn, writeSignIn } from "../../test/sign-ins";
import { importDpopKey } from "../dpop";
import {
  BROKER_URL_VAR,
  brokerTokenClient,
  IDENTITY_ISSUER_SOCKET,
  IDENTITY_VAR,
  ISSUER_SOCKET_VAR,
  KEY_DIR_VAR,
  machineIdentity,
  ROLE_KEY_FILE,
  SESSION_VAR,
} from "../environment";
import { IssuerSocketIdentity } from "../issuer-socket-identity";
import {
  SIGNIN_CLIENT_ID_VAR,
  SIGNIN_CLIENT_SECRET_FILE_VAR,
  SIGNIN_DIR_VAR,
  SIGNIN_ISSUER_VAR,
} from "../signins";
import { FORM_SESSION, SUBJECT_TOKEN_TYPE_KUBERNETES } from "../wire";
import { accepted, type StubTrade, stubBroker } from "./stub";

const prefix = "issuer-sock";
const scratch = temporaryDirectories(prefix, {
  root: socketRoot("issuer-socket-identity.test.ts's issuer socket", (root) =>
    socketPathRefusal(join(root, `${prefix}-XXXXXX`, "issuer.sock"))
  ),
});

const stops: (() => void)[] = [];
afterEach(() => {
  for (const stop of stops.splice(0)) stop();
});

interface Asked {
  readonly method: string;
  readonly path: string;
  readonly contentType: string;
  readonly body: unknown;
}

interface IssuerAnswer {
  readonly status: number;
  readonly body: string;
}

async function fakeIssuer(
  answer: (asked: Asked, count: number) => IssuerAnswer = () => ({
    status: 200,
    body: JSON.stringify({
      token: fixtureSecret("pod"),
      pod_uid: "pod-1",
      expires_at: "2026-12-25T00:00:00Z",
    }),
  })
): Promise<{ readonly path: string; readonly asked: Asked[]; readonly answered: string[] }> {
  const path = join(scratch(), "issuer.sock");
  const asked: Asked[] = [];
  const answered: string[] = [];
  const server: Server = createServer((request, response) => {
    let text = "";
    request.setEncoding("utf8");
    request.on("data", (chunk: string) => {
      text += chunk;
    });
    request.on("end", () => {
      let body: unknown;
      try {
        body = JSON.parse(text);
      } catch {
        body = text;
      }
      const one: Asked = {
        method: request.method ?? "",
        path: request.url ?? "",
        contentType: request.headers["content-type"] ?? "",
        body,
      };
      asked.push(one);
      const given = answer(one, asked.length);
      answered.push(given.body);
      response.writeHead(given.status, { "content-type": "application/json" });
      response.end(given.body);
    });
  });
  const listening = Promise.withResolvers<void>();
  server.once("error", listening.reject);
  server.listen(path, () => listening.resolve());
  await listening.promise;
  stops.push(() => server.close());
  return { path, asked, answered };
}

function field(value: unknown, name: string): string {
  if (typeof value !== "object" || value === null || !(name in value)) return "";
  const read: unknown = Reflect.get(value, name);
  return typeof read === "string" ? read : "";
}

function tokenOf(answer: string): string {
  return field(JSON.parse(answer), "token");
}

interface Broker {
  readonly url: string;
  readonly trades: StubTrade[];
}

function broker(): Broker {
  const stub = stubBroker(() => ({ body: accepted("session-access-token", 600) }));
  stops.push(stub.stop);
  return stub;
}

function socketSource(env: Record<string, string>, session: string): IssuerSocketIdentity {
  const identity = machineIdentity(env);
  if (!(identity instanceof IssuerSocketIdentity)) {
    throw new Error(`${IDENTITY_VAR}=${IDENTITY_ISSUER_SOCKET} made no issuer socket identity`);
  }
  return identity.forSession(session);
}

function sessionEnv(socket: string, keyDir: string, brokerUrl: string): Record<string, string> {
  return {
    [BROKER_URL_VAR]: brokerUrl,
    [IDENTITY_VAR]: IDENTITY_ISSUER_SOCKET,
    [ISSUER_SOCKET_VAR]: socket,
    [KEY_DIR_VAR]: keyDir,
    HOME: scratch(),
    AGENT_SECRETS_SIGNIN_DIR: join(scratch(), "signins"),
  };
}

async function trade(env: Record<string, string>, own: string): Promise<void> {
  const made = await brokerTokenClient(env, own);
  if (made === undefined) throw new Error("the factory made no client for the issuer's socket");
  try {
    await made.client.token();
  } finally {
    made.client.close();
  }
}

async function filesUnder(dir: string): Promise<string[]> {
  const found: string[] = [];
  for (const entry of await readdir(dir, { withFileTypes: true, recursive: true })) {
    if (entry.isFile()) found.push(join(entry.parentPath, entry.name));
  }
  return found;
}

test("each trade asks the socket for a pod token for the client's session and key, and trades that token", async () => {
  const issuer = await fakeIssuer();
  const stub = broker();
  const keyDir = scratch();
  const thumbprint = await writeRoleKey(keyDir);
  await trade(sessionEnv(issuer.path, keyDir, stub.url), "ses-alpha");

  expect(issuer.asked).toEqual([
    {
      method: "POST",
      path: "/v1/session-token",
      contentType: "application/json",
      body: { session: "ses-alpha", thumbprint },
    },
  ]);
  expect(stub.trades).toHaveLength(1);
  const form = stub.trades[0]?.form;
  expect(form?.get("subject_token")).toBe(tokenOf(issuer.answered[0] ?? ""));
  expect(form?.get("subject_token_type")).toBe(SUBJECT_TOKEN_TYPE_KUBERNETES);
  expect(form?.get(FORM_SESSION)).toBe("ses-alpha");
  expect(await calculateJwkThumbprint(stub.trades[0]?.proofHeader.jwk as JWK)).toBe(thumbprint);
});

test("each read asks the socket again, and the token is never written to disk", async () => {
  const issuer = await fakeIssuer((_, count) => ({
    status: 200,
    body: JSON.stringify({ token: `${fixtureSecret("pod")}-${count}`, pod_uid: "pod-1" }),
  }));
  const stub = broker();
  const keyDir = scratch();
  await writeRoleKey(keyDir);
  const env = sessionEnv(issuer.path, keyDir, stub.url);
  const source = socketSource(env, "ses-alpha");
  const first = await source.read();
  const second = await source.read();
  expect([first.token, second.token]).toEqual(issuer.answered.map(tokenOf));
  expect(issuer.asked).toHaveLength(2);

  await trade(env, "ses-alpha");
  const tokens = issuer.answered.map(tokenOf);
  for (const dir of [keyDir, env.HOME ?? "", env.AGENT_SECRETS_SIGNIN_DIR ?? ""]) {
    for (const file of await filesUnder(dir).catch(() => [])) {
      const held = await readFile(file, "utf8");
      for (const token of tokens) expect(held).not.toContain(token);
    }
  }
});

test("a new session id makes the next read ask for that id, with the same key", async () => {
  const issuer = await fakeIssuer();
  const stub = broker();
  const keyDir = scratch();
  const thumbprint = await writeRoleKey(keyDir);
  const env = sessionEnv(issuer.path, keyDir, stub.url);
  await trade(env, "ses-before-clear");
  await trade(env, "ses-after-clear");
  await trade({ ...env, [SESSION_VAR]: "ses-from-the-environment" }, "");
  await trade({ ...env, [SESSION_VAR]: "ses-from-the-environment" }, "ses-after-new");

  expect(issuer.asked.map((asked) => asked.body)).toEqual([
    { session: "ses-before-clear", thumbprint },
    { session: "ses-after-clear", thumbprint },
    { session: "ses-from-the-environment", thumbprint },
    { session: "ses-after-new", thumbprint },
  ]);
  expect(stub.trades.map((trade) => trade.form.get(FORM_SESSION))).toEqual([
    "ses-before-clear",
    "ses-after-clear",
    "ses-from-the-environment",
    "ses-after-new",
  ]);
});

test("a person's sign-in on the machine leaves the session's trade the session's own", async () => {
  const issuer = await fakeIssuer();
  const stub = broker();
  const keyDir = scratch();
  const thumbprint = await writeRoleKey(keyDir);
  const signins = join(scratch(), "signins");
  await writeSignIn(signins, await signedIn("ada@example.com"));
  const secret = join(scratch(), "client-secret");
  await writeFile(secret, `${fixtureSecret("client")}\n`, { mode: 0o600 });
  const made = await brokerTokenClient(
    {
      ...sessionEnv(issuer.path, keyDir, stub.url),
      [SIGNIN_DIR_VAR]: signins,
      [SIGNIN_ISSUER_VAR]: "https://accounts.example",
      [SIGNIN_CLIENT_ID_VAR]: CLIENT_ID,
      [SIGNIN_CLIENT_SECRET_FILE_VAR]: secret,
    },
    "ses-alpha"
  );
  if (made === undefined) throw new Error("the factory made no client for the issuer's socket");
  try {
    expect(made.signIn).toBeUndefined();
    await made.client.token();
  } finally {
    made.client.close();
  }
  const form = stub.trades[0]?.form;
  expect(form?.get("actor_token")).toBeNull();
  expect(form?.get("subject_token")).toBe(tokenOf(issuer.answered[0] ?? ""));
  expect(await calculateJwkThumbprint(stub.trades[0]?.proofHeader.jwk as JWK)).toBe(thumbprint);
});

test("a key directory with no key gets one of mode 0600 in a directory of mode 0700, and keeps it", async () => {
  const issuer = await fakeIssuer();
  const stub = broker();
  const keyDir = join(scratch(), "keys", "sessions");
  const env = sessionEnv(issuer.path, keyDir, stub.url);
  await trade(env, "ses-alpha");
  await trade(env, "ses-beta");

  expect((await stat(keyDir)).mode & 0o777).toBe(0o700);
  expect((await stat(join(keyDir, ROLE_KEY_FILE))).mode & 0o777).toBe(0o600);
  expect(await readdir(keyDir)).toEqual([ROLE_KEY_FILE]);
  const key = await importDpopKey(await readFile(join(keyDir, ROLE_KEY_FILE), "utf8"), "the key");
  const thumbprint = await calculateJwkThumbprint(key.publicJwk);
  const owned = await socketSource(env, "ses-gamma").key();
  expect(await calculateJwkThumbprint(owned.publicJwk)).toBe(thumbprint);
  expect(issuer.asked.map((asked) => field(asked.body, "thumbprint"))).toEqual([
    thumbprint,
    thumbprint,
  ]);
  expect(await calculateJwkThumbprint(stub.trades[1]?.proofHeader.jwk as JWK)).toBe(thumbprint);
});

test("an issuer that gives no token is refused, naming the setting and what the issuer said, never the path", async () => {
  const keyDir = scratch();
  await writeRoleKey(keyDir);
  const named = `the identity issuer's socket ${ISSUER_SOCKET_VAR} names`;
  const refusal = async (socket: string, session = "ses-alpha"): Promise<string> => {
    const source = socketSource(sessionEnv(socket, keyDir, "http://broker.test"), session);
    return await source.read().then(
      () => "no refusal",
      (error: unknown) => (error instanceof Error ? error.message : String(error))
    );
  };

  const absent = join(scratch(), "absent.sock");
  const unreached = await refusal(absent);
  expect(unreached).toStartWith(`${named} could not be reached: `);
  expect(unreached).not.toContain(absent);

  const held = await fakeIssuer(() => ({
    status: 409,
    body: "the auth service refused the session's registration: SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR\n",
  }));
  const said = await refusal(held.path);
  expect(said).toBe(
    `${named} answered HTTP 409: the auth service refused the session's registration: SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR`
  );
  expect(said).not.toContain(held.path);

  const empty = await fakeIssuer(() => ({
    status: 200,
    body: JSON.stringify({ pod_uid: "pod-1" }),
  }));
  expect(await refusal(empty.path)).toBe(`${named} answered no pod token`);

  const unnamed = await fakeIssuer();
  expect(await refusal(unnamed.path, " ")).toBe(
    `${named} mints a pod token for a named session, and this client trades under none`
  );
  expect(unnamed.asked).toHaveLength(0);
});

test("a trade the socket gives no token to fails with what the socket said", async () => {
  const issuer = await fakeIssuer(() => ({
    status: 502,
    body: "the auth service did not register the session",
  }));
  const stub = broker();
  const keyDir = scratch();
  await writeRoleKey(keyDir);
  const made = await brokerTokenClient(sessionEnv(issuer.path, keyDir, stub.url), "ses-alpha");
  if (made === undefined) throw new Error("the factory made no client for the issuer's socket");
  try {
    const failed = await made.client.token().then(
      () => "traded",
      (error: unknown) => (error instanceof Error ? error.message : String(error))
    );
    expect(failed).toContain(
      `${ISSUER_SOCKET_VAR} names answered HTTP 502: the auth service did not register the session`
    );
  } finally {
    made.client.close();
  }
  expect(stub.trades).toHaveLength(0);
});

test("the identity names the socket's setting, then the key directory's", () => {
  expect(() => machineIdentity({ [IDENTITY_VAR]: IDENTITY_ISSUER_SOCKET })).toThrow(
    `${ISSUER_SOCKET_VAR} is required by ${IDENTITY_VAR}=${IDENTITY_ISSUER_SOCKET}`
  );
  expect(() =>
    machineIdentity({
      [IDENTITY_VAR]: IDENTITY_ISSUER_SOCKET,
      [ISSUER_SOCKET_VAR]: "/run/issuer.sock",
    })
  ).toThrow(`${KEY_DIR_VAR} is required by ${IDENTITY_VAR}=${IDENTITY_ISSUER_SOCKET}`);
});
