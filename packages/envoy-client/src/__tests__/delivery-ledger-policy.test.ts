import { describe, expect, test } from "bun:test";
import { decode } from "@toon-format/toon";
import { type ConsumerGapNotice, gapNoticeText } from "../consumer-delivery";
import { closeReplayedRemoval } from "../delivery-ledger";
import { FollowedTopics } from "../host/followed-topics";
import { expandSubscriptionTopics } from "../transport";

const ISSUE = "notifications.dispatch.issue.DSP-1.>";
const OTHER_ISSUE = "notifications.dispatch.issue.DSP-2.>";
const STORED_AT = Date.UTC(2026, 9, 26, 12, 0, 0);

describe("a stored subscription removal", () => {
  const removal = (session: string, topics: readonly string[], created_at?: string) =>
    JSON.stringify({
      source: "dispatch",
      payload: JSON.stringify({
        issue_key: "DSP-1",
        created_at,
        type: "subscription.removed",
        actor: { kind: "user", id: "alice" },
        payload: { session_id: session, by: { kind: "user", id: "alice" }, topics },
      }),
    });

  const host = (followed: Record<string, boolean>) => {
    const open = new FollowedTopics(Object.keys(followed));
    const calls: string[] = [];
    let unregistered = false;
    return {
      open,
      calls,
      unregisteredBeforeReturn: () => unregistered,
      removalHost: {
        sessionID: "ses-1",
        relay: { followedBefore: (topic: string) => followed[topic] === true },
        endedBy: (named: readonly string[]) => open.endedBy(named),
        close: (topic: string) => open.delete(topic),
        unregister: async (topics: readonly string[]) => {
          calls.push(`unregister ${topics.join(" ")}`);
          await Promise.resolve();
          unregistered = true;
        },
        followedChanged: async () => {
          calls.push("followedChanged");
        },
      },
    };
  };

  test("closes only a topic followed before it was stored, and takes it out of the registry", async () => {
    const session = host({ [ISSUE]: true, [OTHER_ISSUE]: false });

    const closed = await closeReplayedRemoval(
      {
        data: removal("ses-1", [ISSUE, OTHER_ISSUE, "notifications.dispatch.issue.DSP-3.>"]),
        storedAtMs: STORED_AT,
      },
      session.removalHost
    );

    expect(closed).toEqual([ISSUE]);
    expect([...session.open]).toEqual([OTHER_ISSUE]);
    expect(session.calls).toEqual([`unregister ${ISSUE}`, "followedChanged"]);
    expect(session.unregisteredBeforeReturn()).toBe(true);
  });

  test("is judged by the time that Dispatch names, and closes each form of its topics", async () => {
    const other = "notifications.dispatch.issue.DSP.DSP-1";
    const base = "notifications.dispatch.issue.DSP-1";
    const session = host({ [base]: true, [other]: true, [ISSUE]: true });
    const asked: number[] = [];
    const closed = await closeReplayedRemoval(
      { data: removal("ses-1", [ISSUE], "2026-10-26T11:00:00Z"), storedAtMs: STORED_AT },
      {
        ...session.removalHost,
        relay: {
          followedBefore: (_topic, at) => {
            asked.push(at);
            return true;
          },
        },
      }
    );

    expect([...closed].sort()).toEqual([base, ISSUE, other]);
    expect([...session.open]).toEqual([]);
    expect(new Set(asked)).toEqual(new Set([STORED_AT - 60 * 60_000]));
  });

  // If this test fails because it is brittle, delete it.
  test("closes nothing for another session's removal, or one stored before the follow", async () => {
    const session = host({ [ISSUE]: true });
    const later = host({ [OTHER_ISSUE]: false });

    expect(
      await closeReplayedRemoval(
        { data: removal("ses-2", [ISSUE]), storedAtMs: STORED_AT },
        session.removalHost
      )
    ).toEqual([]);
    expect(
      await closeReplayedRemoval(
        { data: removal("ses-1", [OTHER_ISSUE]), storedAtMs: STORED_AT },
        later.removalHost
      )
    ).toEqual([]);
    expect(
      await closeReplayedRemoval(
        { data: JSON.stringify({ source: "dispatch" }), storedAtMs: STORED_AT },
        session.removalHost
      )
    ).toEqual([]);
    expect([...session.open]).toEqual([ISSUE]);
    expect([...later.open]).toEqual([OTHER_ISSUE]);
    expect(session.calls).toEqual([]);
  });

  const TOPIC = "notifications.dispatch.issue.DSP-1";
  const BOTH = [TOPIC, ISSUE] as const;
  test.each([
    ["the wide form alone leaves a topic that the agent asked for", BOTH, [ISSUE], [TOPIC]],
    ["the wide form alone takes a topic that the agent did not ask for", [ISSUE], [ISSUE], []],
    ["the topic alone leaves its wide form", BOTH, [TOPIC], [ISSUE]],
    ["both leaves neither", BOTH, BOTH, []],
  ] as const)("that names %s", async (_, asked, named, left) => {
    const session = host(
      Object.fromEntries(expandSubscriptionTopics(asked).map((topic) => [topic, true]))
    );
    session.open.ask(asked);

    const closed = await closeReplayedRemoval(
      { data: removal("ses-1", named), storedAtMs: STORED_AT },
      session.removalHost
    );

    expect(closed).toEqual(BOTH.filter((topic) => !(left as readonly string[]).includes(topic)));
    expect([...session.open]).toEqual([...left]);
    expect(session.open.asked()).toEqual([...left]);
  });
});

describe("a gap notice", () => {
  const card = (notice: ConsumerGapNotice) => decode(gapNoticeText(notice));

  test("is a card for the session, named by its kind", () => {
    expect(card({ kind: "stream_recreated", message: "recreated" })).toEqual({
      envoy: { notice: "stream recreated", detail: "recreated" },
    });
    expect(card({ kind: "retention_gap", message: "too old" })).toEqual({
      envoy: { notice: "messages may be missing", detail: "too old" },
    });
  });
});
