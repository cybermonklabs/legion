import { describe, expect, test } from "bun:test";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import type { NatsConnection } from "@nats-io/nats-core";
import { type CatchupStandIn, catchupStandIn } from "../../test/native/catchup-stand-in";
import { nativeCluster, nativeClusterEnabled, useNativeClusterDirectory } from "../../test/native/cluster";
import { drivenClock } from "../../test/native/driven-clock";
import { hostStandIn, shown } from "../../test/native/host-stand-in";
import { clusterHooks, START_MS, sessionUser, startSession, storeCopy } from "../../test/native/session-harness";
import type { NativeSession } from "../native/session";

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("tester-retention-host");
const USER = sessionUser("sess-tester-retention");
describe.skipIf(!nativeClusterEnabled)("tester retention loss probe", () => {
  const cluster = nativeCluster(clusterDirectory, { sessions: [USER] });
  let harness: NatsConnection;
  let catchup: CatchupStandIn;
  let session: NativeSession | undefined;
  clusterHooks(cluster, {
    async ready(store) {
      harness = await store("harness");
      catchup = await catchupStandIn({ connection: await store("catchup") });
    },
    async close() {
      await session?.close();
      catchup?.release("catchup");
      await catchup?.close();
    },
  });
  test("retention is reported again when a later frame, not the gap-carrying frame, is lost", async () => {
    const first = await storeCopy(cluster, harness, USER, { label: "first carries gap" });
    const second = await storeCopy(cluster, harness, USER, { label: "second lost frame" });
    catchup.watermark(USER.sid, USER.ctx, { accounted_seq: 0 });
    catchup.dropFrame(1);
    catchup.delay("catchup");
    const host = hostStandIn({ directory: hostDirectory() });
    session = await startSession({ cluster, user: USER, clock: drivenClock(START_MS), host });
    await until("both copies delivered", () => shown(host, USER.sid).length === 2);
    const effects = host.events().filter((e) => e.step === "effect");
    const called = host.events().filter((e) => e.step === "called");
    console.log("RETENTION_PROBE", JSON.stringify({
      effects,
      called,
      reads: catchup.requestsOf("catchup", USER).map((r) => r.request),
      frames: session.counters().frames,
    }));
    expect(session.counters().frames.broken_chain).toBeGreaterThan(0);
    expect(called.filter((e) => e.item === "gap")).toHaveLength(2);
    expect(effects.filter((e) => e.item === "copy").map((e) => e.key)).toEqual([first.digest, second.digest]);
    catchup.release("catchup");
  });
});
