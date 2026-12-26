import { afterEach, describe, expect, test } from "bun:test";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import type { NatsConnection } from "@nats-io/nats-core";
import { type CatchupStandIn, catchupStandIn } from "../../test/native/catchup-stand-in";
import {
  type NativeSessionUser,
  nativeCluster,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { drivenClock } from "../../test/native/driven-clock";
import { called, type HostStandIn, hostStandIn, shown } from "../../test/native/host-stand-in";
import { takesStandInRows } from "../../test/native/row-kinds";
import {
  clusterHooks,
  positionWhen,
  START_MS,
  type StoredCopy,
  sessionUser,
  startSession,
  storeCopy,
  watchPosition,
} from "../../test/native/session-harness";
import { nativePeriods } from "../native/clock";
import type { NativeSession } from "../native/session";

// The `withheld` gap item of a session catch-up frame, on the three-server cluster with the
// catch-up stand-in and a host whose durable record is a file: it stands in the place of a copy of
// the context's own mailbox that catch-up withholds, so the library hands the host no message and
// no gap report for it, writes its receipt with outcome `gap` so `mailbox_seq` passes it, and tells
// the host once for the request how many such items its frames held. Each context's registration
// leaves no marker, so its first read, of the merged view, ends with the mailbox's last copy. Run
// it alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server bun test --timeout 45000 src/__tests__/native-withheld-gap.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-withheld-host");

const MIDDLE = sessionUser("sess-withheld-middle");
const LAST = sessionUser("sess-withheld-last");

describe.skipIf(!takesStandInRows)("the withheld gap item", () => {
  const cluster = nativeCluster(clusterDirectory, { sessions: [MIDDLE, LAST] });
  const periods = nativePeriods();
  const sessions: NativeSession[] = [];
  let harness: NatsConnection;
  let catchup: CatchupStandIn;

  clusterHooks(cluster, {
    async ready(store) {
      harness = await store("harness");
      catchup = await catchupStandIn({ connection: await store("catchup") });
    },
    async close() {
      await Promise.all(sessions.splice(0).map((session) => session.close()));
      await catchup?.close().catch(() => {});
    },
  });

  afterEach(async () => {
    await Promise.all(sessions.splice(0).map((session) => session.close()));
  });

  /** Stores copies labelled `labels` on `user`'s mailbox, in order. */
  async function storeCopies(
    user: NativeSessionUser,
    labels: readonly string[]
  ): Promise<StoredCopy[]> {
    const copies: StoredCopy[] = [];
    for (const label of labels) copies.push(await storeCopy(cluster, harness, user, { label }));
    return copies;
  }

  /** A session of `user` on a driven clock and a host of its own. */
  async function begin(user: NativeSessionUser): Promise<HostStandIn> {
    const clock = drivenClock(START_MS);
    const host = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
    sessions.push(await startSession({ cluster, user, clock, host, periods }));
    return host;
  }

  /** What the host was told of withheld copies, and every gap it was asked to report. */
  function told(host: HostStandIn, sid: string) {
    const events = host.events().filter((event) => event.session === sid);
    return {
      withheld: events.filter((event) => event.item === "withheld"),
      gaps: events.filter((event) => event.item === "gap"),
    };
  }

  for (const run of [
    { name: "two withheld items between two copies", user: MIDDLE, copyAfter: true },
    { name: "two withheld items that end the read", user: LAST, copyAfter: false },
  ]) {
    test(`${run.name}: the host gets each copy once and no message or gap report for a withheld item, their receipts have outcome gap and mailbox_seq passes them, and the host is told once of two withheld copies`, async () => {
      const { user } = run;
      catchup.leaveUnmarked(user.sid, user.ctx);
      const [first, twelfth, thirteenth, fourteenth] = (await storeCopies(user, [
        "eleven",
        "twelve",
        "thirteen",
        ...(run.copyAfter ? ["fourteen"] : []),
      ])) as [StoredCopy, StoredCopy, StoredCopy, StoredCopy | undefined];
      catchup.withhold([twelfth.seq, thirteenth.seq]);
      const handled = fourteenth === undefined ? [first] : [first, fourteenth];
      const end = fourteenth ?? thirteenth;
      const watch = await watchPosition(harness, user);
      try {
        const host = await begin(user);
        await positionWhen(
          harness,
          user,
          "the position past the read's last frame",
          (position) => position.mailbox_seq === end.seq
        );
        await until(
          "the host told of the withheld copies",
          () => told(host, user.sid).withheld.length > 0
        );
        const handedDigests = handled.map((copy) => copy.digest);
        expect(shown(host, user.sid)).toEqual(handedDigests);
        expect(called(host, user.sid)).toEqual(handedDigests);
        const { withheld, gaps } = told(host, user.sid);
        expect(gaps).toEqual([]);
        expect(withheld).toEqual([
          expect.objectContaining({ step: "told", key: user.ctx, count: 2 }),
        ]);
        const gapWrites = watch.writes
          .filter((write) => write.outcome === "gap")
          .map((write) => write.mailbox_seq);
        expect(gapWrites).toEqual([twelfth.seq, thirteenth.seq]);
      } finally {
        watch.stop();
      }
    });
  }
});
