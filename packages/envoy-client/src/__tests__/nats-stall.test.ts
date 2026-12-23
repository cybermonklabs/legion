// Run this file from packages/envoy-client with `LEGION_E2E_ENVOY_STACK=1 bun run test:stall:nats`.
// That script is the command this package's target bun_test_nats_stall runs in the test-arm64
// leg, with LEGION_E2E_ENVOY_STACK set by the target and LEGION_ENVOY_STACK_BIN by the leg's
// prepare step, which builds natsd and the listener once: its `--timeout` is the one guard of the
// file's hooks and rows, and it loads the row-deadline preload
// (`@legion/test-fixtures/row-deadline`) their waits end by.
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


// Reserved here, at the file's module scope. Once the `describe` below has stopped the stack, the
// file's `afterAll` removes the directory and waits for the removal (`useEnvoyStackDirectory`).
const stackDirectory = useEnvoyStackDirectory();

describe.skipIf(!envoyStackEnabled)("a NATS connection whose path freezes", () => {
  let stack: EnvoyStack | undefined;
  let stopStack: (() => Promise<void>) | undefined;

  beforeAll(async () => {
    const start = startStoppableEnvoyStack({ work: stackDirectory });
    stopStack = start.stop;
    // What can hang is the stack's start, which builds natsd, fixturebuckets and the listener or
    // uses them from the directory `LEGION_ENVOY_STACK_BIN` names, and waits for natsd and the
    // listener to serve: the start the live describes of pi-envoy and claude-envoy make.
    stack = await settled("the Envoy stack's start", start.started);
  });
  afterAll(async () => {
    // What can hang is the stop of natsd or the listener, which a start cut off makes too.
    if (stopStack !== undefined) await settled("the Envoy stack's stop", stopStack());
  });

  // The row running: its signal, which each of its waits checks on every poll, and the close of
  // each thing it opened, held from the moment the open starts. The `afterEach` below aborts the
  // one and runs the others, so a row that ended, at its guard included, stops polling and leaves
  // no client, publisher or proxy open into the row after it.
  let rowEnd = new AbortController();
  const closes: (() => Promise<void>)[] = [];
  /** `opening`, whose result the row closes once it has ended, an open its guard cut off
   *  included: the close is held from the moment the open starts, and waits for the open to
   *  settle. */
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
    // What can hang is a close, or a connect the row's end cut off, which its own dial timeout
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
      // Without patches/nats@2.29.3.patch's protocol.js hunk this row must fail: on Bun 1.4.4 a
      // 4 MiB backlog still drains into the kernel and the stale close's flush completes, 8 MiB
      // already hangs it, and 32 MiB leaves a margin.
      unackedBytes: 32 * 1024 * 1024,
    },
  ]) {
    test(row, async () => {
      // Held in a const, so the waits' probes below read it narrowed.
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
      const before = Promise.withResolvers<void>();
      const after = Promise.withResolvers<void>();
      let arrivedAt: number | undefined;
      client.subscribe(subject, {
        callback: (error, message) => {
          if (error !== null) return;
          const body = codec.decode(message.data);
          if (body === "before") before.resolve();
          if (body === "after") {
            arrivedAt = Date.now();
            after.resolve();
          }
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
      // The redials are the connections the proxy appended after this point. Taking them by an
      // ordinal rather than by acceptedAt >= frozenAt keeps a redial the proxy accepted inside
      // the freeze's own millisecond, which that comparison bins with the connections before it.
      const beforeFreeze = proxy.connections.length;
      const frozenAt = proxy.freeze();
      // The client's own writes after the freeze, in chunks below natsd's max_payload: more than
      // the frozen path's kernel buffers take, so they stay queued in its socket. Nothing awaits
      // a flush of them, which cannot complete.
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
      await waitFor("the first redial to be accepted", () => proxy.connections.length > beforeFreeze);

      if (stalledRedials > 0) {
        const hung = proxy.connections[beforeFreeze];
        if (hung === undefined) throw new Error("the proxy observed no hung redial");
        expect(hung.subscribedAt).toBeUndefined();
        jest.advanceTimersByTime(9_999);
        await turn();
        expect(hung.closedAt).toBeUndefined();
        jest.advanceTimersByTime(1);
        await settled("the abandoned redial's socket to close", hung.closed);
        await turn();
        jest.advanceTimersByTime(3_000);
      }

      await waitFor("the session's reconnect notification", () => reconnectedAt !== undefined);
      await client.flush();
      publisher.publish(subject, codec.encode("after"));
      await publisher.flush();
      await settled("the message after reconnection", after.promise);
      expect((reconnectedAt ?? Number.POSITIVE_INFINITY) - frozenAt).toBeLessThan(RECOVERY_BOUND_MS);
      expect((arrivedAt ?? Number.POSITIVE_INFINITY) - frozenAt).toBeLessThan(RECOVERY_BOUND_MS);
      const redials = proxy.connections.slice(beforeFreeze);
      expect(redials.length).toBeGreaterThan(stalledRedials);
      expect(redials[stalledRedials]?.subscribedAt).toBeDefined();
    });
  }
});
