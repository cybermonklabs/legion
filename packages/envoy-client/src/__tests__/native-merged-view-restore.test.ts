import { afterEach, describe, expect, test } from "bun:test";
import {
  agentSubject,
  sessionMailboxSubject,
  type TokenAnswer,
  tokenAnswerContextId,
} from "@legion/contracts";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import type { NatsConnection } from "@nats-io/nats-core";
import { type CatchupStandIn, catchupStandIn } from "../../test/native/catchup-stand-in";
import {
  type NativeSessionUser,
  nativeCluster,
  nativeClusterEnabled,
  storeFanoutMarker,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { type DrivenClock, drivenClock } from "../../test/native/driven-clock";
import { called, type HostStandIn, hostStandIn } from "../../test/native/host-stand-in";
import {
  type CopyOptions,
  clusterHooks,
  fence,
  observe,
  positionWhen,
  START_MS,
  type StoredCopy,
  startSession,
  storeCopy,
  TOKEN,
  watchPosition,
} from "../../test/native/session-harness";
import {
  resetRestoredThroughReaderForTests,
  setRestoredThroughReaderForTests,
} from "../native/activation";
import { nativePeriods } from "../native/clock";
import { randomId128 } from "../native/ids";
import type { AgentStreamControl, NativeSession } from "../native/session";

// A context's activation point after a restore of ENVOY_MAILBOXES, on the three-server cluster:
// its registration marker in force when that marker is stored above the restore's
// `restored_through`, and otherwise the first `rebuild_complete` above it. The contracts' tail
// answer names no `restored_through`, so the catch-up stand-in keeps each restore's boundary and
// the library reads it through its test seam (`setRestoredThroughReaderForTests`). The stand-in
// stores no registration marker on its own: each row stores the markers fan-out would, where its
// case puts them. Every row replaces the stream. Run it alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server bun test --timeout 45000 --preload @legion/test-fixtures/row-deadline src/__tests__/native-merged-view-restore.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-merged-view-restore-host");

const ALPHA = "ALPHA";
const BRAVO = "BRAVO";

interface Scoped {
  readonly user: NativeSessionUser;
  readonly token: TokenAnswer;
}

function scoped(sid: string, ...projects: string[]): Scoped {
  const token: TokenAnswer = { ...TOKEN, scope: "named", projects };
  return { user: { sid, ctx: tokenAnswerContextId(token, sid) }, token };
}

const KEPT = "sess-restore-kept";
const O1 = scoped(KEPT, ALPHA, BRAVO);
const W1 = scoped(KEPT, BRAVO);
const LATE = "sess-restore-late";
const N2 = scoped(LATE, ALPHA);
const LOST = "sess-restore-lost-marker";
const C3 = scoped(LOST, ALPHA, BRAVO);
const W3 = scoped(LOST, BRAVO);

function direct(sid: string, project: string, label: string): CopyOptions {
  return {
    label,
    originSubject: agentSubject(project, sid),
    originProject: project,
    publicationId: randomId128(),
  };
}

describe.skipIf(!nativeClusterEnabled)("activation after a restore", () => {
  const cluster = nativeCluster(clusterDirectory, {
    sessions: [O1, W1, N2, C3, W3].map((each) => each.user),
  });
  const periods = nativePeriods();
  const sessions: NativeSession[] = [];
  let harness: NatsConnection;
  let catchup: CatchupStandIn;

  const open = clusterHooks(cluster, {
    async ready(store) {
      harness = await store("harness");
      const stand = await catchupStandIn({
        connection: await store("catchup"),
        markRegistrations: false,
      });
      catchup = stand;
      setRestoredThroughReaderForTests((tail) => stand.restoredThroughOf(tail.mailbox_stream_id));
    },
    async close() {
      resetRestoredThroughReaderForTests();
      await Promise.all(sessions.splice(0).map((session) => session.close()));
      await catchup?.close().catch(() => {});
    },
  });

  afterEach(async () => {
    await Promise.all(sessions.splice(0).map((session) => session.close()));
  });

  interface Started {
    readonly clock: DrivenClock;
    readonly host: HostStandIn;
    readonly controls: AgentStreamControl[];
    readonly session: NativeSession;
  }

  async function begin(context: Scoped): Promise<Started> {
    const clock = drivenClock(START_MS);
    const host = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
    const controls: AgentStreamControl[] = [];
    const session = await startSession({
      cluster,
      user: context.user,
      token: context.token,
      clock,
      host,
      periods,
      controls,
    });
    sessions.push(session);
    return { clock, host, controls, session };
  }

  /** The catch-up reads `context` sent: true for a merged-view read, false for its own
   *  mailbox's. */
  function readForms(context: Scoped): boolean[] {
    return catchup
      .requestsOf("catchup", context.user)
      .map((record) => record.request !== undefined && "read_seq" in record.request);
  }

  function rebuildComplete(context: Scoped): Promise<number> {
    return storeFanoutMarker(harness, {
      kind: "rebuild_complete",
      mailboxSubject: sessionMailboxSubject(context.user.sid, context.user.ctx),
      recoveryId: `recovery-${randomId128()}`,
    });
  }

  /** Stores the marker of `context`'s registration in force, once the registration is stored,
   *  as fan-out does when it applies it, and returns its sequence. */
  async function storeMarker(context: Scoped): Promise<number> {
    const { sid, ctx } = context.user;
    await until("the registration stored", () => catchup.registered(sid, ctx).length > 0);
    return catchup.storeRegistrationMarker(sid, ctx);
  }

  /**
   * After the context's tail answer for the new identity is held and its new stream's frames
   * `count` reached its live subject, releases the answer: every one of them is then decided by
   * that answer.
   */
  async function decideLive(context: Scoped, started: Started, seen: string[], count: number) {
    await until("the new stream's live frames", () => seen.length === count);
    await fence(harness, context.user.sid, started.controls);
    catchup.release("tail");
  }

  /** The context takes `options`' copy live, by its predecessor: no live frame is dropped before
   *  an activation point, and no merged read is asked. */
  async function takenLive(context: Scoped, started: Started, options: CopyOptions) {
    const reads = catchup.requestsOf("catchup", context.user).length;
    const before = started.session.counters().frames.before_activation;
    const copy: StoredCopy = await storeCopy(cluster, harness, context.user, options);
    await until("the live copy handled", () =>
      called(started.host, context.user.sid).includes(copy.digest)
    );
    expect(started.session.counters().frames.before_activation).toBe(before);
    expect(readForms(context).slice(reads)).not.toContain(true);
  }

  test("(1) O's registration marker, which the restore kept below restored_through, activates nothing: O reads its merged view, a sibling's rebuilt copy included, to the first rebuild_complete above it and handles no live copy before it; the new identity voids its watermark", async () => {
    const o = await begin(O1);
    await storeMarker(O1);
    const a1 = direct(KEPT, ALPHA, "A1");
    const first = await storeCopy(cluster, harness, O1.user, a1);
    await positionWhen(
      harness,
      O1.user,
      "A1 durable with a watermark",
      (p) => p.mailbox_seq === first.seq && p.accounted_at !== undefined
    );
    const watch = await watchPosition(harness, O1.user);
    try {
      const seen = await observe(cluster, open, O1.user);
      catchup.hold("tail");
      const readsBefore = catchup.requestsOf("catchup", O1.user).length;
      // O's own start read its merged view to its first marker, and may have dropped live frames.
      const dropsBefore = o.session.counters().frames.before_activation;
      // The restore keeps O's marker and A1; the rebuild then stores W's copy of an earlier
      // source and the rebuild_complete above restored_through, and a new copy A3 comes after.
      const identity = await cluster.replaceMailboxes();
      const kept = await storeMarker(O1);
      const restoredA1 = await storeCopy(cluster, harness, O1.user, a1);
      catchup.restoredThrough(identity, restoredA1.seq);
      expect(kept).toBeLessThan(restoredA1.seq);
      const from = o.host.events().length;
      const b2 = await storeCopy(cluster, harness, W1.user, direct(KEPT, BRAVO, "B2"));
      await rebuildComplete(O1);
      const a3 = await storeCopy(cluster, harness, O1.user, direct(KEPT, ALPHA, "A3"));
      await decideLive(O1, o, seen, 4);
      await until("A3 handled", () => called(o.host, KEPT, from).includes(a3.digest));
      expect(called(o.host, KEPT, from)).toEqual([first.digest, b2.digest, a3.digest]);
      expect(o.session.counters().frames.before_activation - dropsBefore).toBe(4);
      expect(readForms(O1).slice(readsBefore)[0]).toBe(true);
      const gaps = o.host
        .events()
        .slice(from)
        .filter((event) => event.item === "gap" && event.step === "effect");
      expect(gaps.map((event) => event.key)).toEqual([
        `stream ${sessionMailboxSubject(KEPT, O1.user.ctx)} ${identity} stream_replaced`,
      ]);
      // From its activation point on, O takes its own live copies by their predecessor.
      await takenLive(O1, o, direct(KEPT, ALPHA, "A4"));
      const replaced = watch.writes.filter((write) => write.mailbox_stream_id === identity);
      expect(replaced[0]).toMatchObject({ accounted_seq: 0 });
      expect(replaced[0]?.accounted_at).toBeUndefined();
    } finally {
      watch.stop();
    }
  });

  test("(2) N, whose registration fan-out applied after the restore, has its marker stored above restored_through and no rebuild_complete: N activates at its marker", async () => {
    const n = await begin(N2);
    const a1 = direct(LATE, ALPHA, "A1");
    const first = await storeCopy(cluster, harness, N2.user, a1);
    await positionWhen(harness, N2.user, "A1 durable", (p) => p.mailbox_seq === first.seq);
    const seen = await observe(cluster, open, N2.user);
    catchup.hold("tail");
    const readsBefore = catchup.requestsOf("catchup", N2.user).length;
    const identity = await cluster.replaceMailboxes();
    const restoredA1 = await storeCopy(cluster, harness, N2.user, a1);
    catchup.restoredThrough(identity, restoredA1.seq);
    const from = n.host.events().length;
    const marker = await storeMarker(N2);
    expect(marker).toBeGreaterThan(restoredA1.seq);
    const a2 = await storeCopy(cluster, harness, N2.user, direct(LATE, ALPHA, "A2"));
    await decideLive(N2, n, seen, 3);
    await until("A2 handled", () => called(n.host, LATE, from).includes(a2.digest));
    expect(called(n.host, LATE, from)).toEqual([first.digest, a2.digest]);
    expect(readForms(N2).slice(readsBefore)[0]).toBe(true);
    await takenLive(N2, n, direct(LATE, ALPHA, "A3"));
  });

  test("(3) C's marker, which the snapshot lost, is stored again above restored_through after the rebuilt sibling copies of earlier sources: C reads those through its merged view and then activates at the stored-again marker", async () => {
    const c = await begin(C3);
    await storeMarker(C3);
    const b1 = direct(LOST, BRAVO, "B1");
    await storeCopy(cluster, harness, W3.user, b1);
    const a1 = direct(LOST, ALPHA, "A1");
    const first = await storeCopy(cluster, harness, C3.user, a1);
    await positionWhen(harness, C3.user, "A1 durable", (p) => p.mailbox_seq === first.seq);
    const seen = await observe(cluster, open, C3.user);
    catchup.hold("tail");
    // The snapshot kept A1 alone; the rebuild stores W's B1 and then C's marker again.
    const identity = await cluster.replaceMailboxes();
    const restoredA1 = await storeCopy(cluster, harness, C3.user, a1);
    catchup.restoredThrough(identity, restoredA1.seq);
    const from = c.host.events().length;
    const rebuiltB1 = await storeCopy(cluster, harness, W3.user, b1);
    const marker = await storeMarker(C3);
    expect(marker).toBeGreaterThan(rebuiltB1.seq);
    const a2 = await storeCopy(cluster, harness, C3.user, direct(LOST, ALPHA, "A2"));
    await decideLive(C3, c, seen, 3);
    await until("A2 handled", () => called(c.host, LOST, from).includes(a2.digest));
    expect(called(c.host, LOST, from)).toEqual([first.digest, rebuiltB1.digest, a2.digest]);
    await takenLive(C3, c, direct(LOST, ALPHA, "A3"));
  });
});
