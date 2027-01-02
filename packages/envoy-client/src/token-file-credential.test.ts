import { expect, jest, test } from "bun:test";
import { generateKeyPairSync } from "node:crypto";
import { mkdtemp, rename, rm, unlink, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { turnsUntil } from "@legion/test-fixtures/fake-clock";
import { recordTimers } from "@legion/test-fixtures/timer-record";
import type { NatsConnection } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import { type AuthHub, startAuthHub } from "./__tests__/fake-nats-server";
import { NATS_ROOTS, natsUtilTimer } from "./__tests__/held-nats-timers";
import { brokerCredential, brokerRouteConfigured } from "./broker-credential";
import { unhostedDispatch } from "./dispatch-commands/host-session";
import { readEnvoyConfig } from "./envoy-config";
import { envoySettings } from "./envoy-settings";
import { natsFailureReason } from "./errors";
import {
  brokerRedialDelays,
  connectNats,
  NATS_DIAL_PLAN,
  natsConnectionOptions,
} from "./nats-connection";
import {
  brokerNatsCredential,
  keepNatsCredential,
  type SessionNatsCredential,
  sessionNatsCredential,
} from "./nats-credential";
import { tradeFailureReason } from "./trade-failure";
import { createEnvoyClient } from "./transport";

type ReplaceTokenFile = (
  token: string,
  session?: string,
  told?: Readonly<Record<string, string>>
) => Promise<void>;

async function withTokenFile(
  run: (env: Record<string, string>, replace: ReplaceTokenFile) => Promise<void>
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
    await run(env, async (token, session = "session-one", told = {}) => {
      await writeFile(
        `${path}.next`,
        JSON.stringify({
          access_token: token,
          token_type: "DPoP",
          expires_at: new Date(Date.now() + 60000).toISOString(),
          session,
          ...told,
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
    expect((await credential.headers("GET", url))["Authorization"]).toBe("DPoP first-token");
    await replace("new-token");
    expect((await credential.headers("GET", url))["Authorization"]).toBe("DPoP new-token");
    await expect(brokerCredential(env, "session-one", {}).headers("GET", url)).rejects.toThrow(
      "read.json"
    );
  }));

test("token-file mode selects the runtime token over HTTP bearer settings", () =>
  withTokenFile(async (env, replace) => {
    const url = "https://service.example/";
    const settings = {
      ...env,
      DISPATCH_URL: url,
      DISPATCH_TOKEN: "unrelated-dispatch-bearer",
      ENVOY_URL: url,
      ENVOY_TOKEN: "unrelated-envoy-bearer",
    };
    await replace("file-token");
    const dispatch = await unhostedDispatch(settings, "whoami");
    if ("problem" in dispatch) throw new Error(dispatch.problem);
    expect((await dispatch.config.credential.headers("GET", url))["Authorization"]).toBe(
      "DPoP file-token"
    );
    const dir = env["AGENT_SECRETS_KEY_DIR"] ?? "";
    const config = await readEnvoyConfig(join(dir, "envoy.json"), settings, {
      cwd: dir,
    });
    const envoy = await envoySettings(settings, config, {
      nats: false,
      session: "session-one",
    });
    if (!envoy.enabled) throw new Error(envoy.error ?? envoy.notice);
    expect((await envoy.credential?.headers("GET", url))?.["Authorization"]).toBe(
      "DPoP file-token"
    );
  }));

test("the Dispatch command refuses a separately configured broker file pair in token-file mode", () =>
  withTokenFile(async (env) => {
    const conflict = await unhostedDispatch(
      {
        ...env,
        DISPATCH_URL: "https://service.example/",
        DISPATCH_BROKER_TOKEN_FILE: "/example/old-token",
        DISPATCH_BROKER_DPOP_KEY_FILE: "/example/old-key",
      },
      "whoami"
    );
    expect(conflict).toHaveProperty(
      "problem",
      expect.stringContaining("AGENT_SECRETS_MACHINE_IDENTITY")
    );
  }));

test("the Dispatch command resolves token-file credentials and refuses a missing read kind", () =>
  withTokenFile(async (env, replace) => {
    const settings = { ...env, DISPATCH_URL: "https://service.example/" };
    await replace("file-token");
    const dispatch = await unhostedDispatch(settings, "read");
    if ("problem" in dispatch) throw new Error(dispatch.problem);
    expect(
      (await dispatch.config.credential.headers("GET", dispatch.config.url))["Authorization"]
    ).toBe("DPoP file-token");
    const read = await unhostedDispatch(
      {
        ...settings,
        DISPATCH_TOKEN_BROKER_READ: "1",
        DISPATCH_TOKEN: "unrelated-bearer",
      },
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
      const options = {
        baseUrl: server.url.origin,
        retry: false,
        fetch,
      } as const;
      const path = join(env["AGENT_SECRETS_KEY_DIR"] ?? "", "subject");
      await writeFile(path, "fixture-subject-token");
      const legacy = brokerCredential(
        {
          AGENT_SECRETS_URL: server.url.origin,
          AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
          AGENT_SECRETS_MACHINE_TOKEN_FILE: path,
          HOME: env["AGENT_SECRETS_KEY_DIR"],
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

test("token-file NATS readiness waits for a replacement while its lifetime remains open", () =>
  withTokenFile(async (env, replace) => {
    const credential = sessionNatsCredential(env, "session-one");
    await replace("initial-token");
    await credential.ready();
    await unlink(env["CIPHER_TOKEN_FILE"] ?? "");
    const life = AbortSignal.timeout(3000);
    const waiting = credential.ready({ life }).then(
      () => "ready",
      (error: unknown) => error
    );
    await expect(credential.ready()).rejects.toThrow("CIPHER_TOKEN_FILE");
    await replace("new-token");
    expect(await waiting).toBe("ready");
    expect(credential.authenticator("nonce")).toMatchObject({
      auth_token: "new-token",
    });
  }));

test("token-file NATS readiness throws the lifetime's reason rather than an early file error", () =>
  withTokenFile(async (env, replace) => {
    const credential = sessionNatsCredential(env, "session-one");
    const life = AbortSignal.timeout(100);
    const result = await credential.ready({ life }).catch((error: unknown) => error);
    expect(life.aborted).toBe(true);
    expect(result).toBe(life.reason);
    await replace("new-token");
    expect(credential.authenticator("nonce")).toMatchObject({
      auth_token: "new-token",
    });
  }));

test("bounded token-file readiness names the missing file when the deadline expires", () =>
  withTokenFile(async (env) => {
    const credential = sessionNatsCredential(env, "session-one");
    const reason = await credential.ready({ waitForReady: true, boundMs: 400 }).then(
      () => undefined,
      (error: unknown) => error
    );
    expect(tradeFailureReason(reason)).toContain("CIPHER_TOKEN_FILE");
  }));

test("the trading-only NATS factory refuses a token-file environment", () =>
  withTokenFile(async (env, replace) => {
    await replace("file-token");
    expect(() => brokerNatsCredential(env, "session-one")).toThrow("sessionNatsCredential");
    const session = sessionNatsCredential(env, "session-one");
    await session.ready();
    expect(session.authenticator("nonce")).toMatchObject({
      auth_token: "file-token",
    });
  }));

test("each NATS reconnect rereads the file, including a newly mismatched session", () =>
  withTokenFile(async (env, replace) => {
    const credential = sessionNatsCredential(env, "session-one");
    await replace("first-token");
    await credential.ready();
    expect(credential.authenticator("nonce-1")).toMatchObject({
      auth_token: "first-token",
    });
    credential.admitted();
    await replace("foreign-token", "session-two");
    expect(() => credential.authenticator("nonce-2")).toThrow(/session/);
    await replace("new-token");
    expect(credential.authenticator("nonce-3")).toMatchObject({
      auth_token: "new-token",
    });
  }));

test("a token file invalidated after readiness sends no NATS CONNECT; a fresh file allows a new dial", () =>
  withTokenFile(async (env, replace) => {
    const credential = sessionNatsCredential(env, "session-one");
    const hub = startAuthHub();
    let connection: NatsConnection | undefined;
    const options = natsConnectionOptions({
      servers: [hub.url],
      name: "token-file",
      credential: { kind: "broker", broker: credential },
    });
    try {
      await replace("ready-token");
      await credential.ready();
      await replace("foreign-token", "session-two");
      const invalid = connect(options).then((result) => {
        connection = result;
      });
      await expect(invalid).rejects.toThrow(/session/);
      expect(hub.connects()).toBe(0);
      expect(hub.answered).toEqual([]);

      await replace("fresh-token");
      connection = await connect(options);
      expect(hub.answered).toEqual([expect.objectContaining({ admitted: true, token: 1 })]);
    } finally {
      await connection?.close();
      hub.stop();
    }
  }));

const FILE_REDIAL_GUARD_MS = 15_000;

interface FileConnection {
  readonly env: Readonly<Record<string, string>>;
  readonly replace: ReplaceTokenFile;
  readonly hub: AuthHub;
  readonly credential: SessionNatsCredential;
  readonly connection: NatsConnection;
  readonly warnings: readonly string[];
  readonly logs: readonly string[];
  readonly until: (what: string, done: () => boolean) => Promise<void>;
}

function onFileConnection(
  run: (rig: FileConnection) => Promise<void>,
  guardMs?: number
): () => Promise<void> {
  return () => {
    if (guardMs !== undefined) useRowGuard(guardMs);
    return withTokenFile(async (env, replace) => {
      const redialTimer = natsUtilTimer("delay");
      const credential = sessionNatsCredential(env, "session-one");
      const hub = startAuthHub();
      let connection: NatsConnection | undefined;
      let stopKeeping: (() => void) | undefined;
      let stopRecording: (() => void) | undefined;
      let sleepingRedial: number | undefined;
      const whileRedialSleeps = {
        each: () => {
          if (sleepingRedial !== undefined) jest.advanceTimersToNextTimer();
        },
      };
      jest.useFakeTimers();
      try {
        stopRecording = recordTimers(NATS_ROOTS, (step) => {
          if ("timer" in step && step.from === redialTimer) sleepingRedial = step.timer;
          if ("fired" in step && step.fired === sleepingRedial) sleepingRedial = undefined;
        });
        await replace("first-token");
        await credential.ready();
        connection = await connect({
          ...natsConnectionOptions({
            servers: [hub.url],
            name: "token-file-redial",
            credential: { kind: "broker", broker: credential },
          }),
          reconnectDelayHandler: brokerRedialDelays(credential, () => 0),
        });
        const warnings: string[] = [];
        const logs: string[] = [];
        stopKeeping = keepNatsCredential(
          connection,
          credential,
          (warning) => warnings.push(warning),
          (line) => logs.push(line)
        );
        const until = (what: string, done: () => boolean) =>
          turnsUntil(what, done, whileRedialSleeps);
        await run({ env, replace, hub, credential, connection, warnings, logs, until });
      } finally {
        try {
          stopKeeping?.();
          await connection?.close();
        } finally {
          hub.stop();
          stopRecording?.();
          jest.useRealTimers();
        }
      }
    });
  };
}

test(
  "an admitted NATS connection retries local file refusals without sending CONNECT",
  onFileConnection(async ({ env, replace, hub, connection, warnings, logs, until }) => {
    const statuses = connection.status();
    const connectsAtRefusal: number[] = [];
    let recovered = false;
    const resumed = (async () => {
      for await (const status of statuses) {
        if (
          status.type === "error" &&
          "code" in status.error &&
          status.error.code === "NATS_TOKEN_FILE_UNAVAILABLE"
        ) {
          connectsAtRefusal.push(hub.connects());
        }
        if (status.type === "reconnect") {
          recovered = true;
          break;
        }
      }
    })();
    await replace("foreign-token", "session-two");
    hub.refuseAndDrop();
    hub.admit();
    for (const refusal of [1, 2]) {
      await until(`local file refusal ${refusal}`, () => connectsAtRefusal.length >= refusal);
    }
    await replace("fresh-token");
    await until("the connection to recover", () => recovered);
    await resumed;
    expect(recovered).toBe(true);
    expect(connectsAtRefusal).toEqual([1, 1]);
    expect(connection.isClosed()).toBe(false);
    expect(hub.connects()).toBe(2);
    expect(hub.answered.map((answer) => answer.token)).toEqual([1, 2]);
    expect(warnings).toEqual([]);
    expect(logs.filter((line) => line.includes("CIPHER_TOKEN_FILE"))).toHaveLength(2);
    expect(logs.join("\n")).not.toContain(env["CIPHER_TOKEN_FILE"] ?? "");
    expect(logs.at(-1)).toContain("recovered after 2");
  }, FILE_REDIAL_GUARD_MS),
  FILE_REDIAL_GUARD_MS
);

const ANOTHER_LIST = {
  envoy_path: "native",
  envoy_path_problem: "another_list",
  envoy_list_differs: "projects identity",
};

test(
  "a file whose token comes to be of another list leaves the running connection, and the refusals after its end name the parts that differ",
  onFileConnection(async ({ replace, hub, credential, connection, warnings, logs, until }) => {
    await replace("another-list-token", "session-one", ANOTHER_LIST);
    await connection.flush();
    expect(hub.connects()).toBe(1);
    expect(credential.listDiffers()).toBeUndefined();
    hub.refuseAndDrop();
    await until("two refusals of the file's token", () => hub.answered.length === 3);
    await until("both list refusals logged", () => logs.length >= 2);
    expect(credential.listDiffers()).toBe("projects identity");
    hub.admit();
    await until("the admission of the file's token", () => credential.admissions().count === 1);
    expect(hub.answered.map(({ token, admitted }) => [token, admitted])).toEqual([
      [1, true],
      [2, false],
      [2, false],
      [2, true],
    ]);
    expect(warnings).toEqual([]);
    expect(logs.filter((line) => line.includes("projects, identity"))).toHaveLength(2);
    expect(logs.at(-1)).toContain("recovered after 2");
    expect(credential.listDiffers()).toBeUndefined();
    hub.refuseAndDrop();
    await until("a refusal of the token admitted before", () => hub.answered.length === 5);
    expect(credential.listDiffers()).toBeUndefined();
    await replace("next-list-token", "session-one", ANOTHER_LIST);
    await until(
      "another list refusal logged",
      () => logs.filter((line) => line.includes("projects, identity")).length === 3
    );
    expect(credential.listDiffers()).toBe("projects identity");
    expect(warnings).toEqual([]);
  })
);

test("a first dial refused with a file's token of another list fails naming the parts that differ", () =>
  withTokenFile(async (env, replace) => {
    const credential = {
      kind: "broker",
      broker: sessionNatsCredential(env, "session-one"),
    } as const;
    const hub = startAuthHub();
    hub.refuseAndDrop();
    try {
      await replace("another-list-token", "session-one", ANOTHER_LIST);
      await credential.broker.ready();
      const failure = await connectNats(
        connect,
        natsConnectionOptions({ servers: [hub.url], name: "first-dial", credential }),
        { ...NATS_DIAL_PLAN, budgetMs: 1 },
        { credential }
      ).catch((error: unknown) => error);
      expect(natsFailureReason(failure)).toStartWith("Authorization Violation");
      expect(natsFailureReason(failure)).toContain("projects, identity");
    } finally {
      hub.stop();
    }
  }));

test("token-file NATS keeps a nonce-free server refusal fatal and sends no CONNECT", () =>
  withTokenFile(async (env, replace) => {
    const credential = sessionNatsCredential(env, "session-one");
    const hub = startAuthHub(false);
    let connection: NatsConnection | undefined;
    try {
      await replace("file-token");
      await credential.ready();
      const dial = connect(
        natsConnectionOptions({
          servers: [hub.url],
          name: "nonce-free",
          credential: { kind: "broker", broker: credential },
        })
      ).then((result) => {
        connection = result;
      });
      await expect(dial).rejects.toThrow(/auth service/);
      expect(hub.connects()).toBe(0);
    } finally {
      await connection?.close();
      hub.stop();
    }
  }));
