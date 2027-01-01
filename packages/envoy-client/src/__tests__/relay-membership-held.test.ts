import { describe, expect, jest, test } from "bun:test";
import { writeFileSync } from "node:fs";
import * as path from "node:path";
import type { BrokerEnvironment } from "@legion/cipher-client/environment";
import { CLIENT_ID, signedIn, stubIssuer, writeSignIn } from "@legion/cipher-client/test/sign-ins";
import { RETRY_FIRST_WAIT_MS, RETRY_MAX_WAIT_MS } from "@legion/cipher-client/token-client";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { settledInRealTime, turnsUntil } from "@legion/test-fixtures/fake-clock";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { opens, relaySocketFixtures } from "../../test/relay-socket-fixtures";
import { startRelaySocketStandIn } from "../../test/relay-socket-stand-in";
import type { RequestCredential } from "../bearer";
import { brokerCredential } from "../broker-credential";
import { messageFor } from "../errors";
import { connectListenerRelay } from "../listener-relay";

// R4 of the hold (dispatch://INFRA-4143/spec): a hold revokes nothing, and the TypeScript broker
// client discards no credential because of one. The listener closes a held person's relay socket
// with 4403 membership_held and refuses each reopen with HTTP 401; the broker answers each trade
// with membership_held until the release.

const { tempDir, started } = relaySocketFixtures("relay-membership-held");

const PERSON = "ada@example.com";
const SESSION = "ses_held";
const HELD = `${PERSON}'s credentials are held by Dispatch; they work again when ${PERSON} signs in to Dispatch, or when Dispatch can confirm ${PERSON} with Google again`;
const HOUR_MS = 3_600_000;
// listener-relay.ts RELAY_LAST_WAIT_MS: the longest wait between two reopens of the relay socket.
const RELAY_LAST_WAIT_MS = 60_000;
const TRADE_ROOM_MS = 2_000;

interface Attempt {
  readonly at: number;
  readonly token?: string;
  readonly failed?: string;
}

interface Trade {
  readonly at: number;
  readonly answer: "minted" | "membership_held" | "sign-in revoked";
}

async function onFakeClock(body: () => Promise<void>): Promise<void> {
  jest.useFakeTimers();
  try {
    await body();
  } finally {
    jest.useRealTimers();
  }
}

async function signInEnvironment(url: string, issuerUrl: string): Promise<BrokerEnvironment> {
  const dir = tempDir();
  const tokenFile = path.join(dir, "token");
  writeFileSync(tokenFile, `${fixtureSecret("proj")}\n`);
  const signins = path.join(dir, "signins");
  await writeSignIn(signins, await signedIn(PERSON, { client_id: CLIENT_ID }));
  const secret = path.join(dir, "client-secret");
  writeFileSync(secret, `${fixtureSecret("client")}\n`, { mode: 0o600 });
  return {
    HOME: dir,
    AGENT_SECRETS_URL: url,
    AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
    AGENT_SECRETS_MACHINE_TOKEN_FILE: tokenFile,
    AGENT_SECRETS_SIGNIN_DIR: signins,
    AGENT_SECRETS_SIGNIN_ISSUER: issuerUrl,
    AGENT_SECRETS_SIGNIN_CLIENT_ID: CLIENT_ID,
    AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE: secret,
  };
}

// heldRelay is a relay socket of a person's sign-in on this machine, its listener and broker in one
// stand-in. The fake clock moves on only while no attempt of the relay is under way and no request
// of the token client is on the wire, a step at a time (100 ms unless stepMs says otherwise), so
// each wait the relay or the token client sets runs out in its order, and a trade lands at the time
// its wait ends, give or take the steps the clock moves while the trade reads its files and signs.
async function heldRelay(
  options: { readonly tokenSeconds?: number; readonly stepMs?: number } = {}
) {
  const trades: Trade[] = [];
  const broker = { held: false, signInRevoked: false };
  const wire = { open: 0 };
  const realFetch = globalThis.fetch;
  const countedFetch = async (...args: Parameters<typeof fetch>): Promise<Response> => {
    wire.open += 1;
    try {
      return await realFetch(...args);
    } finally {
      wire.open -= 1;
    }
  };
  globalThis.fetch = Object.assign(countedFetch, { preconnect: realFetch.preconnect });
  started.push(() => {
    globalThis.fetch = realFetch;
  });
  const server = startRelaySocketStandIn({
    routes: (request) => {
      if (request.method !== "POST" || new URL(request.url).pathname !== "/v1/oauth/token") {
        return undefined;
      }
      if (broker.signInRevoked) {
        trades.push({ at: Date.now(), answer: "sign-in revoked" });
        return Response.json(
          { error: "invalid_grant", error_description: `${PERSON}'s sign-in was revoked` },
          { status: 400 }
        );
      }
      if (broker.held) {
        trades.push({ at: Date.now(), answer: "membership_held" });
        return Response.json(
          { error: "membership_held", error_description: HELD },
          { status: 400 }
        );
      }
      trades.push({ at: Date.now(), answer: "minted" });
      return undefined;
    },
  });
  started.push(() => server.stop());
  if (options.tokenSeconds !== undefined) server.tokenSeconds = options.tokenSeconds;
  const issuer = await stubIssuer({ clientId: CLIENT_ID, person: PERSON });
  started.push(() => issuer.stop());
  const credential = brokerCredential(await signInEnvironment(server.url, issuer.url), SESSION);

  let releaseAtNextUpgrade = false;
  const release = (): void => {
    broker.held = false;
    server.refuseUpgrades = undefined;
  };
  const attempts: Attempt[] = [];
  const seen = { asked: 0, ended: 0, socket: false, opened: 0 };
  const relayCredential: RequestCredential = {
    ...credential,
    headers: async (...args) => {
      seen.asked += 1;
      try {
        const headers = await credential.headers(...args);
        attempts.push({
          at: Date.now(),
          token: (headers["Authorization"] ?? "").replace(/^DPoP /, ""),
        });
        if (releaseAtNextUpgrade) {
          releaseAtNextUpgrade = false;
          release();
        }
        seen.socket = true;
        return headers;
      } catch (error) {
        attempts.push({ at: Date.now(), failed: messageFor(error) });
        seen.ended += 1;
        throw error;
      }
    },
    stale: (...args) => {
      if (seen.socket) {
        seen.socket = false;
        seen.ended += 1;
      }
      credential.stale?.(...args);
    },
  };
  const idle = (): boolean => {
    const opened = opens(server).length;
    if (opened > seen.opened) {
      seen.opened = opened;
      if (seen.socket) {
        seen.socket = false;
        seen.ended += 1;
      }
    }
    return seen.asked === seen.ended && wire.open === 0;
  };
  const advance = (): void => {
    if (idle()) jest.advanceTimersByTime(options.stepMs ?? 100);
  };
  const state = (): string =>
    `trades ${JSON.stringify(trades.map((trade) => trade.answer))}, attempts ${JSON.stringify(
      attempts.slice(-4)
    )}, upgrades ${JSON.stringify(server.upgrades.slice(-4).map(({ status, why }) => ({ status, why })))}`;

  return {
    server,
    broker,
    trades,
    attempts,
    async open(): Promise<string> {
      const relay = await settledInRealTime(
        "the relay socket to open",
        connectListenerRelay(
          {
            url: server.url,
            session: SESSION,
            credential: relayCredential,
            outage: { refused: () => undefined },
            log: () => undefined,
          },
          AbortSignal.timeout(20_000)
        ),
        state
      );
      started.push(() => relay.close());
      idle();
      return opens(server)[0]?.token ?? "";
    },
    hold(): void {
      broker.held = true;
      server.refuseUpgrades = 401;
    },
    release,
    releaseOnNextUpgrade(): void {
      releaseAtNextUpgrade = true;
    },
    async next(count: number): Promise<Attempt[]> {
      const from = attempts.length;
      await turnsUntil(
        `${count} more attempts of the relay socket`,
        () => idle() && attempts.length >= from + count,
        { each: advance, state }
      );
      return attempts.slice(from, from + count);
    },
    async runUntil(at: number): Promise<void> {
      await turnsUntil(`the fake clock at ${at}`, () => idle() && Date.now() >= at, {
        each: advance,
        state,
      });
    },
    async opened(times: number): Promise<void> {
      await turnsUntil(
        `the relay socket opened ${times} times`,
        () => opens(server).length >= times,
        {
          each: advance,
          state,
        }
      );
    },
  };
}

function gaps(times: readonly number[]): number[] {
  return times.slice(1).map((at, index) => at - (times[index] ?? at));
}

describe("a held person's relay socket", () => {
  test("closed 4403 membership_held, then 401 at each reopen, keeps its token and sign-in, and opens on that token at the first attempt after the release", async () => {
    const rig = await heldRelay();
    await onFakeClock(async () => {
      const kept = await rig.open();
      rig.hold();
      rig.server.close(4403, "membership_held");
      const during = await rig.next(2);
      expect(
        during.map((attempt) => attempt.token ?? attempt.failed),
        "the attempts during the hold present the token in hand: a hold discards no credential (R4)"
      ).toEqual([kept, kept]);
      expect(rig.trades.map((trade) => trade.answer)).toEqual(["minted", "membership_held"]);

      rig.release();
      const [after] = await rig.next(1);
      expect(after?.token ?? after?.failed, "the first attempt after the release").toBe(kept);
      await rig.opened(2);
      expect(opens(rig.server)[1]?.token).toBe(kept);
      expect(rig.trades.map((trade) => trade.answer)).toEqual(["minted", "membership_held"]);
    });
  });

  test("refused 401 at a reopen with no close of 4403 before it, keeps its token and sign-in, and opens on that token at the first attempt after the release", async () => {
    const rig = await heldRelay();
    await onFakeClock(async () => {
      const kept = await rig.open();
      rig.hold();
      rig.server.drop(SESSION);
      const during = await rig.next(3);
      expect(
        during.map((attempt) => attempt.token ?? attempt.failed),
        "the attempts during the hold present the token in hand: a hold discards no credential (R4)"
      ).toEqual([kept, kept, kept]);
      expect(rig.trades.map((trade) => trade.answer)).toEqual(["minted", "membership_held"]);

      rig.release();
      const [after] = await rig.next(1);
      expect(after?.token ?? after?.failed, "the first attempt after the release").toBe(kept);
      await rig.opened(2);
      expect(opens(rig.server)[1]?.token).toBe(kept);
    });
  });

  test("refused 401 for a revoked token trades once for another, and presents the revoked one no more", async () => {
    const rig = await heldRelay();
    await onFakeClock(async () => {
      const revoked = await rig.open();
      rig.server.revoke(revoked);
      rig.server.drop(SESSION);
      const [refused, replaced] = await rig.next(2);
      expect(refused?.token).toBe(revoked);
      expect(replaced?.token ?? replaced?.failed).toBe(
        rig.server.minted[1]?.value ?? "a new token"
      );
      await rig.opened(2);
      expect(opens(rig.server)[1]?.token).toBe(replaced?.token ?? "");
      await rig.runUntil(Date.now() + 10 * 60_000);
      expect(rig.trades.map((trade) => trade.answer)).toEqual(["minted", "minted"]);
      expect(
        rig.server.upgrades
          .filter((upgrade) => upgrade.token === revoked)
          .map(({ status }) => status)
      ).toEqual([101, 401]);
    });
  });

  test("a revoked sign-in during a hold ends the trades", async () => {
    useRowGuard(60_000);
    const rig = await heldRelay();
    await onFakeClock(async () => {
      await rig.open();
      rig.hold();
      rig.server.close(4403, "membership_held");
      await rig.next(1);
      rig.broker.signInRevoked = true;
      const start = Date.now();
      await rig.runUntil(start + HOUR_MS);
      const revokedAt = rig.trades.find((trade) => trade.answer === "sign-in revoked")?.at;
      if (revokedAt === undefined) throw new Error("no trade read the sign-in's revocation");
      const later = rig.trades.filter((trade) => trade.at > revokedAt);
      expect(
        later.length,
        `the trades after the sign-in's final refusal: ${JSON.stringify(later)}`
      ).toBeLessThanOrEqual(1);
      expect(later.every((trade) => trade.at - revokedAt <= RELAY_LAST_WAIT_MS * 2)).toBe(true);
      const presented = rig.attempts.filter(
        (attempt) => attempt.at > revokedAt + RELAY_LAST_WAIT_MS * 2 && attempt.token !== undefined
      );
      expect(presented, "a token presented after the sign-in's final refusal").toEqual([]);
    });
  }, 60_000);

  test("whose token lapses during the hold presents it only while it is live, keeps the sign-in, and opens on a token traded after the release", async () => {
    useRowGuard(60_000);
    const rig = await heldRelay({ tokenSeconds: 120 });
    await onFakeClock(async () => {
      const kept = await rig.open();
      const expiresAt = rig.server.minted[0]?.expiresAt ?? 0;
      rig.hold();
      rig.server.close(4403, "membership_held");
      await rig.runUntil(expiresAt + 2 * 60_000);
      const presentedKept = rig.server.upgrades.filter((upgrade) => upgrade.token === kept);
      expect(presentedKept.length, "the kept token presented during the hold").toBeGreaterThan(2);
      expect(
        presentedKept.filter((upgrade) => upgrade.at >= expiresAt),
        "the kept token presented at or after its expiry"
      ).toEqual([]);

      rig.release();
      const releasedAt = Date.now();
      await rig.opened(2);
      const opened = opens(rig.server)[1];
      expect(opened?.token).not.toBe(kept);
      expect(opened?.token).toBe(rig.server.minted[1]?.value ?? "a new token");
      expect((opened?.at ?? Number.POSITIVE_INFINITY) - releasedAt).toBeLessThanOrEqual(
        2 * RELAY_LAST_WAIT_MS + 1_000
      );
      expect(rig.trades.some((trade) => trade.answer === "sign-in revoked")).toBe(false);
    });
  }, 60_000);

  test("held for an hour presents its kept token at most about once a minute, and trades at most once per retry wait", async () => {
    useRowGuard(60_000);
    const rig = await heldRelay({ tokenSeconds: 2 * 3_600, stepMs: 10 });
    await onFakeClock(async () => {
      const kept = await rig.open();
      rig.hold();
      rig.server.close(4403, "membership_held");
      const start = Date.now();
      await rig.runUntil(start + HOUR_MS);

      const upgrades = rig.server.upgrades.filter((upgrade) => upgrade.at >= start);
      expect(upgrades.every((upgrade) => upgrade.token === kept)).toBe(true);
      expect(
        upgrades.length,
        "upgrades in an hour of hold: the relay's wait doubles from 1 s to a minute"
      ).toBeGreaterThanOrEqual(30);
      expect(upgrades.length).toBeLessThanOrEqual(HOUR_MS / RELAY_LAST_WAIT_MS + 7);
      for (const gap of gaps(upgrades.map((upgrade) => upgrade.at)).slice(6)) {
        expect(
          gap,
          "the wait between two upgrades once it reached a minute"
        ).toBeGreaterThanOrEqual(RELAY_LAST_WAIT_MS);
      }

      // The token client trades again when its retry wait ends (token-client.ts RETRY_FIRST_WAIT_MS,
      // doubling to RETRY_MAX_WAIT_MS), with no jitter that brings the trade sooner while it keeps a
      // token. TRADE_ROOM_MS is the rig's room for a trade's reading of its files and signing,
      // during which the fake clock moves a 10 ms step at each turn though no request is on the wire.
      // On a busy machine one trade can spend more turns there than the room allows, so the room
      // bounds the mean of the delays after the waits' ends, and each gap is bounded below alone.
      const held = rig.trades
        .filter((trade) => trade.answer === "membership_held")
        .map((trade) => trade.at);
      const between = gaps(held);
      const seen = `the gaps between the hold's trades, in ms: ${JSON.stringify(between)}`;
      const longest = RETRY_MAX_WAIT_MS + TRADE_ROOM_MS;
      expect(
        between.length,
        `the hold stopped the trades that see its release; ${seen}`
      ).toBeGreaterThanOrEqual(Math.floor(HOUR_MS / longest) - 2);
      let late = 0;
      for (const [index, gap] of between.entries()) {
        const wait = Math.min(RETRY_FIRST_WAIT_MS * 2 ** index, RETRY_MAX_WAIT_MS);
        const told = `the wait before the hold's trade ${index + 2}`;
        expect(
          gap,
          `${told}: a trade came before the retry wait ended; ${seen}`
        ).toBeGreaterThanOrEqual(wait);
        late += gap - wait;
      }
      expect(
        late / between.length,
        `the mean delay of a trade after its retry wait ended; ${seen}`
      ).toBeLessThan(TRADE_ROOM_MS);

      // Release after this retry has chosen its token, so a successful background trade
      // cannot replace the credential before the relay presents it.
      rig.releaseOnNextUpgrade();
      await rig.opened(2);
      expect(opens(rig.server)[1]?.token).toBe(kept);
    });
  }, 60_000);
});
