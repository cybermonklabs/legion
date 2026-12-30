import { afterEach, beforeEach, describe, expect, jest, spyOn, test } from "bun:test";
import { DEVICE_LOGIN_FILE_NAMED } from "@legion/cipher-client/device-login-file";
import { newDpopKey } from "@legion/cipher-client/dpop";
import { projectedToken } from "@legion/cipher-client/projected-token";
import { BrokerTokenClient } from "@legion/cipher-client/token-client";
import { BrokerRefusedError } from "@legion/cipher-client/token-errors";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import { ProtocolHandler } from "@nats-io/nats-core/internal";
import { brokerCredential } from "../broker-credential";
import { LoggableError } from "../errors";
import {
  type BrokerNatsCredential,
  brokerNatsCredential,
  brokerTokenRefusals,
  followNatsCredential,
  keepNatsCredential,
} from "../nats-credential";
import { natsBrokerStandIns } from "./broker-stand-ins";
import {
  EXPIRED,
  VIOLATION,
  askedOf,
  ending,
  fakeConnection,
  readerAtRest,
  standIn,
  tokenFunctionsOf,
} from "./nats-keeper-stand-ins";

const quiet = () => {};

const { podEnvironment, stubBroker } = natsBrokerStandIns("nats-credential-keeper");

describe("keepNatsCredential", () => {
  beforeEach(() => {
    jest.useFakeTimers();
  });
  afterEach(() => {
    jest.useRealTimers();
  });

  test("keepNatsCredential renews and reconnects before expiry", async () => {
    const broker = stubBroker(2);
    const { credential, asked } = askedOf(
      brokerNatsCredential(podEnvironment(broker.url), "ses_a")
    );
    await credential.ready();
    const first = credential.authenticator("nonce-1") as { auth_token: string };
    const lapses = credential.expiresAt().getTime();
    const fake = fakeConnection(() => credential.authenticator("nonce-again"));
    const warnings: string[] = [];
    const stop = keepNatsCredential(
      fake.connection,
      credential,
      (text) => warnings.push(text),
      quiet
    );
    try {
      jest.advanceTimersByTime(999);
      expect(asked).toEqual([]);
      jest.advanceTimersByTime(1);
      expect(asked).toEqual([lapses - 1_000]);
      await turnsUntil("reconnected with the renewed token", () => fake.reconnects.length > 0);
      const next = credential.authenticator("nonce-3") as {
        auth_token: string;
      };
      expect(next.auth_token).not.toBe(first.auth_token);
      expect(broker.state.minted.length).toBe(2);
      expect(warnings).toEqual([]);
    } finally {
      stop();
    }
    expect(fake.readerStopped()).toBe(true);
    jest.advanceTimersByTime(60_000);
    await turn();
    expect(asked.length).toBe(1);
    expect(fake.reconnects.length).toBe(1);
  });

  test("a token that lives one second is renewed before it lapses", async () => {
    const broker = stubBroker(1);
    const { credential, asked } = askedOf(
      brokerNatsCredential(podEnvironment(broker.url), "ses_a")
    );
    await credential.ready();
    credential.authenticator("nonce-1");
    const lapses = credential.expiresAt().getTime();
    const fake = fakeConnection(() => credential.authenticator("nonce-again"));
    const stop = keepNatsCredential(fake.connection, credential, quiet, quiet);
    try {
      jest.advanceTimersByTime(499);
      expect(asked).toEqual([]);
      jest.advanceTimersByTime(1);
      expect(asked).toEqual([lapses - 500]);
    } finally {
      stop();
    }
  });

  test("a keeper stopped while its flush is unanswered forces no reconnect", async () => {
    const broker = stubBroker(2);
    const credential = brokerNatsCredential(podEnvironment(broker.url), "ses_a");
    await credential.ready();
    credential.authenticator("nonce-1");
    const fake = fakeConnection(() => credential.authenticator("nonce-again"));
    const answer = Promise.withResolvers<void>();
    let flushing = false;
    fake.connection.flush = () => {
      flushing = true;
      return answer.promise;
    };
    const stop = keepNatsCredential(
      fake.connection,
      credential,
      () => {},
      () => {}
    );
    jest.advanceTimersByTime(1_000);
    await turnsUntil("the renewal's flush asked for", () => flushing);
    stop();
    answer.resolve();
    await turn();
    expect(credential.needsReconnect()).toBe(true);
    expect(fake.reconnects).toEqual([]);
  });

  test("a renewal leaves the reconnect to a switch that lands a newer token during its flush", async () => {
    const broker = stubBroker(2);
    let session = "ses_a";
    const credential = brokerNatsCredential(podEnvironment(broker.url), () => session);
    await credential.ready();
    credential.authenticator("nonce-1");
    const fake = fakeConnection(() => credential.authenticator("nonce-again"));
    let flushing = false;
    fake.connection.flush = () => {
      flushing = true;
      return new Promise<void>(() => {});
    };
    const stop = keepNatsCredential(fake.connection, credential, () => {});
    jest.advanceTimersByTime(1_000);
    await turnsUntil("the renewal's flush asked for", () => flushing);
    session = "ses_b";
    await credential.renew(AbortSignal.timeout(1_000), true);
    jest.advanceTimersByTime(5_000);
    await turn();
    stop();
    expect(credential.needsReconnect()).toBe(true);
    expect(fake.reconnects).toEqual([]);
  });

  test("successive renewal failures within WARN_AGAIN_MS are each logged, recovery is logged, no warnings", async () => {
    const broker = stubBroker(2);

    // Wrap globalThis.fetch with an in-flight counter before the
    // token client is created. The client captures this.#fetch at
    // construction (token-client.ts:237), so the wrapper must be
    // in place before credential.ready() triggers the first trade.
    // The counter is the real completion boundary: while a fetch
    // is in flight, advancing fake timers would fire the trade's
    // AbortSignal.timeout(30 s) before the HTTP round-trip
    // (DPoP proof, loopback fetch, JWK thumbprint) has settled.
    let inFlight = 0;
    const realFetch = globalThis.fetch;
    globalThis.fetch = (async (...args: Parameters<typeof fetch>) => {
      inFlight += 1;
      try {
        return await realFetch(...args);
      } finally {
        inFlight -= 1;
      }
    }) as typeof fetch;

    const credential = brokerNatsCredential(podEnvironment(broker.url), "ses_a");
    try {
      await credential.ready();
      credential.authenticator("nonce-1");
      broker.state.down = true;
      const fake = fakeConnection(() => credential.authenticator("nonce-again"));
      const warnings: string[] = [];
      const logged: string[] = [];
      const stop = keepNatsCredential(
        fake.connection,
        credential,
        (text) => warnings.push(text),
        (text) => logged.push(text)
      );
      try {
        // First failure at the renewal due (~1 s into the 2 s token).
        jest.advanceTimersByTime(1_000);
        await turnsUntil("first failure logged", () => logged.length >= 1);
        expect(logged[0]).toContain("1 renewal failed since");
        for (const one of broker.state.minted) expect(logged[0]).not.toContain(one.value);

        // At least one more failure before recovery.
        jest.advanceTimersByTime(2_000);
        await turnsUntil("second failure logged", () => logged.length >= 2);
        expect(logged[1]).toContain("2 renewals failed since");

        // Bring the broker back. The token client's #run() loop is
        // sleeping on a faked setTimeout (jittered 15–30 s). When
        // it wakes, it starts a real HTTP trade: DPoP proof signing
        // (SubtleCrypto), loopback fetch to the stub broker, JWK
        // thumbprint computation on the server. Its per-attempt
        // AbortSignal.timeout(30 s) is also faked. Without the
        // fetch guard, advanceTimersToNextTimer fires the
        // AbortSignal before the ~15–20 event-loop turns the
        // trade needs, aborting it and cascading into 47+ retries.
        //
        // Guard: advance one fake timer per turn, but only when no
        // fetch is in flight. While inFlight > 0, turnsUntil
        // drains setImmediate turns (real I/O processing) without
        // moving the fake clock. After the fetch completes
        // (inFlight === 0), timer advancement resumes and the next
        // keepNatsCredential retry sees the new token.
        broker.state.down = false;
        await turnsUntil(
          "recovery logged",
          () => logged.some((e) => e.includes("renewal recovered after")),
          {
            each: () => {
              if (inFlight === 0 && jest.getTimerCount() > 0) jest.advanceTimersToNextTimer();
            },
            state: () =>
              `${logged.length} logged, ${inFlight} in-flight, ` +
              `${jest.getTimerCount()} timers, ${broker.state.trades} trades`,
          }
        );

        // Count every failure row. Each carries a cumulative count
        // ("N renewal(s) failed since …"). Verify every count is
        // sequential, require at least two, and check the recovery
        // row names the exact final count.
        const failureRows = logged.filter(
          (e) =>
            e.includes("renewal failed since") ||
            e.includes("renewals failed since") ||
            e.includes("could not be renewed")
        );
        expect(failureRows.length).toBeGreaterThanOrEqual(2);
        for (let i = 0; i < failureRows.length; i++) {
          expect(failureRows[i]).toContain(`${i + 1} renewal${i === 0 ? "" : "s"} failed since`);
        }
        const recovery = logged.find((e) => e.includes("renewal recovered after"));
        expect(recovery).toBeDefined();
        expect(recovery).toContain(
          `renewal recovered after ${failureRows.length} failure${failureRows.length === 1 ? "" : "s"}`
        );

        // No minted token values leak into log messages.
        for (const entry of logged) {
          for (const one of broker.state.minted) expect(entry).not.toContain(one.value);
        }

        // Every failure was logged, never warned.
        expect(warnings).toEqual([]);
      } finally {
        stop();
      }
    } finally {
      globalThis.fetch = realFetch;
    }
  });

  test("successive failures assert specific causes: sameToken when live, catch when expired, recovery on success", async () => {
    const start = Date.now();
    const lapses = start + 4_000;
    let expiresAt = lapses;
    let generation = 0;
    let succeed = false;
    const renewedAt: { time: number; live: boolean }[] = [];
    const credential = standIn({
      ready: async () => {},
      renew: async () => {
        const now = Date.now();
        const live = now < lapses;
        renewedAt.push({ time: now, live });
        if (succeed) {
          expiresAt = now + 900_000;
          generation += 1;
          return;
        }
        if (!live) throw new LoggableError("broker down");
        // live: resolve without changing generation/expiresAt → sameToken
      },
      authenticator: () => undefined,
      expiresAt: () => new Date(expiresAt),
      needsReconnect: () => false,
      drop: () => {},
      tokenGeneration: () => generation,
      tokenSession: () => "ses_causes",
    });
    const fake = fakeConnection(() => {});
    const warnings: string[] = [];
    const logged: string[] = [];
    const stop = keepNatsCredential(
      fake.connection,
      credential,
      (text) => warnings.push(text),
      (text) => logged.push(text)
    );
    try {
      // First renewal at half-life (2 s). Token still live → sameToken.
      jest.advanceTimersByTime(2_000);
      await turnsUntil("first failure", () => logged.length >= 1);
      expect(renewedAt[0]?.live).toBe(true);
      expect(logged[0]).toContain("landed no new token");
      expect(logged[0]).toContain("1 renewal failed since");

      // Retry after 1 s (retries=1, step=2000, left=2000, delay=1000).
      // Token still live at t=3000 → sameToken again.
      jest.advanceTimersByTime(1_000);
      await turnsUntil("second sameToken", () => logged.length >= 2);
      expect(renewedAt[1]?.live).toBe(true);
      expect(logged[1]).toContain("landed no new token");
      expect(logged[1]).toContain("2 renewals failed since");

      // Retry after 1 s (retries=2, step=4000, left=1000, delay=1000).
      // Token expired at t=4000 → throw → catch path.
      jest.advanceTimersByTime(1_000);
      await turnsUntil("catch failure", () =>
        logged.some((e) => e.includes("could not be renewed"))
      );
      const catchRenewal = renewedAt.find((r) => !r.live);
      expect(catchRenewal).toBeDefined();
      const catchEntry = logged.find((e) => e.includes("could not be renewed"));
      expect(catchEntry).toContain("broker down");
      expect(catchEntry).toContain("3 renewals failed since");

      // Recovery: retries=3, step=8000, left=0 → delay=8000.
      succeed = true;
      jest.advanceTimersByTime(8_000);
      await turnsUntil("recovery", () => logged.some((e) => e.includes("renewal recovered after")));
      const recovery = logged.find((e) => e.includes("renewal recovered after"));
      expect(recovery).toContain("renewal recovered after 3 failure");

      // Every recoverable failure was logged, never warned.
      expect(warnings).toEqual([]);
    } finally {
      stop();
    }
  });

  test("control: operator log stays separate from caller warnings — failures and recovery in log only, terminal refusals in warn only", async () => {
    let expiresAt = Date.now() + 60_000;
    let generation = 0;
    type Mode = "same" | "throw" | "succeed";
    let mode: Mode = "same";
    const credential = standIn({
      ready: async () => {},
      renew: async () => {
        if (mode === "throw") throw new LoggableError("transient");
        if (mode === "succeed") {
          expiresAt = Date.now() + 900_000;
          generation += 1;
        }
      },
      authenticator: () => undefined,
      expiresAt: () => new Date(expiresAt),
      needsReconnect: () => false,
      drop: () => {},
      tokenGeneration: () => generation,
      tokenSession: () => "ses_control",
    });
    const fake = fakeConnection(() => {});
    const warnings: string[] = [];
    const logged: string[] = [];
    const stop = keepNatsCredential(
      fake.connection,
      credential,
      (text) => warnings.push(text),
      (text) => logged.push(text)
    );
    try {
      // 1. Recoverable failure: sameToken → log only.
      mode = "same";
      jest.advanceTimersByTime(30_000);
      await turnsUntil("sameToken logged", () => logged.length >= 1);
      expect(warnings).toEqual([]);
      expect(logged[0]).toContain("landed no new token");

      // 2. Recoverable failure: throw → log only.
      mode = "throw";
      jest.advanceTimersByTime(2_000);
      await turnsUntil("throw logged", () => logged.length >= 2);
      expect(warnings).toEqual([]);
      expect(logged[1]).toContain("could not be renewed");

      // 3. Recovery → log only. Retry after 4 s (retries=2, step=4000).
      mode = "succeed";
      jest.advanceTimersByTime(4_000);
      await turnsUntil("recovery logged", () => logged.length >= 3);
      expect(warnings).toEqual([]);
      expect(logged[2]).toContain("renewal recovered after");
    } finally {
      stop();
    }
  });

  test("control: a terminal refusal reaches warn, not log", async () => {
    const expiresAt = Date.now() + 60_000;
    const credential = standIn({
      ready: async () => {},
      renew: async () => {
        throw new BrokerRefusedError(403, "access_denied", "token revoked", "this session's trade");
      },
      authenticator: () => undefined,
      expiresAt: () => new Date(expiresAt),
      needsReconnect: () => false,
      drop: () => {},
      tokenGeneration: () => 0,
      tokenSession: () => "ses_terminal",
    });
    const fake = fakeConnection(() => {});
    const warnings: string[] = [];
    const logged: string[] = [];
    const stop = keepNatsCredential(
      fake.connection,
      credential,
      (text) => warnings.push(text),
      (text) => logged.push(text)
    );
    try {
      jest.advanceTimersByTime(30_000);
      await turnsUntil("terminal warned", () => warnings.length >= 1);
      // Terminal refusal reaches warn.
      expect(warnings[0]).toContain("no renewal cures it");
      // No recovery or failure noise in log.
      expect(logged).toEqual([]);
    } finally {
      stop();
    }
  });

  test("a closed connection ends the keeper, its status reader too", async () => {
    const broker = stubBroker(2);
    const { credential, asked } = askedOf(
      brokerNatsCredential(podEnvironment(broker.url), "ses_a")
    );
    await credential.ready();
    credential.authenticator("nonce-1");
    const fake = fakeConnection(() => credential.authenticator("nonce-again"));
    keepNatsCredential(fake.connection, credential, quiet, quiet);
    fake.close();
    await turnsUntil("the keeper's status reader stopped", () => fake.readerStopped());
    jest.advanceTimersByTime(60_000);
    await turn();
    expect(asked).toEqual([]);
    expect(fake.reconnects).toEqual([]);
    expect(broker.state.minted.length).toBe(1);
  });

  test("a connection marked closed before closed() ends trades nothing at the renewal due", async () => {
    const broker = stubBroker(2);
    const { credential, asked } = askedOf(
      brokerNatsCredential(podEnvironment(broker.url), "ses_a")
    );
    await credential.ready();
    credential.authenticator("nonce-1");
    const fake = fakeConnection(() => credential.authenticator("nonce-again"));
    const stop = keepNatsCredential(fake.connection, credential, quiet, quiet);
    try {
      fake.closeQuietly();
      jest.advanceTimersByTime(60_000);
      await turn();
      expect(asked).toEqual([]);
      expect(broker.state.trades).toBe(1);
      expect(fake.reconnects).toEqual([]);
    } finally {
      stop();
    }
  });

  test("while the token in hand is live, the retries after renewals that land no new token halve toward its expiry, so a token landed late is taken before it lapses", async () => {
    const start = Date.now();
    const lapses = start + 900_000;
    let expiresAt = lapses;
    const renewals: number[] = [];
    const credential = standIn({
      ready: async () => {},
      renew: async () => {
        renewals.push(Date.now() - start);
        if (Date.now() >= lapses - 7_000) expiresAt = Date.now() + 900_000;
      },
      authenticator: () => undefined,
      expiresAt: () => new Date(expiresAt),
      needsReconnect: () => false,
      drop: () => {},
      tokenGeneration: () => 0,
      tokenSession: () => "ses_stand_in",
    });
    const stop = keepNatsCredential(fakeConnection(() => {}).connection, credential, quiet, quiet);
    try {
      for (let step = 0; step < 200 && expiresAt === lapses && Date.now() < lapses; step++) {
        jest.advanceTimersToNextTimer();
        await turn();
      }
      expect(expiresAt).not.toBe(lapses);
      expect(renewals.slice(0, 6)).toEqual([450_000, 452_000, 456_000, 464_000, 480_000, 512_000]);
      expect(renewals.slice(-4)).toEqual([856_000, 878_000, 889_000, 894_500]);
    } finally {
      stop();
    }
  });

  test("a token the authenticator took meanwhile is a renewal that landed one: no warning, and the next renewal reckoned from it", async () => {
    const start = Date.now();
    let expiresAt = start + 900_000;
    let generation = 0;
    const renewals: number[] = [];
    const credential = standIn({
      ready: async () => {},
      renew: async () => {
        renewals.push(Date.now() - start);
      },
      authenticator: () => undefined,
      expiresAt: () => new Date(expiresAt),
      needsReconnect: () => false,
      drop: () => {},
      tokenGeneration: () => generation,
      tokenSession: () => "ses_stand_in",
    });
    const warnings: string[] = [];
    const stop = keepNatsCredential(
      fakeConnection(() => {}).connection,
      credential,
      (text) => warnings.push(text),
      quiet
    );
    try {
      jest.advanceTimersByTime(300_000);
      expiresAt = Date.now() + 900_000;
      generation = 1;
      jest.advanceTimersByTime(150_000);
      await turn();
      expect(renewals).toEqual([450_000]);
      expect(warnings).toEqual([]);
      jest.advanceTimersByTime(375_000 - 1);
      await turn();
      expect(renewals).toEqual([450_000]);
      jest.advanceTimersByTime(1);
      await turn();
      expect(renewals).toEqual([450_000, 825_000]);
    } finally {
      stop();
    }
  });

  test("a keeper that attaches after its token landed renews when the token client does", async () => {
    const start = Date.now();
    const renewals: number[] = [];
    const credential = standIn({
      ready: async () => {},
      renew: async () => {
        renewals.push(Date.now() - start);
      },
      authenticator: () => undefined,
      expiresAt: () => new Date(start + 700_000),
      renewsAt: () => new Date(start + 250_000),
      needsReconnect: () => false,
      drop: () => {},
      tokenGeneration: () => 0,
      tokenSession: () => "ses_stand_in",
    });
    const stop = keepNatsCredential(fakeConnection(() => {}).connection, credential, quiet, quiet);
    try {
      jest.advanceTimersByTime(250_000 - 1);
      await turn();
      expect(renewals).toEqual([]);
      jest.advanceTimersByTime(1);
      await turn();
      expect(renewals).toEqual([250_000]);
    } finally {
      stop();
    }
  });
});

describe("keepNatsCredential with a refused live token", () => {
  beforeEach(() => {
    jest.useFakeTimers();
  });
  afterEach(() => {
    jest.useRealTimers();
  });

  // If this test fails because it is brittle, delete it.
  test("each refusal is logged, the second drops the token and trades another", async () => {
    const broker = stubBroker(600);
    const env = podEnvironment(broker.url);
    const { credential, asked, dropped } = askedOf(brokerNatsCredential(env, "ses_a"));
    await credential.ready();
    const first = (credential.authenticator("nonce-1") as { auth_token: string }).auth_token;
    const fake = fakeConnection(() => credential.authenticator("nonce-again"));
    const warnings: string[] = [];
    const logged: string[] = [];
    const stop = keepNatsCredential(
      fake.connection,
      credential,
      (text) => warnings.push(text),
      (text) => logged.push(text)
    );
    try {
      fake.push("error", VIOLATION);
      await readerAtRest(fake);
      expect(warnings).toEqual([]);
      expect(logged).toHaveLength(1);
      expect(logged[0]).toContain("(Authorization Violation)");
      expect(logged[0]).toContain("at the second refusal the token is dropped and another traded");
      jest.advanceTimersByTime(1);
      expect(dropped).toEqual([]);
      expect(asked).toEqual([]);

      fake.push("error", VIOLATION);
      await readerAtRest(fake);
      expect(dropped.length).toBe(1);
      jest.advanceTimersByTime(1);
      expect(asked.length).toBe(1);
      await turnsUntil(
        "reconnected with the token traded after the drop",
        () => fake.reconnects.length > 0
      );
      expect(broker.state.trades).toBe(2);
      const next = (credential.authenticator("nonce-3") as { auth_token: string }).auth_token;
      expect(next).not.toBe(first);
      const headers = await brokerCredential(env, "ses_a").headers("GET", "http://listener.test/");
      expect(headers.Authorization).toBe(`DPoP ${next}`);
      expect(logged).toHaveLength(2);
      expect(logged[1]).toContain("(Authorization Violation)");
      for (const one of broker.state.minted) expect(logged.join("\n")).not.toContain(one.value);

      fake.push("error", VIOLATION);
      fake.push("error", VIOLATION);
      await readerAtRest(fake);
      jest.advanceTimersByTime(1);
      expect(dropped.length).toBe(1);
      expect(asked.length).toBe(1);

      fake.push("reconnect");
      fake.push("error", VIOLATION);
      fake.push("error", VIOLATION);
      await readerAtRest(fake);
      expect(dropped.length).toBe(2);
      jest.advanceTimersByTime(1);
      await turnsUntil("traded after the second outage's drop", () => broker.state.trades === 3, {
        state: () => `${broker.state.trades} trades`,
      });
      expect(logged).toHaveLength(7);
      expect(logged[4]).toContain("recovered after 4 server refusal");
      expect(logged[6]).toContain("(Authorization Violation)");
    } finally {
      stop();
    }
  });

  test("each refusal after a drop logs that no token is dropped again until the connection is back", async () => {
    let generation = 0;
    let expiresAt = Date.now() + 10 * 3_600_000;
    const drops: number[] = [];
    const credential = standIn({
      ready: async () => {},
      renew: async () => {
        generation += 1;
        expiresAt = Date.now() + 10 * 3_600_000 + generation;
      },
      authenticator: () => undefined,
      expiresAt: () => new Date(expiresAt),
      needsReconnect: () => false,
      drop: () => {
        drops.push(Date.now());
      },
      tokenGeneration: () => generation,
      tokenSession: () => "ses_stand_in",
    });
    const fake = fakeConnection(() => {});
    const logged: string[] = [];
    const stop = keepNatsCredential(fake.connection, credential, quiet, (text) =>
      logged.push(text)
    );
    try {
      fake.push("error", VIOLATION);
      fake.push("error", VIOLATION);
      await readerAtRest(fake);
      jest.advanceTimersByTime(1);
      await turn();
      expect(drops.length).toBe(1);
      expect(logged).toHaveLength(2);
      expect(logged[0]).toEndWith(
        "and at the second refusal the token is dropped and another traded"
      );
      expect(logged[1]).toEndWith(
        "and at the second refusal the token is dropped and another traded"
      );
      jest.advanceTimersByTime(30 * 60_000);
      fake.push("error", VIOLATION);
      fake.push("error", VIOLATION);
      await readerAtRest(fake);
      expect(drops.length).toBe(1);
      expect(logged).toHaveLength(4);
      expect(logged[2]).toBe(
        "the NATS server refused the connection's live broker token (Authorization Violation): the auth service is away, or the token was revoked; the connection keeps redialling, and this session's token was dropped and another traded once already, so none is dropped again until the connection is back"
      );
      expect(logged[3]).toBe(logged[2]);
    } finally {
      stop();
    }
  });

  test("two consecutive refusals within the same window each produce a separate log line, and reconnect permits the next episode's refusals to log again", async () => {
    let generation = 0;
    let expiresAt = Date.now() + 10 * 3_600_000;
    const drops: number[] = [];
    const credential = standIn({
      ready: async () => {},
      renew: async () => {
        generation += 1;
        expiresAt = Date.now() + 10 * 3_600_000 + generation;
      },
      authenticator: () => undefined,
      expiresAt: () => new Date(expiresAt),
      needsReconnect: () => false,
      drop: () => {
        drops.push(Date.now());
      },
      tokenGeneration: () => generation,
      tokenSession: () => "ses_per_attempt",
    });
    const fake = fakeConnection(() => {});
    const warnings: string[] = [];
    const logged: string[] = [];
    const stop = keepNatsCredential(
      fake.connection,
      credential,
      (text) => warnings.push(text),
      (text) => logged.push(text)
    );
    try {
      fake.push("error", VIOLATION);
      fake.push("error", VIOLATION);
      await readerAtRest(fake);
      expect(logged).toHaveLength(2);
      expect(logged[0]).toContain("(Authorization Violation)");
      expect(logged[1]).toContain("(Authorization Violation)");
      expect(warnings).toEqual([]);

      jest.advanceTimersByTime(1);
      await turn();
      fake.push("reconnect");
      await readerAtRest(fake);

      fake.push("error", VIOLATION);
      await readerAtRest(fake);
      expect(logged).toHaveLength(4);
      expect(logged[2]).toContain("recovered after 2 server refusal");
      expect(logged[3]).toContain("(Authorization Violation)");
      expect(warnings).toEqual([]);
    } finally {
      stop();
    }
  });

  // If this test fails because it is brittle, delete it.
  test("a refusal of a lapsed token, of one the connection is moving off, of another kind, or the close at the user's expiry drops nothing", async () => {
    let expiresAt = Date.now() + 600_000;
    let moving = false;
    const drops: number[] = [];
    const renewals: number[] = [];
    const credential = standIn({
      ready: async () => {},
      renew: async () => {
        renewals.push(Date.now());
      },
      authenticator: () => undefined,
      expiresAt: () => new Date(expiresAt),
      needsReconnect: () => moving,
      drop: () => {
        drops.push(Date.now());
      },
      tokenGeneration: () => drops.length,
      tokenSession: () => "ses_stand_in",
    });
    const fake = fakeConnection(() => {});
    const warnings: string[] = [];
    const stop = keepNatsCredential(
      fake.connection,
      credential,
      (text) => warnings.push(text),
      quiet
    );
    try {
      fake.push("error", 'Permissions Violation for Subscription to "notifications.agent.x"');
      fake.push("error", 'Permissions Violation for Subscription to "notifications.agent.x"');
      fake.push("error", "");
      fake.push("disconnect");
      await readerAtRest(fake);
      moving = true;
      fake.push("error", VIOLATION);
      fake.push("error", VIOLATION);
      await readerAtRest(fake);
      moving = false;
      expiresAt = Date.now() - 1;
      fake.push("error", VIOLATION);
      fake.push("error", VIOLATION);
      await readerAtRest(fake);
      expiresAt = Date.now() + 600_000;
      fake.push("error", EXPIRED);
      fake.push("error", EXPIRED);
      await readerAtRest(fake);
      expect(drops).toEqual([]);
      expect(warnings).toEqual([]);
      fake.push("error", VIOLATION);
      fake.push("error", VIOLATION);
      await readerAtRest(fake);
      expect(drops.length).toBe(1);
      jest.advanceTimersByTime(1);
      expect(renewals.length).toBe(1);
    } finally {
      stop();
    }
  });

  function heldRenewals(expiresAt: number) {
    const state = { expiresAt, renewals: 0, drops: 0, generation: 0 };
    const pending: (() => void)[] = [];
    const credential = standIn({
      ready: async () => {},
      renew: () => {
        state.renewals += 1;
        const landed = Promise.withResolvers<void>();
        pending.push(() => {
          state.expiresAt = Date.now() + 600_000;
          state.generation += 1;
          landed.resolve();
        });
        return landed.promise;
      },
      authenticator: () => undefined,
      expiresAt: () => new Date(state.expiresAt),
      needsReconnect: () => false,
      drop: () => {
        state.drops += 1;
      },
      tokenGeneration: () => state.generation,
      tokenSession: () => "ses_stand_in",
    });
    return { state, credential, land: () => pending.shift()?.() };
  }

  test("a drop while a renewal is in flight renews again the moment that one lands", async () => {
    const { state, credential, land } = heldRenewals(Date.now() + 600_000);
    const fake = fakeConnection(() => {});
    const stop = keepNatsCredential(fake.connection, credential, quiet, quiet);
    try {
      fake.push("error", VIOLATION);
      fake.push("error", VIOLATION);
      await readerAtRest(fake);
      jest.advanceTimersByTime(1);
      expect(state.renewals).toBe(1);
      fake.push("reconnect");
      fake.push("error", VIOLATION);
      fake.push("error", VIOLATION);
      await readerAtRest(fake);
      expect(state.drops).toBe(2);
      jest.advanceTimersByTime(1);
      expect(state.renewals).toBe(1);
      land();
      await turn();
      jest.advanceTimersByTime(1);
      expect(state.renewals).toBe(2);
    } finally {
      land();
      stop();
    }
  });

  test("a drop's renewal replaces the renewal that was due, rather than adding one", async () => {
    const { state, credential, land } = heldRenewals(Date.now() + 2_000);
    const fake = fakeConnection(() => {});
    const stop = keepNatsCredential(fake.connection, credential, quiet, quiet);
    try {
      fake.push("error", VIOLATION);
      fake.push("error", VIOLATION);
      await readerAtRest(fake);
      jest.advanceTimersByTime(1);
      expect(state.renewals).toBe(1);
      land();
      await turn();
      jest.advanceTimersByTime(1_500);
      expect(state.renewals).toBe(1);
    } finally {
      land();
      stop();
    }
  });

  test("a token dropped while the broker is away is presented no more", async () => {
    const broker = stubBroker(600);
    const credential = brokerNatsCredential(podEnvironment(broker.url), "ses_a");
    await credential.ready();
    credential.authenticator("nonce-1");
    const fake = fakeConnection(() => {});
    const stop = keepNatsCredential(fake.connection, credential, quiet, quiet);
    try {
      broker.state.down = true;
      fake.push("error", VIOLATION);
      fake.push("error", VIOLATION);
      await readerAtRest(fake);
      jest.advanceTimersByTime(1);
      await turnsUntil("traded after the drop", () => broker.state.trades > 1);
      expect(credential.authenticator("nonce-2")).toBeUndefined();
      expect(credential.expiresAt().getTime()).toBe(0);
    } finally {
      stop();
    }
  });

  test("a token traded after a drop, a switch's included, is dropped at its own second refusal", async () => {
    const broker = stubBroker(600);
    let session = "ses_a";
    const env = podEnvironment(broker.url);
    const { credential, dropped } = askedOf(brokerNatsCredential(env, () => session));
    await credential.ready();
    credential.authenticator("nonce-1");
    const fake = fakeConnection(() => credential.authenticator("nonce-again"));
    const stop = keepNatsCredential(fake.connection, credential, quiet, quiet);
    try {
      fake.push("error", VIOLATION);
      fake.push("error", VIOLATION);
      await readerAtRest(fake);
      expect(dropped.length).toBe(1);
      jest.advanceTimersByTime(1);
      await turnsUntil(
        "the broker to record A's token traded after its drop",
        () => broker.state.minted.length === 2,
        {
          state: () =>
            `${broker.state.minted.length} tokens recorded, ${broker.state.trades} trades counted`,
        }
      );
      session = "ses_b";
      await credential.renew(undefined, true);
      expect(broker.state.minted.at(-1)?.session).toBe("ses_b");
      credential.authenticator("nonce-b");
      fake.push("error", VIOLATION);
      await readerAtRest(fake);
      expect(dropped.length).toBe(1);
      fake.push("error", VIOLATION);
      await readerAtRest(fake);
      expect(dropped.length).toBe(2);
      jest.advanceTimersByTime(1);
      await turnsUntil("traded after B's drop", () => broker.state.trades === 4, {
        state: () => `${broker.state.trades} trades`,
      });
    } finally {
      stop();
    }
  });

  test("one refusal of a token and one of the token after it drop neither", async () => {
    const { state, credential, land } = heldRenewals(Date.now() + 600_000);
    const fake = fakeConnection(() => {});
    const stop = keepNatsCredential(fake.connection, credential, quiet, quiet);
    try {
      fake.push("error", VIOLATION);
      await readerAtRest(fake);
      void credential.renew();
      land();
      await turn();
      fake.push("error", VIOLATION);
      await readerAtRest(fake);
      expect(state.drops).toBe(0);
      fake.push("error", VIOLATION);
      await readerAtRest(fake);
      expect(state.drops).toBe(1);
    } finally {
      land();
      stop();
    }
  });

  test("an auth service that refuses every token costs each session one trade for the outage", async () => {
    const broker = stubBroker(600);
    const env = podEnvironment(broker.url);
    const { credential, dropped } = askedOf(brokerNatsCredential(env, "ses_storm"));
    await credential.ready();
    credential.authenticator("nonce-1");
    const fake = fakeConnection(() => credential.authenticator("nonce-again"));
    const stop = keepNatsCredential(fake.connection, credential, quiet, quiet);
    try {
      for (let refusal = 0; refusal < 20; refusal += 1) {
        fake.push("error", VIOLATION);
        await readerAtRest(fake);
        jest.advanceTimersByTime(1);
        await turnsUntil("a token in hand", () => credential.expiresAt().getTime() > Date.now(), {
          state: () => `${broker.state.trades} trades`,
        });
        jest.advanceTimersByTime(2_000 - 1);
      }
      expect(dropped.length).toBe(1);
      expect(broker.state.trades).toBe(2);
      expect(credential.admissions().count).toBe(0);
      fake.push("reconnect");
      fake.push("error", VIOLATION);
      fake.push("error", VIOLATION);
      await readerAtRest(fake);
      expect(credential.admissions().count).toBe(1);
      expect(dropped.length).toBe(2);
    } finally {
      stop();
    }
  });

  test("a temporary mail-path refusal logs each retry and produces no caller warning", async () => {
    let asksAgainValue = false;
    let generation = 0;
    const expiresAt = Date.now() + 10 * 3_600_000;
    const token = {
      expiresAt: () => new Date(expiresAt),
      needsReconnect: () => false,
      drop: () => {},
      tokenGeneration: () => generation,
      tokenSession: () => "ses_mail_path",
      asksAgain: () => asksAgainValue,
    };
    const count = brokerTokenRefusals(token);
    const credential: BrokerNatsCredential = {
      ready: async () => {},
      renew: async () => {
        generation += 1;
      },
      authenticator: () => undefined as never,
      expiresAt: () => new Date(expiresAt),
      needsReconnect: () => false,
      tokenGeneration: () => generation,
      tokenSession: () => "ses_mail_path",
      asksAgain: () => asksAgainValue,
      awaitsAdmission: () => false,
      refused: count.refused,
      admitted: () => {
        count.reset();
      },
      admissions: () => ({ count: 0, dialedAt: undefined }),
    };
    const fake = fakeConnection(() => {});
    const warnings: string[] = [];
    const logged: string[] = [];
    const stop = keepNatsCredential(
      fake.connection,
      credential,
      (text) => warnings.push(text),
      (text) => logged.push(text)
    );
    try {
      asksAgainValue = true;
      fake.push("error", VIOLATION);
      await readerAtRest(fake);
      expect(warnings).toEqual([]);
      expect(logged).toHaveLength(1);
      expect(logged[0]).toContain("cannot tell the session's mail path now");

      fake.push("error", VIOLATION);
      await readerAtRest(fake);
      expect(warnings).toEqual([]);
      expect(logged).toHaveLength(2);

      asksAgainValue = false;
      fake.push("reconnect");
      await readerAtRest(fake);
      expect(warnings).toEqual([]);
      expect(logged).toHaveLength(2);

      fake.push("error", VIOLATION);
      await readerAtRest(fake);
      expect(warnings).toEqual([]);
      expect(logged).toHaveLength(3);
      expect(logged[2]).toContain("(Authorization Violation)");
      expect(logged[2]).toContain("at the second refusal the token is dropped");
    } finally {
      stop();
    }
  });
});

describe("followNatsCredential within a bound", () => {
  beforeEach(() => {
    jest.useFakeTimers();
  });
  afterEach(() => {
    jest.useRealTimers();
  });

  // If this test fails because it is brittle, delete it.
  test("a new session's token that never comes fails at the trade's share of the bound", async () => {
    const broker = stubBroker(600);
    let session = "ses_from";
    const credential = brokerNatsCredential(podEnvironment(broker.url), () => session);
    await credential.ready();
    credential.authenticator("nonce-1");
    broker.state.down = true;
    session = "ses_to";
    const fake = fakeConnection(() => credential.authenticator("nonce-again"));
    let refused = false;
    const warn = spyOn(console, "warn").mockImplementation((line: unknown) => {
      if (String(line).includes("trading again")) refused = true;
    });
    try {
      const follow = ending(followNatsCredential(fake.connection, credential, 4_000));
      await turnsUntil("the new session's first trade answered", () => refused);
      jest.advanceTimersByTime(1_999);
      await turn();
      expect(follow.outcome()).toBeUndefined();
      jest.advanceTimersByTime(1);
      await turnsUntil("the follow's end at 2 s", () => follow.outcome() !== undefined);
      expect(String(follow.outcome())).toContain(
        "the NATS connection could not take the new session's token: "
      );
      expect(String(follow.outcome())).toContain("HTTP 503");
      expect(fake.reconnects).toEqual([]);
    } finally {
      warn.mockRestore();
    }
  });

  // If this test fails because it is brittle, delete it.
  test("a connection that never comes back fails at what is left of the bound", async () => {
    const broker = stubBroker(600);
    let session = "ses_from";
    const credential = brokerNatsCredential(podEnvironment(broker.url), () => session);
    await credential.ready();
    credential.authenticator("nonce-1");
    session = "ses_to";
    const fake = fakeConnection(() => {});
    const follow = ending(followNatsCredential(fake.connection, credential, 4_000));
    await turnsUntil("asked to reconnect", () => fake.reconnects.length === 1);
    jest.advanceTimersByTime(3_999);
    await turn();
    expect(follow.outcome()).toBeUndefined();
    expect(fake.readerStopped()).toBe(false);
    jest.advanceTimersByTime(1);
    await turnsUntil("the follow's end at 4 s", () => follow.outcome() !== undefined);
    expect(String(follow.outcome())).toContain(
      "the NATS connection did not come back as the new session within 4 s"
    );
    expect(fake.reconnects.length).toBe(1);
    expect(fake.readerStopped()).toBe(true);
  });

  // If this test fails because it is brittle, delete it.
  test("a session handoff whose trade takes 25 seconds times out at the trade's share of the bound, and the keeper running beside it produces no warning", async () => {
    const DELAY_MS = 25_000;
    const broker = stubBroker(600);
    let session = "ses_from";
    const credential = brokerNatsCredential(podEnvironment(broker.url), () => session);
    await credential.ready();
    credential.authenticator("nonce-1");
    let handoffInFlight = false;
    const wrapped: BrokerNatsCredential = {
      ...credential,
      renew: (signal, force) => {
        handoffInFlight = true;
        const { promise, resolve, reject } = Promise.withResolvers<void>();
        const timer = setTimeout(() => {
          handoffInFlight = false;
          credential.renew(undefined, force).then(resolve, reject);
        }, DELAY_MS);
        signal?.addEventListener(
          "abort",
          () => {
            handoffInFlight = false;
            clearTimeout(timer);
            reject(signal.reason);
          },
          { once: true }
        );
        return promise;
      },
    };
    const fake = fakeConnection(() => credential.authenticator("nonce-reconnect"));
    const warnings: string[] = [];
    const logged: string[] = [];
    const stopKeeper = keepNatsCredential(
      fake.connection,
      wrapped,
      (text) => warnings.push(text),
      (text) => logged.push(text)
    );
    try {
      const generationBefore = credential.tokenGeneration();
      const sessionBefore = credential.tokenSession();
      session = "ses_to";
      const follow = ending(followNatsCredential(fake.connection, wrapped, 60_000));

      jest.advanceTimersByTime(1);
      await turn();
      expect(handoffInFlight).toBe(true);

      jest.advanceTimersByTime(19_998);
      await turn();
      expect(handoffInFlight).toBe(true);
      expect(follow.outcome()).toBeUndefined();
      expect(warnings).toEqual([]);

      jest.advanceTimersByTime(1);
      await turnsUntil("the follow's end", () => follow.outcome() !== undefined);
      expect(handoffInFlight).toBe(false);
      expect(follow.outcome()).toBeInstanceOf(Error);
      expect(String(follow.outcome())).toContain(
        "the NATS connection could not take the new session's token"
      );

      expect(warnings).toEqual([]);
      expect(credential.tokenGeneration() === generationBefore).toBe(true);
      expect(credential.tokenSession() === sessionBefore).toBe(true);
      const auth = credential.authenticator("nonce-check");
      expect(auth !== undefined).toBe(true);
      expect(auth && typeof auth === "object" && "auth_token" in auth).toBe(true);

      jest.advanceTimersByTime(5_000);
      await turn();
      expect(warnings).toEqual([]);
      expect(logged).toEqual([]);
      expect(credential.tokenGeneration() === generationBefore).toBe(true);
      expect(credential.tokenSession() === sessionBefore).toBe(true);
      const authAfter = credential.authenticator("nonce-after");
      expect(authAfter !== undefined).toBe(true);
      expect(authAfter && typeof authAfter === "object" && "auth_token" in authAfter).toBe(true);
    } finally {
      stopKeeper();
    }
  });
});

describe("a broker credential's own count of refusals", () => {
  test("drops the token at its second refusal once for the session, and again only after an admission", async () => {
    const broker = stubBroker(600);
    const credential = brokerNatsCredential(podEnvironment(broker.url), "ses_count");
    await credential.ready();
    const refused = () => credential.refused(ProtocolHandler.toError(VIOLATION));
    expect(refused()).toEqual({ droppedBefore: false, dropped: false });
    expect(refused()).toEqual({ droppedBefore: false, dropped: true });
    await credential.renew();
    expect(refused()).toEqual({ droppedBefore: true, dropped: false });
    expect(refused()).toEqual({ droppedBefore: true, dropped: false });
    expect(broker.state.minted.length).toBe(2);
    expect(credential.admissions()).toEqual({ count: 0, dialedAt: undefined });
    credential.admitted(1_234);
    expect(credential.admissions()).toEqual({ count: 1, dialedAt: 1_234 });
    expect(refused()).toEqual({ droppedBefore: false, dropped: false });
    expect(refused()).toEqual({ droppedBefore: false, dropped: true });
  });
});

describe("a broker credential on a token client of the host's own", () => {
  test("trades, reads the held token and drops one with that client alone", async () => {
    const broker = stubBroker(600);
    const { AGENT_SECRETS_MACHINE_TOKEN_FILE: identityFile = "" } = podEnvironment(broker.url);
    const client = new BrokerTokenClient({
      brokerUrl: broker.url,
      key: await newDpopKey(),
      subject: projectedToken(identityFile, "identityFile"),
      session: "ses_own",
    });
    const tokens = tokenFunctionsOf(client, "ses_own");
    const dropped: string[] = [];
    const credential = brokerNatsCredential({}, "ses_own", undefined, undefined, {
      ...tokens,
      drop: (traded) => {
        dropped.push(traded.token.accessToken);
        tokens.drop(traded);
      },
    });
    try {
      const first = await client.token();
      expect(credential.authenticator("nonce-1")).toMatchObject({ auth_token: first.accessToken });
      expect(credential.renewsAt?.()).toEqual(new Date(client.renewalOf(first) ?? 0));
      credential.refused(ProtocolHandler.toError(VIOLATION));
      credential.refused(ProtocolHandler.toError(VIOLATION));
      expect(dropped).toEqual([first.accessToken]);
      expect(client.inHand()).toBeUndefined();
      await credential.ready();
      expect(broker.state.minted.map((one) => one.session)).toEqual(["ses_own", "ses_own"]);
      expect(credential.authenticator("nonce-2")).toMatchObject({
        auth_token: broker.state.minted[1]?.value,
      });
    } finally {
      client.close();
    }
  });
});
