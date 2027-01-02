import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { until } from "@legion/test-fixtures/wait";
import { connect } from "@nats-io/transport-node";
import {
  NATS_START_HOOK_MS,
  NATS_STOP_HOOK_MS,
  natsHookDeadline,
  natsServer,
  useNatsServerDirectory,
} from "../../test/nats-server";
import { startStallProxy } from "../../test/stall-proxy";
import { steppedDialClock } from "../../test/stepped-dial-clock";
import { natsConnectionOptions } from "../nats-connection";
import { logNatsOutages } from "../nats-outage";

const serverDirectory = useNatsServerDirectory();

describe.skipIf(process.env["LEGION_E2E"] !== "1")(
  "the log of a NATS connection that is gone",
  () => {
    const server = natsServer(serverDirectory);
    beforeAll(() => server.start(natsHookDeadline(NATS_START_HOOK_MS)));
    afterAll(() => server.stop(natsHookDeadline(NATS_STOP_HOOK_MS)));

    async function watched(reconnectDelayHandler: () => number = () => 20) {
      const proxy = await startStallProxy(server.url.slice("nats://".length));
      const connection = await connect({
        ...natsConnectionOptions({
          servers: [proxy.url],
          name: "outage",
          credential: { kind: "none" },
        }),
        timeout: 250,
        reconnectDelayHandler,
      });
      const stepped = steppedDialClock();
      const lines: string[] = [];
      let session = "ses_first";
      const stop = logNatsOutages(connection, {
        session: () => session,
        log: (text) => lines.push(text),
        clock: stepped.clock,
      });
      const before = proxy.connections.length;
      const dials = () => proxy.connections.length - before;
      return {
        connection,
        dials,
        lines,
        stepped,
        stop,
        moveTo: (next: string) => {
          session = next;
        },
        async lose() {
          proxy.stallNext(1_000);
          proxy.cut();
          await until("the wait of 60 s", () => stepped.armed().includes(60_000));
        },
        async failed(count: number) {
          const from = dials();
          await until(`${count} further dials that fail`, () => dials() > from + count);
        },
        answer: () => proxy.stallNext(-1_000),
        back: () => until("the connection to stand again", () => stepped.armed().length === 0),
        async close() {
          await connection.close();
          await proxy.close();
        },
      };
    }

    test("dials that all time out, then one that stands: a line at 60 s and every 10 minutes, and one at the end", async () => {
      const run = await watched();
      try {
        await run.lose();
        await run.failed(2);
        run.stepped.pass(59_999);
        expect(run.lines).toEqual([]);
        run.stepped.pass(1);
        expect(run.lines).toHaveLength(1);
        expect(run.lines[0]).toMatch(
          /^the session ses_first has had no NATS connection for 60 s \(dials: \d+; the last one began 60 s ago; last failure: timeout\)$/
        );
        await run.failed(2);
        run.moveTo("ses_second");
        run.stepped.pass(600_000);
        expect(run.lines).toHaveLength(2);
        expect(run.lines[1]).toContain(
          "the session ses_second has had no NATS connection for 660 s"
        );
        run.stepped.pass(600_000);
        expect(run.lines).toHaveLength(3);
        const told = Number(/dials: (\d+)/.exec(run.lines[2] ?? "")?.[1]);
        run.answer();
        await run.back();
        expect(run.lines).toHaveLength(4);
        const last =
          /^the session ses_second has a NATS connection again, after 1260 s without one \(dials: (\d+)\)$/.exec(
            run.lines[3] ?? ""
          );
        expect(Number(last?.[1])).toBe(run.dials());
        expect(run.dials()).toBeGreaterThan(told);
      } finally {
        await run.close();
      }
    });

    test("a second outage is told on its own, and one that ends within 60 s is not told", async () => {
      const run = await watched();
      try {
        await run.lose();
        run.stepped.pass(59_999);
        run.answer();
        await run.back();
        expect(run.lines).toEqual([]);
        await run.lose();
        run.stepped.pass(60_000);
        run.answer();
        await run.back();
        expect(run.lines.map((line) => /\d+ s/.exec(line)?.[0])).toEqual(["60 s", "60 s"]);
      } finally {
        await run.close();
      }
    });

    test.each(["stop", "close"] as const)(
      "a %s during the outage leaves no timer and writes no line",
      async (how) => {
        const run = await watched();
        try {
          await run.lose();
          if (how === "stop") run.stop();
          else await run.connection.close();
          await until("no timer", () => run.stepped.armed().length === 0);
          run.stepped.pass(3_600_000);
          expect(run.lines).toEqual([]);
        } finally {
          await run.close();
        }
      }
    );

    test("redials that stopped are told by the age of the last one", async () => {
      const run = await watched(() => 86_400_000);
      try {
        await run.lose();
        run.stepped.pass(60_000);
        expect(run.lines).toEqual([
          "the session ses_first has had no NATS connection for 60 s (dials: 0)",
        ]);
      } finally {
        await run.close();
      }
    });
  }
);
