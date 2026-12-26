import { expect, test } from "bun:test";
import { createPublicKey, generateKeyPairSync, type KeyObject, verify } from "node:crypto";
import { mkdtemp, rename, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { tokenFileClient } from "./environment";

interface Fixture {
  dir: string;
  env: Record<string, string>;
  broker: Bun.Server<undefined>;
  privateKey: KeyObject;
  trades(): number;
  replace(token: string, session?: string, age?: number, file?: string): Promise<void>;
}

async function fixture(run: (fixture: Fixture) => Promise<void>) {
  const f = await setup();
  try {
    await run(f);
  } finally {
    f.broker.stop(true);
    await rm(f.dir, { recursive: true, force: true });
  }
}

async function setup(): Promise<Fixture> {
  const dir = await mkdtemp(join(tmpdir(), "cipher-token-file-"));
  const { privateKey } = generateKeyPairSync("ec", { namedCurve: "P-256" });
  await writeFile(join(dir, "key.pem"), privateKey.export({ type: "pkcs8", format: "pem" }));
  const path = join(dir, "token");
  let trades = 0;
  const broker = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      if (new URL(request.url).pathname !== "/v1/oauth/token")
        return new Response(null, { status: 404 });
      trades += 1;
      return new Response(null, { status: 401 });
    },
  });
  const env = {
    AGENT_SECRETS_URL: broker.url.origin,
    AGENT_SECRETS_MACHINE_IDENTITY: "token-file",
    AGENT_SECRETS_KEY_DIR: dir,
    AGENT_SECRETS_SESSION: "session-one",
    CIPHER_TOKEN_FILE: path,
  };
  return {
    dir,
    env,
    broker,
    privateKey,
    trades: () => trades,
    async replace(token: string, session = "session-one", age = 3600000, file = path) {
      await writeFile(
        `${file}.next`,
        JSON.stringify({
          access_token: token,
          token_type: "DPoP",
          expires_at: new Date(Date.now() + age).toISOString(),
          session,
        })
      );
      await rename(`${file}.next`, file);
    },
  };
}

async function clientOf(env: Record<string, string>, read?: { asOf?: string }) {
  return tokenFileClient(env, "session-one", read);
}

test("token file signs a proof with the key in the key directory", () =>
  fixture(async (f) => {
    await f.replace("file-token");
    const client = await clientOf(f.env);
    const { accessToken } = await client.token();
    const proof = await client.key.proof({
      method: "GET",
      url: "https://service.example/",
      accessToken,
    });
    const [header, claims, signature] = proof.split(".");
    if (signature === undefined) throw new Error("missing signature");
    expect(
      verify(
        "sha256",
        Buffer.from(`${header}.${claims}`),
        { key: createPublicKey(f.privateKey), dsaEncoding: "ieee-p1363" },
        Buffer.from(signature, "base64url")
      )
    ).toBe(true);
  }));

test("token file rereads after each rename", () =>
  fixture(async (f) => {
    const client = await clientOf(f.env);
    await f.replace("first-token");
    expect((await client.token()).accessToken).toBe("first-token");
    await f.replace("new-token");
    expect((await client.token()).accessToken).toBe("new-token");
  }));

test("token file refuses an expired token", () =>
  fixture(async (f) => {
    await f.replace("old-token", "session-one", -1000);
    await expect((await clientOf(f.env)).token()).rejects.toThrow(/expired/);
  }));

test("token file refuses a token for another session", () =>
  fixture(async (f) => {
    const client = await clientOf(f.env);
    await f.replace("foreign-token", "session-two");
    await expect(client.token()).rejects.toThrow(/session/);
    await f.replace("own-token");
    expect((await client.token()).accessToken).toBe("own-token");
  }));

test("token file never trades", () =>
  fixture(async (f) => {
    await f.replace("file-token");
    expect((await (await clientOf(f.env)).token()).accessToken).toBe("file-token");
    expect(f.trades()).toBe(0);
  }));

test.each([
  [{}, "read.json"],
  [{ asOf: "2025-01-01T00:00:00Z" }, "read-as-of-2025-01-01T00:00:00Z.json"],
] as const)("missing %j kind fails closed", (read, name) =>
  fixture(async (f) => {
    await f.replace("write-token");
    const client = await clientOf(f.env, read);
    await expect(client.token()).rejects.toThrow(name);
    await f.replace("read-token", "session-one", 3600000, join(f.dir, name));
    expect((await client.token()).accessToken).toBe("read-token");
  })
);

test.each([
  [{}, "read.json"],
  [{ asOf: "2025-01-01T00:00:00Z" }, "read-as-of-2025-01-01T00:00:00Z.json"],
] as const)("the default path cannot masquerade as the %j kind", (read, name) =>
  fixture(async (f) => {
    const path = join(f.dir, name);
    await f.replace("write-token", "session-one", 3600000, path);
    await expect(clientOf({ ...f.env, CIPHER_TOKEN_FILE: path }, read)).rejects.toThrow(
      /CIPHER_TOKEN_FILE.*reserved/
    );
  })
);
