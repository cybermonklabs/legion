// packages/envoy-client/src/__tests__/listener-relay.test.ts
//
// A session's inbound through the listener's relay socket (`../listener-relay.ts`), against a
// stand-in that serves the socket's wire and the broker's token exchange on one origin
// (`../../test/relay-socket-stand-in.ts`, with the fixtures of `../../test/relay-socket-fixtures.ts`):
// a frame the host answers `done` goes back on the frame's reply; each close code and each refused
// upgrade is opened again as the wire says, each cause counting its own run of waits, with a fresh
// trade only where the token was the cause; an upgrade never answered is dropped and tried again;
// a subject the socket does not carry, and a second subscription, close that subscription alone
// and are logged once; a flush is answered only by its own socket; and a refused trade, and a
// refusal of the session's own relay subject, are told as an inbound outage is. The socket with a
// host's registrations is `./relay-registration.test.ts`,
// and which settings choose the socket is `./envoy-settings.test.ts`.
//
// The rows that wait out a reopen or a deadline run on Bun's fake clock (`onFakeClock`), against
// a real socket: each reads the wait the close logs, and where it reads the wait itself, it reads
// it from the relay's ask for the next open's headers, made inside the timer that starts the open
// (`asksAfter`), so to the millisecond. The waits themselves, each cause and streak, are the table
// at the end (`relayReopenDelay`), which reads no clock.

import { describe, expect, jest, test } from "bun:test";
import { createHash } from "node:crypto";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { settled } from "@legion/test-fixtures/wait";
import {
  frame,
  opens,
  registerOnce,
  relaySocketFixtures,
  until,
} from "../../test/relay-socket-fixtures";
import { standInDeliverSubject } from "../../test/relay-socket-stand-in";
import { createConsumerDelivery } from "../consumer-delivery";
import { messageFor } from "../errors";
import { inboundUnavailable } from "../inbound-outage";
import { ListenerRelay, type RelayEnd, relayReopenDelay, relayRun } from "../listener-relay";
import { registerWithRelay } from "../relay-registration";

const { started, standIn, opened } = relaySocketFixtures("listener-relay");

const encoder = new TextEncoder();

/** Runs `body` on Bun's fake clock, which holds the relay's waits and deadlines and the stand-ins'
 *  timers; sockets and HTTP run in real time, on turns of the event loop. */
async function onFakeClock(body: () => Promise<void>): Promise<void> {
  jest.useFakeTimers();
  try {
    await body();
  } finally {
    jest.useRealTimers();
  }
}

/** Moves the fake clock through `wait`, the wait before the relay's next open, and reads that the
 *  relay asks for that open's headers at its end and not a millisecond before: it asks inside the
 *  timer that starts the open (`asks`, `Heard.asks`). */
function asksAfter(asks: { count: number }, wait: number): void {
  const before = asks.count;
  jest.advanceTimersByTime(wait - 1);
  expect({ wait, asks: asks.count }).toEqual({ wait, asks: before });
  jest.advanceTimersByTime(1);
  expect({ wait, asks: asks.count }).toEqual({ wait, asks: before + 1 });
}

describe("a relay socket", () => {
  test("hands the host a frame, and the host's done goes back on the frame's reply", async () => {
    const server = standIn();
    const relay = await opened(server, "ses_a");
    const delivery = createConsumerDelivery({
      sessionID: "ses_a",
      host: {
        deliver: (handed) => handed.done(),
        gap: () => undefined,
        log: () => undefined,
      },
      publish: (reply, body) => relay.publish(reply, encoder.encode(body)),
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: () => true,
    });
    const subscription = relay.subscribe(delivery.subject);
    void (async () => {
      for await (const message of subscription) delivery.receive(message);
    })();
    await relay.flush();
    const reply = server.deliver("ses_a", frame("ses_a", 7));
    if (reply === undefined) throw new Error("the stand-in holds no relay subscription of ses_a");
    await until(
      () => server.receipts.some((receipt) => receipt.reply === reply && receipt.body === "done"),
      () =>
        `frame 7 of stream-1 on notifications.agent.ses_a was never answered done on its reply; the stand-in read ${JSON.stringify(server.receipts)} and refused ${JSON.stringify(server.refusedPublishes)}`
    );
    expect(server.receipts.filter((receipt) => receipt.reply === reply).map((r) => r.body)).toEqual(
      ["received", "done"]
    );
    expect(server.refusedPublishes).toEqual([]);
    // Each `sub` and `pub` carried the wire's members and nothing more.
    expect(server.malformed).toEqual([]);
  });

  test("closed 4401 reopens at once with a fresh token, and takes its subject again", async () => {
    const server = standIn();
    const logs: string[] = [];
    const relay = await opened(server, "ses_a", { logs });
    relay.subscribe(standInDeliverSubject("ses_a"));
    await relay.flush();
    server.close(4401, "credential_expired");
    await until(
      () => opens(server).length === 2,
      () => `no reopen after a 4401 close; upgrades ${JSON.stringify(server.upgrades)}`
    );
    expect(logs.filter((line) => line.includes(" closed ("))).toEqual([
      "the listener's relay socket for ses_a closed (4401 credential_expired); it opens again in 0 ms",
    ]);
    const [before, after] = opens(server);
    expect(after?.token).not.toBe(before?.token);
    expect(server.minted.map((one) => one.session)).toEqual(["ses_a", "ses_a"]);
    await until(
      () => server.subs.length === 2,
      () => `the reopened socket took no subject again; it took ${JSON.stringify(server.subs)}`
    );
  });

  test("closed 4403 reopens with a fresh token after 1 s, then 2 s", async () => {
    const server = standIn();
    const logs: string[] = [];
    const asks = { count: 0 };
    const logged = () => logs.filter((line) => line.includes("4403"));
    await onFakeClock(async () => {
      await opened(server, "ses_a", { logs, asks });
      server.close(4403, "credential_refused");
      await turnsUntil("the 4403 close", () => logged().length === 1);
      asksAfter(asks, 1_000);
      await turnsUntil("the reopen after the 4403 close", () => opens(server).length === 2);
      server.close(4403, "credential_refused");
      await turnsUntil("the second 4403 close", () => logged().length === 2);
    });
    // The waits are the logged ones (`relayReopenDelay`), and the first was waited out.
    expect(logged()).toEqual([
      "the listener's relay socket for ses_a closed (4403 credential_refused); it opens again in 1000 ms",
      "the listener's relay socket for ses_a closed (4403 credential_refused); it opens again in 2000 ms",
    ]);
    const [first, second] = opens(server);
    expect(second?.token).not.toBe(first?.token);
  });

  test("closed 1013 reopens after 5 s, then 10 s, on the token it holds", async () => {
    useRowGuard(30_000);
    const server = standIn();
    const logs: string[] = [];
    const asks = { count: 0 };
    const logged = () => logs.filter((line) => line.includes("1013"));
    await onFakeClock(async () => {
      await opened(server, "ses_a", { logs, asks });
      server.close(1013, "broker_unavailable");
      await turnsUntil("the 1013 close", () => logged().length === 1);
      asksAfter(asks, 5_000);
      await turnsUntil("the reopen after the 1013 close", () => opens(server).length === 2);
      server.close(1013, "broker_unavailable");
      await turnsUntil("the second 1013 close", () => logged().length === 2);
    });
    expect(logged()).toEqual([
      "the listener's relay socket for ses_a closed (1013 broker_unavailable); it opens again in 5000 ms",
      "the listener's relay socket for ses_a closed (1013 broker_unavailable); it opens again in 10000 ms",
    ]);
    expect(new Set(opens(server).map((upgrade) => upgrade.token)).size).toBe(1);
  }, 30_000);

  test("4401 and 1012 reopen at once however often they come", async () => {
    // The listener sends 4401 at most once a check and 1012 once a stop, so neither runs up a
    // wait, however close together they come, and neither waits out a wait the other ran up.
    const server = standIn();
    const logs: string[] = [];
    await opened(server, "ses_a", { logs });
    const closes = [
      [4401, "credential_expired"],
      [1012, "listener_stopping"],
      [4401, "credential_expired"],
      [1012, "listener_stopping"],
    ] as const;
    for (const [index, [code, reason]] of closes.entries()) {
      server.close(code, reason);
      await until(
        () => opens(server).length === index + 2,
        () =>
          `no reopen after close ${index + 1} (${code}); upgrades ${JSON.stringify(server.upgrades)}`
      );
    }
    expect(logs.filter((line) => line.includes(" closed ("))).toEqual(
      closes.map(
        ([code, reason]) =>
          `the listener's relay socket for ses_a closed (${code} ${reason}); it opens again in 0 ms`
      )
    );
  });

  // R24 of dispatch://INFRA-3589 on this path: a session is told that it receives nothing only
  // when its socket is closed and does not open again soon. A 4401 or a 1012 close opens again at
  // once. So the host's outage report, which the socket and the registrations share, is told
  // nothing, and the registration after the reopens tells no restore, since no outage was told.
  test("a socket closed 4401 or 1012 and reopened at once tells the session no outage", async () => {
    const server = standIn();
    const told: string[] = [];
    const restored: string[] = [];
    const outage = inboundUnavailable(({ why }) => told.push(why), {
      restored: ({ why }) => restored.push(why),
    });
    const relay = await opened(server, "ses_a", { outage });
    // A running session: a registration was accepted before the closes, so the start race's hold
    // (`InboundUnavailable.noRelay`) is over, and an outage would be told at once.
    await registerOnce(outage, () => false);

    server.close(4401, "credential_expired");
    await until(
      () => opens(server).length === 2,
      () => `no reopen after the 4401 close; upgrades ${JSON.stringify(server.upgrades)}`
    );
    server.close(1012, "listener_stopping");
    await until(
      () => opens(server).length === 3,
      () => `no reopen after the 1012 close; upgrades ${JSON.stringify(server.upgrades)}`
    );
    await relay.flush();
    await registerOnce(outage, () => false);

    expect([told, restored]).toEqual([[], []]);
  });

  // R24 of dispatch://INFRA-3589 on this path. A first open that does not land within the host's
  // bound is a socket the client opens again. So the registration after it, which finds no relay
  // subject, is held: `held` hears of it at once, and the session is told nothing inside the
  // bound. A relay subject the listener refuses is the listener's answer, so the socket tells it
  // at once, inside that same hold.
  test("a first open that fails within its bound is held, and a refused relay subject is told at once", async () => {
    useRowGuard(15_000);
    let clock = 0;
    const told: string[] = [];
    const held: (string | undefined)[] = [];
    const outage = inboundUnavailable(({ why }) => told.push(why), {
      now: () => clock,
      firstOpenBoundMs: 60_000,
      held: (relayMissing) => held.push(relayMissing),
    });
    const registerWithNoRelay = (relayMissing: string) =>
      registerWithRelay({
        relay: undefined,
        relayMissing,
        ownAgentSubject: "notifications.agent.ses_a",
        followed: () => [],
        outage,
        send: () => Promise.resolve("registered"),
        answered: () => undefined,
        drop: () => undefined,
        log: () => undefined,
      }).catch(() => undefined);

    // Every upgrade is refused 429, which says nothing of the token: no socket opens in the bound,
    // which the row moves the fake clock through once the first refusal is logged.
    const unopened = standIn();
    unopened.refuseUpgrades = 429;
    const logs: string[] = [];
    let failure: string | undefined;
    await onFakeClock(async () => {
      let ended = false;
      void opened(unopened, "ses_a", { outage, logs, boundMs: 1_500 }).then(
        () => {
          ended = true;
        },
        (error: unknown) => {
          ended = true;
          failure = messageFor(error);
        }
      );
      await turnsUntil("the first upgrade refused 429", () => logs.length > 0);
      jest.advanceTimersByTime(1_500);
      await turnsUntil("the first open to end", () => ended);
    });
    if (failure === undefined) throw new Error("a socket opened though every upgrade was refused");
    await registerWithNoRelay(failure);
    clock = 59_999;
    await registerWithNoRelay(failure);
    expect([held, told]).toEqual([[failure], []]);

    // Inside that hold, the listener refuses the session's own relay subject.
    const server = standIn();
    server.refuseOwnSubject = true;
    const relay = await opened(server, "ses_a", { outage });
    relay.subscribe(standInDeliverSubject("ses_a"));
    await until(
      () => told.length > 0,
      () => "the refused relay subject was never told"
    );
    expect(told).toEqual([
      `the listener's relay socket refused the subject ${standInDeliverSubject("ses_a")} (subject_not_granted)`,
    ]);
  }, 15_000);

  test("a 1013 after a 4403 waits 5 s, not 10 s: each close counts its own run of waits", async () => {
    const server = standIn();
    const logs: string[] = [];
    const asks = { count: 0 };
    const logged = (code: string) => logs.filter((line) => line.includes(code));
    await onFakeClock(async () => {
      await opened(server, "ses_a", { logs, asks });
      server.close(4403, "credential_refused");
      await turnsUntil("the 4403 close", () => logged("4403").length === 1);
      asksAfter(asks, 1_000);
      await turnsUntil("the reopen after the 4403 close", () => opens(server).length === 2);
      server.close(1013, "broker_unavailable");
      await turnsUntil("the 1013 close", () => logged("1013").length === 1);
    });
    expect(logged("1013")).toEqual([
      "the listener's relay socket for ses_a closed (1013 broker_unavailable); it opens again in 5000 ms",
    ]);
  });

  test("1001 reopens at once, then after 1 s while it repeats", async () => {
    // A proxy's 1001 and a socket that ended with no close frame (1006) can repeat as fast as a
    // socket opens, so a repeat within a minute waits 1 s doubling to a minute.
    const server = standIn();
    const logs: string[] = [];
    const logged = () => logs.filter((line) => line.includes("1001"));
    await onFakeClock(async () => {
      await opened(server, "ses_a", { logs });
      server.close(1001, "going_away");
      await turnsUntil("the first 1001 close", () => logged().length === 1);
      // Bun's fake clock runs a 0 ms timer only once it moves, by a millisecond at least.
      jest.advanceTimersByTime(1);
      await turnsUntil("the reopen after the first 1001 close", () => opens(server).length === 2);
      server.close(1001, "going_away");
      await turnsUntil("the second 1001 close", () => logged().length === 2);
    });
    expect(logged()).toEqual([
      "the listener's relay socket for ses_a closed (1001 going_away); it opens again in 0 ms",
      "the listener's relay socket for ses_a closed (1001 going_away); it opens again in 1000 ms",
    ]);
  });

  test("closed 1008 bad_frame reopens after 1 s, then 2 s, on the token it holds, the close logged", async () => {
    // The listener answers a frame it cannot read `bad_frame` and closes 1008: this client's
    // fault, so it is told in the log and waited on as any other close is.
    const server = standIn();
    const logs: string[] = [];
    const asks = { count: 0 };
    const logged = () => logs.filter((line) => line.includes("1008"));
    await onFakeClock(async () => {
      await opened(server, "ses_a", { logs, asks });
      server.refuseFrame("ses_a");
      await turnsUntil("the 1008 close", () => logged().length === 1);
      asksAfter(asks, 1_000);
      await turnsUntil("the reopen after the 1008 close", () => opens(server).length === 2);
      server.refuseFrame("ses_a");
      await turnsUntil("the second 1008 close", () => logged().length === 2);
    });
    expect(logged()).toEqual([
      "the listener's relay socket for ses_a closed (1008 bad_frame: one of the frames sent since its last pong, none); it opens again in 1000 ms",
      "the listener's relay socket for ses_a closed (1008 bad_frame: one of the frames sent since its last pong, none); it opens again in 2000 ms",
    ]);
    expect(new Set(opens(server).map((upgrade) => upgrade.token)).size).toBe(1);
    expect(logs.filter((line) => line.includes("answered bad_frame"))).toEqual([
      "the listener's relay socket for ses_a answered bad_frame",
    ]);
  });

  test("a 1008 bad_frame close names the ops of the frames sent since the listener last answered a ping", async () => {
    // The listener's `bad_frame` names no op: the frame it could not read is one of those this
    // client sent since its last pong, which the listener had answered only after every earlier one.
    const server = standIn();
    const logs: string[] = [];
    const relay = await opened(server, "ses_a", { logs });
    // A `sub` and an `unsub` the pong below answers, so neither is named for them.
    relay.subscribe(standInDeliverSubject("ses_a")).unsubscribe();
    await relay.flush();
    // Both go out after the pong above, and no ping follows them.
    relay.subscribe(standInDeliverSubject("ses_a"));
    relay.publish("notifications.envoy.relayreply.unknown", new Uint8Array());
    server.refuseFrame("ses_a");
    await until(
      () => logs.some((line) => line.includes("1008 bad_frame")),
      () => `no 1008 close was logged; the log holds ${JSON.stringify(logs)}`
    );
    expect(logs.filter((line) => line.includes("1008 bad_frame"))).toEqual([
      "the listener's relay socket for ses_a closed (1008 bad_frame: one of the frames sent since its last pong, sub, pub); it opens again in 1000 ms",
    ]);
  });

  test("a frame carrying a 1 MiB body is handed over, and one past 2 MiB is dropped and logged once", async () => {
    // A relay frame carries one NATS message, at most 1 MiB, as base64 inside its JSON: about
    // 1.4 MiB. A frame past 2 MiB is no listener's, and is dropped unread; its message comes again
    // after the session consumer's ack wait, as any frame left unanswered does.
    const server = standIn();
    const logs: string[] = [];
    const relay = await opened(server, "ses_a", { logs });
    const subscription = relay.subscribe(standInDeliverSubject("ses_a"));
    await relay.flush();
    const iterator = subscription[Symbol.asyncIterator]();
    server.deliver("ses_a", { headers: frame("ses_a", 1).headers, data: "x".repeat(1 << 20) });
    const first = await settled("first 1 MiB relay frame", iterator.next());
    expect(first.value?.data.byteLength).toBe(1 << 20);

    for (const seq of [2, 3]) {
      server.deliver("ses_a", { headers: frame("ses_a", seq).headers, data: "y".repeat(2 << 20) });
    }
    server.deliver("ses_a", frame("ses_a", 4));
    const next = await settled("relay frame 4 after oversized frames", iterator.next());
    expect(next.value?.headers.get("Envoy-Stream-Seq")).toBe("4");
    expect(logs.filter((line) => line.includes("past"))).toEqual([
      "the listener's relay socket for ses_a sent a frame past 2 MiB, which no relay frame is; it is dropped, and its message comes again after the consumer's ack wait",
    ]);
  });

  test("after a 1013, upgrades refused 503 wait 5 s doubling on the token it holds, the status logged", async () => {
    // While the listener cannot ask the broker it refuses every upgrade 503. Bun names the status
    // in its error event (`Expected 101 status code: 503`), so the wait goes on doubling from the
    // 1013's 5 s and the token in hand is presented again: the broker's absence is no fault of it.
    useRowGuard(30_000);
    const server = standIn();
    const logs: string[] = [];
    const asks = { count: 0 };
    const refused = () => server.upgrades.filter((upgrade) => upgrade.status === 503);
    let trades = 0;
    await onFakeClock(async () => {
      await opened(server, "ses_a", { logs, asks });
      trades = server.tradesAsked;
      server.refuseUpgrades = 503;
      server.close(1013, "broker_unavailable");
      await turnsUntil("the 1013 close", () => logs.some((line) => line.includes("1013")));
      asksAfter(asks, 5_000);
      await turnsUntil(
        "the upgrade refused 503",
        () => refused().length >= 1 && logs.some((line) => line.includes("HTTP 503")),
        { state: () => `upgrades ${JSON.stringify(server.upgrades)}` }
      );
    });
    expect(server.tradesAsked - trades).toBe(0);
    expect(new Set(server.upgrades.map((upgrade) => upgrade.token)).size).toBe(1);
    expect(logs.filter((line) => line.includes("1013") || line.includes("503"))).toEqual([
      "the listener's relay socket for ses_a closed (1013 broker_unavailable); it opens again in 5000 ms",
      "the listener's relay socket for ses_a could not be opened: the listener refused the upgrade with HTTP 503; it is tried again in 10000 ms, the wait doubling to a minute while it fails",
    ]);
  }, 30_000);

  test("an upgrade refused 401 trades a fresh token; one refused 429 opens again on the token it holds", async () => {
    // 401 and 403 say the token was the cause, so the next open trades for a fresh one and the
    // waits run as after 4403; any other status says nothing against the token.
    useRowGuard(40_000);
    const server = standIn();
    const refusedWith = (status: number) =>
      server.upgrades.filter((upgrade) => upgrade.status === status);
    // What this row reads is which token each upgrade presents, not the waits between them, so
    // the fake clock moves a millisecond a turn through those waits.
    const step = {
      each: () => jest.advanceTimersByTime(1),
      state: () => `upgrades ${JSON.stringify(server.upgrades)}`,
    };
    let trades = 0;
    await onFakeClock(async () => {
      await opened(server, "ses_a");
      trades = server.tradesAsked;
      server.refuseUpgrades = 429;
      server.close(1012, "listener_stopping");
      await turnsUntil("two upgrades refused 429", () => refusedWith(429).length >= 2, step);
      server.refuseUpgrades = 401;
      await turnsUntil("two upgrades refused 401", () => refusedWith(401).length >= 2, step);
      server.refuseUpgrades = undefined;
      await turnsUntil(
        "the socket to open once upgrades are taken again",
        () => opens(server).length === 2,
        step
      );
    });
    const held = opens(server)[0]?.token;
    // Refused 429: the token it held, both times; the first 401 is still presented that token.
    expect(
      refusedWith(429).map((upgrade) => (upgrade.token === held ? "the token it held" : "another"))
    ).toEqual(["the token it held", "the token it held"]);
    const [after429, again] = refusedWith(401);
    expect(after429?.token).toBe(held);
    // Each open after a 401 trades a fresh token: the second 401's, and the open's after it.
    const fresh = [again?.token, opens(server)[1]?.token];
    expect(new Set([held, ...fresh]).size).toBe(3);
    expect(server.tradesAsked - trades).toBe(2);
  }, 40_000);

  test("an upgrade refused 403 trades a fresh token, and waits 1 s, then 2 s, as after 4403", async () => {
    useRowGuard(30_000);
    const server = standIn();
    const logs: string[] = [];
    const asks = { count: 0 };
    const stales = { count: 0 };
    const refused = () => server.upgrades.filter((upgrade) => upgrade.status === 403);
    let trades = 0;
    await onFakeClock(async () => {
      await opened(server, "ses_a", { logs, asks, stales });
      trades = server.tradesAsked;
      server.refuseUpgrades = 403;
      server.close(1012, "listener_stopping");
      await turnsUntil("the 1012 close", () => logs.some((line) => line.includes("1012")));
      // Bun's fake clock runs a 0 ms timer only once it moves, by a millisecond at least.
      jest.advanceTimersByTime(1);
      // The relay tells the credential its token was refused just before it sets the next wait.
      await turnsUntil("the first upgrade refused 403", () => stales.count === 1);
      asksAfter(asks, 1_000);
      await turnsUntil("the second upgrade refused 403", () => stales.count === 2);
      server.refuseUpgrades = undefined;
      asksAfter(asks, 2_000);
      await turnsUntil(
        "the socket to open once upgrades are taken again",
        () => opens(server).length === 2
      );
    });
    const held = opens(server)[0]?.token;
    const [first, second] = refused();
    // The 1012 says nothing against the token, so the first upgrade after it presents it.
    expect(first?.token).toBe(held);
    // Each open after a 403 trades a fresh token: the second 403's, and the open's after it.
    expect(new Set([held, second?.token, opens(server)[1]?.token]).size).toBe(3);
    expect(server.tradesAsked - trades).toBe(2);
    // The stand-in took upgrades again once it had refused two, so the open is the next attempt.
    expect({
      afterFirst: (second?.at ?? 0) - (first?.at ?? 0) >= 1_000,
      afterSecond: (opens(server)[1]?.at ?? 0) - (second?.at ?? 0) >= 2_000,
    }).toEqual({ afterFirst: true, afterSecond: true });
  }, 30_000);

  test("every open presents a proof of its own, the token it holds or a fresh one", async () => {
    // A reopen after 1012 presents the token in hand, and one after 4401 a fresh one: either way
    // its proof is new, since a proof names the one request it was signed for.
    const server = standIn();
    await opened(server, "ses_a");
    server.close(1012, "listener_stopping");
    await until(
      () => opens(server).length === 2,
      () => `no reopen after the 1012 close; upgrades ${JSON.stringify(server.upgrades)}`
    );
    server.close(4401, "credential_expired");
    await until(
      () => opens(server).length === 3,
      () => `no reopen after the 4401 close; upgrades ${JSON.stringify(server.upgrades)}`
    );
    const [first, second, third] = opens(server);
    expect([second?.token === first?.token, third?.token === first?.token]).toEqual([true, false]);
    const proofs = opens(server).map((upgrade) => upgrade.proof);
    expect(proofs.every((proof) => proof !== "")).toBe(true);
    expect(new Set(proofs).size).toBe(3);
  });

  test("an upgrade the listener never answers is dropped after 20 s, logged, and tried again", async () => {
    // A path that takes the connection and never answers the upgrade holds the socket connecting
    // with no close: unbounded, the session would receive nothing and say nothing until restarted.
    let connections = 0;
    const silent = Bun.listen({
      hostname: "127.0.0.1",
      port: 0,
      socket: {
        open: () => {
          connections += 1;
        },
        data: () => undefined,
      },
    });
    started.push(() => silent.stop(true));
    const logs: string[] = [];
    // Never traded or checked: the listener here answers nothing, so any token will do.
    const token = fixtureSecret("relay");
    const asks = { count: 0 };
    // The upgrade's deadline and the wait before the next open are timers on Bun's fake clock, and
    // the socket is real. The clock moves a millisecond a turn up to the deadline, so a deadline
    // that ran out sooner would have its close told by then, and stands while the row waits for
    // the close.
    await onFakeClock(async () => {
      const relay = new ListenerRelay({
        url: `http://127.0.0.1:${silent.port}`,
        session: "ses_a",
        credential: {
          scheme: "DPoP",
          headers: async () => {
            asks.count += 1;
            return { Authorization: `DPoP ${token}`, DPoP: "a-proof" };
          },
          secret: () => token,
        },
        outage: { refused: () => undefined },
        log: (line) => logs.push(line),
      });
      started.push(() => relay.close());
      await turnsUntil("the relay's first connection", () => connections === 1);
      for (let elapsed = 0; elapsed < 19_999; elapsed += 1) {
        jest.advanceTimersByTime(1);
        await turn();
      }
      expect({ logs, connections }).toEqual({ logs: [], connections: 1 });
      jest.advanceTimersByTime(1);
      await turnsUntil("the unanswered upgrade's end", () => logs.length > 0);
      expect(logs).toEqual([
        "the listener's relay socket for ses_a could not be opened: the upgrade was not answered within 20 s; it is tried again in 1000 ms, the wait doubling to a minute while it fails",
      ]);
      asksAfter(asks, 1_000);
      await turnsUntil("the relay's second connection", () => connections === 2);
    });
  });

  test("a subject it does not carry closes that subscription alone, logged once", async () => {
    const server = standIn();
    const logs: string[] = [];
    const relay = await opened(server, "ses_a", { logs });
    const relayed = relay.subscribe(standInDeliverSubject("ses_a"));
    const refused = [
      relay.subscribe("agentstream.ses_a.control"),
      relay.subscribe("agentstream.ses_a.control"),
    ];
    // Each refused subscription ends with an error naming the subject and code, as a nats.js
    // subscription a server refused does, so its reader is told why.
    const ended = await settled(
      "both refused agentstream.ses_a.control subscriptions to end",
      Promise.all(
        refused.map((subscription) =>
          subscription[Symbol.asyncIterator]()
            .next()
            .then(
              (next) => (next.done === true ? "ended with no error" : "yielded a frame"),
              (error: unknown) => (error instanceof Error ? error.message : String(error))
            )
        )
      )
    );
    expect(ended).toEqual([
      "the listener's relay socket refused the subject agentstream.ses_a.control (subject_not_granted)",
      "the listener's relay socket refused the subject agentstream.ses_a.control (subject_not_granted)",
    ]);
    expect(server.refusedSubs).toEqual([
      { session: "ses_a", subject: "agentstream.ses_a.control", code: "subject_not_granted" },
      { session: "ses_a", subject: "agentstream.ses_a.control", code: "subject_not_granted" },
    ]);
    expect(logs.filter((line) => line.includes("agentstream.ses_a.control"))).toEqual([
      "the listener's relay socket for ses_a refused the subject agentstream.ses_a.control (subject_not_granted); that subscription is closed",
    ]);
    // The relay subscription goes on.
    server.deliver("ses_a", frame("ses_a", 1));
    const iterator = relayed[Symbol.asyncIterator]();
    const next = await settled("first relayed frame", iterator.next());
    expect(next.done).toBe(false);
    expect(next.value?.headers?.get("Envoy-Stream-Seq")).toBe("1");
  });

  test("a second subscription the socket refuses (subscription_limit) ends alone, logged once", async () => {
    // A socket holds one subscription; the listener answers a second `subscription_limit` and keeps
    // the socket open, so the first goes on receiving.
    const server = standIn();
    const logs: string[] = [];
    const relay = await opened(server, "ses_a", { logs });
    const subject = standInDeliverSubject("ses_a");
    const first = relay.subscribe(subject);
    const second = relay.subscribe(subject);
    await relay.flush();
    const secondNow = await Promise.race([
      second[Symbol.asyncIterator]()
        .next()
        .then(
          (next) => (next.done === true ? "ended with no error" : "yielded a frame"),
          (error: unknown) => (error instanceof Error ? error.message : String(error))
        ),
      // The listener answered the second `sub` before the pong above: a second round trip is past
      // anything still to come about it.
      relay.flush().then(() => "still open a round trip after the listener refused it"),
    ]);
    expect(secondNow).toBe(
      `the listener's relay socket refused the subject ${subject} (subscription_limit)`
    );
    expect(server.refusedSubs).toEqual([{ session: "ses_a", subject, code: "subscription_limit" }]);
    expect(logs.filter((line) => line.includes("subscription_limit"))).toEqual([
      `the listener's relay socket for ses_a refused the subject ${subject} (subscription_limit); that subscription is closed`,
    ]);
    // The first still receives.
    expect(server.deliver("ses_a", frame("ses_a", 1))).toBeDefined();
    const next = await settled("first subscription frame 1", first[Symbol.asyncIterator]().next());
    expect(next.value?.headers.get("Envoy-Stream-Seq")).toBe("1");
  });

  test("a flush resolves once the listener has handled every sub sent before it", async () => {
    // The listener reads a socket's frames one at a time and handles a `sub` in full before the
    // next frame; a successful `sub` has no answer of its own. So the pong to a ping sent after
    // it is what says it is held.
    const server = standIn();
    const relay = await opened(server, "ses_a");
    const subject = standInDeliverSubject("ses_a");
    relay.subscribe(subject);
    await relay.flush();
    // Read at once, before the stand-in's event loop could run again.
    const handled = server.handled.filter((one) => one.session === "ses_a").map((one) => one.frame);
    if (!handled.includes(`sub 1 ${subject}`)) {
      throw new Error(
        `flush resolved before the listener handled sub 1 of ${subject}; it had handled ${JSON.stringify(handled)}`
      );
    }
    expect(handled).toEqual([`sub 1 ${subject}`, "ping 1"]);
    expect(server.deliver("ses_a", frame("ses_a", 1))).toBeDefined();
  });

  test("a repeated header's values reach the host in order, each name's case kept", async () => {
    const server = standIn();
    const relay = await opened(server, "ses_a");
    const subscription = relay.subscribe(standInDeliverSubject("ses_a"));
    await relay.flush();
    server.deliver(
      "ses_a",
      frame("ses_a", 3, { "X-Envoy-Trace": ["one", "two"], "x-envoy-trace": ["lower"] })
    );
    const next = await settled(
      "relay frame with repeated trace header",
      subscription[Symbol.asyncIterator]().next()
    );
    if (next.done === true) throw new Error("the relay subscription ended with no frame");
    expect(next.value.headers.values("X-Envoy-Trace")).toEqual(["one", "two"]);
    expect(next.value.headers.get("X-Envoy-Trace")).toBe("one");
    expect(next.value.headers.values("x-envoy-trace")).toEqual(["lower"]);
    expect(next.value.headers.get("Envoy-Stream-Seq")).toBe("3");
    expect(next.value.headers.values("Envoy-Gap")).toEqual([]);
  });

  test("a refused trade is told once, and the socket opens once the broker trades", async () => {
    const server = standIn();
    server.trades = "refuse";
    const told: string[] = [];
    const asks = { count: 0 };
    const answers = { count: 0 };
    const restored = { count: 0 };
    const outage = inboundUnavailable(({ why }) => told.push(why), {
      restored: () => {
        restored.count += 1;
      },
    });
    // The relay asks its credential again 1 s, 2 s, 4 s and 8 s after each failure, on timers of
    // Bun's fake clock, and asks inside the timer, so the row reads each wait to the millisecond.
    // The token client answers a refusal again with no trade until its own retry, which it draws
    // between 7.5 s and 15 s after the refusal (`RETRY_FIRST_WAIT_MS`,
    // @legion/cipher-client/token-client), on the same clock, which stands still while a trade or
    // a socket is under way: so the ask at 7 s trades nothing and the one at 15 s trades.
    await onFakeClock(async () => {
      let outcome: string | undefined;
      void opened(server, "ses_a", { asks, answers, outage, boundMs: 50_000 }).then(
        () => {
          outcome = "open";
        },
        (error: unknown) => {
          outcome = messageFor(error);
        }
      );
      // The relay takes an answer in promise jobs, which have all run by the turn after it.
      const answered = async (ask: number) => {
        await turnsUntil(`the credential's answer to ask ${ask}`, () => answers.count >= ask);
        await turn();
      };
      await answered(1);
      expect(told).toHaveLength(1);
      // Asked again after 1 s, then 2 s: still refused, and told no second time.
      asksAfter(asks, 1_000);
      await answered(2);
      asksAfter(asks, 2_000);
      await answered(3);
      expect(told).toHaveLength(1);
      expect(told[0]).toContain(
        "the secrets broker refused the projected service-account token AGENT_SECRETS_MACHINE_TOKEN_FILE names: HTTP 400 invalid_grant"
      );
      server.trades = "mint";
      const traded = server.tradesAsked;
      asksAfter(asks, 4_000);
      await answered(4);
      expect({ trades: server.tradesAsked - traded, outcome }).toEqual({
        trades: 0,
        outcome: undefined,
      });
      asksAfter(asks, 8_000);
      await turnsUntil("the socket to open once the broker trades", () => outcome !== undefined);
      expect(outcome).toBe("open");
      expect(server.tradesAsked - traded).toBe(1);
      expect(opens(server)).toHaveLength(1);
    });
    // The socket's open ends no outage; the registration the open lets the host make is accepted,
    // and that ends the outage the failed trade told, once.
    await registerOnce(outage, () => false);
    expect(restored.count).toBe(1);
  });

  test("a trade that fails for a session the relay has since followed away from tells no outage", async () => {
    // `follow` opens for the session the host moved to while the old session's trade still waits;
    // when that trade fails, its open no longer stands, and the outage report is the new
    // session's, so it is told nothing.
    const listener = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch: (request, server) =>
        server.upgrade(request, { headers: { "Sec-WebSocket-Protocol": "envoy-relay.v1" } })
          ? undefined
          : new Response("not an upgrade", { status: 400 }),
      websocket: { message: () => undefined },
    });
    started.push(() => listener.stop(true));
    let session = "ses_a";
    const oldTrade = Promise.withResolvers<Readonly<Record<string, string>>>();
    const token = fixtureSecret("relay");
    const told: string[] = [];
    const relay = new ListenerRelay({
      url: `http://127.0.0.1:${listener.port}`,
      session: () => session,
      credential: {
        scheme: "DPoP",
        headers: async (_method, _url, forSession) =>
          forSession === "ses_a"
            ? oldTrade.promise
            : { Authorization: `DPoP ${token}`, DPoP: "a-proof" },
        secret: () => token,
      },
      outage: { refused: (why) => told.push(String(why)) },
      log: () => undefined,
    });
    started.push(() => relay.close());
    session = "ses_b";
    await relay.follow(5_000);
    oldTrade.reject(new Error("the trade for ses_a failed"));
    // A round trip on ses_b's socket: anything the old trade's failure set off has run by now.
    await relay.flush();
    expect(told).toEqual([]);
  });

  test("follows the session its name reads now, with that session's own token", async () => {
    const server = standIn();
    let session = "ses_a";
    const relay = await opened(server, () => session);
    session = "ses_b";
    await relay.follow();
    expect(opens(server).map((upgrade) => upgrade.session)).toEqual(["ses_a", "ses_b"]);
    expect(server.minted.map((one) => one.session)).toEqual(["ses_a", "ses_b"]);
  });

  test("a flush pending when follow() opens another session's socket rejects, and no pong of the new socket answers it", async () => {
    // A flush is a round trip on one socket: one whose socket is dropped is never answered there,
    // and the next socket's pong says nothing of what the dropped one took.
    const server = standIn();
    let session = "ses_a";
    const relay = await opened(server, () => session);
    // Its ping goes out on ses_a's socket before the follow below drops that socket.
    const pinged = relay.flush();
    for (let turn = 0; turn < 10; turn += 1) await Promise.resolve();
    // Its socket is taken now, and its ping would go out only after the follow below.
    const waiting = relay.flush();
    const outcomes = [pinged, waiting].map((flush) =>
      flush.then(
        () => "resolved",
        (error: unknown) => `rejected: ${error instanceof Error ? error.message : String(error)}`
      )
    );
    session = "ses_b";
    await relay.follow();
    await relay.flush();
    const settled = await Promise.all(
      outcomes.map((outcome) =>
        Promise.race([outcome, relay.flush().then(() => "pending after two round trips")])
      )
    );
    expect(settled).toEqual([
      "rejected: the listener's relay socket was opened again before it answered the flush",
      "rejected: the listener's relay socket closed before the flush was sent",
    ]);
    expect(server.handled).toContainEqual({ session: "ses_a", frame: "ping 1" });
  });

  test("a reopen is a disconnect and then a reconnect on status(), from which a host begins its next epoch", async () => {
    // Both hosts register a new epoch at `reconnect`, so the listener restarts the session's relay
    // at its ack floor and nothing published while the socket was away is lost.
    const server = standIn();
    const relay = await opened(server, "ses_a");
    const statuses = relay.status()[Symbol.asyncIterator]();
    server.close(1012, "listener_stopping");
    const next = () =>
      settled(
        "the relay's next status after the 1012 close",
        statuses.next().then((read) => (read.done === true ? "ended" : read.value.type))
      );
    const seen = [await next(), await next()];
    expect(seen).toEqual(["disconnect", "reconnect"]);
  });

  test("a socket the path drops with no close frame (1006) reopens at once and takes its subject again", async () => {
    const server = standIn();
    const logs: string[] = [];
    const relay = await opened(server, "ses_a", { logs });
    relay.subscribe(standInDeliverSubject("ses_a"));
    await relay.flush();
    server.drop("ses_a");
    await until(
      () => opens(server).length === 2 && server.subs.length === 2,
      () =>
        `no reopen and no subject taken again after the drop; upgrades ${JSON.stringify(server.upgrades)}, subs ${JSON.stringify(server.subs)}`
    );
    expect(logs.filter((line) => line.includes(" closed ("))).toEqual([
      "the listener's relay socket for ses_a closed (1006); it opens again in 0 ms",
    ]);
  });

  test("a socket that answers no ping for 20 s is ended, logged, and opened again", async () => {
    // A path that froze keeps the socket open with nothing on it. The client pings every 10 s,
    // and a socket that answered neither of two is ended (1006) and opened again at once. The
    // listener here completes the upgrade and then reads nothing, so it answers no ping.
    let upgrades = 0;
    const deaf = Bun.listen({
      hostname: "127.0.0.1",
      port: 0,
      socket: {
        data: (socket, data) => {
          const text = Buffer.from(data).toString("latin1");
          const key = /Sec-WebSocket-Key: (.+)\r\n/i.exec(text)?.[1]?.trim();
          if (key === undefined) return;
          upgrades += 1;
          const accept = createHash("sha1")
            .update(`${key}258EAFA5-E914-47DA-95CA-C5AB0DC85B11`)
            .digest("base64");
          socket.write(
            `HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: ${accept}\r\nSec-WebSocket-Protocol: envoy-relay.v1\r\n\r\n`
          );
        },
      },
    });
    started.push(() => deaf.stop(true));
    const logs: string[] = [];
    // Never traded or checked: this listener reads nothing, so any token will do.
    const token = fixtureSecret("relay");
    // The pings and the check that ends the socket are timers on Bun's fake clock, and the socket
    // is real: the clock moves only once the socket is open, so the check runs at the times the
    // client set (two unanswered pings, at 10 s and 20 s, end it at 30 s) however long the socket
    // took to open, and it logs as it ends the socket, so each step reads the log at once.
    await onFakeClock(async () => {
      const relay = new ListenerRelay({
        url: `http://127.0.0.1:${deaf.port}`,
        session: "ses_a",
        credential: {
          scheme: "DPoP",
          headers: async () => ({ Authorization: `DPoP ${token}`, DPoP: "a-proof" }),
          secret: () => token,
        },
        outage: { refused: () => undefined },
        log: (line) => logs.push(line),
      });
      started.push(() => relay.close());
      let open = false;
      void relay.opened().then(() => {
        open = true;
      });
      await turnsUntil("the deaf socket to open", () => open, {
        state: () => `upgrades ${upgrades}, log ${JSON.stringify(logs)}`,
      });
      jest.advanceTimersByTime(29_999);
      expect(logs).toEqual([]);
      jest.advanceTimersByTime(1);
      expect(logs).toEqual([
        "the listener's relay socket for ses_a: the socket answered no ping for 20 s",
      ]);
      await turnsUntil("the ended socket's close", () => logs.length >= 2, {
        state: () => `log ${JSON.stringify(logs)}`,
      });
      expect(logs.slice(1)).toEqual([
        "the listener's relay socket for ses_a closed (1006); it opens again in 0 ms",
      ]);
      // Bun's fake clock runs a 0 ms timer only once it moves, by a millisecond at least.
      jest.advanceTimersByTime(1);
      await turnsUntil("the socket opened again", () => upgrades === 2, {
        state: () => `upgrades ${upgrades}, log ${JSON.stringify(logs)}`,
      });
    });
  });

  test("a frame that is no JSON, and a msg whose headers are no map of lists, are dropped and logged once; later frames go on", async () => {
    const server = standIn();
    const logs: string[] = [];
    const relay = await opened(server, "ses_a", { logs });
    const subscription = relay.subscribe(standInDeliverSubject("ses_a"));
    await relay.flush();
    const sid = Number(
      /^sub (\d+) /.exec(
        server.handled.find((one) => one.frame.startsWith("sub "))?.frame ?? ""
      )?.[1]
    );
    const malformed = JSON.stringify({
      op: "msg",
      sid,
      subject: standInDeliverSubject("ses_a"),
      reply: "notifications.envoy.relayreply.x",
      headers: { "Envoy-Subject": "notifications.agent.ses_a" },
      data: Buffer.from("{}").toString("base64"),
    });
    for (const text of ["no json", "no json", malformed, malformed]) server.sendRaw("ses_a", text);
    server.deliver("ses_a", frame("ses_a", 9));
    const next = await settled(
      "relay frame 9 after non-JSON frame",
      subscription[Symbol.asyncIterator]().next()
    );
    expect(next.value?.headers.get("Envoy-Stream-Seq")).toBe("9");
    expect(logs).toEqual([
      "the listener's relay socket for ses_a sent a frame that is no JSON",
      "the listener's relay socket for ses_a sent a msg whose headers are not a map of names to lists of strings; it is dropped",
    ]);
  });

  test("an err code the wire does not name is logged once in all, cut short, and a named one once", async () => {
    // The code is the listener's text: a listener sending code after code, or one code of any
    // length, grows the log by one line of bounded length.
    const server = standIn();
    const logs: string[] = [];
    await opened(server, "ses_a", { logs });
    const long = `x${"y".repeat(10_000)}`;
    for (const code of [long, "another_unknown", "publish_not_granted", "publish_not_granted"]) {
      server.sendRaw("ses_a", JSON.stringify({ op: "err", code }));
    }
    // A round trip after them: the listener's frames reach the client in order.
    server.sendRaw("ses_a", JSON.stringify({ op: "err", code: "bad_frame" }));
    await until(
      () => logs.some((line) => line.includes("answered bad_frame")),
      () => `the last err was never logged; the log holds ${JSON.stringify(logs)}`
    );
    expect(logs).toEqual([
      `the listener's relay socket for ses_a answered ${long.slice(0, 64)}…, a code this client does not know; later unknown codes are not logged`,
      "the listener's relay socket for ses_a answered publish_not_granted",
      "the listener's relay socket for ses_a answered bad_frame",
    ]);
  });

  test("drain unsubscribes every subscription, waits for the listener to take that, and closes", async () => {
    const server = standIn();
    const relay = await opened(server, "ses_a");
    const subject = standInDeliverSubject("ses_a");
    const subscription = relay.subscribe(subject);
    const statuses = relay.status()[Symbol.asyncIterator]();
    await relay.flush();
    await relay.drain();
    expect(relay.isClosed()).toBe(true);
    expect(server.handled.filter((one) => one.frame.startsWith("unsub "))).toHaveLength(1);
    expect((await subscription[Symbol.asyncIterator]().next()).done).toBe(true);
    expect((await statuses.next()).done).toBe(true);
  });
});

// The wait before each open again (`relayReopenDelay`), by how the last open ended and how many
// of its run (`relayRun`) came before it with no socket open a minute between: no clock read.
describe("how long a relay socket waits before it opens again", () => {
  const cases: readonly (readonly [string, RelayEnd, readonly number[]])[] = [
    ["closed 4401", { closed: 4401 }, [0, 0, 0]],
    ["closed 1012", { closed: 1012 }, [0, 0, 0]],
    ["closed 4403", { closed: 4403 }, [1_000, 2_000, 4_000]],
    ["closed 1013", { closed: 1013 }, [5_000, 10_000, 20_000]],
    ["closed 1001", { closed: 1001 }, [0, 1_000, 2_000]],
    ["closed 1006", { closed: 1006 }, [0, 1_000, 2_000]],
    ["closed 1008", { closed: 1008 }, [1_000, 2_000, 4_000]],
    ["refused 401", { refused: 401, after: undefined }, [1_000, 2_000, 4_000]],
    ["refused 403", { refused: 403, after: 4401 }, [1_000, 2_000, 4_000]],
    ["refused 503 after a 1013", { refused: 503, after: 1013 }, [5_000, 10_000, 20_000]],
    ["refused 503 after a 1012", { refused: 503, after: 1012 }, [1_000, 2_000, 4_000]],
    ["refused 429", { refused: 429, after: undefined }, [1_000, 2_000, 4_000]],
    ["never answered", { refused: undefined, after: 1012 }, [1_000, 2_000, 4_000]],
  ];

  test("each cause waits as its run says, doubling with each end of that run", () => {
    expect(
      cases.map(([name, end]) => [name, [0, 1, 2].map((streak) => relayReopenDelay(end, streak))])
    ).toEqual(cases.map(([name, , waits]) => [name, [...waits]]));
  });

  test("no wait passes a minute", () => {
    expect(cases.map(([name, end]) => [name, relayReopenDelay(end, 20)])).toEqual(
      cases.map(([name, , waits]) => [name, waits[2] === 0 ? 0 : 60_000])
    );
  });

  test("the token's causes share one run, the broker's another, and each other close its own", () => {
    expect(cases.map(([name, end]) => [name, relayRun(end)])).toEqual([
      ["closed 4401", "closed 4401"],
      ["closed 1012", "closed 1012"],
      ["closed 4403", "token"],
      ["closed 1013", "broker"],
      ["closed 1001", "closed 1001"],
      ["closed 1006", "closed 1006"],
      ["closed 1008", "closed 1008"],
      ["refused 401", "token"],
      ["refused 403", "token"],
      ["refused 503 after a 1013", "broker"],
      ["refused 503 after a 1012", "unopened"],
      ["refused 429", "unopened"],
      ["never answered", "unopened"],
    ]);
  });
});
