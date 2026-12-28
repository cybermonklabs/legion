import { afterEach, beforeEach, describe, expect, jest, spyOn, test } from "bun:test";
import { DEVICE_LOGIN_FILE_NAMED } from "@legion/cipher-client/device-login-file";
import { newDpopKey } from "@legion/cipher-client/dpop";
import { projectedToken } from "@legion/cipher-client/projected-token";
import { type BrokerToken, BrokerTokenClient } from "@legion/cipher-client/token-client";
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
  type NatsToken,
  type RefusalCountedToken,
} from "../nats-credential";
import { natsBrokerStandIns } from "./broker-stand-ins";

const { podEnvironment, stubBroker } = natsBrokerStandIns("nats-credential-keeper");

class StatusReader {
  stopped = false;
  readonly #queued: Status[] = [];
  #pushed = Promise.withResolvers<void>();
  #waiting = false;

  drained(): boolean {
    return this.#queued.length === 0 && (this.#waiting || this.stopped);
  }

  push(status: Status): void {
    this.#queued.push(status);
    this.#pushed.resolve();
  }

  stop(): void {
    this.stopped = true;
    this.#pushed.resolve();
  }

  async *[Symbol.asyncIterator](): AsyncGenerator<Status> {
    for (;;) {
      const next = this.#queued.shift();
      if (next !== undefined) {
        yield next;
        continue;
      }
      if (this.stopped) return;
      this.#pushed = Promise.withResolvers<void>();
      this.#waiting = true;
      await this.#pushed.promise;
      this.#waiting = false;
    }
  }
}

function fakeConnection(onConnect: () => unknown) {
  let closed = false;
  const ended = Promise.withResolvers<undefined>();
  const reconnects: number[] = [];
  const readers: StatusReader[] = [];
  return {
    reconnects,
    readerStopped: () => readers.every((reader) => reader.stopped),
    drained: () => readers.every((reader) => reader.drained()),
    push: (type: string, data = "") => {
      for (const reader of readers) reader.push({ type, data } as Status);
    },
    connection: {
      reconnect: async () => {
        reconnects.push(Date.now());
        await onConnect();
      },
      isClosed: () => closed,
      closed: () => ended.promise,
      status: () => {
        const reader = new StatusReader();
        readers.push(reader);
        return reader;
      },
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
  parts: Omit<
    BrokerNatsCredential,
    "refused" | "admitted" | "admissions" | "asksAgain" | "listDiffers" | "awaitsAdmission"
  > &
    Omit<RefusalCountedToken, "asksAgain" | "listDiffers">
): BrokerNatsCredential {
  const token = {
    ...parts,
    asksAgain: () => false,
    listDiffers: () => undefined,
    awaitsAdmission: () => false,
  };
  const count = brokerTokenRefusals(token);
  let admissions: NatsAdmissions = { count: 0, dialedAt: undefined };
  return {
    ...token,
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
    const stop = keepNatsCredential(fake.connection, credential, (text) => warnings.push(text));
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
    const stop = keepNatsCredential(fake.connection, credential, () => {});
    try {
      jest.advanceTimersByTime(499);
      expect(asked).toEqual([]);
      jest.advanceTimersByTime(1);
      expect(asked).toEqual([lapses - 500]);
    } finally {
      stop();
    }
  });

  test("a renewal that lands no new token is warned about, never naming the token", async () => {
    const broker = stubBroker(2);
    const credential = brokerNatsCredential(podEnvironment(broker.url), "ses_a");
    await credential.ready();
    credential.authenticator("nonce-1");
    broker.state.down = true;
    const fake = fakeConnection(() => credential.authenticator("nonce-again"));
    const warnings: string[] = [];
    const stop = keepNatsCredential(fake.connection, credential, (text) => warnings.push(text));
    try {
      jest.advanceTimersByTime(1_000);
      await turnsUntil("warned of the renewal", () => warnings.length > 0);
      expect(warnings.join("\n")).toContain("landed no new token");
      for (const one of broker.state.minted) expect(warnings.join("\n")).not.toContain(one.value);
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
    keepNatsCredential(fake.connection, credential, () => {});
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
    const stop = keepNatsCredential(fake.connection, credential, () => {});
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
    const stop = keepNatsCredential(fakeConnection(() => {}).connection, credential, (text) =>
      warnings.push(text)
    );
    return { failed, renewals: () => renewals, warnings, stop };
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
      expect(keeper.warnings[0]).toEndWith(
        "; it is tried again, and the connection reconnects once a token is live"
      );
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
    const stop = keepNatsCredential(fakeConnection(() => {}).connection, credential, () => {});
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
    const stop = keepNatsCredential(fakeConnection(() => {}).connection, credential, (text) =>
      warnings.push(text)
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
    const stop = keepNatsCredential(fakeConnection(() => {}).connection, credential, () => {});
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
      expect(keeper.warnings[0]).toEndWith("the connection reconnects once a token is live");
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
    const stop = keepNatsCredential(fake.connection, credential, (text) => warnings.push(text));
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
    const stop = keepNatsCredential(fake.connection, credential, (text) => warnings.push(text));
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
    const stop = keepNatsCredential(fake.connection, credential, (text) => warnings.push(text));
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
    const stop = keepNatsCredential(fake.connection, credential, () => {});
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
    const stop = keepNatsCredential(fake.connection, credential, () => {});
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
    const stop = keepNatsCredential(fake.connection, credential, () => {});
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
    const stop = keepNatsCredential(fake.connection, credential, () => {});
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
    const stop = keepNatsCredential(fake.connection, credential, () => {});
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
    const stop = keepNatsCredential(fake.connection, credential, () => {});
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

  test("a token that a session switch landed is renewed at its own half-life, not at the one before it", async () => {
    const broker = stubBroker(900);
    let session = "ses_a";
    const { credential, asked } = askedOf(
      brokerNatsCredential(podEnvironment(broker.url), () => session)
    );
    await credential.ready();
    credential.authenticator("nonce-1");
    credential.admitted();
    const start = Date.now();
    const fake = fakeConnection(() => {
      credential.authenticator("nonce-again");
      fake.push("reconnect");
    });
    const stop = keepNatsCredential(fake.connection, credential, () => {});
    try {
      jest.advanceTimersByTime(100_000);
      session = "ses_b";
      broker.state.seconds = 60;
      await followNatsCredential(fake.connection, credential);
      await readerAtRest(fake);
      jest.advanceTimersByTime(29_999);
      expect(asked.map((at) => at - start)).toEqual([100_000]);
      jest.advanceTimersByTime(1);
      expect(asked.map((at) => at - start)).toEqual([100_000, 130_000]);
    } finally {
      stop();
    }
  });

  test("a status that comes while the keeper's own renewal reconnects leaves that renewal's schedule", async () => {
    const broker = stubBroker(600);
    const { credential, asked } = askedOf(
      brokerNatsCredential(podEnvironment(broker.url), "ses_a")
    );
    await credential.ready();
    credential.authenticator("nonce-1");
    const start = Date.now();
    let back = false;
    const fake = fakeConnection(async () => {
      credential.authenticator("nonce-again");
      fake.push("disconnect");
      await readerAtRest(fake);
      back = true;
    });
    const warnings: string[] = [];
    const stop = keepNatsCredential(fake.connection, credential, (text) => warnings.push(text));
    try {
      jest.advanceTimersByTime(300_000);
      await turnsUntil("reconnected with the renewed token", () => back);
      await turn();
      jest.advanceTimersByTime(299_999);
      expect(warnings).toEqual([]);
      expect(asked.map((at) => at - start)).toEqual([300_000]);
      jest.advanceTimersByTime(1);
      expect(asked.map((at) => at - start)).toEqual([300_000, 600_000]);
    } finally {
      stop();
    }
  });
});

describe("a broker token to try again", () => {
  beforeEach(() => {
    jest.useFakeTimers();
  });
  afterEach(() => {
    jest.useRealTimers();
  });

  test("the keeper trades again each half minute, and reconnects only on a token without the problem", async () => {
    const broker = stubBroker(600);
    const credential = brokerNatsCredential(podEnvironment(broker.url), "ses_a");
    await credential.ready();
    credential.authenticator("nonce-1");
    const fake = fakeConnection(() => credential.authenticator("nonce-again"));
    const warnings: string[] = [];
    const stop = keepNatsCredential(fake.connection, credential, (text) => warnings.push(text));
    const landed = async (trades: number): Promise<void> => {
      await turnsUntil(`trade ${trades} landed`, () => credential.tokenGeneration() === trades);
      await turn();
    };
    try {
      broker.state.pathProblem = "try_again";
      jest.advanceTimersByTime(300_000);
      await landed(2);
      for (const trades of [3, 4]) {
        jest.advanceTimersByTime(29_999);
        await turn();
        expect(broker.state.trades).toBe(trades - 1);
        jest.advanceTimersByTime(1);
        await landed(trades);
      }
      expect(fake.reconnects).toEqual([]);
      broker.state.pathProblem = "";
      jest.advanceTimersByTime(30_000);
      await turnsUntil("reconnected with the token without the problem", () => {
        return fake.reconnects.length > 0;
      });
      expect(broker.state.trades).toBe(5);
      jest.advanceTimersByTime(299_999);
      await turn();
      expect(broker.state.trades).toBe(5);
      expect(fake.reconnects.length).toBe(1);
      expect(warnings).toEqual([]);
    } finally {
      stop();
    }
  });

  test("refusals of it drop nothing and trade nothing before the half minute", async () => {
    const broker = stubBroker(600);
    broker.state.pathProblem = "try_again";
    const { credential, dropped } = askedOf(
      brokerNatsCredential(podEnvironment(broker.url), "ses_a")
    );
    await credential.ready();
    credential.authenticator("nonce-1");
    const fake = fakeConnection(() => credential.authenticator("nonce-again"));
    const warnings: string[] = [];
    const stop = keepNatsCredential(fake.connection, credential, (text) => warnings.push(text));
    try {
      for (let refusal = 0; refusal < 4; refusal += 1) {
        fake.push("error", "AUTHORIZATION_VIOLATION");
        await readerAtRest(fake);
        jest.advanceTimersByTime(7_000);
        await turn();
      }
      expect(dropped).toEqual([]);
      expect(broker.state.trades).toBe(1);
      expect(warnings).toEqual([
        "the NATS server refused the connection's broker token (AUTHORIZATION_VIOLATION): the auth service cannot tell the session's mail path now; the connection keeps redialling, and another token is traded every 30 s until it can",
      ]);
      broker.state.pathProblem = "";
      jest.advanceTimersByTime(2_000);
      await turnsUntil("reconnected with the token traded at the half minute", () => {
        return fake.reconnects.length > 0;
      });
      expect(broker.state.trades).toBe(2);
    } finally {
      stop();
    }
  });

  test("one that a session switch landed is traded again half a minute after it, not at the half-life of the token before it", async () => {
    const broker = stubBroker(900);
    let session = "ses_a";
    const { credential, asked } = askedOf(
      brokerNatsCredential(podEnvironment(broker.url), () => session)
    );
    await credential.ready();
    credential.authenticator("nonce-1");
    credential.admitted();
    const start = Date.now();
    const fake = fakeConnection(() => {
      credential.authenticator("nonce-again");
      fake.push("error", "AUTHORIZATION_VIOLATION");
    });
    const stop = keepNatsCredential(fake.connection, credential, () => {});
    try {
      session = "ses_b";
      broker.state.pathProblem = "try_again";
      const follow = ending(followNatsCredential(fake.connection, credential));
      await turnsUntil("dialled as the new session", () => fake.reconnects.length === 1);
      await readerAtRest(fake);
      jest.advanceTimersByTime(8_000);
      await turnsUntil("the follow's end at 8 s", () => follow.outcome() !== undefined);
      expect(String(follow.outcome())).toContain(
        "the NATS connection did not come back as the new session within 8 s"
      );
      jest.advanceTimersByTime(21_999);
      expect(asked.map((at) => at - start)).toEqual([0]);
      broker.state.pathProblem = "";
      jest.advanceTimersByTime(1);
      expect(asked.map((at) => at - start)).toEqual([0, 30_000]);
      await turnsUntil("reconnected with the token without the problem", () => {
        return fake.reconnects.length === 2;
      });
      expect(broker.state.minted.map((one) => one.session)).toEqual(["ses_a", "ses_b", "ses_b"]);
    } finally {
      stop();
    }
  });

  test("a dial that waits for a token trades again once the half minute is over", async () => {
    const broker = stubBroker(600);
    broker.state.pathProblem = "try_again";
    const credential = brokerNatsCredential(podEnvironment(broker.url), "ses_a");
    await credential.ready();
    jest.advanceTimersByTime(29_999);
    await credential.ready();
    expect(broker.state.trades).toBe(1);
    broker.state.pathProblem = "";
    jest.advanceTimersByTime(1);
    await credential.ready();
    expect(broker.state.trades).toBe(2);
    expect(credential.authenticator("nonce-1")).toMatchObject({
      auth_token: broker.state.minted[1]?.value,
    });
    jest.advanceTimersByTime(60_000);
    await credential.ready();
    expect(broker.state.trades).toBe(2);
  });
});

describe("a broker token of another list of projects", () => {
  beforeEach(() => {
    jest.useFakeTimers();
  });
  afterEach(() => {
    jest.useRealTimers();
  });

  const LIST_HELD =
    "the NATS server refused the connection's broker token (AUTHORIZATION_VIOLATION): another connection of this session holds another list of projects, which differs in: projects, access; the connection keeps redialling, and the server takes the token once that list is free";

  async function keptConnection() {
    const broker = stubBroker(600);
    const env = podEnvironment(broker.url);
    const { credential, dropped } = askedOf(brokerNatsCredential(env, "ses_a"));
    await credential.ready();
    credential.authenticator("nonce-1");
    credential.admitted();
    const fake = fakeConnection(() => credential.authenticator("nonce-again"));
    const warnings: string[] = [];
    const stop = keepNatsCredential(fake.connection, credential, (text) => warnings.push(text));
    const redialRefused = async () => {
      credential.authenticator("nonce-redial");
      fake.push("error", "AUTHORIZATION_VIOLATION");
      await readerAtRest(fake);
    };
    const tokenInHand = async () => {
      jest.advanceTimersByTime(1);
      await turnsUntil("a token in hand", () => credential.expiresAt().getTime() > Date.now());
    };
    broker.state.pathProblem = "another_list";
    broker.state.listDiffers = "projects access";
    return { broker, env, credential, dropped, fake, warnings, stop, redialRefused, tokenInHand };
  }

  async function renewedOntoAnotherList() {
    const kept = await keptConnection();
    jest.advanceTimersByTime(300_000);
    await turnsUntil(
      "the token of another list in hand",
      () => kept.credential.tokenGeneration() === 2
    );
    await turn();
    return kept;
  }

  test("the keeper takes it in hand and leaves the running connection, until a token without the problem", async () => {
    const { broker, env, credential, fake, warnings, stop } = await renewedOntoAnotherList();
    try {
      expect(credential.listDiffers()).toBe("projects access");
      const headers = await brokerCredential(env, "ses_a").headers("GET", "http://dispatch.test/");
      expect(headers.Authorization).toBe(`DPoP ${broker.state.minted[1]?.value}`);
      broker.state.pathProblem = "";
      broker.state.listDiffers = "";
      jest.advanceTimersByTime(299_999);
      await turn();
      expect(broker.state.trades).toBe(2);
      expect(fake.reconnects).toEqual([]);
      jest.advanceTimersByTime(1);
      await turnsUntil("reconnected with the token without the problem", () => {
        return fake.reconnects.length > 0;
      });
      expect(broker.state.trades).toBe(3);
      expect(credential.listDiffers()).toBeUndefined();
      expect(warnings).toEqual([]);
    } finally {
      stop();
    }
  });

  test("a connection that ended by itself redials with it, trades one more at the second refusal alone, and is admitted with that one", async () => {
    const kept = await renewedOntoAnotherList();
    const { broker, credential, dropped, fake, warnings, stop, redialRefused, tokenInHand } = kept;
    try {
      fake.push("disconnect");
      await redialRefused();
      expect(dropped).toEqual([]);
      expect(warnings).toEqual([LIST_HELD]);
      await redialRefused();
      expect(dropped.length).toBe(1);
      expect(credential.expiresAt().getTime()).toBe(0);
      expect(credential.listDiffers()).toBe("projects access");
      await tokenInHand();
      for (let refusal = 0; refusal < 6; refusal += 1) {
        await redialRefused();
        jest.advanceTimersByTime(10_000);
        await turn();
      }
      expect(dropped.length).toBe(1);
      expect(broker.state.trades).toBe(3);
      expect(fake.reconnects).toEqual([]);
      expect(warnings).toEqual([LIST_HELD]);
      expect(credential.authenticator("nonce-free")).toMatchObject({
        auth_token: broker.state.minted[2]?.value,
      });
      fake.push("reconnect");
      await readerAtRest(fake);
      expect(credential.listDiffers()).toBeUndefined();
      await redialRefused();
      expect(warnings.slice(1)).toEqual([
        expect.stringContaining("the auth service is away, or the token was revoked"),
      ]);
      jest.advanceTimersByTime(240_000);
      await turnsUntil("the next token in hand", () => credential.tokenGeneration() === 4);
      await redialRefused();
      expect(warnings.slice(2)).toEqual([LIST_HELD]);
    } finally {
      stop();
    }
  });

  test("the parts that differ are warned of at once after another refusal's warning, and again where they change", async () => {
    const kept = await keptConnection();
    const { broker, credential, warnings, stop, redialRefused, tokenInHand } = kept;
    try {
      await redialRefused();
      await redialRefused();
      await tokenInHand();
      await redialRefused();
      expect(warnings).toEqual([
        expect.stringContaining("the auth service is away, or the token was revoked"),
        LIST_HELD,
      ]);
      broker.state.listDiffers = "identity";
      jest.advanceTimersByTime(300_000);
      await turnsUntil("the renewed token in hand", () => credential.tokenGeneration() === 3);
      await redialRefused();
      await redialRefused();
      expect(warnings.slice(2)).toEqual([expect.stringContaining("which differs in: identity;")]);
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

  async function switching() {
    const broker = stubBroker(600);
    const host = { session: "ses_from" };
    const credential = brokerNatsCredential(podEnvironment(broker.url), () => host.session);
    await credential.ready();
    credential.authenticator("nonce-1");
    credential.admitted();
    const fake = fakeConnection(() => {
      credential.authenticator("nonce-again");
    });
    const following = async () => {
      const follow = ending(followNatsCredential(fake.connection, credential, 4_000));
      await turnsUntil(
        "the follow at its wait for the connection, or its end",
        () => !fake.readerStopped() || follow.outcome() !== undefined
      );
      return follow;
    };
    return { broker, host, credential, fake, following };
  }

  async function failedSwitch(problem = "") {
    const { broker, host, credential, fake, following } = await switching();
    const failing = async () => {
      const follow = await following();
      jest.advanceTimersByTime(4_000);
      await turnsUntil("the follow's end", () => follow.outcome() !== undefined);
      expect(String(follow.outcome())).toContain(
        "the NATS connection did not come back as the new session within 4 s"
      );
    };
    host.session = "ses_to";
    broker.state.pathProblem = problem;
    await failing();
    return { broker, host, credential, fake, following, failing };
  }

  for (const [problem, token] of [
    ["", "a token without a problem"],
    ["try_again", "a token to try again"],
    ["another_list", "a token of another list"],
  ] as const) {
    test(`a follow after one that failed waits for an admission of ${token} too`, async () => {
      const { broker, fake, following, failing } = await failedSwitch(problem);
      await failing();
      const admitted = await following();
      expect(admitted.outcome()).toBeUndefined();
      fake.push("reconnect");
      await turnsUntil("the follow's end", () => admitted.outcome() !== undefined);
      expect(admitted.outcome()).toBe("followed");
      const asked = fake.reconnects.length;
      expect((await following()).outcome()).toBe("followed");
      expect(fake.reconnects.length).toBe(asked);
      expect(broker.state.minted.map((one) => one.session)).toEqual(["ses_from", "ses_to"]);
    });
  }

  async function landedDuringTheFollow(problem: string) {
    const { broker, host, credential, fake, following } = await switching();
    host.session = "ses_to";
    broker.state.seconds = 2;
    const follow = await following();
    expect(fake.reconnects.length).toBe(1);
    broker.state.pathProblem = problem;
    broker.state.seconds = 600;
    jest.advanceTimersByTime(1_000);
    await credential.renew();
    expect(credential.needsReconnect()).toBe(true);
    fake.push("reconnect");
    await readerAtRest(fake);
    await turn();
    expect(broker.state.minted.map((one) => one.session)).toEqual(["ses_from", "ses_to", "ses_to"]);
    return { fake, follow, following };
  }

  for (const [problem, token] of [
    ["try_again", "a token to try again"],
    ["another_list", "a token of another list"],
  ] as const) {
    test(`a follow ends on its own session's admitted connection where ${token} landed since`, async () => {
      const { fake, follow, following } = await landedDuringTheFollow(problem);
      expect(follow.outcome()).toBe("followed");
      expect((await following()).outcome()).toBe("followed");
      expect(fake.reconnects.length).toBe(1);
    });
  }

  test("a follow reconnects once more where a token without a problem landed since, and ends at its admission", async () => {
    const { fake, follow } = await landedDuringTheFollow("");
    expect(follow.outcome()).toBeUndefined();
    expect(fake.reconnects.length).toBe(2);
    fake.push("reconnect");
    await turnsUntil("the follow's end", () => follow.outcome() !== undefined);
    expect(follow.outcome()).toBe("followed");
    expect(fake.reconnects.length).toBe(2);
  });

  test("a follow after one that failed returns at once where the hub admitted the token meanwhile", async () => {
    const { credential, fake, following } = await failedSwitch();
    credential.admitted();
    const asked = fake.reconnects.length;
    expect((await following()).outcome()).toBe("followed");
    expect(fake.reconnects.length).toBe(asked);
  });

  test("a switch back to a session admitted before the failed one waits for a new admission of its token", async () => {
    const { broker, host, failing } = await failedSwitch();
    host.session = "ses_from";
    await failing();
    await failing();
    expect(broker.state.minted.map((one) => one.session)).toEqual(["ses_from", "ses_to"]);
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
    const given = (token: BrokerToken): NatsToken => ({
      token,
      key: client.key,
      session: "ses_own",
      renewsAt: client.renewalOf(token),
    });
    const dropped: string[] = [];
    const credential = brokerNatsCredential({}, "ses_own", undefined, undefined, {
      trade: async (signal, waitForReady) => given(await client.token(signal, { waitForReady })),
      held: () => {
        const token = client.inHand();
        return token === undefined ? undefined : given(token);
      },
      drop: ({ token }) => {
        dropped.push(token.accessToken);
        client.drop(token.accessToken);
      },
    });
    try {
      const first = await client.token();
      expect(credential.authenticator("nonce-1")).toMatchObject({ auth_token: first.accessToken });
      expect(credential.renewsAt?.()).toEqual(new Date(client.renewalOf(first) ?? 0));
      credential.refused("AUTHORIZATION_VIOLATION");
      credential.refused("AUTHORIZATION_VIOLATION");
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
