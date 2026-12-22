// packages/envoy-client/src/__tests__/nats-credential-keeper.test.ts
//
// A session's broker NATS credential against a stand-in connection whose status a row pushes:
// how `keepNatsCredential` renews the token ahead of its expiry and reconnects with it, how it
// warns of, counts and drops a live token the server refuses (once per session until the
// connection is back), and how `followNatsCredential` keeps within its bound. The credential's
// wire, `envoySettings`' resolution and the real nats-server rows are nats-credential.test.ts's.

import { afterEach, beforeEach, describe, expect, jest, spyOn, test } from "bun:test";
import { DEVICE_LOGIN_FILE_NAMED } from "@legion/cipher-client/device-login-file";
import {
  DEVICE_LOGIN_COMMAND,
  DeviceLoginEndedError,
  DeviceLoginReplacedError,
  TradeRetryingError,
} from "@legion/cipher-client/token-errors";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import type { Status } from "@nats-io/nats-core";
import { ProtocolHandler } from "@nats-io/nats-core/internal";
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

/** The server's refusals of the credential a CONNECT presented, in nats-server's words: an
 *  authorization violation, and a user whose authentication expired. */
const VIOLATION = "Authorization Violation";
const EXPIRED = "User Authentication Expired";

/** A connection as the keeper sees it: each reconnect is a new CONNECT, which asks the
 *  credential's authenticator again, as nats.js does, and its status is what a row pushes, read
 *  until the reader is stopped. `drained` says the reader has taken every status pushed and waits
 *  for the next: it reads each one to the end before it asks for another, so what it did of them
 *  is done. `closeQuietly` marks it closed without ending `closed()`: the moment between the two
 *  in nats.js. */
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
    /** Pushes a status of `type` onto the status the keeper reads; an `error` carries the error
     *  nats.js makes of the server's `-ERR` `text` (protocol.js `toError`). */
    push: (type: Status["type"], text = "") => {
      queued.push(
        (type === "error"
          ? { type, error: ProtocolHandler.toError(text) }
          : { type, server: "fake" }) as Status
      );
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

/** Turns until the keeper's status reader has done what it does with every status pushed. */
function readerAtRest(fake: { readonly drained: () => boolean }): Promise<void> {
  return turnsUntil("the keeper's reader at rest", fake.drained);
}

/** `credential` with the time of each renewal the keeper asks of it kept in `asked`, and of each
 *  drop in `dropped`: what the keeper decides, apart from how long the trade and the reconnect
 *  after it take. Each is kept as the keeper calls it, so once a timer of the keeper's has run,
 *  what it asked is there. A drop is the credential's own count's (`refused`), so it is read off
 *  what `refused` answers. */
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
      refused: (error) => {
        const refusal = credential.refused(error);
        if (refusal?.dropped === true) dropped.push(Date.now());
        return refusal;
      },
    },
  };
}

/** A stand-in credential that counts refusals as a credential does: its own count
 *  (`brokerTokenRefusals`) over `parts`, which drops through `parts.drop`, started over at each
 *  admission. */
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

// These run on Bun's fake clock, which the keeper's timer, the token client's expiry, the stub
// broker's lapses and every `AbortSignal.timeout` keep time by alike (`Date.now` and timers both),
// while each trade is a real HTTP trade at the stub broker, which runs on turns of the event loop.
// A row moves the clock itself, so what it reads of when the keeper asked for a renewal
// (`askedOf`) is the keeper's own decision, to the millisecond; and a renewal that would come
// after the keeper was stopped shows, since moving the clock past it runs its timer.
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
      // Asked for the next token at half the two-second life of the one the connection presented,
      // and not a millisecond before.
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
    // Stopped, it asks for nothing at the next renewal's time nor a minute on, and its status
    // reader is stopped.
    expect(fake.readerStopped()).toBe(true);
    jest.advanceTimersByTime(60_000);
    await turn();
    expect(asked.length).toBe(1);
    expect(fake.reconnects.length).toBe(1);
  });

  test("a token that lives one second is renewed before it lapses", async () => {
    // The broker allows one-second tokens (BROKER_ACCESS_TOKEN_SECONDS=1): no floor on the wait
    // may push the renewal past the token's own expiry.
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
    // The token client answers the token in hand through a transient exchange failure, so the
    // connection keeps it, and the session is told its renewals are not landing.
    const broker = stubBroker(2);
    const credential = brokerNatsCredential(podEnvironment(broker.url), "ses_a");
    await credential.ready();
    credential.authenticator("nonce-1");
    broker.state.down = true;
    const fake = fakeConnection(() => credential.authenticator("nonce-again"));
    const warnings: string[] = [];
    const stop = keepNatsCredential(fake.connection, credential, (text) => warnings.push(text));
    try {
      // The renewal due at half the token's two-second life.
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
    // Stopped by `closed()` alone: nothing else stops the status reader, nor the renewal due at
    // one second.
    await turnsUntil("the keeper's status reader stopped", () => fake.readerStopped());
    jest.advanceTimersByTime(60_000);
    await turn();
    expect(asked).toEqual([]);
    expect(fake.reconnects).toEqual([]);
    expect(broker.state.minted.length).toBe(1);
  });

  test("a connection marked closed before closed() ends trades nothing at the renewal due", async () => {
    // nats.js marks a connection closed before its closed() promise settles: a renewal falling
    // due between the two would renew for, and reconnect, a connection that is gone.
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
      // Past the renewal due at half the token's two-second life, and long after.
      jest.advanceTimersByTime(60_000);
      await turn();
      expect(asked).toEqual([]);
      expect(broker.state.trades).toBe(1);
      expect(fake.reconnects).toEqual([]);
    } finally {
      stop();
    }
  });

  /** A keeper over a stand-in credential whose two-second token falls due for renewal at once,
   *  and whose renewals each wait on `failed`, counted in `renewals()`; its warnings go to
   *  `warnings`. With `outcomes`, each renewal in turn comes to the next of them instead, the last
   *  one again once they run out: an error it throws, or the life in milliseconds of a token it
   *  lands. */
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
    // pi-envoy's stop stops the keeper before its connection drains (`stopInboundKeeper`), and
    // shows what the keeper warns in the stopping session's pane. A renewal already away when the
    // keeper stops then fails, and the session is told nothing of it. The control row below is
    // the same failure with the keeper running.
    const keeper = failingRenewal();
    // The renewal due before the two-second token lapses goes away, and then the keeper stops.
    jest.advanceTimersByTime(2_000);
    expect(keeper.renewals()).toBe(1);
    keeper.stop();
    keeper.failed.reject(new Error("the broker is unreachable"));
    await turn();
    // Nothing renews again, at the first retry's time nor a minute on.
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
      // The first retry comes two seconds after the failure.
      jest.advanceTimersByTime(60_000);
      await turn();
      expect(keeper.warnings).toEqual([
        expect.stringContaining("the NATS connection's broker token could not be renewed ("),
      ]);
      // A transient failure still promises the token a later renewal lands.
      expect(keeper.warnings[0]).toEndWith(
        "; it is tried again, and the connection reconnects once a token is live"
      );
      expect(keeper.renewals()).toBe(2);
    } finally {
      keeper.stop();
    }
  });

  test("while the token in hand is live, the retries after renewals that land no new token halve toward its expiry, so a token landed late is taken before it lapses", async () => {
    // The token client keeps the token in hand through a broker it cannot reach, so each renewal
    // lands no new token until the client's own trade lands one, here 7 s before the lapse.
    // Doubling to a minute alone, the retries from the renewal at 450 s would come at 872 s and
    // then at 932 s, after the lapse; halving what is left, the last ones come seconds apart.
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
      // The first renewal at the token's half life, then retries 2 s doubling, then halving.
      expect(renewals.slice(0, 6)).toEqual([450_000, 452_000, 456_000, 464_000, 480_000, 512_000]);
      expect(renewals.slice(-4)).toEqual([856_000, 878_000, 889_000, 894_500]);
    } finally {
      stop();
    }
  });

  test("a token the authenticator took meanwhile is a renewal that landed one: no warning, and the next renewal reckoned from it", async () => {
    // The server closed the connection at the old token's lapse, and the authenticator took the
    // token the session's token client had renewed for another caller (`adopt`) before the
    // keeper's renewal came. That renewal is answered the same token, which is new to the keeper.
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
      // The authenticator takes a renewed token at 300 s, before the keeper's renewal at 450 s.
      jest.advanceTimersByTime(300_000);
      expiresAt = Date.now() + 900_000;
      generation = 1;
      jest.advanceTimersByTime(150_000);
      await turn();
      expect(renewals).toEqual([450_000]);
      expect(warnings).toEqual([]);
      // The next renewal comes at half of what that token had left at 450 s: 375 s on.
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
    // The session's other callers took the token 200 s before the keeper attached. Half of what
    // is left when it attaches would come 100 s after the token client's own renewal moment.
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

  // A transient failure's words change at every retry (its counts and its seconds), so its warning
  // waits out the half hour whatever its words: a warner that compared them would warn at every
  // retry through a broker outage, and pi-envoy shows each warning as a notice.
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

  // A refusal no trade cures (`isFinalRefusal`) brings no token to this process: the token client
  // answers every retry with it. Its warning names the cure and says no renewal cures it, never
  // that the connection reconnects once a token is live. The retry schedule is kept, and a repeat
  // of the same text is held back for the half hour however many retries meet it.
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

  // A transient failure warned of just before does not hold the refusal's cure back for the half
  // hour: the refusal no trade cures is warned of on a cadence of its own.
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

  // One cure can bring another: the person runs the command an ended device login names, which
  // writes a new key, and this process, which still proves the key it started with, then refuses
  // the login as replaced. That second cure is warned of at once, not held back for the half hour
  // behind the command already run; a repeat of it is held back.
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

  // A renewal that lands ends the refusal: the same refusal coming back within the half hour, a
  // Dispatch sign-in turned off and on again, say, is a new one and is warned of.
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

// On the fake clock too: a refusal is read as the status reader takes it (`readerAtRest`), and
// the renewal a drop asks for runs on a timer of the keeper's set for now, which a row runs by
// moving the clock the one millisecond Bun's clock moves for it. Tokens live ten minutes, so no
// renewal falls due inside a row.
describe("keepNatsCredential with a refused live token", () => {
  beforeEach(() => {
    jest.useFakeTimers();
  });
  afterEach(() => {
    jest.useRealTimers();
  });

  test("two refusals are warned of once, drop the token here and in the token client, and trade another", async () => {
    // A token the broker revoked before it lapsed: the auth service refuses every CONNECT that
    // presents it, and nats.js redials on its backoff (`brokerRedialDelays`).
    const broker = stubBroker(600);
    const env = podEnvironment(broker.url);
    const { credential, asked, dropped } = askedOf(brokerNatsCredential(env, "ses_a"));
    await credential.ready();
    const first = (credential.authenticator("nonce-1") as { auth_token: string }).auth_token;
    const fake = fakeConnection(() => credential.authenticator("nonce-again"));
    const warnings: string[] = [];
    const stop = keepNatsCredential(fake.connection, credential, (text) => warnings.push(text));
    try {
      fake.push("error", VIOLATION);
      await readerAtRest(fake);
      expect(warnings).toEqual([
        "the NATS server refused the connection's live broker token (Authorization Violation): the auth service is away, or the token was revoked; the connection keeps redialling, and at the second refusal the token is dropped and another traded",
      ]);
      // One refusal can be the auth service's own outage: nothing is dropped, and nothing renewed.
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
      // The token client dropped it too, so the session's HTTP calls present the new token.
      const headers = await brokerCredential(env, "ses_a").headers("GET", "http://listener.test/");
      expect(headers.Authorization).toBe(`DPoP ${next}`);
      // Rate-limited: still the one warning, and it names no token.
      expect(warnings.length).toBe(1);
      for (const one of broker.state.minted) expect(warnings.join("\n")).not.toContain(one.value);

      // Refused again before the connection is back: the new token does not cure an auth service
      // that is away, and this session was dropped for this outage, so nothing more is dropped,
      // and no renewal is asked for.
      fake.push("error", VIOLATION);
      fake.push("error", VIOLATION);
      await readerAtRest(fake);
      jest.advanceTimersByTime(1);
      expect(dropped.length).toBe(1);
      expect(asked.length).toBe(1);

      // Back, and then refused twice: a new outage, warned of and cured as the first was.
      fake.push("reconnect");
<<<<<<< a91fd6e5a7acee5d22580fa28f24e6e1b84ef092
      fake.push("error", EXPIRED);
      fake.push("error", EXPIRED);
||||||| 2c843cd0ac79b744dff6d68f94af34223fb7e93f
      fake.push("error", "AUTHENTICATION_EXPIRED");
      fake.push("error", "AUTHENTICATION_EXPIRED");
=======
      fake.push("error", "AUTHORIZATION_VIOLATION");
      fake.push("error", "AUTHORIZATION_VIOLATION");
>>>>>>> 46ca9037265a3fb1cbaba03c7eb8cc18a52c332f
      await readerAtRest(fake);
      expect(dropped.length).toBe(2);
      jest.advanceTimersByTime(1);
      await turnsUntil("traded after the second outage's drop", () => broker.state.trades === 3, {
        state: () => `${broker.state.trades} trades`,
      });
      expect(warnings.length).toBe(2);
<<<<<<< a91fd6e5a7acee5d22580fa28f24e6e1b84ef092
      expect(warnings[1]).toContain("(User Authentication Expired)");
||||||| 2c843cd0ac79b744dff6d68f94af34223fb7e93f
      expect(warnings[1]).toContain("(AUTHENTICATION_EXPIRED)");
=======
      expect(warnings[1]).toContain("(AUTHORIZATION_VIOLATION)");
>>>>>>> 46ca9037265a3fb1cbaba03c7eb8cc18a52c332f
    } finally {
      stop();
    }
  });

  test("the warning repeated after a drop says no token is dropped again until the connection is back", async () => {
    // The deep review of dfa2ea1f59, m1: the repeat, 30 minutes on, still promised a drop the
    // per-session limit no longer makes.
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
      fake.push("error", VIOLATION);
      fake.push("error", VIOLATION);
      await readerAtRest(fake);
      jest.advanceTimersByTime(1);
      await turn();
      expect(drops.length).toBe(1);
      expect(warnings).toHaveLength(1);
      expect(warnings[0]).toEndWith(
        "and at the second refusal the token is dropped and another traded"
      );
      // 30 minutes on, the outage lasting, the warning is said again, of what it does now.
      jest.advanceTimersByTime(30 * 60_000);
      fake.push("error", VIOLATION);
      fake.push("error", VIOLATION);
      await readerAtRest(fake);
      expect(drops.length).toBe(1);
      expect(warnings).toHaveLength(2);
      expect(warnings[1]).toBe(
        "the NATS server refused the connection's live broker token (Authorization Violation): the auth service is away, or the token was revoked; the connection keeps redialling, and this session's token was dropped and another traded once already, so none is dropped again until the connection is back"
      );
    } finally {
      stop();
    }
  });

  test("a refusal of a lapsed token, of one the connection is moving off, of another kind, or the close at the user's expiry drops nothing", async () => {
    // A stand-in credential, so each condition is set alone.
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
      // Not a refusal of the credential: a subscribe the server denied, an `-ERR` that names no
      // refusal, a disconnect. Each condition is set once the reader has taken the statuses before
      // it.
      fake.push("error", 'Permissions Violation for Subscription to "notifications.agent.x"');
      fake.push("error", 'Permissions Violation for Subscription to "notifications.agent.x"');
      fake.push("error", "");
      fake.push("disconnect");
      await readerAtRest(fake);
      // The connection is about to present the token in hand, not the one refused.
      moving = true;
      fake.push("error", VIOLATION);
      fake.push("error", VIOLATION);
      await readerAtRest(fake);
      // A token that lapsed is the renewal's to replace.
      moving = false;
      expiresAt = Date.now() - 1;
<<<<<<< a91fd6e5a7acee5d22580fa28f24e6e1b84ef092
      fake.push("error", EXPIRED);
      fake.push("error", EXPIRED);
||||||| 2c843cd0ac79b744dff6d68f94af34223fb7e93f
      fake.push("error", "AUTHENTICATION_EXPIRED");
      fake.push("error", "AUTHENTICATION_EXPIRED");
=======
      fake.push("error", "AUTHORIZATION_VIOLATION");
      fake.push("error", "AUTHORIZATION_VIOLATION");
      await readerAtRest(fake);
      // The server closes the connection at its user's expiry, ten minutes after the auth service
      // admitted it whatever the token's life, and the reconnect is decided again: no refusal of
      // the live token in hand.
      expiresAt = Date.now() + 600_000;
      fake.push("error", "AUTHENTICATION_EXPIRED");
      fake.push("error", "AUTHENTICATION_EXPIRED");
>>>>>>> 46ca9037265a3fb1cbaba03c7eb8cc18a52c332f
      await readerAtRest(fake);
      expect(drops).toEqual([]);
      expect(warnings).toEqual([]);
      // The control: the same two refusals of a live token in hand drop it, and the renewal the
      // drop asks for runs.
<<<<<<< a91fd6e5a7acee5d22580fa28f24e6e1b84ef092
      expiresAt = Date.now() + 600_000;
      fake.push("error", VIOLATION);
      fake.push("error", VIOLATION);
||||||| 2c843cd0ac79b744dff6d68f94af34223fb7e93f
      expiresAt = Date.now() + 600_000;
      fake.push("error", "AUTHORIZATION_VIOLATION");
      fake.push("error", "AUTHORIZATION_VIOLATION");
=======
      fake.push("error", "AUTHORIZATION_VIOLATION");
      fake.push("error", "AUTHORIZATION_VIOLATION");
>>>>>>> 46ca9037265a3fb1cbaba03c7eb8cc18a52c332f
      await readerAtRest(fake);
      expect(drops.length).toBe(1);
      jest.advanceTimersByTime(1);
      expect(renewals.length).toBe(1);
    } finally {
      stop();
    }
  });

  /** A stand-in credential whose renewals the row lands by hand, each with a token that lives
   *  ten minutes; `expiresAt` is when the token in hand lapses. */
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
      fake.push("error", VIOLATION);
      fake.push("error", VIOLATION);
      await readerAtRest(fake);
      jest.advanceTimersByTime(1);
      expect(state.renewals).toBe(1);
      // Back, and refused twice again while that renewal is still in flight.
      fake.push("reconnect");
      fake.push("error", VIOLATION);
      fake.push("error", VIOLATION);
      await readerAtRest(fake);
      expect(state.drops).toBe(2);
      jest.advanceTimersByTime(1);
      expect(state.renewals).toBe(1);
      // It lands a token that lives ten minutes, so only the drop's ask renews again now, at
      // once: what the landing sets off settles within a turn, and the renewal it asks for runs
      // on the keeper's timer for now.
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
    // The token in hand lapses in 2 s, so a renewal is due at 1 s; the drop renews at once and
    // lands a token that lives ten minutes, after which nothing is due for minutes.
    const { state, credential, land } = heldRenewals(Date.now() + 2_000);
    const fake = fakeConnection(() => {});
    const stop = keepNatsCredential(fake.connection, credential, () => {});
    try {
      fake.push("error", VIOLATION);
      fake.push("error", VIOLATION);
      await readerAtRest(fake);
      jest.advanceTimersByTime(1);
      expect(state.renewals).toBe(1);
      land();
      await turn();
      // Past the renewal that was due at 1 s.
      jest.advanceTimersByTime(1_500);
      expect(state.renewals).toBe(1);
    } finally {
      land();
      stop();
    }
  });

  test("a token dropped while the broker is away is presented no more", async () => {
    // The renewal after the drop fails, so the connection holds no token: each CONNECT presents
    // nothing and trades for one, rather than present the token the server refused.
    const broker = stubBroker(600);
    const credential = brokerNatsCredential(podEnvironment(broker.url), "ses_a");
    await credential.ready();
    credential.authenticator("nonce-1");
    const fake = fakeConnection(() => {});
    const stop = keepNatsCredential(fake.connection, credential, () => {});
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

  // The review of c19c0722bf, R1: a count kept across tokens, and a drop allowed once until the
  // connection was back whatever its session, left a revoked token of a session switched to after
  // an earlier drop presented until its renewal, and let one refusal each of two tokens drop the
  // second.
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
      // Session A's token is revoked: dropped at its second refusal, with no reconnect after.
      fake.push("error", VIOLATION);
      fake.push("error", VIOLATION);
      await readerAtRest(fake);
      expect(dropped.length).toBe(1);
      jest.advanceTimersByTime(1);
      // The token, not the trade's count: the broker counts a trade before it records the token it
      // mints, and the check below reads whose token it recorded last.
      await turnsUntil(
        "the broker to record A's token traded after its drop",
        () => broker.state.minted.length === 2,
        {
          state: () =>
            `${broker.state.minted.length} tokens recorded, ${broker.state.trades} trades counted`,
        }
      );
      // The host moves to session B, whose token is revoked too, before the connection is back.
      session = "ses_b";
      await credential.renew(undefined, true);
      expect(broker.state.minted.at(-1)?.session).toBe("ses_b");
      credential.authenticator("nonce-b");
      fake.push("error", VIOLATION);
      await readerAtRest(fake);
      // B's first refusal is not B's second, whatever A's count was.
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
    const stop = keepNatsCredential(fake.connection, credential, () => {});
    try {
      fake.push("error", VIOLATION);
      await readerAtRest(fake);
      // A renewal lands another token, which the server refuses once.
      void credential.renew();
      land();
      await turn();
      fake.push("error", VIOLATION);
      await readerAtRest(fake);
      expect(state.drops).toBe(0);
      // The control: that token's own second refusal drops it.
      fake.push("error", VIOLATION);
      await readerAtRest(fake);
      expect(state.drops).toBe(1);
    } finally {
      land();
      stop();
    }
  });

  test("an auth service that refuses every token costs each session one trade for the outage", async () => {
    // The hub's auth service is away and the broker is up: every CONNECT is refused whatever its
    // token, and nats.js redials, here every 2 s, the shortest wait of its backoff
    // (`brokerRedialDelays`). 20 refusals, 40 s of it: one drop and one trade, not one every second
    // refusal.
    const broker = stubBroker(600);
    const env = podEnvironment(broker.url);
    const { credential, dropped } = askedOf(brokerNatsCredential(env, "ses_storm"));
    await credential.ready();
    credential.authenticator("nonce-1");
    const fake = fakeConnection(() => credential.authenticator("nonce-again"));
    const stop = keepNatsCredential(fake.connection, credential, () => {});
    try {
      for (let refusal = 0; refusal < 20; refusal += 1) {
        fake.push("error", VIOLATION);
        await readerAtRest(fake);
        // The renewal a drop asks for runs at once on the keeper's timer, and its trade lands.
        jest.advanceTimersByTime(1);
        await turnsUntil("a token in hand", () => credential.expiresAt().getTime() > Date.now(), {
          state: () => `${broker.state.trades} trades`,
        });
        jest.advanceTimersByTime(2_000 - 1);
      }
      expect(dropped.length).toBe(1);
      expect(broker.state.trades).toBe(2);
      // The control: back, and refused twice again, is a new outage, with its one drop. The
      // keeper notes the admission, which the session's redial handler reads too
      // (`brokerRedialDelays`).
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
});

// The review of 2fa6fbf7cf, m3: a session switch's follow inside a pass whose deadline is shorter
// than the default is bounded by that pass (`followNatsCredential`'s `boundMs`); at the default it
// is the 20 s trade and the 8 s reconnect it always was (nats-credential-deadlines.test.ts). On the
// fake clock, which the follow's bounds keep time by: once only its timers are left, a row moves
// the clock to a millisecond before the bound and then onto it, so the bound is read as the
// follow's own, however loaded the machine.
describe("followNatsCredential within a bound", () => {
  beforeEach(() => {
    jest.useFakeTimers();
  });
  afterEach(() => {
    jest.useRealTimers();
  });

  /** The follow's outcome once it ends: the error it rejects with, or "followed". */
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

  test("a new session's token that never comes fails at the trade's share of the bound", async () => {
    const broker = stubBroker(600);
    let session = "ses_from";
    const credential = brokerNatsCredential(podEnvironment(broker.url), () => session);
    await credential.ready();
    credential.authenticator("nonce-1");
    broker.state.down = true;
    session = "ses_to";
    const fake = fakeConnection(() => credential.authenticator("nonce-again"));
    // The token client says what a trade came to at the wait after it.
    let refused = false;
    const warn = spyOn(console, "warn").mockImplementation((line: unknown) => {
      if (String(line).includes("trading again")) refused = true;
    });
    try {
      // 4 s: the connection's share is half of it, so the trade waits 2 s, then names what the
      // last trade came to.
      const follow = ending(followNatsCredential(fake.connection, credential, 4_000));
      // The new session's first trade answered 503: from here only the follow's timers are left,
      // and the token client's next trade, 15 s on.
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

  test("a connection that never comes back fails at what is left of the bound", async () => {
    const broker = stubBroker(600);
    let session = "ses_from";
    const credential = brokerNatsCredential(podEnvironment(broker.url), () => session);
    await credential.ready();
    credential.authenticator("nonce-1");
    session = "ses_to";
    // The connection is asked to reconnect, and no status ever says it is back.
    const fake = fakeConnection(() => {});
    const follow = ending(followNatsCredential(fake.connection, credential, 4_000));
    // The token landed with the clock where the follow started it, so all 4 s of the bound are
    // left for the connection, which the follow asks to reconnect.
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

// The credential owns its one count, which its keeper and every dial that opens its connection
// read through `refused`, so a refusal the keeper read and one a dial read are two refusals of one
// token, and a session refused pass after pass drops one token for the outage.
describe("a broker credential's own count of refusals", () => {
  test("drops the token at its second refusal once for the session, and again only after an admission", async () => {
    const broker = stubBroker(600);
    const credential = brokerNatsCredential(podEnvironment(broker.url), "ses_count");
    await credential.ready();
    const refused = () => credential.refused(ProtocolHandler.toError(VIOLATION));
    expect(refused()).toEqual({ droppedBefore: false, dropped: false });
    expect(refused()).toEqual({ droppedBefore: false, dropped: true });
    // The trade the drop asks for lands the next token, which the hub refuses as it did the first:
    // twice, and kept.
    await credential.renew();
    expect(refused()).toEqual({ droppedBefore: true, dropped: false });
    expect(refused()).toEqual({ droppedBefore: true, dropped: false });
    expect(broker.state.minted.length).toBe(2);
    // A connection is admitted: the count starts over, and the redial handler reads the admission.
    expect(credential.admissions()).toEqual({ count: 0, dialedAt: undefined });
    credential.admitted(1_234);
    expect(credential.admissions()).toEqual({ count: 1, dialedAt: 1_234 });
    expect(refused()).toEqual({ droppedBefore: false, dropped: false });
    expect(refused()).toEqual({ droppedBefore: false, dropped: true });
  });
});
