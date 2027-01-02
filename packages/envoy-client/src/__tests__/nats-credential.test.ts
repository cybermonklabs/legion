import {
  beforeAll,
  describe,
  expect,
  jest,
  setDefaultTimeout,
  setSystemTime,
  test,
} from "bun:test";
import { createHash, createPublicKey, verify } from "node:crypto";
import { closeSync, mkdirSync, openSync, readFileSync, writeFileSync } from "node:fs";
import * as path from "node:path";
import { thumbprintOf } from "@legion/cipher-client/test/sign-ins";
import { HANG_GUARD_MS } from "@legion/test-fixtures/hang-guard";
import type { NatsConnection, Status } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import type { Subprocess } from "bun";
import {
  awaitReady,
  checkoutBinaries,
  envoyStackEnabled,
  natsdAddresses,
  STOP_GRACE_MS,
  stopProcess,
  useEnvoyStackDirectory,
} from "../../test/envoy-stack";
import { type StallProxy, startStallProxy } from "../../test/stall-proxy";
import { brokerCredential } from "../broker-credential";
import { readEnvoyConfig } from "../envoy-config";
import { type EnvoyEnvironment, envoySettings } from "../envoy-settings";
import { LoggableError } from "../errors";
import { natsConnectionOptions } from "../nats-connection";
import {
  brokerNatsCredential,
  followNatsCredential,
  keepNatsCredential,
  type NatsCredential,
} from "../nats-credential";
import { natsBrokerStandIns } from "./broker-stand-ins";
import { startAuthHub } from "./fake-nats-server";

setDefaultTimeout(HANG_GUARD_MS);

const { podEnvironment, stubBroker, tempDir } = natsBrokerStandIns("nats-credential");

function verifiedProof(sig: string): {
  readonly header: {
    readonly typ: string;
    readonly alg: string;
    readonly jwk: JsonWebKey;
  };
  readonly claims: Record<string, unknown>;
} {
  const [header = "", claims = "", signature = ""] = Buffer.from(sig, "base64url")
    .toString("utf8")
    .split(".");
  const decoded = (part: string) => JSON.parse(Buffer.from(part, "base64url").toString("utf8"));
  const read = { header: decoded(header), claims: decoded(claims) };
  const key = createPublicKey({ key: read.header.jwk, format: "jwk" });
  const signed = Buffer.from(`${header}.${claims}`);
  const raw = Buffer.from(signature, "base64url");
  if (!verify("sha256", signed, { key, dsaEncoding: "ieee-p1363" }, raw)) {
    throw new Error("the connection proof's signature does not verify with its own key");
  }
  return read;
}

const configFile = () => path.join(tempDir(), "envoy.json");

async function resolved(
  env: EnvoyEnvironment,
  file?: unknown,
  config = configFile()
): Promise<NatsCredential | { readonly off: string }> {
  if (file !== undefined) writeFileSync(config, JSON.stringify(file));
  const settings = await envoySettings(
    env,
    await readEnvoyConfig(config, env, { cwd: tempDir() }),
    { session: "ses_a" }
  );
  if (!settings.enabled) throw new Error(`Envoy is off: ${settings.error ?? settings.notice}`);
  if ("off" in settings.inbound) return settings.inbound;
  if (!("natsCredential" in settings.inbound)) throw new Error("inbound is the relay socket");
  return settings.inbound.natsCredential;
}

describe("which credential a session connects to NATS with", () => {
  test("a broker route uses the session's token without NATS_AUTH", async () => {
    const broker = stubBroker(600);
    const env = podEnvironment(broker.url);
    for (const childEnv of [env, { ...env, NATS_AUTH: "" }]) {
      const credential = await resolved(childEnv);
      expect(credential).toMatchObject({ kind: "broker" });
      if (!("kind" in credential) || credential.kind !== "broker")
        throw new Error("no broker credential");
      await credential.broker.ready();
      expect(credential.broker.authenticator("nonce")).toMatchObject({
        auth_token: broker.state.minted[0]?.value,
      });
    }
    expect(broker.state.minted.map(({ session }) => session)).toEqual(["ses_a"]);
  });

  test("no broker route or seed resolves to none", async () => {
    expect(await resolved({ ENVOY_NATS_URL: "nats://nats.internal.example:4222" })).toEqual({
      kind: "none",
    });
  });

  test("a broker route without NATS_AUTH reports a failed token trade", async () => {
    const broker = stubBroker(600);
    broker.state.unregistered = true;
    const credential = await resolved(podEnvironment(broker.url));
    expect(credential).toMatchObject({ kind: "broker" });
    if (!("kind" in credential) || credential.kind !== "broker")
      throw new Error("no broker credential");
    await expect(credential.broker.ready()).rejects.toBeInstanceOf(LoggableError);
    expect(broker.state.trades).toBeGreaterThan(0);
    expect(broker.state.minted).toEqual([]);
  });

  test("a seed and no NATS_AUTH resolves to the seed, as it does today", async () => {
    expect(
      await resolved({
        ...podEnvironment("http://broker.test"),
        NATS_NKEY_SEED: "SUSEED",
      })
    ).toEqual({
      kind: "seed",
      seed: { value: "SUSEED", source: "NATS_NKEY_SEED" },
    });
  });

  test("NATS_AUTH=broker with a broker route resolves to the session's broker token", async () => {
    const credential = await resolved({
      ...podEnvironment("http://broker.test"),
      NATS_AUTH: "broker",
    });
    expect("kind" in credential && credential.kind).toBe("broker");
  });

  // If this test fails because it is brittle, delete it.
  test("a hub with no auth service is refused naming the setting that chose the broker token", async () => {
    const env = podEnvironment("http://broker.test");
    const config = configFile();
    const fromFile = await resolved(
      env,
      {
        envoy: {
          natsUrls: ["nats://nats.internal.example:4222"],
          natsAuth: "broker",
        },
      },
      config
    );
    if (!("kind" in fromFile) || fromFile.kind !== "broker")
      throw new Error("no broker credential");
    expect(() => fromFile.broker.authenticator(undefined)).toThrow(
      new Error(
        `envoy.natsAuth in ${config} is broker, but the NATS server sent no nonce to sign: it runs no auth service, so set NATS_AUTH=none for this hub`
      )
    );
    const fromVariable = await resolved({ ...env, NATS_AUTH: "broker" });
    if (!("kind" in fromVariable) || fromVariable.kind !== "broker")
      throw new Error("no broker credential");
    expect(() => fromVariable.broker.authenticator(undefined)).toThrow(
      "NATS_AUTH is broker, but the NATS server sent no nonce to sign: it runs no auth service, so set NATS_AUTH=none for this hub"
    );
  });

  test("envoy.natsAuth broker goes only to the servers written beside it", async () => {
    const env = podEnvironment("http://broker.test");
    for (const natsUrls of [["nats://nats.elsewhere.example:4222"], undefined]) {
      const config = configFile();
      expect(await resolved(env, { envoy: { natsUrls, natsAuth: "broker" } }, config)).toEqual({
        off: `ENVOY_NATS_URL names other servers than ${config}'s envoy.natsUrls; set NATS_AUTH=broker for them`,
      });
    }
    const fromVariable = await resolved(
      { ...env, NATS_AUTH: "broker" },
      { envoy: { natsUrls: ["nats://nats.elsewhere.example:4222"] } }
    );
    expect("kind" in fromVariable && fromVariable.kind).toBe("broker");
  });

  test("an explicit none resolves to none beside a broker route", async () => {
    const env = podEnvironment("http://broker.test");
    const file = {
      envoy: {
        natsUrls: ["nats://nats.internal.example:4222"],
        natsAuth: "broker",
      },
    };
    expect(await resolved({ ...env, NATS_AUTH: "none" })).toEqual({ kind: "none" });
    expect(await resolved(env, { envoy: { natsAuth: "none" } })).toEqual({ kind: "none" });
    expect(await resolved({ ...env, NATS_AUTH: "none" }, file)).toEqual({ kind: "none" });
  });

  // If this test fails because it is brittle, delete it.
  test("NATS_AUTH=broker with a key dir and no machine identity resolves inbound off", async () => {
    const env: EnvoyEnvironment = {
      HOME: tempDir(),
      ENVOY_NATS_URL: "nats://nats.internal.example:4222",
      AGENT_SECRETS_URL: "http://broker.test",
      AGENT_SECRETS_KEY_DIR: tempDir(),
      NATS_AUTH: "broker",
    };
    expect(await resolved(env)).toEqual({
      off: "NATS_AUTH is broker, but AGENT_SECRETS_MACHINE_IDENTITY names no identity this machine proves",
    });
  });

  // If this test fails because it is brittle, delete it.
  test("NATS_AUTH=broker with no broker resolves inbound off naming the gap", async () => {
    const env = {
      ...podEnvironment("http://broker.test"),
      AGENT_SECRETS_URL: "",
      NATS_AUTH: "broker",
    };
    expect(await resolved(env)).toEqual({
      off: "NATS_AUTH is broker, but AGENT_SECRETS_URL names no secrets broker to trade it at",
    });
  });

  // If this test fails because it is brittle, delete it.
  test("NATS_AUTH=broker beside a seed resolves inbound off naming both", async () => {
    const env = {
      ...podEnvironment("http://broker.test"),
      NATS_AUTH: "broker",
      NATS_NKEY_SEED: "SUSEED",
    };
    expect(await resolved(env)).toEqual({
      off: "NATS_AUTH is broker, and NATS_NKEY_SEED names an nkey seed: set one of the two",
    });
  });

  test("NATS_AUTH=none beside a seed resolves to the seed", async () => {
    const env = {
      ...podEnvironment("http://broker.test"),
      NATS_AUTH: "none",
      NATS_NKEY_SEED: "SUSEED",
    };
    expect(await resolved(env)).toEqual({
      kind: "seed",
      seed: { value: "SUSEED", source: "NATS_NKEY_SEED" },
    });
  });

  test("another value resolves inbound off naming the setting and its two values, not the value", async () => {
    const env = podEnvironment("http://broker.test");
    expect(await resolved({ ...env, NATS_AUTH: "SUAPASTEDSEED" })).toEqual({
      off: "NATS_AUTH is neither broker nor none",
    });
    const config = configFile();
    expect(await resolved(env, { envoy: { natsAuth: "Broker" } }, config)).toEqual({
      off: `envoy.natsAuth in ${config} is neither broker nor none`,
    });
  });

  test("a caller that opens no NATS connection resolves no credential", async () => {
    const env = {
      ...podEnvironment("http://broker.test"),
      NATS_AUTH: "broker",
    };
    const config = await readEnvoyConfig(configFile(), env, {
      cwd: tempDir(),
    });
    const settings = await envoySettings(env, config, { nats: false });
    expect(settings.enabled && settings.inbound).toEqual({
      off: "this session opens no NATS connection",
    });
  });

  test("NATS_AUTH=broker for a caller that names no session resolves inbound off naming it", async () => {
    const env = {
      ...podEnvironment("http://broker.test"),
      NATS_AUTH: "broker",
    };
    const config = await readEnvoyConfig(configFile(), env, {
      cwd: tempDir(),
    });
    const settings = await envoySettings(env, config, {});
    expect(settings.enabled && settings.inbound).toEqual({
      off: "NATS_AUTH is broker, but this process names no session for its NATS connection's token",
      noSessionNamed: true,
    });
  });

  test("a broker token whose session name reads none trades nothing and says so", async () => {
    const broker = stubBroker(600);
    let session = "";
    const credential = brokerNatsCredential(podEnvironment(broker.url), () => session);
    const refusal =
      "NATS_AUTH is broker, but this process names no session for its NATS connection's token";
    await expect(credential.ready({ waitForReady: true })).rejects.toThrow(refusal);
    await expect(credential.renew()).rejects.toThrow(refusal);
    expect(() => credential.authenticator("nonce-1")).toThrow(LoggableError);
    expect(broker.state.trades).toBe(0);
    session = "ses_named";
    await credential.ready();
    expect(broker.state.trades).toBe(1);
    expect(broker.state.minted.map((one) => one.session)).toEqual(["ses_named"]);
  });
});

describe("the broker token's authenticator", () => {
  test("authenticator signs the server's nonce", async () => {
    const broker = stubBroker(600);
    const credential = brokerNatsCredential(podEnvironment(broker.url), "ses_a");
    const asked = Date.now();
    expect(() => credential.authenticator("nonce-0")).toThrow(LoggableError);
    await credential.ready();
    const answered = Date.now();
    const auth = credential.authenticator("nonce-1") as {
      auth_token: string;
      sig: string;
    };
    expect(Object.keys(auth).sort()).toEqual(["auth_token", "sig"]);
    const [minted] = broker.state.minted;
    expect(auth.auth_token).toBe(minted?.value ?? "no token minted");
    expect(minted?.session).toBe("ses_a");
    const proof = verifiedProof(auth.sig);
    expect(proof.header.typ).toBe("dpop+jwt");
    expect(proof.header.alg).toBe("ES256");
    expect(proof.claims["nonce"]).toBe("nonce-1");
    expect(proof.claims["htm"]).toBe("CONNECT");
    expect(proof.claims["htu"]).toBe("nats:connect");
    expect(proof.claims["ath"]).toBe(
      createHash("sha256").update(auth.auth_token).digest("base64url")
    );
    expect(await thumbprintOf(proof.header.jwk)).toBe(minted?.jkt ?? "no key");
    const again = credential.authenticator("nonce-2") as {
      auth_token: string;
      sig: string;
    };
    expect(again.auth_token).toBe(auth.auth_token);
    expect(verifiedProof(again.sig).claims["nonce"]).toBe("nonce-2");
    for (const nonce of [undefined, ""]) {
      expect(() => credential.authenticator(nonce)).toThrow(
        "NATS_AUTH is broker, but the NATS server sent no nonce to sign: it runs no auth service, so set NATS_AUTH=none for this hub"
      );
    }
    const late = credential.expiresAt().getTime() - (minted?.expiresAt ?? 0);
    expect(late).toBeGreaterThanOrEqual(0);
    expect(late).toBeLessThanOrEqual(answered - asked);
  });

  test("a token that lapses after ready and before the first nonce sends no CONNECT", async () => {
    const broker = stubBroker(600);
    const hub = startAuthHub();
    const credential = brokerNatsCredential(podEnvironment(broker.url), "ses_a");
    try {
      await credential.ready();
      setSystemTime(new Date(credential.expiresAt().getTime() + 1));
      const outcome = await connect(
        natsConnectionOptions({
          servers: [hub.url],
          name: "lapsed",
          credential: { kind: "broker", broker: credential },
        })
      ).then(
        async (connection) => {
          await connection.close();
          return "connected";
        },
        (error: unknown) => (error instanceof Error ? error.message : String(error))
      );
      expect(outcome).toContain("NATS_AUTH is broker, and the session has no token to present yet");
      expect(hub.connects()).toBe(0);
      expect(hub.answered).toEqual([]);
    } finally {
      setSystemTime();
      hub.stop();
    }
  });
});

describe("one token per session for HTTP and NATS", () => {
  test("the NATS credential presents the token and key the listener calls present", async () => {
    const broker = stubBroker(600);
    const env = podEnvironment(broker.url);
    const headers = await brokerCredential(env, "ses_shared").headers(
      "POST",
      "http://listener.test/v1/messages/send"
    );
    const credential = brokerNatsCredential(env, "ses_shared");
    await credential.ready();
    const auth = credential.authenticator("nonce-1") as {
      auth_token: string;
      sig: string;
    };
    expect(broker.state.minted).toHaveLength(1);
    expect(headers["Authorization"]).toBe(`DPoP ${auth.auth_token}`);
    const httpKey = JSON.parse(
      Buffer.from((headers["DPoP"] ?? "").split(".")[0] ?? "", "base64url").toString("utf8")
    ) as { readonly jwk: JsonWebKey };
    expect(await thumbprintOf(verifiedProof(auth.sig).header.jwk)).toBe(
      await thumbprintOf(httpKey.jwk)
    );
  });
});

const stackDirectory = useEnvoyStackDirectory();
let stackBin = "";

interface CalloutHub {
  readonly natsUrl: string;
  refusals(): number;
  serviceRefusals(): number;
  logs(): string;
  stop(): Promise<void>;
}

async function natsdHealthy(log: string, signal: AbortSignal): Promise<boolean> {
  const addresses = natsdAddresses(log);
  if (addresses === undefined) return false;
  return (await fetch(`http://${addresses.monitor}/healthz`, { signal })).ok;
}

async function startCalloutHub(
  name: string,
  brokerUrl: string,
  deadline: number
): Promise<CalloutHub> {
  const work = path.join(stackDirectory, name);
  const bin = stackBin;
  const keys = path.join(work, "callout-keys");
  mkdirSync(keys, { recursive: true });
  const { PATH = "" } = process.env;
  const budget = () => ({ timeoutMs: deadline - Date.now(), tailLines: 10 });
  const processes: Subprocess[] = [];
  const stop = async () => {
    for (const child of processes.reverse()) await stopProcess(child, "SIGTERM");
  };
  try {
    const natsLog = path.join(work, "natsd.log");
    const natsOut = openSync(natsLog, "a");
    const natsd = Bun.spawn(
      [
        path.join(bin, "natsd"),
        ...["-p", "-1", "-m", "-1"],
        ...["-store_dir", path.join(work, "nats-store"), "-callout-keys", keys],
      ],
      { env: { PATH, HOME: work }, stdout: natsOut, stderr: natsOut }
    );
    closeSync(natsOut);
    processes.push(natsd);
    await awaitReady("natsd", natsd, natsLog, budget(), (signal) => natsdHealthy(natsLog, signal));
    const addresses = natsdAddresses(natsLog);
    if (addresses === undefined) throw new Error(`natsd named no address in ${natsLog}`);
    const natsUrl = `nats://${addresses.client}`;
    const calloutLog = path.join(work, "calloutd.log");
    const calloutOut = openSync(calloutLog, "a");
    const calloutd = Bun.spawn(
      [
        path.join(bin, "calloutd"),
        ...["-keys", keys, "-nats", natsUrl],
        ...["-introspect", `${brokerUrl}/v1/oauth/introspect`],
      ],
      { env: { PATH, HOME: work }, stdout: calloutOut, stderr: calloutOut }
    );
    closeSync(calloutOut);
    processes.push(calloutd);
    await awaitReady("calloutd", calloutd, calloutLog, budget(), async () =>
      readFileSync(calloutLog, "utf8").includes("calloutd: ready")
    );
    const count = (file: string, text: string) =>
      readFileSync(file, "utf8")
        .split("\n")
        .filter((line) => line.includes(text)).length;
    const refusals = () => count(natsLog, "authentication error");
    const serviceRefusals = () => count(calloutLog, "refused a NATS connection");
    const tail = (file: string) => readFileSync(file, "utf8").split("\n").slice(-40).join("\n");
    const logs = () =>
      `calloutd.log, its last 40 lines:\n${tail(calloutLog)}\nnatsd.log, its last 40 lines:\n${tail(natsLog)}`;
    return { natsUrl, refusals, serviceRefusals, logs, stop };
  } catch (error) {
    await stop();
    throw error;
  }
}

const CLOSE_MS = 5_000;

const ROW_ROOM_MS = CLOSE_MS + 2 * STOP_GRACE_MS + 5_000;

async function byDeadline<T>(
  step: Promise<T>,
  deadline: number,
  what: string,
  abandoned?: (value: T) => void
): Promise<T> {
  const passed = Promise.withResolvers<never>();
  const timer = setTimeout(
    () => passed.reject(new Error(`${what} had not come by the row's deadline`)),
    Math.max(0, deadline - Date.now())
  );
  try {
    return await Promise.race([step, passed.promise]);
  } catch (error) {
    if (abandoned !== undefined) void step.then(abandoned, () => {});
    throw error;
  } finally {
    clearTimeout(timer);
  }
}

async function closeWithin(connection: NatsConnection | undefined): Promise<void> {
  if (connection === undefined) return;
  await byDeadline(connection.close(), Date.now() + CLOSE_MS, "the connection's close").catch(
    () => {}
  );
}

function statusNote(status: Status): string {
  return status.type === "error" ? `${status.type} ${status.error.name}` : status.type;
}

describe.skipIf(!envoyStackEnabled)(
  "a session's connection to a hub behind the auth service",
  () => {
    beforeAll(async () => {
      stackBin = await checkoutBinaries({
        bin: path.join(stackDirectory, "bin"),
        packages: ["./internal/testnats/cmd/natsd", "./internal/testnats/cmd/calloutd"],
        stack: "auth callout",
        binaries: "natsd and calloutd",
      });
    }, 300_000);

    test("reconnects after two refusals once a token is live again", async () => {
      const rowDeadline = Date.now() + 60_000 - ROW_ROOM_MS;
      let echoed = "";
      const broker = stubBroker(5, undefined, (form) => {
        echoed = form.get("subject_token") ?? "";
        return Response.json(
          {
            code: "ISSUER_UNAVAILABLE",
            error: "temporarily_unavailable",
            error_description: `broker outage: ${echoed}`,
          },
          { status: 503 }
        );
      });
      const hub = await startCalloutHub("reconnect", broker.url, rowDeadline);
      let proxy: StallProxy | undefined;
      let connection: NatsConnection | undefined;
      let stopKeeping = () => {};
      const realNow = Date.now;
      const clock = jest.spyOn(Date, "now");
      try {
        const sent: number[] = [];
        const missing = Promise.withResolvers<{ kind: "credentialless CONNECT" }>();
        proxy = await startStallProxy(new URL(hub.natsUrl).host, (client) => {
          let partial = "";
          const firstCommand = (chunk: Buffer) => {
            partial += chunk.toString("utf8");
            const end = partial.indexOf("\r\n");
            if (end < 0) return;
            client.off("data", firstCommand);
            if (!partial.startsWith("CONNECT ")) return;
            const frame = JSON.parse(partial.slice("CONNECT ".length, end)) as {
              auth_token?: string;
            };
            if (!frame.auth_token) missing.resolve({ kind: "credentialless CONNECT" });
            sent.push(broker.state.minted.findIndex((one) => one.value === frame.auth_token));
          };
          client.on("data", firstCommand);
        });
        const credential = brokerNatsCredential(podEnvironment(broker.url), "ses_e2e");
        await credential.ready({ boundMs: rowDeadline - Date.now() });
        const failedTrade = Promise.withResolvers<{ kind: "failed trade"; error: unknown }>();
        const opened = await byDeadline(
          connect({
            ...natsConnectionOptions({
              servers: [proxy.url],
              name: "nats-credential-expiry",
              credential: { kind: "broker", broker: credential },
            }),
            reconnectDelayHandler: () => 100,
            authenticator: (nonce?: string) => {
              try {
                return credential.authenticator(nonce);
              } catch (error) {
                if (error instanceof Error && error.message.includes("HTTP 503"))
                  failedTrade.resolve({ kind: "failed trade", error });
                throw error;
              }
            },
          }),
          rowDeadline,
          "natsd's answer to the first connect",
          (late) => void late.close()
        );
        connection = opened;
        const subscription = opened.subscribe("notifications.envoy.deliver.ses_e2e");
        await byDeadline(opened.flush(), rowDeadline, "natsd's answer to the subscription flush");
        const reconnected = Promise.withResolvers<void>();
        const statuses = opened.status();
        void (async () => {
          for await (const status of statuses) {
            if (status.type === "reconnect") {
              reconnected.resolve();
              break;
            }
          }
        })();
        const warned = Promise.withResolvers<string>();
        stopKeeping = keepNatsCredential(opened, credential, (text) => {
          if (text.startsWith("NATS_AUTH is broker,") && text.includes("HTTP 503"))
            warned.resolve(text);
        });
        expect(sent).toEqual([0]);

        broker.state.down = true;
        const expiry = credential.expiresAt().getTime();
        const advanceBy = Math.max(0, expiry - realNow() + 1);
        clock.mockImplementation(() => realNow() + advanceBy);
        expect(credential.expiresAt().getTime()).toBeLessThanOrEqual(Date.now());
        const redial = opened.reconnect();
        void redial.catch(() => {});
        const outage = await byDeadline(
          Promise.race([missing.promise, failedTrade.promise]),
          rowDeadline,
          "the expired-token redial to reject the handshake locally or send a credentialless CONNECT"
        );
        expect(outage.kind).toBe("failed trade");
        if (outage.kind !== "failed trade") throw new Error(outage.kind);
        expect(outage.error).toBeInstanceOf(LoggableError);
        expect(echoed.length).toBeGreaterThan(0);
        expect(String(outage.error)).toContain("HTTP 503");
        expect(String(outage.error)).toContain("temporarily_unavailable");
        expect(String(outage.error).includes(echoed)).toBe(false);
        expect(sent).toEqual([0]);
        expect(opened.isClosed()).toBe(false);
        const warning = await byDeadline(
          warned.promise,
          rowDeadline,
          "the keeper to report the failed trade"
        );
        expect(warning.includes(echoed)).toBe(false);

        broker.state.seconds = 900;
        broker.state.down = false;
        await byDeadline(reconnected.promise, rowDeadline, "the connection to recover");
        await byDeadline(redial, rowDeadline, "the forced redial to finish");
        expect(sent).toEqual([0, 1]);
        expect(opened.isClosed()).toBe(false);
        expect(subscription.isClosed()).toBe(false);
        await byDeadline(opened.rtt(), rowDeadline, "natsd's answer to a round trip");
      } finally {
        clock.mockRestore();
        stopKeeping();
        await closeWithin(connection);
        await proxy?.close();
        await hub.stop();
      }
    }, 60_000);

    const REVOKED_ROW_MS = 120_000;

    test(
      "a token revoked before it lapses is dropped at the second refusal, and the connection comes back",
      async () => {
        const started = Date.now();
        const rowDeadline = started + REVOKED_ROW_MS - ROW_ROOM_MS;
        const trace: string[] = [];
        const note = (what: string) => trace.push(`${Date.now() - started} ms: ${what}`);
        const broker = stubBroker(600);
        const hub = await startCalloutHub("revoked", broker.url, rowDeadline);
        note("the hub is up");
        let connection: NatsConnection | undefined;
        let stopKeeping = () => {};
        try {
          const selected = await resolved({
            ...podEnvironment(broker.url),
            ENVOY_NATS_URL: hub.natsUrl,
          });
          expect(selected).toMatchObject({ kind: "broker" });
          if (!("kind" in selected) || selected.kind !== "broker")
            throw new Error("no broker credential");
          const credential = selected.broker;
          await credential.ready({ boundMs: rowDeadline - Date.now() });
          const opened = await byDeadline(
            connect(
              natsConnectionOptions({
                servers: [hub.natsUrl],
                name: "nats-credential-revoked",
                credential: selected,
              })
            ),
            rowDeadline,
            "natsd's answer to the first connect",
            (late) => void late.close()
          );
          connection = opened;
          const reconnected: number[] = [];
          void (async () => {
            for await (const status of opened.status()) {
              note(`status ${statusNote(status)}`);
              if (status.type === "reconnect") reconnected.push(Date.now());
            }
          })();
          const warnings: string[] = [];
          const logged: string[] = [];
          stopKeeping = keepNatsCredential(
            opened,
            credential,
            (text) => {
              note(`keeper: ${text}`);
              warnings.push(text);
            },
            (text) => {
              note(`keeper-log: ${text}`);
              logged.push(text);
            }
          );
          await byDeadline(opened.flush(), rowDeadline, "natsd's answer to the flush");

          note("the broker revokes the token, and the connection redials");
          const revoked = broker.state.minted[0]?.value ?? "";
          broker.state.revoked.add(revoked);
          const at = Date.now();
          await byDeadline(opened.reconnect(), rowDeadline, "the reconnect nats.js was asked for");
          while (!reconnected.some((when) => when > at) && Date.now() < rowDeadline)
            await Bun.sleep(100);
          if (!reconnected.some((when) => when > at))
            throw new Error(
              [
                `the connection had not come back by ${Math.round((rowDeadline - started) / 1000)} s into the row; natsd refused ${hub.refusals()} connection(s), and the broker minted ${broker.state.minted.length} token(s)`,
                "the client, by milliseconds since the row began:",
                ...trace,
                hub.logs(),
              ].join("\n")
            );
          expect(hub.refusals()).toBeGreaterThanOrEqual(2);
          expect(broker.state.minted.length).toBe(2);
          const liveRefusals = logged.filter((line) =>
            line.includes("refused the connection's live broker token (Authorization Violation)")
          );
          expect(liveRefusals.length).toBeGreaterThanOrEqual(2);
          const refusalPlural = liveRefusals.length === 1 ? "" : "s";
          const serverRecoveries = logged.filter((line) =>
            line.includes(`recovered after ${liveRefusals.length} server refusal${refusalPlural}`)
          );
          expect(serverRecoveries).toHaveLength(1);
          for (const one of broker.state.minted) {
            expect(logged.join("\n")).not.toContain(one.value);
          }
          for (const one of broker.state.minted) {
            expect(warnings.join("\n")).not.toContain(one.value);
          }
          expect(warnings).toEqual([]);
          expect(opened.isClosed()).toBe(false);
          expect(
            await byDeadline(opened.rtt(), rowDeadline, "natsd's answer to the round trip")
          ).toBeGreaterThanOrEqual(0);
        } finally {
          stopKeeping();
          await closeWithin(connection);
          await hub.stop();
        }
      },
      REVOKED_ROW_MS
    );

    const SWITCH_ROW_MS = 120_000;

    test(
      "a session switch subscribes the new session only once the connection is admitted as it",
      async () => {
        const rowDeadline = Date.now() + SWITCH_ROW_MS - ROW_ROOM_MS;
        const broker = stubBroker(600);
        const hub = await startCalloutHub("switch", broker.url, rowDeadline);
        let connection: NatsConnection | undefined;
        try {
          let session = "ses_before";
          const credential = brokerNatsCredential(podEnvironment(broker.url), () => session);
          await credential.ready({ boundMs: rowDeadline - Date.now() });
          const opened = await byDeadline(
            connect(
              natsConnectionOptions({
                servers: [hub.natsUrl],
                name: "nats-credential-switch",
                credential: { kind: "broker", broker: credential },
              })
            ),
            rowDeadline,
            "natsd's answer to the first connect",
            (late) => void late.close()
          );
          connection = opened;
          const before = opened.subscribe("notifications.envoy.deliver.ses_before");
          await byDeadline(opened.flush(), rowDeadline, "natsd's answer to the flush");
          expect(before.isClosed()).toBe(false);

          before.unsubscribe();
          session = "ses_after";
          await followNatsCredential(opened, credential, rowDeadline - Date.now());
          const after = opened.subscribe("notifications.envoy.deliver.ses_after");
          await byDeadline(opened.flush(), rowDeadline, "natsd's answer to the flush");
          expect(after.isClosed()).toBe(false);
          expect(broker.state.minted.map((one) => one.session)).toEqual([
            "ses_before",
            "ses_after",
          ]);
          await followNatsCredential(opened, credential, rowDeadline - Date.now());
          expect(broker.state.minted.length).toBe(2);
        } finally {
          await closeWithin(connection);
          await hub.stop();
        }
      },
      SWITCH_ROW_MS
    );

    const NO_AUTH_ROW_MS = 120_000;

    test(
      "NATS_AUTH=broker against a hub with no auth service fails naming it",
      async () => {
        const rowDeadline = Date.now() + NO_AUTH_ROW_MS - ROW_ROOM_MS;
        const broker = stubBroker(600);
        const work = path.join(stackDirectory, "no-auth");
        mkdirSync(work, { recursive: true });
        const natsLog = path.join(work, "natsd.log");
        const natsOut = openSync(natsLog, "a");
        const { PATH = "" } = process.env;
        const natsd = Bun.spawn(
          [
            path.join(stackBin, "natsd"),
            ...["-p", "-1", "-m", "-1"],
            ...["-store_dir", path.join(work, "nats-store")],
          ],
          { env: { PATH, HOME: work }, stdout: natsOut, stderr: natsOut }
        );
        closeSync(natsOut);
        try {
          await awaitReady(
            "natsd",
            natsd,
            natsLog,
            { timeoutMs: rowDeadline - Date.now(), tailLines: 10 },
            (signal) => natsdHealthy(natsLog, signal)
          );
          const addresses = natsdAddresses(natsLog);
          if (addresses === undefined) throw new Error(`natsd named no address in ${natsLog}`);
          const credential = brokerNatsCredential(podEnvironment(broker.url), "ses_no_auth");
          await credential.ready({ boundMs: rowDeadline - Date.now() });
          const dialled = connect(
            natsConnectionOptions({
              servers: [`nats://${addresses.client}`],
              name: "nats-credential-no-auth",
              credential: { kind: "broker", broker: credential },
            })
          );
          await expect(
            byDeadline(
              dialled,
              rowDeadline,
              "natsd's answer to the dial",
              (late) => void late.close()
            )
          ).rejects.toThrow(
            "NATS_AUTH is broker, but the NATS server sent no nonce to sign: it runs no auth service, so set NATS_AUTH=none for this hub"
          );
        } finally {
          await stopProcess(natsd, "SIGTERM");
        }
      },
      NO_AUTH_ROW_MS
    );
  }
);
