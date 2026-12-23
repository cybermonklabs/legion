import { afterEach, describe, expect, test } from "bun:test";
import { SUBJECT_MAX_BYTES } from "@legion/contracts";
import {
  CATCHUP_LIMITS,
  decodeCatchupTopicText,
  ENVOY_CONTEXT_PART_REQUEST_MAX_BYTES,
  type EnvoyContextRefusalWord,
  encodeCatchupAuthorityParts,
  envoyTopicDigest,
  type TokenAnswer,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import type { NatsConnection } from "@nats-io/nats-core";
import {
  type CatchupRequestRecord,
  type CatchupStandIn,
  catchupStandIn,
  changeOf,
  type StagedItem,
} from "../../test/native/catchup-stand-in";
import {
  type NativeSessionUser,
  nativeCluster,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { type DrivenClock, drivenClock } from "../../test/native/driven-clock";
import { hostStandIn } from "../../test/native/host-stand-in";
import { takesStandInRows } from "../../test/native/row-kinds";
import {
  clusterHooks,
  positionWhen,
  START_MS,
  startSession,
  TOKEN,
} from "../../test/native/session-harness";
import { nativePeriods } from "../native/clock";
import type { NativeSession } from "../native/session";

// The change cases of the merged view's check on the three-server cluster with the catch-up
// stand-in: a registration of 256 topics of the longest subject, each byte past its prefix one
// JSON writes as two, and an authority of three parts, which the library sends as part requests of
// at most 524,288 bytes with its manifest last; a part request and a commit whose answers are lost;
// and a commit refused text_missing and one refused authority_missing, after each of which the
// library stores every text and part again and commits again under the same change id. Run it
// alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server bun test --timeout 45000 --preload @legion/test-fixtures/row-deadline src/__tests__/native-merged-view-changes.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-merged-view-changes-host");

const DAY_MS = 24 * 60 * 60 * 1000;
/** No heartbeat and no presence put falls inside a row's moves of the clock. */
const periods = nativePeriods({ heartbeatMs: DAY_MS, presenceMs: DAY_MS });

/** A token whose authority, the JSON text its context id hashes, spans three parts of 262,144
 *  bytes: 45,000 projects of ten characters. */
const LARGE_TOKEN: TokenAnswer = {
  ...TOKEN,
  projects: Array.from({ length: 45_000 }, (_, i) => `P${String(i).padStart(9, "0")}`),
};

/** 256 topics of SUBJECT_MAX_BYTES each, every byte past its prefix a `"`, which JSON writes as
 *  two. */
const TOPICS = Array.from({ length: CATCHUP_LIMITS.topics }, (_, i) => {
  const prefix = `notifications.${String(i).padStart(3, "0")}.`;
  return prefix + '"'.repeat(SUBJECT_MAX_BYTES - prefix.length);
});

function largeUser(sid: string): NativeSessionUser {
  return { sid, ctx: tokenAnswerContextId(LARGE_TOKEN, sid) };
}

const LOST = largeUser("sess-changes-large");
const TEXT = largeUser("sess-changes-text-missing");
const AUTHORITY = largeUser("sess-changes-authority-missing");

describe.skipIf(!takesStandInRows)("the merged view's change cases", () => {
  const cluster = nativeCluster(clusterDirectory, { sessions: [LOST, TEXT, AUTHORITY] });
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
    catchup.release();
    await Promise.all(sessions.splice(0).map((session) => session.close()));
  });

  /** `user`'s session on a driven clock under LARGE_TOKEN, its host following TOPICS, and a probe
   *  that throws once the session stopped, so a wait on it ends at once. The host's first
   *  contextIsNew answer throws, so the registration that acknowledges the new context's challenge
   *  waits for the row to move the clock (`challenged`). */
  async function begin(user: NativeSessionUser): Promise<{
    readonly clock: DrivenClock;
    readonly running: () => void;
  }> {
    const clock = drivenClock(START_MS);
    const host = hostStandIn({
      directory: hostDirectory(),
      now: () => clock.now(),
      follows: TOPICS,
    });
    host.answerContextIsNew(["throw"]);
    const session = await startSession({
      cluster,
      user,
      clock,
      host,
      periods,
      token: LARGE_TOKEN,
    });
    sessions.push(session);
    let stopped: string | undefined;
    void session.ended.then((end) => {
      stopped = end.reason === "failed" ? `failed: ${String(end.error)}` : end.reason;
    });
    return {
      clock,
      running: () => {
        if (stopped !== undefined) throw new Error(`the session stopped: ${stopped}`);
      },
    };
  }

  /** The count of `user`'s registration requests once its first registration met the new
   *  context's challenge and the host's question waits on the clock: the knobs a row sets after it
   *  take the registration that acknowledges the challenge, which `clock`'s move then sends. */
  async function challenged(user: NativeSessionUser, clock: DrivenClock): Promise<number> {
    await until("the host asked again after its throw", () =>
      clock.pending().some((timer) => timer.ms === periods.hostRetryMs)
    );
    return catchup.requestsOf("register", user).length;
  }

  /** Every request of `user`'s registration from its `from`th on, each a part request or a
   *  manifest of at most ENVOY_CONTEXT_PART_REQUEST_MAX_BYTES under one change id. */
  function registration(user: NativeSessionUser, from: number): CatchupRequestRecord[] {
    const sent = catchup.requestsOf("register", user).slice(from);
    for (const record of sent) {
      expect(record.bytes).toBeLessThanOrEqual(ENVOY_CONTEXT_PART_REQUEST_MAX_BYTES);
      expect(record.part !== undefined || record.manifest !== undefined).toBe(true);
    }
    expect(new Set(sent.map(changeOf)).size).toBe(1);
    return sent;
  }

  /** The topic texts and the staged authority parts the part requests of `sent` carried, each pass
   *  of the change, a manifest ending it, apart. */
  function passes(sent: readonly CatchupRequestRecord[]) {
    const out: { texts: Set<string>; parts: Map<number, Uint8Array>; manifests: number }[] = [];
    let pass = { texts: new Set<string>(), parts: new Map<number, Uint8Array>(), manifests: 0 };
    for (const record of sent) {
      if (record.manifest !== undefined) {
        pass.manifests += 1;
        out.push(pass);
        pass = { texts: new Set(), parts: new Map(), manifests: 0 };
        continue;
      }
      for (const item of record.part?.items ?? []) {
        if (item.kind === "topic_text") pass.texts.add(decodeCatchupTopicText(item.bytes));
        else pass.parts.set(item.index, item.bytes);
      }
    }
    if (pass.texts.size > 0 || pass.parts.size > 0) out.push(pass);
    return out;
  }

  /** The three parts of `user`'s context's authority, as the contracts write them. */
  function authorityOf(user: NativeSessionUser): Uint8Array[] {
    return encodeCatchupAuthorityParts(user.sid, LARGE_TOKEN);
  }

  test("a registration of 256 topics of the longest subject and a three-part authority goes as part requests of at most 524,288 bytes under one change id, its manifest last; the first part's lost answer sends that part again, and the lost commit answer's retry is answered by the one registration it made, under which the context is read", async () => {
    const { sid, ctx } = LOST;
    const { clock, running } = await begin(LOST);
    const from = await challenged(LOST, clock);
    catchup.dropAnswer("register");
    catchup.dropManifestAnswer("register");
    clock.advance(periods.hostRetryMs);
    await until("the first part sent", () => {
      running();
      return catchup.requestsOf("register", LOST).length === from + 1;
    });
    clock.advance(periods.catchupAnswerWaitMs);
    await until("the first manifest sent", () => {
      running();
      return registration(LOST, from).some((record) => record.manifest !== undefined);
    });
    clock.advance(periods.catchupAnswerWaitMs);
    const [registered] = await until(
      "the manifest sent again and the registration answered",
      () => {
        running();
        const manifests = registration(LOST, from).filter(
          (record) => record.manifest !== undefined
        );
        const committed = catchup.registered(sid, ctx);
        return manifests.length === 2 && committed.length > 0 ? committed : undefined;
      }
    );

    const sent = registration(LOST, from);
    const change = changeOf(sent[0]) ?? "";
    expect(change).toMatch(/^[0-9a-f]{32}$/);
    // The part whose answer was lost went again, the same part of the same change.
    expect(sent[1]?.part).toEqual(sent[0]?.part);
    // One pass of parts, its first part twice, then the manifest, and the manifest again.
    const kinds = sent.map((record) => (record.manifest === undefined ? "part" : "manifest"));
    expect(kinds.slice(-2)).toEqual(["manifest", "manifest"]);
    expect(kinds.slice(0, -2).every((kind) => kind === "part")).toBe(true);
    expect(kinds.length).toBeGreaterThan(4);
    const [pass] = passes(sent);
    expect([...(pass?.texts ?? [])].sort()).toEqual([...TOPICS].sort());
    const authority = authorityOf(LOST);
    expect(authority).toHaveLength(3);
    expect([...(pass?.parts.keys() ?? [])].sort()).toEqual([0, 1, 2]);
    for (const [index, part] of authority.entries()) {
      expect(pass?.parts.get(index)).toEqual(part);
    }
    const manifest = sent.at(-1)?.manifest;
    expect(manifest).toMatchObject({
      change,
      kind: "registration",
      parts: 3,
      acknowledges: { reason: "unknown" },
    });
    expect(manifest?.topics.map((topic) => topic.t)).toEqual(TOPICS.map(envoyTopicDigest));
    expect(manifest?.topics.every((topic) => topic.f)).toBe(true);
    expect(sent.at(-2)?.manifest).toEqual(manifest);

    // The lost commit's retry took effect once: one registration, and the context is read under
    // it.
    expect(registered?.commit.change).toBe(change);
    const position = await positionWhen(
      harness,
      LOST,
      "the context read up to its registration marker",
      (written) => written.read_seq > 0
    );
    expect(position).toMatchObject({
      registration_seq: registered?.commit.registration_seq,
      registration_stream: registered?.commit.registration_stream,
    });
    expect(catchup.registered(sid, ctx)).toHaveLength(1);
  });

  for (const [word, user, item] of [
    ["text_missing", TEXT, { topic: TOPICS[0] as string }],
    ["authority_missing", AUTHORITY, { part: 1 }],
  ] as const satisfies readonly (readonly [
    EnvoyContextRefusalWord,
    NativeSessionUser,
    StagedItem,
  ])[]) {
    test(`a commit refused ${word} stores every topic text and authority part again and commits again under the same change id, which lands`, async () => {
      const { sid, ctx } = user;
      const { clock, running } = await begin(user);
      const from = await challenged(user, clock);
      catchup.forgetBeforeManifest(sid, ctx, item);
      clock.advance(periods.hostRetryMs);
      const [registered] = await until("the registration answered", () => {
        running();
        const committed = catchup.registered(sid, ctx);
        return committed.length > 0 ? committed : undefined;
      });

      const sent = registration(user, from);
      const change = changeOf(sent[0]) ?? "";
      expect(catchup.contextRefusals(sid, ctx)).toEqual([
        { change, refused: word, retry_after_ms: 0 },
      ]);
      expect(registered?.commit.change).toBe(change);
      // Two passes, each every text and part and then the manifest: the second stored again
      // what the first commit missed.
      const [first, second] = passes(sent);
      for (const pass of [first, second]) {
        expect(pass?.manifests).toBe(1);
        expect(pass?.texts.size).toBe(TOPICS.length);
        expect([...(pass?.parts.keys() ?? [])].sort()).toEqual([0, 1, 2]);
      }
      if ("topic" in item) expect(second?.texts.has(item.topic)).toBe(true);
      else expect(second?.parts.get(item.part)).toEqual(authorityOf(user)[item.part] as Uint8Array);
      expect(passes(sent)).toHaveLength(2);
      const position = await positionWhen(
        harness,
        user,
        "the context registered",
        (written) => written.registration_seq === registered?.commit.registration_seq
      );
      expect(position.registration_stream).toBe(registered?.commit.registration_stream as string);
      expect(catchup.registered(sid, ctx)).toHaveLength(1);
    });
  }
});
