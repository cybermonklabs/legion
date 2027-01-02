import { beforeAll, describe, expect, setDefaultTimeout, test } from "bun:test";
import { createHash, createPublicKey, verify } from "node:crypto";
import { closeSync, mkdirSync, openSync, readFileSync } from "node:fs";
import * as path from "node:path";
import { thumbprintOf } from "@legion/cipher-client/test/sign-ins";
import { RETRY_FIRST_WAIT_MS } from "@legion/cipher-client/token-client";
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
import { brokerCredential } from "../broker-credential";
import {
  BROKER_REDIAL_CAP_MS,
  BROKER_REDIAL_POLL_MS,
  natsConnectionOptions,
} from "../nats-connection";
import { brokerNatsCredential, keepNatsCredential, TRADE_DEADLINE_MS } from "../nats-credential";
import { natsBrokerStandIns } from "./broker-stand-ins";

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

describe("the broker token's authenticator", () => {
  test("a broker token whose session name reads none trades nothing and says so", async () => {
    const broker = stubBroker(600);
    let session = "";
    const credential = brokerNatsCredential(podEnvironment(broker.url), () => session);
    const refusal =
      "NATS_AUTH is broker, but this process names no session for its NATS connection's token";
    await expect(credential.ready({ waitForReady: true })).rejects.toThrow(refusal);
    await expect(credential.renew()).rejects.toThrow(refusal);
    expect(credential.authenticator("nonce-1")).toBeUndefined();
    expect(broker.state.trades).toBe(0);
    session = "ses_named";
    await credential.ready();
    expect(broker.state.trades).toBe(1);
    expect(broker.state.minted.map((one) => one.session)).toEqual(["ses_named"]);
  });

  test("authenticator signs the server's nonce", async () => {
    const broker = stubBroker(600);
    const credential = brokerNatsCredential(podEnvironment(broker.url), "ses_a");
    const asked = Date.now();
    expect(credential.authenticator("nonce-0")).toBeUndefined();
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
        "NATS_AUTH is broker, but the NATS server sent no nonce to sign: it runs no auth service, so unset NATS_AUTH for this hub"
      );
    }
    const late = credential.expiresAt().getTime() - (minted?.expiresAt ?? 0);
    expect(late).toBeGreaterThanOrEqual(0);
    expect(late).toBeLessThanOrEqual(answered - asked);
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

    const RECONNECT_ROW_MS = 180_000;

    test(
      "reconnects after two refusals once a token is live again",
      async () => {
        const started = Date.now();
        const rowDeadline = started + RECONNECT_ROW_MS - ROW_ROOM_MS;
        const trace: string[] = [];
        const note = (what: string) => trace.push(`${Date.now() - started} ms: ${what}`);
        const outage = Promise.withResolvers<void>();
        const broker = stubBroker(3, outage.promise);
        const hub = await startCalloutHub("reconnect", broker.url, rowDeadline);
        note("the hub is up");
        let connection: NatsConnection | undefined;
        let stopKeeping = () => {};
        try {
          const credential = brokerNatsCredential(podEnvironment(broker.url), "ses_e2e");
          await credential.ready({ boundMs: rowDeadline - Date.now() });
          note(`token in hand, lapsing at ${credential.expiresAt().getTime() - started} ms`);
          const options = natsConnectionOptions({
            servers: [hub.natsUrl],
            name: "nats-credential-e2e",
            credential: { kind: "broker", broker: credential },
          });
          const authenticate = options.authenticator as (nonce?: string) => unknown;
          const opened = await byDeadline(
            connect({
              ...options,
              reconnectDelayHandler: () => 100,
              authenticator: ((nonce?: string) => {
                const auth = authenticate(nonce) as { auth_token?: string } | undefined;
                note(
                  `CONNECT ${auth?.auth_token === undefined ? "presents nothing" : "presents the token"}`
                );
                return auth;
              }) as typeof options.authenticator,
            }),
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
          opened.subscribe("notifications.envoy.deliver.ses_e2e");
          await byDeadline(opened.flush(), rowDeadline, "natsd's answer to the flush");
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

          note("the broker goes away");
          const initialTrades = broker.state.trades;
          broker.state.down = true;
          const reconnectMs = RETRY_FIRST_WAIT_MS + BROKER_REDIAL_CAP_MS + BROKER_REDIAL_POLL_MS;
          const until = async (holds: () => boolean, by: number) => {
            while (!holds() && Date.now() < by) await Bun.sleep(100);
            return holds();
          };
          const into = (at: number) => `${Math.round((at - started) / 1000)} s into the row`;
          const failed = (what: string) =>
            new Error(
              [
                `${what}; natsd refused ${hub.refusals()} connection(s) (the auth service logged ${hub.serviceRefusals()} refusal(s)), and the connection is ${opened.isClosed() ? "closed" : "open"}`,
                "the client, by milliseconds since the row began:",
                ...trace,
                hub.logs(),
              ].join("\n")
            );
          const refusedBy = Math.min(rowDeadline - reconnectMs, Date.now() + TRADE_DEADLINE_MS);
          if (!(await until(() => hub.refusals() >= 2, refusedBy)))
            throw failed(`natsd had not refused 2 connections by ${into(refusedBy)}`);
          expect(opened.isClosed()).toBe(false);
          expect(broker.state.failuresSent).toBe(0);
          expect(broker.state.trades - initialTrades).toBe(1);
          outage.resolve();
          const tradedWhileDown = () =>
            logged.some((line) => line.includes("could not be renewed"));
          if (!(await until(tradedWhileDown, rowDeadline - reconnectMs)))
            throw failed(
              `the keeper had not logged a failed broker trade by ${into(rowDeadline - reconnectMs)}`
            );

          expect(broker.state.failuresSent).toBe(1);
          note("the broker is back");
          const back = Date.now();
          broker.state.seconds = 900;
          broker.state.down = false;
          if (!(await until(() => reconnected.some((at) => at > back), rowDeadline)))
            throw failed(`the connection had not come back by ${into(rowDeadline)}`);
          expect(opened.isClosed()).toBe(false);
          expect(
            await byDeadline(opened.rtt(), rowDeadline, "natsd's answer to the round trip")
          ).toBeGreaterThanOrEqual(0);
          const allRenewalFailures = logged.filter((line) => line.includes("it is tried again"));
          expect(allRenewalFailures.length).toBeGreaterThanOrEqual(1);
          expect(allRenewalFailures.some((line) => line.includes("could not be renewed"))).toBe(
            true
          );
          const allRecoveries = logged.filter((line) =>
            line.includes("broker token renewal recovered after")
          );
          expect(allRecoveries).toHaveLength(1);
          const failurePlural = allRenewalFailures.length === 1 ? "" : "s";
          expect(allRecoveries[0]).toContain(
            `broker token renewal recovered after ${allRenewalFailures.length} failure${failurePlural}`
          );
          const lastFailure = allRenewalFailures.at(-1);
          const recovery = allRecoveries[0];
          if (!lastFailure || !recovery) throw failed("missing renewal failure or recovery");
          expect(logged.indexOf(recovery)).toBeGreaterThan(logged.lastIndexOf(lastFailure));
          for (const one of broker.state.minted) {
            expect(logged.join("\n")).not.toContain(one.value);
          }
          for (const one of broker.state.minted) {
            expect(warnings.join("\n")).not.toContain(one.value);
          }
          expect(warnings).toEqual([]);
        } finally {
          outage.resolve();
          stopKeeping();
          await closeWithin(connection);
          await hub.stop();
        }
      },
      RECONNECT_ROW_MS
    );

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
          const credential = brokerNatsCredential(podEnvironment(broker.url), "ses_revoked");
          await credential.ready({ boundMs: rowDeadline - Date.now() });
          const opened = await byDeadline(
            connect(
              natsConnectionOptions({
                servers: [hub.natsUrl],
                name: "nats-credential-revoked",
                credential: { kind: "broker", broker: credential },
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
            "NATS_AUTH is broker, but the NATS server sent no nonce to sign: it runs no auth service, so unset NATS_AUTH for this hub"
          );
        } finally {
          await stopProcess(natsd, "SIGTERM");
        }
      },
      NO_AUTH_ROW_MS
    );
  }
);
