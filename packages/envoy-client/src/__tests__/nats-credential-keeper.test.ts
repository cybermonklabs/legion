import { afterEach, beforeEach, describe, expect, jest, spyOn, test } from "bun:test";
import { DEVICE_LOGIN_FILE_NAMED } from "@legion/cipher-client/device-login-file";
import { TRADE_ATTEMPT_MS } from "@legion/cipher-client/token-client";
import {
  DEVICE_LOGIN_COMMAND,
  DeviceLoginEndedError,
  DeviceLoginReplacedError,
  TradeRetryingError,
} from "@legion/cipher-client/token-errors";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import type { Status } from "nats";
import { brokerCredential } from "../broker-credential";
import {
  type BrokerNatsCredential,
  brokerNatsCredential,
  brokerTokenRefusals,
  followNatsCredential,
  keepNatsCredential,
  type NatsAdmissions,
  type RefusalCountedToken,
} from "../nats-credential";
import { natsBrokerStandIns } from "./broker-stand-ins";

const { podEnvironment, stubBroker } = natsBrokerStandIns("nats-credential-keeper");

function fakeConnection(onConnect: () => void) {
  let closed = false;
  const ended = Promise.withResolvers<undefined>();
  const reconnects: number[] = [];
  const queued: Status[] = [];
  let wake: (() => void) | undefined;
  let readerStopped = false;
  let waiting = false;
  const statuses = {
    stop: () => {
      readerStopped = true;
      wake?.();
    },
    async *[Symbol.asyncIterator](): AsyncGenerator<Status> {
      for (;;) {
        const next = queued.shift();
        if (next !== undefined) {
          yield next;
          continue;
        }
        if (readerStopped) return;
        waiting = true;
        await new Promise<void>((resolve) => {
          wake = resolve;
        });
        waiting = false;
        wake = undefined;
      }
    },
  };
  return {
    reconnects,
    readerStopped: () => readerStopped,
    drained: () => queued.length === 0 && (waiting || readerStopped),
    push: (type: string, data = "") => {
      queued.push({ type, data } as Status);
      wake?.();
    },
    connection: {
      reconnect: async () => {
        reconnects.push(Date.now());
        onConnect();
      },
      isClosed: () => closed,
      closed: () => ended.promise,
      status: () => statuses,
    },
    close: () => {
      closed = true;
      ended.resolve(undefined);
    },
    closeQuietly: () => {
      closed = true;
    },
  };
}

function readerAtRest(fake: { readonly drained: () => boolean }): Promise<void> {
  return turnsUntil("the keeper's reader at rest", fake.drained);
}

function askedOf(credential: BrokerNatsCredential): {
  readonly credential: BrokerNatsCredential;
  readonly asked: number[];
  readonly dropped: number[];
} {
  const asked: number[] = [];
  const dropped: number[] = [];
  return {
    asked,
    dropped,
    credential: {
      ...credential,
      renew: (signal, waitForReady) => {
        asked.push(Date.now());
        return credential.renew(signal, waitForReady);
      },
      refused: (code) => {
        const refusal = credential.refused(code);
        if (refusal?.dropped === true) dropped.push(Date.now());
        return refusal;
      },
    },
  };
}

function standIn(
  parts: Omit<BrokerNatsCredential, "refused" | "admitted" | "admissions"> & RefusalCountedToken
): BrokerNatsCredential {
  const count = brokerTokenRefusals(parts);
  let admissions: NatsAdmissions = { count: 0, dialedAt: undefined };
  return {
    ...parts,
    refused: count.refused,
    admitted: (dialedAt) => {
      admissions = { count: admissions.count + 1, dialedAt };
      count.reset();
    },
    admissions: () => admissions,
  };
}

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
      () => {}
    );
    try {
      jest.advanceTimersByTime(999);
      expect(asked).toEqual([]);
      jest.advanceTimersByTime(1);
      expect(asked).toEqual([lapses - 1_000]);
      await turnsUntil("reconnected with the renewed token", () => fake.reconnects.length > 0);
      const next = credential.authenticator("nonce-3") as { auth_token: string };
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
    const stop = keepNatsCredential(
      fake.connection,
      credential,
      () => {},
      () => {}
    );
    try {
      jest.advanceTimersByTime(499);
      expect(asked).toEqual([]);
      jest.advanceTimersByTime(1);
      expect(asked).toEqual([lapses - 500]);
    } finally {
      stop();
    }
  });

  test("a renewal that lands no new token is told of, never naming the token", async () => {
    const broker = stubBroker(2);
    const credential = brokerNatsCredential(podEnvironment(broker.url), "ses_a");
    await credential.ready();
    credential.authenticator("nonce-1");
    broker.state.down = true;
    const fake = fakeConnection(() => credential.authenticator("nonce-again"));
    const said: string[] = [];
    const say = (text: string) => said.push(text);
    const stop = keepNatsCredential(fake.connection, credential, say, say);
    try {
      jest.advanceTimersByTime(1_000);
      await turnsUntil("told of the renewal", () => said.length > 0);
      expect(said.join("\n")).toContain("landed no new token");
      for (const one of broker.state.minted) expect(said.join("\n")).not.toContain(one.value);
      expect(fake.reconnects).toEqual([]);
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
    keepNatsCredential(
      fake.connection,
      credential,
      () => {},
      () => {}
    );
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
    const stop = keepNatsCredential(
      fake.connection,
      credential,
      () => {},
      () => {}
    );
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

  const RETRIED_FIRST =
    /; it is tried again, and the connection reconnects once a token is live \(1 renewal failed since \S+\)$/;

  function failingRenewal(outcomes?: readonly (Error | number)[]) {
    let lapses = Date.now() + 2_000;
    const failed = Promise.withResolvers<void>();
    let renewals = 0;
    const credential = standIn({
      ready: async () => {},
      renew: async () => {
        renewals += 1;
        if (outcomes === undefined) return await failed.promise;
        const outcome = outcomes[Math.min(renewals, outcomes.length) - 1];
        if (outcome instanceof Error) throw outcome;
        if (outcome !== undefined) lapses = Date.now() + outcome;
      },
      authenticator: () => undefined,
      expiresAt: () => new Date(lapses),
      needsReconnect: () => false,
      drop: () => {},
      tokenGeneration: () => 0,
      tokenSession: () => "ses_stand_in",
    });
    const warnings: string[] = [];
    const logged: string[] = [];
    const stop = keepNatsCredential(
      fakeConnection(() => {}).connection,
      credential,
      (text) => warnings.push(text),
      (text) => logged.push(text)
    );
    return { failed, renewals: () => renewals, warnings, logged, stop };
  }

  test("a renewal in flight when the keeper is stopped warns nothing when it fails, and arms no retry", async () => {
    const keeper = failingRenewal();
    jest.advanceTimersByTime(2_000);
    expect(keeper.renewals()).toBe(1);
    keeper.stop();
    keeper.failed.reject(new Error("the broker is unreachable"));
    await turn();
    jest.advanceTimersByTime(60_000);
    await turn();
    expect(keeper.warnings).toEqual([]);
    expect(keeper.renewals()).toBe(1);
  });

  test("control: a renewal that fails while the keeper runs is warned of and renewed again at the retry", async () => {
    const keeper = failingRenewal();
    try {
      jest.advanceTimersByTime(2_000);
      expect(keeper.renewals()).toBe(1);
      keeper.failed.reject(new Error("the broker is unreachable"));
      await turn();
      jest.advanceTimersByTime(60_000);
      await turn();
      expect(keeper.warnings).toEqual([
        expect.stringContaining("the NATS connection's broker token could not be renewed ("),
      ]);
      expect(keeper.warnings[0]).toMatch(RETRIED_FIRST);
      expect(keeper.renewals()).toBe(2);
    } finally {
      keeper.stop();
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
    const stop = keepNatsCredential(
      fakeConnection(() => {}).connection,
      credential,
      () => {},
      () => {}
    );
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
      () => {}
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
    const stop = keepNatsCredential(
      fakeConnection(() => {}).connection,
      credential,
      () => {},
      () => {}
    );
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

  test("two transient failures with different words are warned of once in the half hour", async () => {
    const keeper = failingRenewal([
      new TradeRetryingError("trading again in 2 s (1 failed)"),
      new TradeRetryingError("trading again in 4 s (2 failed)"),
    ]);
    try {
      jest.advanceTimersByTime(2_000);
      await turn();
      jest.advanceTimersByTime(60_000);
      await turn();
      expect(keeper.renewals()).toBe(2);
      expect(keeper.warnings).toHaveLength(1);
      expect(keeper.warnings[0]).toContain("trading again in 2 s (1 failed)");
      expect(keeper.logged).toEqual([expect.stringContaining("trading again in 4 s (2 failed)")]);
      expect(keeper.logged[0]).toContain("(2 renewals failed since ");
    } finally {
      keeper.stop();
    }
  });

  test("a renewal refused for good warns once that no renewal cures it, and keeps its schedule", async () => {
    const keeper = failingRenewal();
    try {
      jest.advanceTimersByTime(2_000);
      expect(keeper.renewals()).toBe(1);
      keeper.failed.reject(
        new DeviceLoginReplacedError(DEVICE_LOGIN_FILE_NAMED, DEVICE_LOGIN_COMMAND)
      );
      await turn();
      for (let minute = 0; minute < 3; minute += 1) {
        jest.advanceTimersByTime(60_000);
        await turn();
      }
      expect(keeper.warnings).toHaveLength(1);
      expect(keeper.warnings[0]).toContain("start a new session to trade the new one");
      expect(keeper.warnings[0]).toEndWith(
        "; no renewal cures it, so once the token in hand lapses the NATS server refuses each redial of the connection while the refusal lasts"
      );
      expect(keeper.warnings[0]).not.toContain("reconnects once a token is live");
      expect(keeper.renewals()).toBe(4);
    } finally {
      keeper.stop();
    }
  });

  test("a renewal refused for good right after a transient failure is warned of at once", async () => {
    const keeper = failingRenewal([
      new Error("the broker is unreachable"),
      new DeviceLoginReplacedError(DEVICE_LOGIN_FILE_NAMED, DEVICE_LOGIN_COMMAND),
    ]);
    try {
      jest.advanceTimersByTime(2_000);
      await turn();
      jest.advanceTimersByTime(60_000);
      await turn();
      expect(keeper.renewals()).toBe(2);
      expect(keeper.warnings).toHaveLength(2);
      expect(keeper.warnings[0]).toMatch(RETRIED_FIRST);
      expect(keeper.warnings[1]).toEndWith("each redial of the connection while the refusal lasts");
    } finally {
      keeper.stop();
    }
  });

  test("a refusal for good whose words differ from the last one warned is warned of at once", async () => {
    const keeper = failingRenewal([
      new DeviceLoginEndedError(
        `this machine's device login (${DEVICE_LOGIN_FILE_NAMED})`,
        DEVICE_LOGIN_COMMAND
      ),
      new DeviceLoginReplacedError(DEVICE_LOGIN_FILE_NAMED, DEVICE_LOGIN_COMMAND),
    ]);
    try {
      jest.advanceTimersByTime(2_000);
      await turn();
      for (let minute = 0; minute < 2; minute += 1) {
        jest.advanceTimersByTime(60_000);
        await turn();
      }
      expect(keeper.renewals()).toBe(3);
      expect(keeper.warnings).toHaveLength(2);
      expect(keeper.warnings[0]).toContain(
        `it was revoked or ran out; run: ${DEVICE_LOGIN_COMMAND}`
      );
      expect(keeper.warnings[1]).toContain("start a new session to trade the new one");
    } finally {
      keeper.stop();
    }
  });

  test("the same refusal for good after a renewal that landed is warned of again", async () => {
    const replaced = new DeviceLoginReplacedError(DEVICE_LOGIN_FILE_NAMED, DEVICE_LOGIN_COMMAND);
    const keeper = failingRenewal([replaced, 4_000, replaced]);
    try {
      jest.advanceTimersByTime(2_000);
      await turn();
      for (let minute = 0; minute < 3; minute += 1) {
        jest.advanceTimersByTime(60_000);
        await turn();
      }
      expect(keeper.renewals()).toBe(4);
      expect(keeper.warnings).toHaveLength(2);
      for (const warning of keeper.warnings) {
        expect(warning).toContain("start a new session to trade the new one");
      }
    } finally {
      keeper.stop();
    }
  });

  test("a renewal whose trade begins a second after it asks and lands just inside the token client's own attempt warns nothing, logs nothing, and reconnects with the new token", async () => {
    const attemptBegins = 1_000;
    let expiresAt = Date.now() + 900_000;
    let generation = 0;
    let stale = false;
    const credential = standIn({
      ready: async () => {},
      renew: (signal) => {
        const { promise, resolve } = Promise.withResolvers<void>();
        const landed = setTimeout(
          () => {
            expiresAt = Date.now() + 900_000;
            generation += 1;
            stale = true;
            resolve();
          },
          attemptBegins + TRADE_ATTEMPT_MS - 1
        );
        signal?.addEventListener(
          "abort",
          () => {
            clearTimeout(landed);
            resolve();
          },
          { once: true }
        );
        return promise;
      },
      authenticator: () => undefined,
      expiresAt: () => new Date(expiresAt),
      needsReconnect: () => stale,
      drop: () => {},
      tokenGeneration: () => generation,
      tokenSession: () => "ses_stand_in",
    });
    const fake = fakeConnection(() => {
      stale = false;
    });
    const warnings: string[] = [];
    const logged: string[] = [];
    const stop = keepNatsCredential(
      fake.connection,
      credential,
      (text) => warnings.push(text),
      (text) => logged.push(text)
    );
    try {
      jest.advanceTimersByTime(450_000);
      await turn();
      for (let second = 0; second <= (attemptBegins + TRADE_ATTEMPT_MS) / 1_000; second += 1) {
        jest.advanceTimersByTime(1_000);
        await turn();
      }
      expect({ warnings, logged }).toEqual({ warnings: [], logged: [] });
      expect(fake.reconnects).toHaveLength(1);
      expect(generation).toBe(1);
    } finally {
      stop();
    }
  });

  function scriptedRenewal(lifeMs: number, outcomes: readonly ("fails" | number)[]) {
    let lapses = Date.now() + lifeMs;
    let generation = 0;
    let renewals = 0;
    const credential = standIn({
      ready: async () => {},
      renew: async () => {
        renewals += 1;
        const outcome = outcomes[Math.min(renewals, outcomes.length) - 1];
        if (outcome === "fails") {
          throw new TradeRetryingError(
            "the trade had no answer within 30 s; trading again in 9 s (1 failed)"
          );
        }
        if (outcome !== undefined) {
          lapses = Date.now() + outcome;
          generation += 1;
        }
      },
      authenticator: () => undefined,
      expiresAt: () => new Date(lapses),
      needsReconnect: () => false,
      drop: () => {},
      tokenGeneration: () => generation,
      tokenSession: () => "ses_stand_in",
    });
    const warnings: string[] = [];
    const logged: string[] = [];
    const stop = keepNatsCredential(
      fakeConnection(() => {}).connection,
      credential,
      (text) => warnings.push(text),
      (text) => logged.push(text)
    );
    const started = Date.now();
    return {
      warnings,
      logged,
      renewals: () => renewals,
      stop,
      at: (ms: number) => new Date(started + ms).toISOString(),
      run: async (ms: number) => {
        for (let step = 0; step < ms / 500; step += 1) {
          jest.advanceTimersByTime(500);
          await turn();
        }
      },
    };
  }

  test("a renewal that fails while the token in hand is live goes to the log with how many failed in the episode, never to the pane", async () => {
    const keeper = scriptedRenewal(900_000, ["fails", "fails", 900_000, "fails", 900_000]);
    try {
      await keeper.run(456_000);
      expect(keeper.renewals()).toBe(3);
      expect(keeper.warnings).toEqual([]);
      expect(keeper.logged).toEqual([
        expect.stringContaining(`(1 renewal failed since ${keeper.at(450_000)})`),
        expect.stringContaining(`(2 renewals failed since ${keeper.at(450_000)})`),
      ]);
      expect(keeper.logged[0]).toStartWith(
        "the NATS connection's broker token could not be renewed ("
      );

      await keeper.run(450_000);
      expect(keeper.renewals()).toBe(4);
      expect(keeper.warnings).toEqual([]);
      expect(keeper.logged[2]).toContain(`(1 renewal failed since ${keeper.at(906_000)})`);
    } finally {
      keeper.stop();
    }
  });

  test("a renewal that fails once the token in hand has lapsed is warned of in the pane once in the half hour, and the log takes each one after it", async () => {
    const keeper = scriptedRenewal(2_000, ["fails"]);
    try {
      await keeper.run(2_000);
      expect(keeper.logged).toHaveLength(1);
      expect(keeper.warnings).toEqual([
        expect.stringContaining("the NATS connection's broker token could not be renewed ("),
      ]);
      expect(keeper.warnings[0]).toContain(
        `; it is tried again, and the connection reconnects once a token is live (2 renewals failed since ${keeper.at(1_000)})`
      );
      await keeper.run(10 * 60_000);
      expect(keeper.warnings).toHaveLength(1);
      expect(keeper.logged.length).toBe(keeper.renewals() - 1);
      expect(keeper.logged.at(-1)).toContain(
        `(${keeper.renewals()} renewals failed since ${keeper.at(1_000)})`
      );
    } finally {
      keeper.stop();
    }
  });

  test("a renewal that lands keeps the renewal warning's half-hour hold: the next lapse inside it is not warned of again, one after it is", async () => {
    const keeper = scriptedRenewal(2_000, ["fails", "fails", 4_000, "fails"]);
    try {
      await keeper.run(6_000);
      expect(keeper.renewals()).toBe(3);
      expect(keeper.warnings).toHaveLength(1);
      await keeper.run(10 * 60_000);
      expect(keeper.renewals()).toBeGreaterThan(5);
      expect(keeper.warnings).toHaveLength(1);
      await keeper.run(21 * 60_000);
      expect(keeper.warnings).toHaveLength(2);
    } finally {
      keeper.stop();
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
  test("two refusals are warned of once, drop the token here and in the token client, and trade another", async () => {
    const broker = stubBroker(600);
    const env = podEnvironment(broker.url);
    const { credential, asked, dropped } = askedOf(brokerNatsCredential(env, "ses_a"));
    await credential.ready();
    const first = (credential.authenticator("nonce-1") as { auth_token: string }).auth_token;
    const fake = fakeConnection(() => credential.authenticator("nonce-again"));
    const warnings: string[] = [];
    const stop = keepNatsCredential(
      fake.connection,
      credential,
      (text) => warnings.push(text),
      () => {}
    );
    try {
      fake.push("error", "AUTHORIZATION_VIOLATION");
      await readerAtRest(fake);
      expect(warnings).toEqual([
        "the NATS server refused the connection's live broker token (AUTHORIZATION_VIOLATION): the auth service is away, or the token was revoked; the connection keeps redialling, and at the second refusal the token is dropped and another traded",
      ]);
      jest.advanceTimersByTime(1);
      expect(dropped).toEqual([]);
      expect(asked).toEqual([]);

      fake.push("error", "AUTHORIZATION_VIOLATION");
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
      expect(warnings.length).toBe(1);
      for (const one of broker.state.minted) expect(warnings.join("\n")).not.toContain(one.value);

      fake.push("error", "AUTHORIZATION_VIOLATION");
      fake.push("error", "AUTHORIZATION_VIOLATION");
      await readerAtRest(fake);
      jest.advanceTimersByTime(1);
      expect(dropped.length).toBe(1);
      expect(asked.length).toBe(1);

      fake.push("reconnect");
      fake.push("error", "AUTHORIZATION_VIOLATION");
      fake.push("error", "AUTHORIZATION_VIOLATION");
      await readerAtRest(fake);
      expect(dropped.length).toBe(2);
      jest.advanceTimersByTime(1);
      await turnsUntil("traded after the second outage's drop", () => broker.state.trades === 3, {
        state: () => `${broker.state.trades} trades`,
      });
      expect(warnings.length).toBe(2);
      expect(warnings[1]).toContain("(AUTHORIZATION_VIOLATION)");
    } finally {
      stop();
    }
  });

  test("the warning repeated after a drop says no token is dropped again until the connection is back", async () => {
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
    const warnings: string[] = [];
    const stop = keepNatsCredential(
      fake.connection,
      credential,
      (text) => warnings.push(text),
      () => {}
    );
    try {
      fake.push("error", "AUTHORIZATION_VIOLATION");
      fake.push("error", "AUTHORIZATION_VIOLATION");
      await readerAtRest(fake);
      jest.advanceTimersByTime(1);
      await turn();
      expect(drops.length).toBe(1);
      expect(warnings).toHaveLength(1);
      expect(warnings[0]).toEndWith(
        "and at the second refusal the token is dropped and another traded"
      );
      jest.advanceTimersByTime(30 * 60_000);
      fake.push("error", "AUTHORIZATION_VIOLATION");
      fake.push("error", "AUTHORIZATION_VIOLATION");
      await readerAtRest(fake);
      expect(drops.length).toBe(1);
      expect(warnings).toHaveLength(2);
      expect(warnings[1]).toBe(
        "the NATS server refused the connection's live broker token (AUTHORIZATION_VIOLATION): the auth service is away, or the token was revoked; the connection keeps redialling, and this session's token was dropped and another traded once already, so none is dropped again until the connection is back"
      );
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
      () => {}
    );
    try {
      fake.push("error", "PERMISSIONS_VIOLATION");
      fake.push("error", "PERMISSIONS_VIOLATION");
      fake.push("error", "");
      fake.push("disconnect", "AUTHORIZATION_VIOLATION");
      await readerAtRest(fake);
      moving = true;
      fake.push("error", "AUTHORIZATION_VIOLATION");
      fake.push("error", "AUTHORIZATION_VIOLATION");
      await readerAtRest(fake);
      moving = false;
      expiresAt = Date.now() - 1;
      fake.push("error", "AUTHORIZATION_VIOLATION");
      fake.push("error", "AUTHORIZATION_VIOLATION");
      await readerAtRest(fake);
      expiresAt = Date.now() + 600_000;
      fake.push("error", "AUTHENTICATION_EXPIRED");
      fake.push("error", "AUTHENTICATION_EXPIRED");
      await readerAtRest(fake);
      expect(drops).toEqual([]);
      expect(warnings).toEqual([]);
      fake.push("error", "AUTHORIZATION_VIOLATION");
      fake.push("error", "AUTHORIZATION_VIOLATION");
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
    const stop = keepNatsCredential(
      fake.connection,
      credential,
      () => {},
      () => {}
    );
    try {
      fake.push("error", "AUTHORIZATION_VIOLATION");
      fake.push("error", "AUTHORIZATION_VIOLATION");
      await readerAtRest(fake);
      jest.advanceTimersByTime(1);
      expect(state.renewals).toBe(1);
      fake.push("reconnect");
      fake.push("error", "AUTHORIZATION_VIOLATION");
      fake.push("error", "AUTHORIZATION_VIOLATION");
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
    const stop = keepNatsCredential(
      fake.connection,
      credential,
      () => {},
      () => {}
    );
    try {
      fake.push("error", "AUTHORIZATION_VIOLATION");
      fake.push("error", "AUTHORIZATION_VIOLATION");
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
    const stop = keepNatsCredential(
      fake.connection,
      credential,
      () => {},
      () => {}
    );
    try {
      broker.state.down = true;
      fake.push("error", "AUTHORIZATION_VIOLATION");
      fake.push("error", "AUTHORIZATION_VIOLATION");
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
    const stop = keepNatsCredential(
      fake.connection,
      credential,
      () => {},
      () => {}
    );
    try {
      fake.push("error", "AUTHORIZATION_VIOLATION");
      fake.push("error", "AUTHORIZATION_VIOLATION");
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
      fake.push("error", "AUTHORIZATION_VIOLATION");
      await readerAtRest(fake);
      expect(dropped.length).toBe(1);
      fake.push("error", "AUTHORIZATION_VIOLATION");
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
    const stop = keepNatsCredential(
      fake.connection,
      credential,
      () => {},
      () => {}
    );
    try {
      fake.push("error", "AUTHORIZATION_VIOLATION");
      await readerAtRest(fake);
      void credential.renew();
      land();
      await turn();
      fake.push("error", "AUTHORIZATION_VIOLATION");
      await readerAtRest(fake);
      expect(state.drops).toBe(0);
      fake.push("error", "AUTHORIZATION_VIOLATION");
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
    const stop = keepNatsCredential(
      fake.connection,
      credential,
      () => {},
      () => {}
    );
    try {
      for (let refusal = 0; refusal < 20; refusal += 1) {
        fake.push("error", "AUTHORIZATION_VIOLATION");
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
      fake.push("error", "AUTHORIZATION_VIOLATION");
      fake.push("error", "AUTHORIZATION_VIOLATION");
      await readerAtRest(fake);
      expect(credential.admissions().count).toBe(1);
      expect(dropped.length).toBe(2);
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

  function ending(following: Promise<void>): { readonly outcome: () => unknown } {
    let outcome: unknown;
    following.then(
      () => {
        outcome = "followed";
      },
      (error: unknown) => {
        outcome = error;
      }
    );
    return { outcome: () => outcome };
  }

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
});

describe("a broker credential's own count of refusals", () => {
  test("drops the token at its second refusal once for the session, and again only after an admission", async () => {
    const broker = stubBroker(600);
    const credential = brokerNatsCredential(podEnvironment(broker.url), "ses_count");
    await credential.ready();
    const refused = () => credential.refused("AUTHORIZATION_VIOLATION");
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
