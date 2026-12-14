import { describe, expect, test } from "bun:test";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import type { NatsConnection } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import { type CatchupStandIn, catchupStandIn } from "../../test/native/catchup-stand-in";
import { nativeCluster, nativeClusterEnabled, useNativeClusterDirectory } from "../../test/native/cluster";
import { drivenClock } from "../../test/native/driven-clock";
import { hostStandIn, shown } from "../../test/native/host-stand-in";
import { clusterHooks, readPosition, START_MS, sessionUser, startSession, storeCopy } from "../../test/native/session-harness";
import { type StallProxy, startStallProxy } from "../../test/stall-proxy";
import type { NativeSession } from "../native/session";

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("tester-reconnect-host");
const USER = sessionUser("sess-tester-reconnect");

describe.skipIf(!nativeClusterEnabled)("tester reconnect identity probe", () => {
  const cluster = nativeCluster(clusterDirectory, { sessions: [USER] });
  let harness: NatsConnection;
  let catchup: CatchupStandIn;
  let session: NativeSession | undefined;
  let proxy: StallProxy | undefined;
  const gate = Promise.withResolvers<void>();
  clusterHooks(cluster, {
    async ready(store) {
      harness = await store("harness");
      catchup = await catchupStandIn({ connection: await store("catchup") });
    },
    async close() {
      gate.resolve();
      await session?.close();
      await proxy?.close();
      await catchup?.close();
    },
  });

  test("a reconnect cannot deliver under the old identity while subscription confirmation waits", async () => {
    const urls = cluster.urls;
    proxy = await startStallProxy((urls[0] as string).replace(/^nats:\/\//, ""));
    const clock = drivenClock(START_MS);
    const host = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
    let holdConfirmation = false;
    let confirmationWaiting = false;
    session = await startSession({
      cluster,
      user: USER,
      host,
      clock,
      servers: [proxy.url, urls[1] as string],
      connect: async (options) => {
        const connection = await connect(options);
        const flush = connection.flush.bind(connection);
        connection.flush = async () => {
          await flush();
          if (holdConfirmation) {
            confirmationWaiting = true;
            await gate.promise;
          }
        };
        return connection;
      },
    });
    const before = await storeCopy(cluster, harness, USER, { label: "before" });
    await until("initial copy durable", async () => {
      const read = await readPosition(harness, USER);
      return read?.position.mailbox_seq === before.seq;
    });
    const tailsBefore = catchup.requestsOf("tail", USER).length;
    holdConfirmation = true;
    await proxy.close();
    await until("reconnect waiting on subscription confirmation", () => confirmationWaiting);
    expect(catchup.requestsOf("tail", USER).length).toBe(tailsBefore);
    const after = await storeCopy(cluster, harness, USER, { label: "after reconnect before confirmation" });
    // A bounded observation of absence while the reconnect's confirmation is held.
    await Bun.sleep(3000);
    const whileHeld = { shown: shown(host, USER.sid), tails: catchup.requestsOf("tail", USER).length,
      mailbox_seq: (await readPosition(harness, USER))?.position.mailbox_seq };
    holdConfirmation = false;
    gate.resolve();
    await until("the copy delivered after confirmation", () => shown(host, USER.sid).includes(after.digest));
    const done = { shown: shown(host, USER.sid), tails: catchup.requestsOf("tail", USER).length };
    console.log("RECONNECT_PROBE", JSON.stringify({ tailsBefore, whileHeld, done, before: before.digest, after: after.digest }));
    expect(whileHeld.shown).toEqual([before.digest]);
    expect(whileHeld.tails).toBe(tailsBefore);
    expect(whileHeld.mailbox_seq).toBe(before.seq);
    expect(done.tails).toBeGreaterThan(tailsBefore);
    expect(done.shown).toEqual([before.digest, after.digest]);
  });
});
