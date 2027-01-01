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
  type LedgerState,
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
    relayed: [] as string[],
    relayedSubjects: () => host.relayed,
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

    expect(
      ledger.delivered({
        source: "dispatch",
        dedupe_key: "dispatch:delivery:7",
      })
    ).toBe(true);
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

    expect(
      await ledger.recordDeliveredFor("ses-other", {
        event_id: "evt-elsewhere",
      })
    ).toBe(false);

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
    const queued = ledger.recordDeliveredFor(SESSION, {
      event_id: "evt-left-in-the-queue",
    });
    host.writeSession = "ses-other";
    landing.resolve();
    await earlier;

    expect(await queued).toBe(false);
    expect(host.writes.flatMap((write) => write.delivered.map((entry) => entry.event_id))).toEqual([
      "evt-first",
    ]);
  });

  test("recorded while an earlier write runs are written as the host leaves the session", async () => {
    const writing = Promise.withResolvers<void>();
    const landing = Promise.withResolvers<void>();
    host.writeWith = () => {
      host.writeWith = () => undefined;
      writing.resolve();
      return landing.promise;
    };

    const earlier = ledger.recordDelivered({ event_id: "evt-first" });
    await settled("first delivery-ledger write to start", writing.promise);
    const queued = ledger.recordDelivered({ event_id: "evt-second" });
    const left = ledger.leave();
    host.session = "ses-other";
    landing.resolve();
    await Promise.all([earlier, queued]);
    expect(await left).toBe(true);

    expect(host.writes.map((write) => write.delivered.map((entry) => entry.event_id))).toEqual([
      ["evt-first"],
      ["evt-second"],
    ]);
    expect(host.writes[1]?.snapshot().ledger.map((entry) => entry.event_id)).toEqual([
      "evt-first",
      "evt-second",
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
    expect(host.writes.at(-1)?.snapshot().state).toEqual({
      topics: [AGENT, ISSUE],
    });
  });

  test("are written again where the host saved another list, until it saves them as they are", async () => {
    const saves: LedgerState[] = [{ topics: [AGENT], unfollowed: [ISSUE] }];
    const lists: LedgerChange["state"][] = [];
    const own = createDeliveryLedger({
      host: {
        ...host,
        followedSubjects: () => [AGENT, ISSUE],
        write: async ({ state }) => {
          lists.push(state);
          return saves.shift();
        },
      },
    });
    for (let list = 0; list < 3; list += 1) await own.followedChanged();

    expect(lists).toEqual([{ topics: [AGENT, ISSUE] }, { topics: [AGENT, ISSUE] }]);
  });

  test.each([true, false])(
    "are written as the host leaves behind a running write, and the change answers whether they landed: %s",
    async (lands) => {
      const writing = Promise.withResolvers<void>();
      const landing = Promise.withResolvers<void>();
      host.writeWith = () => {
        host.writeWith = () =>
          lands ? undefined : Promise.reject(new Error("the records are closed"));
        writing.resolve();
        return landing.promise;
      };
      host.followed = [AGENT, ISSUE];
      const earlier = ledger.followedChanged();
      await settled("first delivery-ledger write to start", writing.promise);
      host.followed = [AGENT, TEAM];
      const waiting = ledger.followedChanged([ISSUE]);
      const left = ledger.leave();
      host.session = undefined;
      landing.resolve();

      expect(await Promise.all([earlier, waiting, left])).toEqual([true, lands, lands]);
      expect(host.writes.map(({ state }) => state)).toEqual([
        { topics: [AGENT, ISSUE] },
        { topics: [AGENT, TEAM], unfollowed: [ISSUE] },
      ]);
    }
  );

  test("are written as the host leaves while an unfollow that they have undone is still being written", async () => {
    host.followed = [AGENT, ISSUE];
    await ledger.followedChanged();
    const writing = Promise.withResolvers<void>();
    const landing = Promise.withResolvers<void>();
    host.writeWith = () => {
      host.writeWith = () => undefined;
      writing.resolve();
      return landing.promise;
    };
    host.followed = [AGENT];
    const unfollowing = ledger.followedChanged([ISSUE]);
    await settled("the write of the unfollow to start", writing.promise);
    host.followed = [AGENT, ISSUE];
    const following = ledger.followedChanged();
    const left = ledger.leave();
    host.session = undefined;
    landing.resolve();

    expect(await Promise.all([unfollowing, following, left])).toEqual([true, true, true]);
    expect(host.writes.at(-1)?.state).toEqual({ topics: [AGENT, ISSUE] });
  });

  test("are not written as the host leaves a session that never followed anything", async () => {
    expect(await ledger.leave()).toBe(true);
    expect(host.writes).toEqual([]);
  });

  test("answer that they are not saved where the host has no session open", async () => {
    host.session = undefined;
    expect(await ledger.followedChanged()).toBe(false);
  });

  test("are not written once a restore has moved the ledger to another session's record", async () => {
    const writing = ledger.followedChanged();
    ledger.restore({ ledger: [] });
    await writing;

    expect(host.writes).toEqual([]);
  });
});

describe("the names the agent asked for that the ledger persists", () => {
  test("are written for followed topics alone, also where only a name changed", async () => {
    const asked: string[] = [];
    ledger = createDeliveryLedger({
      host: { ...host, followedSubjects: () => host.followed, askedSubjects: () => asked },
      now: () => clock.now,
    });
    host.followed = [ISSUE, TEAM];
    await ledger.followedChanged();
    expect(host.writes.at(-1)?.state).toEqual({ topics: [ISSUE, TEAM] });

    asked.push(TEAM, ROLE);
    await ledger.followedChanged();
    expect(host.writes.at(-1)?.state).toEqual({ topics: [ISSUE, TEAM], asked: [TEAM] });

    ledger.restore({ ledger: [], state: { topics: [ISSUE, TEAM], asked: [TEAM] } });
    const writes = host.writes.length;
    await ledger.followedChanged();
    expect(host.writes).toHaveLength(writes);
  });
});

describe("a name whose topic the ledger leaves out", () => {
  const following = async () => {
    ledger = createDeliveryLedger({
      host: { ...host, followedSubjects: () => host.followed, askedSubjects: () => [ISSUE, TEAM] },
      now: () => clock.now,
    });
    host.followed = [ISSUE, TEAM];
    await ledger.followedChanged();
  };

  test("goes with a follow that is undone as the session is left", async () => {
    await following();
    await ledger.leave([TEAM]);
    expect(host.writes.at(-1)?.state).toEqual({ topics: [ISSUE], asked: [ISSUE] });
  });

  test("goes with an unfollow that is saved ahead of its call", async () => {
    await following();
    await ledger.unfollow([TEAM]);
    expect(host.writes.at(-1)?.state).toEqual({
      topics: [ISSUE],
      asked: [ISSUE],
      unfollowed: [TEAM],
    });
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
    expect(host.writes.at(-1)?.state).toEqual({
      topics: [AGENT],
      unfollowed: [ISSUE],
    });

    host.followed = [AGENT, ISSUE];
    await ledger.followedChanged();
    expect(host.writes.at(-1)?.state).toEqual({ topics: [AGENT, ISSUE] });
    expect(ledger.state()).toEqual({ topics: [AGENT, ISSUE] });
  });

  test("stay owed when a subagent that followed another topic ends, and only that topic goes with it", async () => {
    await ledger.followedChanged([ISSUE]);
    host.relayed = [AGENT, TEAM];
    await ledger.followedChanged();
    expect(host.writes.at(-1)?.state).toEqual({ topics: [AGENT], unfollowed: [ISSUE, TEAM] });
    expect(ledger.state()).toEqual({ topics: [AGENT], unfollowed: [ISSUE] });

    host.relayed = [];
    await ledger.followedChanged();
    expect(host.writes.at(-1)?.state).toEqual({ topics: [AGENT], unfollowed: [ISSUE] });
  });

  test("name no topic that a subagent and the session itself follow", async () => {
    host.followed = [AGENT, TEAM];
    host.relayed = [TEAM];
    await ledger.followedChanged();
    expect(host.writes.at(-1)?.state).toEqual({ topics: [AGENT, TEAM] });
  });

  test("come back from a restore, and a client of the earlier release still reads the state", async () => {
    const state = { topics: [AGENT], unfollowed: [ISSUE] };
    ledger.restore({ state, ledger: [] });

    expect(ledger.state()).toEqual(state);
    await ledger.followedChanged();
    expect(host.writes).toEqual([]);

    const earlier = z.object({ topics: z.array(z.string()).default([]) });
    expect(earlier.parse(state)).toEqual({ topics: [AGENT] });
    expect(LedgerStateSchema.parse({ topics: [AGENT] })).toEqual({
      topics: [AGENT],
    });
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
    expect(ledger.state()).toEqual({
      topics: [AGENT, full],
      unfollowed: [ISSUE],
    });

    ledger.restore({ state, ledger: [] });
    ledger.restore({ state: { topics: [AGENT] }, ledger: [] });
    expect(ledger.state()).toEqual({ topics: [AGENT] });
  });
});

describe("an unfollow while the start has not brought the follows back", () => {
  const saved = { topics: [AGENT, ISSUE, TEAM], unfollowed: ["notifications.team.beta"] };

  test("is saved as a change of the saved lists, though the host follows nothing yet", async () => {
    ledger.restore({ state: saved, ledger: [] });
    host.followed = [];
    expect(await ledger.unfollow([ISSUE], ["team.gamma"])).toBe(true);
    const state = {
      topics: [AGENT, TEAM],
      unfollowed: [ISSUE, "notifications.team.beta"],
      unreleasedShortKeys: ["team.gamma"],
    };
    expect(host.writes.map((write) => write.state)).toEqual([state]);
    expect(ledger.state()).toEqual(state);
  });

  test("answers that it is not saved where no session is open", async () => {
    host.session = undefined;
    expect(await ledger.unfollow([ISSUE])).toBe(false);
    expect(host.writes).toEqual([]);
  });
});

test("a session that is left saves its topics without the follows that the switch undoes", async () => {
  host.followed = [AGENT, ISSUE, TEAM];
  await ledger.followedChanged();
  expect(await ledger.leave([TEAM])).toBe(true);
  expect(host.writes.at(-1)?.state).toEqual({ topics: [AGENT, ISSUE] });
});

test("a follow in one spelling ends the debt of an unfollow in the other one", async () => {
  const other = "notifications.dispatch.issue.DSP.DSP-1.>";
  host.followed = [AGENT];
  await ledger.followedChanged([other]);
  expect(ledger.state().unfollowed).toEqual([other]);
  expect(releasedOnResume([other], { topics: [ISSUE], unfollowed: [other] })).toEqual([]);
  host.followed = [AGENT, ISSUE];
  await ledger.followedChanged();
  expect(ledger.state()).toEqual({ topics: [AGENT, ISSUE] });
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
    const frame = envelope({
      event_id: "evt-lost",
      payload_summary: "DSP-1 needs review",
    });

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
    const frame = envelope({
      event_id: "evt-elsewhere",
      topic: "notifications.team.deploy",
    });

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
      envelope({
        event_id: "evt-toon",
        payload_summary: "line one\nnotice: forged",
      }),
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

describe("wire replay after consumer deletion: ledger suppresses redelivered acked events", () => {
  test("acked event recorded before restart is suppressed after restore; pending event not recorded is not suppressed", async () => {
    const acked = { event_id: "evt-acked", dedupe_key: "key-acked" };
    expect(await ledger.recordDeliveredFor(SESSION, acked)).toBe(true);
    expect(ledger.delivered(acked)).toBe(true);

    const pending = { event_id: "evt-pending", dedupe_key: "key-pending" };
    expect(ledger.delivered(pending)).toBe(false);

    const snapshot = host.writes.at(-1)!.snapshot();
    const restored = createDeliveryLedger({ host, now: () => clock.now });
    restored.restore(snapshot);

    expect(restored.delivered(acked)).toBe(true);

    expect(restored.delivered(pending)).toBe(false);
  });

  test("two events with identical text but distinct event_ids are both recorded independently", async () => {
    const eventA = { event_id: "evt-sametext-a", dedupe_key: "key-sametext-a" };
    const eventB = { event_id: "evt-sametext-b", dedupe_key: "key-sametext-b" };

    expect(await ledger.recordDeliveredFor(SESSION, eventA)).toBe(true);
    expect(await ledger.recordDeliveredFor(SESSION, eventB)).toBe(true);

    expect(ledger.delivered(eventA)).toBe(true);
    expect(ledger.delivered(eventB)).toBe(true);

    const snapshot = host.writes.at(-1)!.snapshot();
    const restored = createDeliveryLedger({ host, now: () => clock.now });
    restored.restore(snapshot);
    expect(restored.delivered(eventA)).toBe(true);
    expect(restored.delivered(eventB)).toBe(true);
  });

  test("earlier pending before later ACK: both shown and recorded, both suppressed on replay", async () => {
    const pending = {
      event_id: "evt-earlier-pending",
      dedupe_key: "key-pending",
    };
    const acked = { event_id: "evt-later-acked", dedupe_key: "key-acked" };

    expect(await ledger.recordDeliveredFor(SESSION, pending)).toBe(true);
    expect(await ledger.recordDeliveredFor(SESSION, acked)).toBe(true);

    const snapshot = host.writes.at(-1)!.snapshot();
    const restored = createDeliveryLedger({ host, now: () => clock.now });
    restored.restore(snapshot);

    expect(restored.delivered(pending)).toBe(true);
    expect(restored.delivered(acked)).toBe(true);
  });

  test("crash before ledger write: shown event not persisted appears on replay (the real hole)", async () => {
    host.writeWith = () => Promise.reject(new Error("crash before write"));

    const crashed = { event_id: "evt-crashed" };
    expect(await ledger.recordDeliveredFor(SESSION, crashed)).toBe(false);

    host.writeWith = () => undefined;

    const survived = { event_id: "evt-survived" };
    expect(await ledger.recordDeliveredFor(SESSION, survived)).toBe(true);

    const snapshot = host.writes.at(-1)!.snapshot();
    const restored = createDeliveryLedger({ host, now: () => clock.now });
    restored.restore(snapshot);

    expect(restored.delivered(crashed)).toBe(true);
    expect(restored.delivered(survived)).toBe(true);
  });

  test("control: bypassing the ledger check would show the acked event twice — the ledger prevents it", async () => {
    const event = { event_id: "evt-control" };
    expect(await ledger.recordDeliveredFor(SESSION, event)).toBe(true);

    const snapshot = host.writes.at(-1)!.snapshot();
    const restored = createDeliveryLedger({ host, now: () => clock.now });
    restored.restore(snapshot);

    expect(restored.delivered(event)).toBe(true);

    const bypassed = createDeliveryLedger({ host, now: () => clock.now });
    expect(bypassed.delivered(event)).toBe(false);
  });
});
