import { afterEach, beforeEach, describe, expect, jest, test } from "bun:test";
import { DEVICE_LOGIN_FILE_NAMED } from "@legion/cipher-client/device-login-file";
import { TRADE_ATTEMPT_MS } from "@legion/cipher-client/token-client";
import {
  DEVICE_LOGIN_COMMAND,
  DeviceLoginEndedError,
  DeviceLoginReplacedError,
  TradeRetryingError,
} from "@legion/cipher-client/token-errors";
import { turn } from "@legion/test-fixtures/fake-clock";
import { keepNatsCredential } from "../nats-credential";
import { fakeConnection, standIn } from "./nats-keeper-stand-ins";

describe("keepNatsCredential's renewal failures", () => {
  beforeEach(() => {
    jest.useFakeTimers();
  });
  afterEach(() => {
    jest.useRealTimers();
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

  test("control: a renewal that fails while the keeper runs is logged and renewed again at the retry", async () => {
    const keeper = failingRenewal();
    try {
      jest.advanceTimersByTime(2_000);
      expect(keeper.renewals()).toBe(1);
      keeper.failed.reject(new Error("the broker is unreachable"));
      await turn();
      jest.advanceTimersByTime(60_000);
      await turn();
      expect(keeper.warnings).toEqual([]);
      const failures = keeper.logged.filter((line) => line.includes("could not be renewed"));
      expect(failures.length).toBeGreaterThanOrEqual(1);
      expect(failures[0]).toContain("the NATS connection's broker token could not be renewed (");
      expect(failures[0]).toMatch(RETRIED_FIRST);
      expect(keeper.renewals()).toBe(2);
    } finally {
      keeper.stop();
    }
  });

  test("two transient failures with different words are logged, never warned", async () => {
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
      expect(keeper.warnings).toEqual([]);
      const failures = keeper.logged.filter((line) => line.includes("could not be renewed"));
      expect(failures).toHaveLength(2);
      expect(failures[0]).toContain("trading again in 2 s (1 failed)");
      expect(failures[1]).toContain("trading again in 4 s (2 failed)");
      expect(failures[1]).toContain("(2 renewals failed since ");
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

  test("a renewal refused for good right after a transient failure: transient is logged, terminal is warned", async () => {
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
      const failures = keeper.logged.filter((line) => line.includes("could not be renewed"));
      expect(failures).toHaveLength(2);
      expect(failures[1]).toContain("start a new session to trade the new one");
      expect(failures[0]).toMatch(RETRIED_FIRST);
      expect(keeper.warnings).toHaveLength(1);
      expect(keeper.warnings[0]).toEndWith("each redial of the connection while the refusal lasts");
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
        expect.stringContaining("renewal recovered after 2 failure"),
      ]);
      expect(keeper.logged[0]).toStartWith(
        "the NATS connection's broker token could not be renewed ("
      );

      await keeper.run(450_000);
      expect(keeper.renewals()).toBe(4);
      expect(keeper.warnings).toEqual([]);
      expect(keeper.logged[3]).toContain(`(1 renewal failed since ${keeper.at(906_000)})`);
    } finally {
      keeper.stop();
    }
  });

  test("a renewal that fails once the token in hand has lapsed is logged, never warned, because recovery is still in progress", async () => {
    const keeper = scriptedRenewal(2_000, ["fails"]);
    try {
      await keeper.run(2_000);
      expect(keeper.warnings).toEqual([]);
      expect(keeper.logged).toHaveLength(3);
      expect(keeper.logged).toContainEqual(
        expect.stringContaining(`token expired at ${keeper.at(2_000)}`)
      );
      expect(keeper.logged.at(-1)).toContain(
        `; it is tried again, and the connection reconnects once a token is live (2 renewals failed since ${keeper.at(1_000)})`
      );
      await keeper.run(10 * 60_000);
      expect(keeper.warnings).toEqual([]);
      expect(keeper.logged.length).toBe(keeper.renewals() + 1);
      expect(keeper.logged.filter((line) => line.includes("token expired"))).toHaveLength(1);
      expect(keeper.logged.at(-1)).toContain(
        `(${keeper.renewals()} renewals failed since ${keeper.at(1_000)})`
      );
    } finally {
      keeper.stop();
    }
  });

  test("a renewal that fails after lapse and then lands: neither lapse episode is warned", async () => {
    const keeper = scriptedRenewal(2_000, ["fails", "fails", 4_000, "fails"]);
    try {
      await keeper.run(6_000);
      expect(keeper.renewals()).toBe(3);
      expect(keeper.warnings).toEqual([]);
      await keeper.run(10 * 60_000);
      expect(keeper.renewals()).toBeGreaterThan(5);
      expect(keeper.warnings).toEqual([]);
      await keeper.run(21 * 60_000);
      expect(keeper.warnings).toEqual([]);
    } finally {
      keeper.stop();
    }
  });

  test("negative: a terminal refusal still warns even though recoverable failures do not", async () => {
    const keeper = failingRenewal([
      new DeviceLoginReplacedError(DEVICE_LOGIN_FILE_NAMED, DEVICE_LOGIN_COMMAND),
    ]);
    try {
      jest.advanceTimersByTime(2_000);
      await turn();
      expect(keeper.warnings).toHaveLength(1);
      expect(keeper.warnings[0]).toContain("start a new session to trade the new one");
      expect(keeper.warnings[0]).toEndWith(
        "; no renewal cures it, so once the token in hand lapses the NATS server refuses each redial of the connection while the refusal lasts"
      );
      expect(keeper.logged.filter((line) => line.includes("could not be renewed"))).toHaveLength(1);
    } finally {
      keeper.stop();
    }
  });

  test("negative mutant: a terminal refusal without a cause still warns", async () => {
    const keeper = failingRenewal([
      new DeviceLoginEndedError("the device login", DEVICE_LOGIN_COMMAND),
    ]);
    try {
      jest.advanceTimersByTime(2_000);
      await turn();
      expect(keeper.warnings).toHaveLength(1);
      expect(keeper.warnings[0]).toContain("it was revoked or ran out");
      expect(keeper.warnings[0]).toEndWith(
        "; no renewal cures it, so once the token in hand lapses the NATS server refuses each redial of the connection while the refusal lasts"
      );
      expect(keeper.logged.filter((line) => line.includes("could not be renewed"))).toHaveLength(1);
    } finally {
      keeper.stop();
    }
  });

  // If this test fails because it is brittle, delete it.
  test("a renewal that takes 25 seconds succeeds within RENEWAL_DEADLINE_MS, warns nothing, logs nothing, and the credential stays usable", async () => {
    const TOKEN_LIFE_MS = 60_000;
    const DELAY_MS = 25_000;
    const start = Date.now();
    let expiresAt = start + TOKEN_LIFE_MS;
    let generation = 0;
    let stale = false;
    let renewalInFlight = false;
    const credential = standIn({
      ready: async () => {},
      renew: (signal) => {
        renewalInFlight = true;
        const { promise, resolve, reject } = Promise.withResolvers<void>();
        const landed = setTimeout(() => {
          renewalInFlight = false;
          expiresAt = Date.now() + 900_000;
          generation += 1;
          stale = true;
          resolve();
        }, DELAY_MS);
        signal?.addEventListener(
          "abort",
          () => {
            renewalInFlight = false;
            clearTimeout(landed);
            reject(signal.reason);
          },
          { once: true }
        );
        return promise;
      },
      authenticator: () => ({ auth_token: `token_${generation}` }),
      expiresAt: () => new Date(expiresAt),
      needsReconnect: () => stale,
      drop: () => {},
      tokenGeneration: () => generation,
      tokenSession: () => "ses_stand_in",
    });
    const renewalDue = Math.round((expiresAt - start) / 2);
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
      jest.advanceTimersByTime(renewalDue - 1);
      await turn();
      expect(generation).toBe(0);
      expect(renewalInFlight).toBe(false);
      expect(warnings).toEqual([]);

      jest.advanceTimersByTime(1);
      await turn();
      expect(renewalInFlight).toBe(true);
      expect(generation).toBe(0);
      expect(warnings).toEqual([]);

      jest.advanceTimersByTime(DELAY_MS - 1_000);
      await turn();
      expect(warnings).toEqual([]);
      expect(logged).toEqual([]);
      expect(renewalInFlight).toBe(true);
      expect(generation).toBe(0);

      jest.advanceTimersByTime(1_000);
      await turn();
      expect(renewalInFlight).toBe(false);
      expect(generation).toBe(1);
      expect(warnings).toEqual([]);
      expect(logged).toEqual([]);
      expect(fake.reconnects).toHaveLength(1);
      const auth = credential.authenticator("nonce");
      expect(auth && typeof auth === "object" && "auth_token" in auth).toBe(true);
    } finally {
      stop();
    }
  });

  test("a DeviceLoginReplacedError that persists for three hours warns once and logs every failed attempt", async () => {
    const replaced = new DeviceLoginReplacedError(DEVICE_LOGIN_FILE_NAMED, DEVICE_LOGIN_COMMAND);
    const keeper = failingRenewal([replaced]);
    try {
      for (let step = 0; step < 10; step += 1) {
        jest.advanceTimersByTime(1_000);
        await turn();
      }
      for (let minute = 0; minute < 180; minute += 1) {
        jest.advanceTimersByTime(60_000);
        await turn();
      }
      expect(keeper.renewals()).toBeGreaterThan(100);
      expect(keeper.warnings).toHaveLength(1);
      expect(keeper.warnings[0]).toContain("no renewal cures it");
      expect(keeper.logged.filter((line) => line.includes("could not be renewed"))).toHaveLength(
        keeper.renewals()
      );
    } finally {
      keeper.stop();
    }
  });

  test("recovery after a sustained final refusal logs the recovery once, and a new refusal warns independently", async () => {
    const replaced = new DeviceLoginReplacedError(DEVICE_LOGIN_FILE_NAMED, DEVICE_LOGIN_COMMAND);
    const keeper = failingRenewal([replaced, 900_000, replaced]);
    try {
      for (let step = 0; step < 10; step += 1) {
        jest.advanceTimersByTime(1_000);
        await turn();
      }
      expect(keeper.renewals()).toBeGreaterThanOrEqual(2);
      expect(keeper.warnings).toHaveLength(1);
      expect(keeper.logged.length).toBeGreaterThanOrEqual(1);
      expect(keeper.logged.some((l) => l.includes("recovered"))).toBe(true);
      for (let minute = 0; minute < 10; minute += 1) {
        jest.advanceTimersByTime(60_000);
        await turn();
      }
      expect(keeper.warnings).toHaveLength(2);
      for (const warning of keeper.warnings) {
        expect(warning).toContain("no renewal cures it");
      }
    } finally {
      keeper.stop();
    }
  });

  test("transient and terminal failures in the same episode: each is logged, only the terminal is warned", async () => {
    const keeper = failingRenewal([
      new TradeRetryingError("trading again in 2 s (1 failed)"),
      new DeviceLoginReplacedError(DEVICE_LOGIN_FILE_NAMED, DEVICE_LOGIN_COMMAND),
      new TradeRetryingError("trading again in 4 s (3 failed)"),
    ]);
    try {
      for (let step = 0; step < 10; step += 1) {
        jest.advanceTimersByTime(1_000);
        await turn();
      }
      for (let minute = 0; minute < 3; minute += 1) {
        jest.advanceTimersByTime(60_000);
        await turn();
      }
      expect(keeper.renewals()).toBeGreaterThanOrEqual(3);
      expect(keeper.warnings).toHaveLength(1);
      expect(keeper.warnings[0]).toContain("no renewal cures it");
      expect(keeper.logged.filter((line) => line.includes("could not be renewed"))).toHaveLength(
        keeper.renewals()
      );
    } finally {
      keeper.stop();
    }
  });

  test("the log records when the token in hand expires during a failure episode", async () => {
    const keeper = scriptedRenewal(2_000, ["fails", "fails", "fails"]);
    try {
      await keeper.run(4_000);
      expect(keeper.renewals()).toBeGreaterThanOrEqual(2);
      expect(keeper.logged.filter((line) => line.includes("token expired"))).toHaveLength(1);
    } finally {
      keeper.stop();
    }
  });
});
