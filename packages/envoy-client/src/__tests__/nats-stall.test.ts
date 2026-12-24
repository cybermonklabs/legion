import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, jest, test } from "bun:test";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import { settled } from "@legion/test-fixtures/wait";
import { connect, Events, StringCodec } from "nats";
import {
  type EnvoyStack,
  envoyStackEnabled,
  releaseAll,
  startStoppableEnvoyStack,
  throwIfExited,
  throwIfRowEnded,
  useEnvoyStackDirectory,
} from "../../test/envoy-stack";
import { startStallProxy } from "../../test/stall-proxy";
import { RECOVERY_BOUND_MS } from "../../test/stall-scenario";
import { natsConnectionOptions } from "../nats-connection";

const codec = StringCodec();

const stackDirectory = useEnvoyStackDirectory();

describe.skipIf(!envoyStackEnabled)("a NATS connection whose path freezes", () => {
  let stack: EnvoyStack | undefined;
  let stopStack: (() => Promise<void>) | undefined;

  beforeAll(async () => {
    const start = startStoppableEnvoyStack({ work: stackDirectory });
    stopStack = start.stop;
    stack = await settled("the Envoy stack's start", start.started);
  });
  afterAll(async () => {
    if (stopStack !== undefined) await settled("the Envoy stack's stop", stopStack());
  });

  let rowEnd = new AbortController();
  const closes: (() => Promise<void>)[] = [];
  const closedWithRow = <T extends { close(): Promise<void> }>(opening: Promise<T>): Promise<T> => {
    closes.push(async () => {
      await (await opening.catch(() => undefined))?.close();
    });
    return opening;
  };
  beforeEach(() => {
    rowEnd = new AbortController();
  });
  afterEach(async () => {
    rowEnd.abort(new Error("the row ended"));
    jest.useRealTimers();
    await settled("the row's closes", releaseAll(closes, "the row's closes"));
  });

  for (const { row, slug, stalledRedials, unackedBytes } of [
    {
      row: "A: with natsConnectionOptions it reconnects and receives again within 60 s of the freeze",
      slug: "a",
      stalledRedials: 0,
      unackedBytes: 0,
    },
    {
      row: "B: with natsConnectionOptions it reconnects and receives again within 60 s of the freeze when its first redial also hangs, and closes the hung redial's socket once it gives up on it",
      slug: "b",
      stalledRedials: 1,
      unackedBytes: 0,
    },
    {
      row: "C: with natsConnectionOptions it reconnects and receives again within 60 s of the freeze when it wrote data the frozen path never acknowledged",
      slug: "c",
      stalledRedials: 0,
      unackedBytes: 32 * 1024 * 1024,
    },
  ]) {
    // If this test fails because it is brittle, delete it.
    test(row, async () => {
      const envoy = stack;
      if (envoy === undefined) throw new Error("the Envoy stack did not start");
      const { signal: ended } = rowEnd;
      const proxy = await closedWithRow(startStallProxy(envoy.natsHostPort));
      const publisher = await closedWithRow(
        connect({ servers: [envoy.natsUrl], name: `nats-stall-pub-${slug}` })
      );
      jest.useFakeTimers();
      const client = await closedWithRow(
        connect(
          natsConnectionOptions({
            servers: [proxy.url],
            name: `nats-stall-${slug}`,
            credential: { kind: "none" },
          })
        )
      );
      const subject = `nats-stall.${slug}.${crypto.randomUUID()}`;
      let arrivedBefore = false;
      let arrivedAt: number | undefined;
      client.subscribe(subject, {
        callback: (error, message) => {
          if (error !== null) return;
          const body = codec.decode(message.data);
          if (body === "before") arrivedBefore = true;
          if (body === "after") arrivedAt = Date.now();
        },
      });
      await client.flush();
      publisher.publish(subject, codec.encode("before"));
      await publisher.flush();
      await turnsUntil("the message published before the freeze", () => arrivedBefore);

      let reconnectedAt: number | undefined;
      void (async () => {
        for await (const status of client.status()) {
          if (status.type === Events.Reconnect) reconnectedAt ??= Date.now();
        }
      })();
      proxy.stallNext(stalledRedials);
      const beforeFreeze = proxy.connections.length;
      const frozenAt = proxy.freeze();
      const chunk = new Uint8Array(64 * 1024);
      for (let sent = 0; sent < unackedBytes; sent += chunk.length) {
        client.publish(`${subject}.unacked`, chunk);
      }
      const waitFor = (what: string, observed: () => boolean) =>
        turnsUntil(what, () => {
          throwIfRowEnded(ended, `waiting for ${what}`);
          throwIfExited(envoy, `waiting for ${what}`);
          return observed();
        });

      for (let ping = 0; ping < 3; ping++) {
        jest.advanceTimersByTime(10_000);
        await turn();
      }
      await waitFor(
        "the first redial to be accepted",
        () => proxy.connections.length > beforeFreeze
      );

      if (stalledRedials > 0) {
        const hung = proxy.connections[beforeFreeze];
        if (hung === undefined) throw new Error("the proxy observed no hung redial");
        expect(hung.subscribedAt).toBeUndefined();
        jest.advanceTimersByTime(9_999);
        await turn();
        expect(hung.closedAt).toBeUndefined();
        jest.advanceTimersByTime(1);
        await waitFor("the abandoned redial's socket to close", () => hung.closedAt !== undefined);
        await turn();
        jest.advanceTimersByTime(3_000);
      }

      await waitFor("the session's reconnect notification", () => reconnectedAt !== undefined);
      await client.flush();
      publisher.publish(subject, codec.encode("after"));
      await publisher.flush();
      await waitFor("the message after reconnection", () => arrivedAt !== undefined);
      expect((reconnectedAt ?? Number.POSITIVE_INFINITY) - frozenAt).toBeLessThan(
        RECOVERY_BOUND_MS
      );
      expect((arrivedAt ?? Number.POSITIVE_INFINITY) - frozenAt).toBeLessThan(RECOVERY_BOUND_MS);
      const redials = proxy.connections.slice(beforeFreeze);
      expect(redials.length).toBeGreaterThan(stalledRedials);
      expect(redials[stalledRedials]?.subscribedAt).toBeDefined();
    });
  }
});
