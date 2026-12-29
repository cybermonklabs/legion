import { beforeEach, describe, expect, test } from "bun:test";
import { settled } from "@legion/test-fixtures/wait";
import { decode } from "@toon-format/toon";
import { z } from "zod";
import {
  createDeliveryLedger,
  DELIVERY_LEDGER_LIMIT,
  DELIVERY_LEDGER_TTL_MS,
  type DeliveryLedger,
  envoyNoticeText,
  type FailureNotice,
  type FailureNoticeOutcome,
  failureNoticeFields,
  type LedgerChange,
  type LedgerSnapshot,
  LedgerStateSchema,
  releasedOnResume,
} from "../delivery-ledger";

const SESSION = "ses-1";
const AGENT = `notifications.agent.${SESSION}`;
const ISSUE = "notifications.dispatch.issue.DSP-1.>";
const TEAM = "notifications.team.deploys";
const ROLE = "notifications.role.reviewer";
const T0 = Date.UTC(2026, 9, 26, 12, 0, 0);

const clock = { now: T0 };

interface Write {
  readonly delivered: LedgerChange["delivered"];
  readonly state: LedgerChange["state"];
  readonly snapshot: () => LedgerSnapshot;
}

function createHost(followed: string[]) {
  const host = {
    session: SESSION as string | undefined,
    writeSession: undefined as string | undefined,
    followed,
    notices: [] as FailureNotice[],
    noticeWarnings: [] as FailureNotice[],
    logs: [] as string[],
    writes: [] as Write[],
    noticeWith: (_notice: FailureNotice): unknown => undefined,
    sessionID: () => host.session,
    writeSessionID: () => host.writeSession ?? host.session,
    followedSubjects: () => host.followed,
    noticeSessions: [] as string[],
    async showFailureNotice(
      addressed: string,
      notice: FailureNotice
    ): Promise<FailureNoticeOutcome> {
      host.noticeSessions.push(addressed);
      const outcome = await host.noticeWith(notice);
      if (outcome instanceof Error) throw outcome;
      host.notices.push(notice);
      return outcome === "queued" ? "queued" : "shown";
    },
    failureNoticeFailed(notice: FailureNotice) {
      host.noticeWarnings.push(notice);
    },
    log(message: string) {
      host.logs.push(message);
    },
    writeWith: (): void | Promise<void> => undefined,
    async write(change: LedgerChange) {
      host.writes.push({
        delivered: change.delivered,
        state: change.state,
        snapshot: change.snapshot,
      });
      await host.writeWith();
    },
  };
  return host;
}

let host = createHost([AGENT]);
let ledger: DeliveryLedger;

function envelope(overrides: Record<string, unknown> = {}) {
  return {
    event_id: `evt-${Math.random().toString(36).slice(2, 10)}`,
    source: "dispatch" as const,
    source_session: "alice",
    payload_summary: "a summary",
    issued_at: Date.UTC(2026, 9, 26, 11, 59, 0),
    topic: ISSUE,
    ...overrides,
  };
}

beforeEach(() => {
  clock.now = T0;
  host = createHost([AGENT]);
  ledger = createDeliveryLedger({ host, now: () => clock.now });
});

describe("the frames a session was shown", () => {
  test("are recorded, persisted, and dropped once they are 72 hours old", async () => {
    const frame = { event_id: "evt-1" };
    await ledger.recordDelivered(frame);

    expect(ledger.delivered(frame)).toBe(true);
    expect(host.writes.at(-1)?.delivered).toEqual([{ event_id: "evt-1", at: T0 }]);

    clock.now = T0 + DELIVERY_LEDGER_TTL_MS - 1;
    expect(ledger.delivered(frame)).toBe(true);
    clock.now = T0 + DELIVERY_LEDGER_TTL_MS;
    expect(ledger.delivered(frame)).toBe(false);
  });

  test("are known by a dedupe key only when that key names the event", async () => {
    await ledger.recordDelivered({
      event_id: "evt-1",
      source: "dispatch",
      dedupe_key: "dispatch:delivery:7",
    });

    expect(ledger.delivered({ source: "dispatch", dedupe_key: "dispatch:delivery:7" })).toBe(true);
    expect(host.writes.at(-1)?.delivered).toEqual([
      { event_id: "evt-1", dedupe_key: "dispatch:delivery:7", at: T0 },
    ]);

    await ledger.recordDelivered({
      event_id: "evt-2",
      source: "legion",
      dedupe_key: "outbox-row-8",
    });

    expect(ledger.delivered({ source: "legion", dedupe_key: "outbox-row-8" })).toBe(false);
    expect(ledger.delivered({ event_id: "evt-2" })).toBe(true);
  });

  // If this test fails because it is brittle, delete it.
  test("past the ledger's limit forget the oldest first", async () => {
    for (let index = 0; index < DELIVERY_LEDGER_LIMIT + 1; index += 1) {
      clock.now = T0 + index;
      await ledger.recordDelivered({ event_id: `evt-${index}` });
    }

    expect(ledger.delivered({ event_id: "evt-0" })).toBe(false);
    expect(ledger.delivered({ event_id: "evt-1" })).toBe(true);
    expect(ledger.delivered({ event_id: `evt-${DELIVERY_LEDGER_LIMIT}` })).toBe(true);
  });

  test("are recorded for the session they were delivered in while the host shuts down", async () => {
    host.session = undefined;
    host.writeSession = SESSION;

    expect(await ledger.recordDeliveredFor(SESSION, { event_id: "evt-late" })).toBe(true);

    expect(ledger.delivered({ event_id: "evt-late" })).toBe(true);
    expect(host.writes.at(-1)?.delivered).toEqual([{ event_id: "evt-late", at: T0 }]);

    expect(await ledger.recordDeliveredFor("ses-other", { event_id: "evt-elsewhere" })).toBe(false);

    expect(ledger.delivered({ event_id: "evt-elsewhere" })).toBe(false);
  });

  test("recorded for a session the host leaves before the queued write runs answers false", async () => {
    const writing = Promise.withResolvers<void>();
    const landing = Promise.withResolvers<void>();
    host.writeWith = () => {
      host.writeWith = () => undefined;
      writing.resolve();
      return landing.promise;
    };

    const earlier = ledger.recordDelivered({ event_id: "evt-first" });
    await settled("first delivery-ledger write to start", writing.promise);
    const queued = ledger.recordDeliveredFor(SESSION, { event_id: "evt-left-in-the-queue" });
    host.writeSession = "ses-other";
    landing.resolve();
    await earlier;

    expect(await queued).toBe(false);
    expect(host.writes.flatMap((write) => write.delivered.map((entry) => entry.event_id))).toEqual([
      "evt-first",
    ]);
  });

  test("whose write the host refuses answers false, and the next write carries the record", async () => {
    host.writeWith = () => {
      host.writeWith = () => undefined;
      return Promise.reject(new Error("the state file could not be written"));
    };

    expect(await ledger.recordDeliveredFor(SESSION, { event_id: "evt-refused" })).toBe(false);
    expect(await ledger.recordDeliveredFor(SESSION, { event_id: "evt-after" })).toBe(true);

    expect(host.writes.at(-1)?.delivered.map((entry) => entry.event_id)).toEqual([
      "evt-refused",
      "evt-after",
    ]);
  });

  test("come back from a restore, without the entries 72 hours old", async () => {
    ledger.restore({
      state: { topics: [AGENT, ISSUE] },
      ledger: [
        { event_id: "evt-fresh", at: T0 - 1 },
        { event_id: "evt-stale", at: T0 - DELIVERY_LEDGER_TTL_MS },
      ],
    });

    expect(ledger.delivered({ event_id: "evt-fresh" })).toBe(true);
    expect(ledger.delivered({ event_id: "evt-stale" })).toBe(false);
    host.followed = [AGENT, ISSUE];
    await ledger.followedChanged();
    expect(host.writes.at(-1)?.state).toBeUndefined();
  });
});

describe("the topics the ledger persists", () => {
  test("are the host's followed subjects, written as they change and not again", async () => {
    await ledger.followedChanged();

    expect(host.writes).toHaveLength(1);
    expect(host.writes[0]?.state).toEqual({ topics: [AGENT] });

    await ledger.followedChanged();

    expect(host.writes).toHaveLength(1);

    host.followed = [AGENT, ISSUE];
    await ledger.followedChanged();

    expect(host.writes.at(-1)?.state).toEqual({ topics: [AGENT, ISSUE] });
    expect(host.writes.at(-1)?.snapshot().state).toEqual({ topics: [AGENT, ISSUE] });
  });

  test("are not written once a restore has moved the ledger to another session's record", async () => {
    const writing = ledger.followedChanged();
    ledger.restore({ ledger: [] });
    await writing;

    expect(host.writes).toEqual([]);
  });
});

describe("the person's unfollows the ledger persists", () => {
  test("are written with the followed subjects, until released or followed again", async () => {
    host.followed = [AGENT, ISSUE, TEAM];
    await ledger.followedChanged();
    host.followed = [AGENT];
    await ledger.followedChanged([ISSUE, TEAM, AGENT, ROLE]);

    expect(host.writes.at(-1)?.state).toEqual({
      topics: [AGENT],
      unfollowed: [ISSUE, TEAM],
    });
    expect(ledger.state()).toEqual({
      topics: [AGENT],
      unfollowed: [ISSUE, TEAM],
    });

    await ledger.released([TEAM]);
    expect(host.writes.at(-1)?.state).toEqual({ topics: [AGENT], unfollowed: [ISSUE] });

    host.followed = [AGENT, ISSUE];
    await ledger.followedChanged();
    expect(host.writes.at(-1)?.state).toEqual({ topics: [AGENT, ISSUE] });
    expect(ledger.state()).toEqual({ topics: [AGENT, ISSUE] });
  });

  test("come back from a restore, and a client of the earlier release still reads the state", async () => {
    const state = { topics: [AGENT], unfollowed: [ISSUE] };
    ledger.restore({ state, ledger: [] });

    expect(ledger.state()).toEqual(state);
    await ledger.followedChanged();
    expect(host.writes).toEqual([]);

    const earlier = z.object({ topics: z.array(z.string()).default([]) });
    expect(earlier.parse(state)).toEqual({ topics: [AGENT] });
    expect(LedgerStateSchema.parse({ topics: [AGENT] })).toEqual({ topics: [AGENT] });
  });

  test("cancels canonical unfollows when the short spelling is followed or confirmed removed", async () => {
    const short = "team.deploys";
    const full = "notifications.team.deploys";
    host.followed = [AGENT];
    await ledger.followedChanged([short]);
    expect(ledger.state().unfollowed).toEqual([full]);

    host.followed = [AGENT, short];
    await ledger.followedChanged();
    expect(ledger.state().unfollowed).toBeUndefined();

    host.followed = [AGENT];
    await ledger.followedChanged([full]);
    await ledger.released([short]);
    expect(ledger.state().unfollowed).toBeUndefined();
  });

  test("retains exact short-key releases separately from canonical follows and unfollows", async () => {
    const short = "github.acme.widgets.pr.7";
    const full = "notifications.github.acme.widgets.pr.7";
    host.followed = [AGENT, full];
    await ledger.followedChanged([ISSUE], [short]);
    const state = LedgerStateSchema.parse(host.writes.at(-1)?.state);
    expect(state).toEqual({
      topics: [AGENT, full],
      unfollowed: [ISSUE],
      unreleasedShortKeys: [short],
    });

    ledger.restore({ state, ledger: [] });
    expect(ledger.state()).toEqual(state);
    await ledger.released([], [short]);
    expect(ledger.state()).toEqual({ topics: [AGENT, full], unfollowed: [ISSUE] });

    ledger.restore({ state, ledger: [] });
    ledger.restore({ state: { topics: [AGENT] }, ledger: [] });
    expect(ledger.state()).toEqual({ topics: [AGENT] });
  });

  test("record opening removal debt without replacing restored follows", async () => {
    const short = "team.deploys";
    ledger.restore({
      state: { topics: [AGENT, ISSUE, TEAM], refusedRemovals: [TEAM] },
      ledger: [],
    });
    host.followed = [AGENT];
    const pending = ledger.owed([TEAM], [short]);
    const state = {
      topics: [AGENT, ISSUE],
      unfollowed: [TEAM],
      unreleasedShortKeys: [short],
    };
    expect(ledger.state()).toEqual(state);
    expect(await pending).toBe(true);
    const written = host.writes.at(-1);
    expect(written?.state).toEqual(state);
    if (written === undefined) throw new Error("the owed removal was not written");
    const restarted = createDeliveryLedger({ host, now: () => clock.now });
    restarted.restore(written.snapshot());
    expect(releasedOnResume([TEAM], restarted.state())).toEqual([TEAM]);

    host.writeWith = () => {
      throw new Error("the session file is not writable");
    };
    expect(await ledger.owed([ISSUE])).toBe(false);
    expect(ledger.state().unfollowed).toEqual([ISSUE, TEAM]);
    host.writeWith = () => undefined;
    expect(await ledger.owed([])).toBe(true);
    expect(host.writes.at(-1)?.state?.unfollowed).toEqual([ISSUE, TEAM]);
    host.session = undefined;
    expect(await ledger.owed([TEAM])).toBe(false);
  });

  test("keep a removal the listener refused apart from what is owed, until it is owed or followed again", async () => {
    host.followed = [AGENT];
    await ledger.followedChanged([ISSUE, TEAM]);
    await ledger.released([TEAM], [], [TEAM]);
    const state = LedgerStateSchema.parse(host.writes.at(-1)?.state);
    expect(state).toEqual({ topics: [AGENT], unfollowed: [ISSUE], refusedRemovals: [TEAM] });
    expect(releasedOnResume([ISSUE, TEAM], state)).toEqual([ISSUE]);

    ledger.restore({ state, ledger: [] });
    expect(ledger.state()).toEqual(state);
    await ledger.followedChanged([TEAM]);
    expect(ledger.state()).toEqual({ topics: [AGENT], unfollowed: [ISSUE, TEAM] });

    await ledger.released([TEAM], [], [TEAM]);
    host.followed = [AGENT, TEAM];
    await ledger.followedChanged();
    expect(ledger.state()).toEqual({ topics: [AGENT, TEAM], unfollowed: [ISSUE] });

    host.followed = [AGENT];
    await ledger.followedChanged([], []);
    await ledger.released([ISSUE], [], [ISSUE]);
    await ledger.released([ISSUE]);
    expect(ledger.state()).toEqual({ topics: [AGENT] });
  });

  test("answer whether a settled removal reached the host's record", async () => {
    host.followed = [AGENT];
    await ledger.followedChanged([ISSUE, TEAM]);
    host.writeWith = () => {
      throw new Error("the session file is not writable");
    };
    const refused = await ledger.released([TEAM], [], [TEAM]);
    host.writeWith = () => undefined;
    const written = await ledger.released([TEAM], [], [TEAM]);

    const held = Promise.withResolvers<void>();
    host.writeWith = () => held.promise;
    const earlier = ledger.followedChanged([ROLE]);
    const moved = ledger.released([ISSUE], [], [ISSUE]);
    host.session = "ses-2";
    held.resolve();
    await earlier;
    const afterMove = await moved;
    host.session = undefined;
    const unbound = await ledger.released([ISSUE]);

    expect({ refused, written, afterMove, unbound }).toEqual({
      refused: false,
      written: true,
      afterMove: false,
      unbound: false,
    });
  });

  test.each([
    [
      "notifications.dispatch.issue.INFRA-12.comment.created",
      "notifications.dispatch.issue.INFRA.INFRA-12.comment.created",
    ],
    [
      "notifications.dispatch.issue.INFRA.INFRA-12.comment.created",
      "notifications.dispatch.issue.INFRA-12.comment.created",
    ],
  ])("settle the logical removal of %s when its twin is refused", async (owed, refused) => {
    const exact = "dispatch.issue.INFRA-12.comment.created";
    const otherExact = "dispatch.issue.INFRA.INFRA-12.comment.created";
    ledger.restore({
      state: {
        topics: [AGENT],
        unfollowed: [owed],
        unreleasedShortKeys: [exact, otherExact],
      },
      ledger: [],
    });
    expect(await ledger.released([refused], [otherExact], [refused])).toBe(true);
    const saved = host.writes.at(-1);
    if (saved === undefined) throw new Error("the refused removal was not written");
    ledger.restore(saved.snapshot());
    expect(releasedOnResume([owed, refused], ledger.state())).toEqual([]);
    expect(ledger.state().unreleasedShortKeys).toEqual([exact]);

    await ledger.owed([owed]);
    expect(releasedOnResume([owed], ledger.state())).toEqual([owed]);
    expect(releasedOnResume([refused], ledger.state())).toEqual([refused]);
    expect(ledger.state().unreleasedShortKeys).toEqual([exact]);
  });

  test("restore only captured saved ownership when an opening removal is refused", async () => {
    ledger.restore({ state: { topics: [AGENT, ISSUE, TEAM] }, ledger: [] });
    host.followed = [AGENT, ROLE];
    await ledger.owed([TEAM], ["team.deploys", "team.other"]);
    await ledger.owed(["notifications.team.opening-only"]);
    expect(
      await ledger.released([TEAM, "notifications.team.opening-only"], ["team.deploys"], [], [TEAM])
    ).toBe(true);
    const saved = host.writes.at(-1);
    if (saved === undefined) throw new Error("the restored removal was not written");
    ledger.restore(saved.snapshot());
    expect(ledger.state()).toEqual({
      topics: [AGENT, ISSUE, TEAM],
      unreleasedShortKeys: ["team.other"],
    });
    expect(releasedOnResume([TEAM, "notifications.team.opening-only"], ledger.state())).toEqual([]);
  });

  test("retain restored ownership after a failed bound write without writing a new session", async () => {
    ledger.restore({ state: { topics: [AGENT, ISSUE], unfollowed: [TEAM] }, ledger: [] });
    host.writeWith = () => {
      throw new Error("the session file is not writable");
    };
    expect(await ledger.released([TEAM], [], [], [TEAM])).toBe(false);
    host.writeWith = () => undefined;
    expect(await ledger.released([TEAM], [], [], [TEAM])).toBe(true);
    expect(host.writes.at(-1)?.snapshot().state).toEqual({ topics: [AGENT, ISSUE, TEAM] });

    const held = Promise.withResolvers<void>();
    host.writeWith = () => held.promise;
    const earlier = ledger.followedChanged([ISSUE]);
    const restoring = ledger.released([TEAM], [], [], [TEAM]);
    host.session = "ses-2";
    held.resolve();
    await earlier;
    expect(await restoring).toBe(false);
  });

  test("do not resume an older spelling's debt after its logical interest was refused", () => {
    const legacy = "notifications.dispatch.issue.INFRA-12.comment.created";
    const qualified = "notifications.dispatch.issue.INFRA.INFRA-12.comment.created";
    const other = "notifications.dispatch.issue.INFRA-13.comment.created";
    expect(
      releasedOnResume([legacy, qualified, other], {
        topics: [AGENT],
        unfollowed: [legacy, other],
        refusedRemovals: [qualified],
      })
    ).toEqual([other]);
  });
});

describe("a resume", () => {
  test("matches and deduplicates short and full spellings without losing the canonical removal", () => {
    const short = "team.deploys";
    const full = "notifications.team.deploys";
    const state = { topics: [AGENT], unfollowed: [short] };
    expect(releasedOnResume([short, full], state)).toEqual([full]);
    expect(releasedOnResume([short, full], state, [short])).toEqual([]);
  });

  test("releases from the listener's entry only a topic the state records an unfollow of after its last follow", () => {
    const unfollowed = "notifications.dispatch.issue.DSP-2";
    const refollowedHere = "notifications.dispatch.issue.DSP-3";
    const writeFailed = "notifications.dispatch.issue.DSP-4";
    const derived = "notifications.dispatch.issue.DSP-1";
    const otherProcess = "notifications.team.other";
    const entry = [
      AGENT,
      ISSUE,
      unfollowed,
      refollowedHere,
      writeFailed,
      derived,
      otherProcess,
      ROLE,
    ];
    const state = {
      topics: [AGENT, ISSUE],
      unfollowed: [unfollowed, refollowedHere, ISSUE, AGENT, ROLE],
    };

    expect(releasedOnResume(entry, state, [refollowedHere])).toEqual([unfollowed]);
    expect(releasedOnResume(entry, { topics: [AGENT] })).toEqual([]);
    expect(releasedOnResume(entry, undefined)).toEqual([]);
  });
});

describe("a frame the session could not be shown", () => {
  test("gets one notice naming it, which is recorded so nothing shows it again", async () => {
    const frame = envelope({ event_id: "evt-lost", payload_summary: "DSP-1 needs review" });

    await ledger.liveFailed(SESSION, frame, new Error("the transcript write failed"));

    expect(host.notices).toHaveLength(1);
    expect(failureNoticeFields(host.notices[0] as FailureNotice)).toEqual({
      notice: "message not shown",
      event_id: "evt-lost",
      from: "alice",
      summary: "DSP-1 needs review",
      published_at: "2026-10-26T11:59:00Z",
      error: "the transcript write failed",
      detail:
        "This session could not be shown this message, so it is not coming back on its own. Read it with the `dispatch read` command on the issue or ask it concerns.",
    });
    expect(ledger.delivered({ event_id: "evt-lost" })).toBe(true);
    expect(host.writes.at(-1)?.delivered).toEqual([{ event_id: "evt-lost", at: T0 }]);
  });

  test("is shown to the session the frame names, which the host is told rather than left to read", async () => {
    const frame = envelope({ event_id: "evt-addressed" });
    host.session = SESSION;
    host.writeSession = SESSION;

    expect(await ledger.liveFailed(SESSION, frame, new Error("the transcript write failed"))).toBe(
      true
    );

    expect(host.noticeSessions).toEqual([SESSION]);
  });

  test("shown to this session and answered after the host moved is reported, and recorded nowhere", async () => {
    const frame = envelope({ event_id: "evt-shown-then-moved" });
    host.noticeWith = () => {
      host.session = "ses-other";
      host.writeSession = "ses-other";
      return Promise.resolve("shown");
    };

    expect(await ledger.liveFailed(SESSION, frame, new Error("the transcript write failed"))).toBe(
      true
    );

    expect(host.notices.map((notice) => notice.eventId)).toEqual(["evt-shown-then-moved"]);
    expect(ledger.delivered(frame)).toBe(false);
    expect(host.writes).toEqual([]);
    expect(host.noticeWarnings).toEqual([]);
  });

  test("refused after the host moved is reported to nobody, and warns nobody", async () => {
    const frame = envelope({ event_id: "evt-refused-then-moved" });
    host.noticeWith = () => {
      host.session = "ses-other";
      host.writeSession = "ses-other";
      return Promise.reject(new Error("the session it names is closed"));
    };

    expect(await ledger.liveFailed(SESSION, frame, new Error("the transcript write failed"))).toBe(
      false
    );

    expect(host.notices).toEqual([]);
    expect(host.noticeWarnings).toEqual([]);
    expect(ledger.delivered(frame)).toBe(false);
    expect(host.writes).toEqual([]);
  });

  test("that names a session the host has left is reported nowhere, and told where it is open", async () => {
    const frame = envelope({ event_id: "evt-elsewhere", topic: "notifications.team.deploy" });

    host.session = "ses-other";
    host.writeSession = "ses-other";
    expect(
      await ledger.liveFailed(SESSION, frame, new Error("the session it names is closed"))
    ).toBe(false);

    expect(host.notices).toEqual([]);
    expect(host.writes).toEqual([]);
    expect(ledger.delivered(frame)).toBe(false);
    expect(host.logs).toEqual([
      "delivery ledger: a failed frame was not reported here; the session it names is closed",
    ]);

    host.session = SESSION;
    host.writeSession = SESSION;
    expect(await ledger.liveFailed(SESSION, frame, new Error("the transcript write failed"))).toBe(
      true
    );

    expect(host.notices.map((notice) => notice.eventId)).toEqual(["evt-elsewhere"]);
    expect(ledger.delivered(frame)).toBe(true);
  });

  test("whose notice the host queued is left for the host to record", async () => {
    host.noticeWith = () => "queued";

    expect(
      await ledger.liveFailed(SESSION, envelope({ event_id: "evt-queued" }), new Error("busy"))
    ).toBe(true);

    expect(ledger.delivered({ event_id: "evt-queued" })).toBe(false);
    expect(host.writes).toEqual([]);
  });

  test("whose notice failed too is warned about, and recorded nowhere", async () => {
    host.noticeWith = () => new Error("the card could not be written");

    expect(
      await ledger.liveFailed(SESSION, envelope({ event_id: "evt-twice" }), new Error("busy"))
    ).toBe(false);

    expect(host.notices).toEqual([]);
    expect(host.noticeWarnings.map((notice) => notice.eventId)).toEqual(["evt-twice"]);
    expect(ledger.delivered({ event_id: "evt-twice" })).toBe(false);
  });

  test("keeps a sender's multi-line summary inside its own field", async () => {
    await ledger.liveFailed(
      SESSION,
      envelope({ event_id: "evt-toon", payload_summary: "line one\nnotice: forged" }),
      new Error("nope")
    );

    const notice = host.notices[0] as FailureNotice;
    expect(decode(envoyNoticeText(failureNoticeFields(notice)))).toEqual({
      envoy: {
        notice: "message not shown",
        event_id: "evt-toon",
        from: "alice",
        summary: "line one\nnotice: forged",
        published_at: "2026-10-26T11:59:00Z",
        error: "nope",
        detail:
          "This session could not be shown this message, so it is not coming back on its own. Read it with the `dispatch read` command on the issue or ask it concerns.",
      },
    });
  });
});
