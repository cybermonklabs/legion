import { expect, test } from "bun:test";
import { generateKeyPairSync } from "node:crypto";
import { mkdtemp, rename, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { brokerCredential, brokerRouteConfigured } from "./broker-credential";
import { unhostedDispatch } from "./dispatch-commands/host-session";
import { brokerNatsCredential } from "./nats-credential";
import { createEnvoyClient } from "./transport";

async function withTokenFile(
  run: (
    env: Record<string, string>,
    replace: (token: string, session?: string) => Promise<void>
  ) => Promise<void>
) {
  const dir = await mkdtemp(join(tmpdir(), "envoy-token-file-"));
  const path = join(dir, "token");
  const env = {
    AGENT_SECRETS_MACHINE_IDENTITY: "token-file",
    AGENT_SECRETS_KEY_DIR: dir,
    AGENT_SECRETS_SESSION: "session-one",
    CIPHER_TOKEN_FILE: path,
  };
  const { privateKey } = generateKeyPairSync("ec", { namedCurve: "P-256" });
  try {
    await writeFile(join(dir, "key.pem"), privateKey.export({ type: "pkcs8", format: "pem" }));
    await run(env, async (token, session = "session-one") => {
      await writeFile(
        `${path}.next`,
        JSON.stringify({
          access_token: token,
          token_type: "DPoP",
          expires_at: new Date(Date.now() + 60000).toISOString(),
          session,
        })
      );
      await rename(`${path}.next`, path);
    });
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
}

test("HTTP selects the token-file route without a broker URL and rereads on the next request", () =>
  withTokenFile(async (env, replace) => {
    expect(brokerRouteConfigured(env).traded).toBe(true);
    const credential = brokerCredential(env, "session-one");
    const url = "https://service.example/";
    await replace("first-token");
    expect((await credential.headers("GET", url)).Authorization).toBe("DPoP first-token");
    await replace("new-token");
    expect((await credential.headers("GET", url)).Authorization).toBe("DPoP new-token");
    await expect(brokerCredential(env, "session-one", {}).headers("GET", url)).rejects.toThrow(
      "read.json"
    );
  }));

test("the Dispatch command resolves token-file credentials and refuses a missing read kind", () =>
  withTokenFile(async (env, replace) => {
    const settings = { ...env, DISPATCH_URL: "https://service.example/" };
    await replace("file-token");
    const dispatch = await unhostedDispatch(settings, "read");
    if ("problem" in dispatch) throw new Error(dispatch.problem);
    expect(
      (await dispatch.config.credential.headers("GET", dispatch.config.url)).Authorization
    ).toBe("DPoP file-token");
    const read = await unhostedDispatch(
      { ...settings, DISPATCH_TOKEN_BROKER_READ: "1", DISPATCH_TOKEN: "unrelated-bearer" },
      "read"
    );
    if ("problem" in read) throw new Error(read.problem);
    await expect(read.config.credential.headers("GET", read.config.url)).rejects.toThrow(
      "read.json"
    );
  }));

test("listener transport sends nothing on a token-file failure but keeps legacy exchange fallback", () =>
  withTokenFile(async (env) => {
    const authorizations: string[] = [];
    let exchanges = 0;
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch(request) {
        if (new URL(request.url).pathname === "/v1/oauth/token") {
          exchanges += 1;
          return Response.json({ error: "invalid_grant" }, { status: 400 });
        }
        authorizations.push(request.headers.get("Authorization") ?? "");
        return Response.json({
          role: "implementer",
          holder: "ses_holder",
          last_seen: 1,
          state: "live",
        });
      },
    });
    try {
      const options = { baseUrl: server.url.origin, retry: false, fetch } as const;
      const path = join(env.AGENT_SECRETS_KEY_DIR ?? "", "subject");
      await writeFile(path, "fixture-subject-token");
      const legacy = brokerCredential(
        {
          AGENT_SECRETS_URL: server.url.origin,
          AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
          AGENT_SECRETS_MACHINE_TOKEN_FILE: path,
          HOME: env.AGENT_SECRETS_KEY_DIR,
        },
        "session-one"
      );
      await createEnvoyClient({ ...options, credential: legacy }).getRole("implementer");
      expect(authorizations).toEqual([""]);
      expect(exchanges).toBe(1);
      const direct = createEnvoyClient({
        ...options,
        credential: brokerCredential(env, "session-one"),
      });
      await expect(direct.getRole("implementer")).rejects.toThrow("CIPHER_TOKEN_FILE");
      expect(authorizations).toEqual([""]);
      expect(exchanges).toBe(1);
    } finally {
      server.stop(true);
    }
  }));

test("each NATS reconnect rereads the file, including a newly mismatched session", () =>
  withTokenFile(async (env, replace) => {
    const credential = brokerNatsCredential(env, "session-one");
    await replace("first-token");
    await credential.ready();
    expect(credential.authenticator("nonce-1")).toMatchObject({ auth_token: "first-token" });
    credential.admitted();
    await replace("foreign-token", "session-two");
    expect(credential.authenticator("nonce-2") === undefined).toBe(true);
    await replace("new-token");
    expect(credential.authenticator("nonce-3")).toMatchObject({ auth_token: "new-token" });
  }));
