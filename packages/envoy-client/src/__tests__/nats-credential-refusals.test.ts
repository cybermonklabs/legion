import { afterEach, beforeEach, describe, expect, jest, test } from "bun:test";
import { type DpopKey, newDpopKey } from "@legion/cipher-client/dpop";
import { BrokerTokenClient } from "@legion/cipher-client/token-client";
import { SUBJECT_TOKEN_TYPE_KUBERNETES } from "@legion/cipher-client/wire";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { ProtocolHandler } from "@nats-io/nats-core/internal";
import { brokerCredential } from "../broker-credential";
import { brokerRedialDelays } from "../nats-connection";
import { brokerNatsCredential, followNatsCredential, keepNatsCredential } from "../nats-credential";
import { natsBrokerStandIns } from "./broker-stand-ins";
import {
  askedOf,
  EXPIRED,
  ending,
  fakeConnection,
  readerAtRest,
  standIn,
  tokenFunctionsOf,
  VIOLATION,
} from "./nats-keeper-stand-ins";

const { podEnvironment, stubBroker } = natsBrokerStandIns("nats-credential-refusals");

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
      expect(logged).toEqual([
        "the NATS server refused the connection's live broker token (Authorization Violation): the auth service is away, or the token was revoked; the connection keeps redialling, and at the second refusal the token is dropped and another traded",
      ]);
      expect(warnings).toEqual([]);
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
      expect(headers["Authorization"]).toBe(`DPoP ${next}`);
      expect(warnings).toEqual([]);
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
      expect(warnings).toEqual([]);
      expect(logged.at(-1)).toContain("(Authorization Violation)");
    } finally {
      stop();
    }
  });

  test("two refusals during a hold discard nothing: the token in hand is presented at each dial until another lands, and the hold's trades come at most once per retry wait", async () => {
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
    const second = async (): Promise<void> => {
      await turnsUntil("no trade on the wire", () => wire.open === 0);
      jest.advanceTimersByTime(1_000);
      for (let turns = 0; turns < 5; turns += 1) await turn();
    };
    let stop = () => {};
    try {
      const broker = stubBroker(600);
      const env = podEnvironment(broker.url);
      const { credential, dropped } = askedOf(brokerNatsCredential(env, "ses_held"));
      const fake = fakeConnection(() => credential.authenticator("nonce-again"));
      const state = () => `${broker.state.trades} trades, ${broker.state.minted.length} minted`;
      await credential.ready();
      const presented = (nonce: string) =>
        (credential.authenticator(nonce) as { auth_token: string } | undefined)?.auth_token;
      const first = presented("nonce-1");
      expect(first).toBeDefined();
      stop = keepNatsCredential(fake.connection, credential, () => {});
      broker.state.held = true;
      fake.push("error", VIOLATION);
      fake.push("error", VIOLATION);
      await readerAtRest(fake);
      expect(dropped.length).toBe(1);
      jest.advanceTimersByTime(1);
      await turnsUntil(
        "the trade that the second refusal asks for",
        () => broker.state.trades === 2,
        { state }
      );
      await credential.ready();
      expect(
        presented("nonce-2"),
        "the second refusal during a hold discarded the live token: the next dial presents nothing"
      ).toBe(first);
      const headers = await brokerCredential(env, "ses_held").headers(
        "GET",
        "http://listener.test/"
      );
      expect(headers["Authorization"]).toBe(`DPoP ${first}`);

      for (let at = 0; at < 180; at += 1) {
        await second();
        expect(presented(`nonce-held-${at}`), `the dial ${at + 1} s into the hold`).toBe(first);
      }
      const held = broker.state.trades - 2;
      const told = `${held} trades in three minutes of hold: the retry wait, 15 s doubling to 60 s with no jitter that brings a trade sooner, allows at most 4, at 15, 45, 105 and 165 s`;
      expect(held, told).toBeLessThanOrEqual(4);
      expect(
        held,
        `the hold stopped the trades that see its release. ${told}`
      ).toBeGreaterThanOrEqual(3);
      expect(broker.state.minted.length).toBe(1);

      broker.state.held = false;
      expect(presented("nonce-released"), "the dial after the release").toBe(first);
      await turnsUntil(
        "the token traded after the release, and a reconnect with it",
        () => broker.state.minted.length >= 2 && fake.reconnects.length > 0,
        {
          state,
          each: () => {
            if (wire.open === 0) jest.advanceTimersByTime(1_000);
          },
        }
      );
      const after = presented("nonce-after");
      expect(after).not.toBe(first);
      expect(broker.state.minted.slice(1).map((one) => one.value)).toContain(after ?? "");
    } finally {
      stop();
      globalThis.fetch = realFetch;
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
      jest.advanceTimersByTime(1);
      await turn();
      expect(drops.length).toBe(1);
      expect(warnings).toEqual([]);
      expect(logged).toHaveLength(2);
      expect(logged[0]).toEndWith(
        "and at the second refusal the token is dropped and another traded"
      );
      jest.advanceTimersByTime(30 * 60_000);
      fake.push("error", VIOLATION);
      fake.push("error", VIOLATION);
      await readerAtRest(fake);
      expect(drops.length).toBe(1);
      expect(warnings).toEqual([]);
      expect(logged).toHaveLength(4);
      expect(logged[2]).toBe(
        "the NATS server refused the connection's live broker token (Authorization Violation): the auth service is away, or the token was revoked; the connection keeps redialling, and this session's token was dropped and another traded once already, so none is dropped again until the connection is back"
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
    const stop = keepNatsCredential(fake.connection, credential, () => {});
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
    const stop = keepNatsCredential(fake.connection, credential, () => {});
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

  test("a token dropped while the broker is away is presented until another lands", async () => {
    const broker = stubBroker(600);
    const credential = brokerNatsCredential(podEnvironment(broker.url), "ses_a");
    await credential.ready();
    const first = broker.state.minted[0]?.value;
    expect(first).toBeDefined();
    expect(credential.authenticator("nonce-1")).toMatchObject({ auth_token: first });
    const expiresAt = credential.expiresAt().getTime();
    const fake = fakeConnection(() => {});
    const stop = keepNatsCredential(fake.connection, credential, () => {});
    try {
      broker.state.down = true;
      fake.push("error", VIOLATION);
      fake.push("error", VIOLATION);
      await readerAtRest(fake);
      jest.advanceTimersByTime(1);
      await turnsUntil("traded after the drop", () => broker.state.trades > 1);
      expect(credential.authenticator("nonce-2")).toMatchObject({ auth_token: first });
      expect(credential.expiresAt().getTime()).toBe(expiresAt);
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
    const stop = keepNatsCredential(fake.connection, credential, () => {});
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
    const stop = keepNatsCredential(fake.connection, credential, () => {});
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

  test("one that lands while the keeper waits for its flush leaves the running connection alone", async () => {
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
    const stop = keepNatsCredential(fake.connection, credential, () => {});
    try {
      jest.advanceTimersByTime(1_000);
      await turnsUntil("the renewal's flush asked for", () => flushing);
      broker.state.pathProblem = "try_again";
      jest.advanceTimersByTime(1_000);
      await credential.renew();
      expect(credential.refusedNow()).toBe(true);
      answer.resolve();
      await turn();
      expect(fake.reconnects).toEqual([]);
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
    const logged: string[] = [];
    const stop = keepNatsCredential(
      fake.connection,
      credential,
      (text) => warnings.push(text),
      (text) => logged.push(text)
    );
    try {
      for (let refusal = 0; refusal < 4; refusal += 1) {
        fake.push("error", VIOLATION);
        await readerAtRest(fake);
        jest.advanceTimersByTime(7_000);
        await turn();
      }
      expect(dropped).toEqual([]);
      expect(broker.state.trades).toBe(1);
      expect(warnings).toEqual([]);
      expect(logged[0]).toBe(
        "the NATS server refused the connection's broker token (Authorization Violation): the auth service cannot tell the session's mail path now; the connection keeps redialling, and another token is traded every 30 s until it can"
      );
      broker.state.pathProblem = "";
      jest.advanceTimersByTime(2_000);
      await turnsUntil("reconnected with the token traded at the half minute", () => {
        return fake.reconnects.length > 0;
      });
      expect(broker.state.trades).toBe(2);
      fake.push("reconnect");
      await readerAtRest(fake);
      expect(logged.filter((text) => text.includes("mail path"))).toHaveLength(4);
      expect(
        logged.filter((text) => text.includes("recovered after 4 server refusals"))
      ).toHaveLength(1);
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
      fake.push("error", VIOLATION);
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

  const TRADES_FAIL_FROM_S = 20;
  const FIRST_FAILED_TRADE_S = 30;

  async function secondsUntilPresented(key: DpopKey, tradesBackS: number, pathBackS: number) {
    const broker = { down: false, pathProblem: "try_again" };
    const minted: { readonly value: string; readonly good: boolean }[] = [];
    let begun = 0;
    let failed = 0;
    const client = new BrokerTokenClient({
      brokerUrl: "http://broker.test",
      key,
      session: "ses_late",
      subject: {
        describe: () => "a scripted identity",
        read: async () => {
          begun += 1;
          return { token: "projected.token", tokenType: SUBJECT_TOKEN_TYPE_KUBERNETES };
        },
      },
      fetch: Object.assign(
        async () => {
          if (broker.down) return new Response("the broker is away", { status: 503 });
          const { pathProblem } = broker;
          const value = fixtureSecret("access");
          minted.push({ value, good: pathProblem === "" });
          return Response.json({
            access_token: value,
            issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
            token_type: "DPoP",
            expires_in: 900,
            ...(pathProblem === "" ? {} : { envoy_path_problem: pathProblem }),
          });
        },
        { preconnect: () => {} }
      ),
      log: () => {
        failed += 1;
      },
    });
    const noTradeInFlight = () =>
      begun === failed + minted.length && client.inHand()?.accessToken === minted.at(-1)?.value;
    const credential = brokerNatsCredential(
      {},
      "ses_late",
      undefined,
      undefined,
      tokenFunctionsOf(client, "ses_late")
    );
    await credential.ready();
    const redialWait = brokerRedialDelays(credential, () => 1);
    const fake = fakeConnection(() => {});
    const stop = keepNatsCredential(fake.connection, credential, () => {});
    let dialedAt = Date.now();
    try {
      for (let second = 0; second < pathBackS + 200; second += 1) {
        if (second === TRADES_FAIL_FROM_S) broker.down = true;
        if (second === tradesBackS) broker.down = false;
        if (second === pathBackS) broker.pathProblem = "";
        jest.advanceTimersByTime(1_000);
        await turn();
        await turnsUntil("no trade in flight", noTradeInFlight);
        await turn();
        if (dialedAt + redialWait() > Date.now()) continue;
        dialedAt = Date.now();
        const { auth_token } = credential.authenticator(`nonce-${second}`) as {
          auth_token: string;
        };
        if (minted.some((one) => one.good && one.value === auth_token)) {
          return second + 1 - pathBackS;
        }
        fake.push("error", VIOLATION);
        await readerAtRest(fake);
      }
      return Number.POSITIVE_INFINITY;
    } finally {
      stop();
      client.close();
    }
  }

  for (const [pathLaterS, when] of [
    [0, "at once with the trades"],
    [15, "15 s after the trades"],
    [45, "45 s after the trades"],
  ] as const) {
    test(`a good token that follows failed trades is presented within a minute of the recovery, the path readable ${when}`, async () => {
      const key = await newDpopKey();
      const late: string[] = [];
      for (let backS = FIRST_FAILED_TRADE_S + 1; backS < 240; backS += 7) {
        const took = await secondsUntilPresented(key, backS, backS + pathLaterS);
        if (took > 60) late.push(`all back at ${backS + pathLaterS} s, presented ${took} s later`);
      }
      expect(late).toEqual([]);
    });
  }
});

test("a refusal of a CONNECT that presented no token counts for none, also where one has landed since", async () => {
  const broker = stubBroker(600);
  const credential = brokerNatsCredential(podEnvironment(broker.url), "ses_a");
  const refused = () => credential.refused(ProtocolHandler.toError(VIOLATION));
  await credential.ready();
  expect(refused()).toBeUndefined();
  credential.authenticator("nonce-1");
  expect(refused()).toMatchObject({ dropped: false });
  expect(refused()).toMatchObject({ dropped: true });
});

describe("a broker token of another list of projects", () => {
  beforeEach(() => {
    jest.useFakeTimers();
  });
  afterEach(() => {
    jest.useRealTimers();
  });

  const LIST_HELD = expect.stringContaining("projects, access");

  async function keptConnection() {
    const broker = stubBroker(600);
    const env = podEnvironment(broker.url);
    const { credential, dropped } = askedOf(brokerNatsCredential(env, "ses_a"));
    await credential.ready();
    credential.authenticator("nonce-1");
    credential.admitted();
    const fake = fakeConnection(() => credential.authenticator("nonce-again"));
    const warnings: string[] = [];
    const logged: string[] = [];
    const stop = keepNatsCredential(
      fake.connection,
      credential,
      (text) => warnings.push(text),
      (text) => logged.push(text)
    );
    const redialRefused = async () => {
      credential.authenticator("nonce-redial");
      fake.push("error", VIOLATION);
      await readerAtRest(fake);
    };
    const tokenInHand = async () => {
      jest.advanceTimersByTime(1);
      await turnsUntil("a token in hand", () => credential.expiresAt().getTime() > Date.now());
    };
    broker.state.pathProblem = "another_list";
    broker.state.listDiffers = "projects access";
    return {
      broker,
      env,
      credential,
      dropped,
      fake,
      warnings,
      logged,
      stop,
      redialRefused,
      tokenInHand,
    };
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
      expect(headers["Authorization"]).toBe(`DPoP ${broker.state.minted[1]?.value}`);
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

  test("a login while the hub refuses it presents the token that the token client renewed since for another caller", async () => {
    const broker = stubBroker(600);
    Object.assign(broker.state, { pathProblem: "another_list", listDiffers: "projects access" });
    const env = podEnvironment(broker.url);
    const credential = brokerNatsCredential(env, "ses_a");
    await credential.ready();
    expect(credential.authenticator("nonce-1")).toMatchObject({
      auth_token: broker.state.minted[0]?.value,
    });
    Object.assign(broker.state, { pathProblem: "", listDiffers: "" });
    jest.advanceTimersByTime(300_000);
    await brokerCredential(env, "ses_a").headers("GET", "http://dispatch.test/");
    expect(broker.state.minted).toHaveLength(2);
    expect(credential.listDiffers()).toBe("projects access");
    expect(credential.authenticator("nonce-2")).toMatchObject({
      auth_token: broker.state.minted[1]?.value,
    });
    expect(credential.listDiffers()).toBeUndefined();
  });

  test("a connection that ended by itself redials with it, trades one more at the second refusal alone, and is admitted with that one", async () => {
    const kept = await renewedOntoAnotherList();
    const {
      broker,
      credential,
      dropped,
      fake,
      warnings,
      logged,
      stop,
      redialRefused,
      tokenInHand,
    } = kept;
    try {
      fake.push("disconnect");
      await redialRefused();
      expect(dropped).toEqual([]);
      expect(warnings).toEqual([]);
      expect(logged).toContainEqual(LIST_HELD);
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
      expect(warnings).toEqual([]);
      expect(logged).toContainEqual(LIST_HELD);
      expect(credential.authenticator("nonce-free")).toMatchObject({
        auth_token: broker.state.minted[2]?.value,
      });
      fake.push("reconnect");
      await readerAtRest(fake);
      expect(credential.listDiffers()).toBeUndefined();
      await redialRefused();
      expect(warnings).toEqual([]);
      expect(logged).toContainEqual(
        expect.stringContaining("the auth service is away, or the token was revoked")
      );
      jest.advanceTimersByTime(240_000);
      await turnsUntil("the next token in hand", () => credential.tokenGeneration() === 4);
      await redialRefused();
      expect(warnings).toEqual([]);
      expect(logged.at(-1)).toEqual(LIST_HELD);
    } finally {
      stop();
    }
  });

  test("the log names each part that differs at each refusal, including changes", async () => {
    const kept = await keptConnection();
    const { broker, credential, warnings, logged, stop, redialRefused, tokenInHand } = kept;
    try {
      await redialRefused();
      await redialRefused();
      await tokenInHand();
      await redialRefused();
      expect(logged).toContainEqual(
        expect.stringContaining("the auth service is away, or the token was revoked")
      );
      expect(warnings).toEqual([]);
      expect(logged).toContainEqual(LIST_HELD);
      broker.state.listDiffers = "identity";
      jest.advanceTimersByTime(300_000);
      await turnsUntil("the renewed token in hand", () => credential.tokenGeneration() === 3);
      await redialRefused();
      await redialRefused();
      broker.state.listDiffers = "words\nof a newer broker";
      jest.advanceTimersByTime(300_000);
      await turnsUntil("the token after it in hand", () => credential.tokenGeneration() === 4);
      await redialRefused();
      await redialRefused();
      expect(warnings).toEqual([]);
      expect(logged.filter((line) => line.includes("which differs in: identity;"))).toHaveLength(2);
      expect(
        logged.filter((line) =>
          line.includes("holds another list of projects; the connection keeps redialling")
        )
      ).toHaveLength(2);
    } finally {
      stop();
    }
  });
});

describe("a broker credential's own count of refusals", () => {
  test("drops the token at its second refusal once for the session, and again only after an admission", async () => {
    const broker = stubBroker(600);
    const credential = brokerNatsCredential(podEnvironment(broker.url), "ses_count");
    await credential.ready();
    const refused = () => credential.refused(ProtocolHandler.toError(VIOLATION));
    credential.authenticator("nonce-1");
    expect(refused()).toEqual({ droppedBefore: false, dropped: false });
    expect(refused()).toEqual({ droppedBefore: false, dropped: true });
    await credential.renew();
    credential.authenticator("nonce-2");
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
