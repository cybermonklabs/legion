import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, test } from "bun:test";
import { settled, until } from "@legion/test-fixtures/wait";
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

const seconds = (ms: number): string => `${(ms / 1000).toFixed(1)} s`;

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
    test(row, async () => {
      const envoy = stack;
      if (envoy === undefined) throw new Error("the Envoy stack did not start");
      const { signal: ended } = rowEnd;
      const proxy = await closedWithRow(startStallProxy(envoy.natsHostPort));
      const publisher = await closedWithRow(
        connect({ servers: [envoy.natsUrl], name: `nats-stall-pub-${slug}` })
      );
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
      const before = Promise.withResolvers<void>();
      let arrivedAt: number | undefined;
      client.subscribe(subject, {
        callback: (error, message) => {
          if (error !== null) return;
          const body = codec.decode(message.data);
          if (body === "before") before.resolve();
          else arrivedAt ??= Date.now();
        },
      });
      await client.flush();
      publisher.publish(subject, codec.encode("before"));
      await publisher.flush();
      await settled("the message published before the freeze", before.promise);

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
      const recovering = "a publish to arrive, or the recovery's bound to pass";
      let attempt = 0;
      const publish = (): void => {
        if (ended.aborted) return;
        publisher.publish(subject, codec.encode(`after-${attempt}`));
        attempt += 1;
      };
      publish();
      const publishing = setInterval(publish, 250);
      try {
        await until(recovering, () => {
          throwIfRowEnded(ended, `waiting for ${recovering}`);
          throwIfExited(envoy, `waiting for ${recovering}`);
          return arrivedAt !== undefined || Date.now() - frozenAt >= RECOVERY_BOUND_MS;
        });
      } finally {
        clearInterval(publishing);
      }

      const reconnectMs = reconnectedAt === undefined ? undefined : reconnectedAt - frozenAt;
      const receiveMs = arrivedAt === undefined ? undefined : arrivedAt - frozenAt;
      const reconnected = reconnectMs === undefined ? "none" : seconds(reconnectMs);
      const received = receiveMs === undefined ? "never" : seconds(receiveMs);
      const label = `nats-stall row ${slug.toUpperCase()}`;
      console.log(
        `${label}: reconnect ${reconnected}, first publish received ${received} after the freeze`
      );
      expect(reconnectMs).toBeDefined();
      expect(reconnectMs ?? Number.POSITIVE_INFINITY).toBeLessThan(RECOVERY_BOUND_MS);
      expect(receiveMs).toBeDefined();
      expect(receiveMs ?? Number.POSITIVE_INFINITY).toBeLessThan(RECOVERY_BOUND_MS);
      const redials = proxy.connections.slice(beforeFreeze);
      expect(redials.length).toBeGreaterThan(stalledRedials);
      expect(
        redials.slice(0, stalledRedials).every((opened) => opened.subscribedAt === undefined)
      ).toBe(true);
      expect(redials[stalledRedials]?.subscribedAt).toBeDefined();
      const closing = "the client to close a hung redial";
      for (const hung of redials.slice(0, stalledRedials)) {
        const closedAt = await until(closing, () => {
          throwIfRowEnded(ended, `waiting for ${closing}`);
          throwIfExited(envoy, `waiting for ${closing}`);
          return hung.closedAt;
        });
        const accepted = seconds(hung.acceptedAt - frozenAt);
        const closed = seconds(closedAt - hung.acceptedAt);
        console.log(
          `${label} hung redial: accepted ${accepted} after the freeze, closed ${closed} after it was accepted`
        );
      }
    });
  }
});
