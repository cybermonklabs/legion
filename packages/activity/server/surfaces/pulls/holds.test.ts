import { describe, expect, test } from "bun:test";
import { pageSize } from "../../../shared/contract";
import type { PullHold } from "./holds";
import {
  at,
  credited,
  type EventRow,
  generationTo,
  holdOf,
  iso,
  openState as open,
  type PullsRows,
  publishRows,
  pullUrl,
  type QueueRow,
  fixtureRepo as repo,
} from "./rows-fixture";

const jobUrl = (id: number) => `https://github.com/${repo}/actions/runs/9/job/${id}`;
const reviewUrl = (number: number, id: number) =>
  `https://github.com/${repo}/pull/${number}#pullrequestreview-${id}`;

describe("a check hold", () => {
  const rows: PullsRows = {
    credits: credited(1, 2, 3, 4),
    snapshots: [
      open(1, at("10:00:00"), "aaa"),
      open(1, at("14:00:00"), "bbb"),
      open(2, at("09:00:00"), "ccc"),
      { ...open(3, at("09:00:00"), "ddd"), state: "draft" },
      open(4, at("09:00:00"), "eee"),
    ],
    events: [
      {
        number: 4,
        id: "attempt:40:1",
        kind: "attempt",
        label: "Retried",
        outcome: "failure",
        native: at("13:00:00"),
        received: at("13:00:10"),
        until: at("14:00:10"),
        revision: "eee",
      },
      {
        number: 4,
        id: "attempt:40:1",
        kind: "attempt",
        label: "Retried",
        outcome: "success",
        native: at("13:00:00"),
        received: at("14:00:10"),
        revision: "eee",
      },
      {
        number: 1,
        id: "job:11",
        kind: "job",
        label: "build",
        outcome: "failure",
        native: at("11:00:00"),
        received: at("11:00:10"),
        revision: "aaa",
        runId: "9",
      },
      {
        number: 1,
        id: "job:12",
        kind: "job",
        outcome: "cancelled",
        native: at("15:00:00"),
        received: at("15:00:10"),
        revision: "bbb",
      },
      {
        number: 1,
        id: "job:13",
        kind: "job",
        outcome: "skipped",
        native: at("15:10:00"),
        received: at("15:10:10"),
        revision: "bbb",
      },
      {
        number: 2,
        id: "attempt:20:1",
        kind: "attempt",
        label: "CI",
        outcome: "timed_out",
        native: at("15:20:00"),
        received: at("15:20:10"),
        revision: "ccc",
        runId: "20",
        attempt: 1,
      },
      {
        number: 2,
        id: "job:21",
        kind: "job",
        outcome: "failure",
        native: at("15:30:00"),
        received: at("15:30:10"),
        revision: "zzz",
      },
      {
        number: 3,
        id: "job:31",
        kind: "job",
        label: "e2e",
        outcome: "in_progress",
        native: at("16:00:00"),
        received: at("16:00:10"),
        until: at("17:00:10"),
        revision: "ddd",
        runId: "9",
      },
      {
        number: 3,
        id: "job:31",
        kind: "job",
        label: "e2e",
        outcome: "failure",
        native: at("16:00:00"),
        received: at("17:00:10"),
        revision: "ddd",
        runId: "9",
      },
    ],
  };

  test("is a failed or timed-out attempt or job on the head at the cutoff", async () => {
    await publishRows(rows, ({ holds }) => {
      const now = holds();
      expect(holdOf(now, 1)).toBeNull();
      expect(holdOf(now, 4)).toBeNull();
      expect(holdOf(now, 2)).toEqual({
        kind: "check",
        label: "CI",
        outcome: "timed_out",
        at: iso(at("15:20:00")),
        receivedAt: iso(at("15:20:10")),
        url: `https://github.com/${repo}/actions/runs/20/attempts/1`,
      });
      expect(holdOf(now, 3)).toEqual({
        kind: "check",
        label: "e2e",
        outcome: "failure",
        at: iso(at("16:00:00")),
        receivedAt: iso(at("17:00:10")),
        url: jobUrl(31),
      });
    });
  });

  test("follows the head and the outcome visible at an earlier cutoff", async () => {
    await publishRows(rows, ({ holds }) => {
      const noon = holds({ observedAt: at("12:00:00") });
      expect(holdOf(noon, 1)).toEqual({
        kind: "check",
        label: "build",
        outcome: "failure",
        at: iso(at("11:00:00")),
        receivedAt: iso(at("11:00:10")),
        url: jobUrl(11),
      });
      expect(holdOf(noon, 2)).toBeNull();
      const running = holds({ observedAt: at("16:30:00") });
      expect(holdOf(running, 1)).toBeNull();
      expect(holdOf(running, 3)).toBeNull();
      expect(holdOf(holds({ observedAt: at("13:30:00") }), 4)).toMatchObject({
        label: "Retried",
        outcome: "failure",
      });
    });
  });
});

test("a failed job holds only from its kept receipt, not while its state is unknown", async () => {
  const rows: PullsRows = {
    credits: credited(50),
    snapshots: [open(50, at("08:00:00"), "h50")],
    events: [
      {
        number: 50,
        id: "job:501",
        kind: "job",
        label: "build",
        outcome: "failure",
        native: at("12:00:00"),
        unknownFrom: at("11:00:00"),
        received: at("13:00:00"),
        revision: "h50",
        runId: "9",
      },
    ],
  };
  await publishRows(rows, ({ holds }) => {
    expect(holdOf(holds({ observedAt: at("12:30:00") }), 50)).toBeNull();
    expect(holdOf(holds({ observedAt: at("13:00:00") }), 50)).toEqual({
      kind: "check",
      label: "build",
      outcome: "failure",
      at: iso(at("12:00:00")),
      receivedAt: iso(at("13:00:00")),
      url: jobUrl(501),
    });
  });
});

test("only the newest attempt of a run on the head, with its jobs, decides a check hold", async () => {
  const attempt = (
    number: number,
    n: number,
    outcome: string,
    minute: string,
    received = `${minute}:30`
  ): EventRow => ({
    number,
    id: `attempt:${number}0:${n}`,
    kind: outcome === "queued" ? "request" : "attempt",
    label: "ci",
    outcome,
    native: at(`${minute}:00`),
    received: at(received),
    revision: `h${number}`,
    runId: `${number}0`,
    attempt: n,
  });
  const job = (
    number: number,
    n: number,
    outcome: string,
    minute: string,
    received = `${minute}:30`
  ): EventRow => ({
    number,
    id: `job:${number}${n}`,
    kind: "job",
    label: "build",
    outcome,
    native: at(`${minute}:00`),
    received: at(received),
    revision: `h${number}`,
    runId: `${number}0`,
    attempt: n,
  });
  const rows: PullsRows = {
    credits: credited(60, 61, 62, 63, 64),
    snapshots: [60, 61, 62, 63, 64].map((number) => open(number, at("08:00:00"), `h${number}`)),
    events: [
      attempt(60, 1, "failure", "09:00"),
      job(60, 1, "failure", "09:05"),
      attempt(60, 2, "success", "10:00"),
      job(60, 2, "success", "10:05"),
      attempt(61, 1, "success", "09:00"),
      attempt(61, 2, "failure", "10:00"),
      attempt(62, 1, "failure", "09:00"),
      attempt(62, 2, "queued", "10:00"),
      attempt(63, 1, "failure", "09:00", "10:30:00"),
      job(63, 1, "failure", "09:05", "10:35:00"),
      attempt(63, 2, "success", "10:00"),
      job(63, 2, "success", "10:05"),
      attempt(64, 1, "success", "09:00", "10:30:00"),
      attempt(64, 2, "failure", "10:00"),
    ],
  };
  await publishRows(rows, ({ holds }) => {
    const now = holds();
    expect(holdOf(now, 60)).toBeNull();
    expect(holdOf(now, 61)).toMatchObject({
      kind: "check",
      outcome: "failure",
      at: iso(at("10:00:00")),
    });
    expect(holdOf(now, 62)).toBeNull();
    const beforeRerun = holds({ observedAt: at("09:45:00") });
    expect(holdOf(beforeRerun, 60)).toMatchObject({ outcome: "failure", at: iso(at("09:05:00")) });
    expect(holdOf(beforeRerun, 61)).toBeNull();
    expect(holdOf(beforeRerun, 62)).toMatchObject({ outcome: "failure", at: iso(at("09:00:00")) });
    for (const observedAt of [generationTo, at("10:32:00")])
      expect(holdOf(holds({ observedAt }), 63)).toBeNull();
    for (const observedAt of [generationTo, at("10:20:00")])
      expect(holdOf(holds({ observedAt }), 64)).toMatchObject({
        kind: "check",
        outcome: "failure",
        at: iso(at("10:00:00")),
      });
  });
});

describe("a review hold", () => {
  const decision = (
    number: number,
    id: number,
    label: string,
    outcome: string,
    native: string | null,
    received: string
  ): EventRow => ({
    number,
    id: `${outcome === "dismissed" ? "dismissal" : "decision"}:${id}`,
    kind: "decision",
    label,
    outcome,
    native: native === null ? null : at(native),
    received: at(received),
  });
  const review = (number: number, label: string, id: number, native: string): PullHold => ({
    kind: "review",
    label,
    outcome: "changes_requested",
    at: iso(at(native)),
    receivedAt: iso(at(native) + 5_000),
    url: reviewUrl(number, id),
  });

  test("is a change request until its reviewer approves later or the review is dismissed", async () => {
    const rows: PullsRows = {
      credits: credited(10),
      snapshots: [open(10, at("08:00:00"), "h10")],
      events: [
        decision(10, 100, "alice", "changes_requested", "10:00:00", "10:00:05"),
        decision(10, 101, "alice", "approved", "12:00:00", "12:00:05"),
        decision(10, 200, "bob", "changes_requested", "13:00:00", "13:00:05"),
        decision(10, 200, "bob", "dismissed", null, "14:00:00"),
        decision(10, 302, "carol", "approved", "14:00:00", "14:00:05"),
        decision(10, 300, "carol", "changes_requested", "15:00:00", "15:00:05"),
        decision(10, 301, "dave", "approved", "16:00:00", "16:00:05"),
      ],
    };
    await publishRows(rows, ({ holds }) => {
      expect(holdOf(holds(), 10)).toEqual(review(10, "carol", 300, "15:00:00"));
      expect(holdOf(holds({ observedAt: at("11:00:00") }), 10)).toEqual(
        review(10, "alice", 100, "10:00:00")
      );
      expect(holdOf(holds({ observedAt: at("13:30:00") }), 10)).toEqual(
        review(10, "bob", 200, "13:00:00")
      );
      expect(holdOf(holds({ observedAt: at("14:30:00") }), 10)).toBeNull();
    });
  });

  test("a dismissal clears only its own review, not the reviewer's other change requests", async () => {
    const rows: PullsRows = {
      credits: credited(11),
      snapshots: [open(11, at("08:00:00"), "h11")],
      events: [
        decision(11, 110, "alice", "changes_requested", "10:00:00", "10:00:05"),
        decision(11, 111, "alice", "changes_requested", "11:00:00", "11:00:05"),
        decision(11, 111, "alice", "dismissed", null, "12:00:00"),
      ],
    };
    await publishRows(rows, ({ holds }) => {
      expect(holdOf(holds({ observedAt: at("11:30:00") }), 11)).toEqual(
        review(11, "alice", 111, "11:00:00")
      );
      for (const observedAt of [at("12:30:00"), generationTo])
        expect(holdOf(holds({ observedAt }), 11)).toEqual(review(11, "alice", 110, "10:00:00"));
    });
  });
});

describe("a queue hold", () => {
  const queue = (
    number: number,
    action: string,
    reason: string,
    native: string,
    received: string
  ): QueueRow => ({ number, action, reason, native: at(native), received: at(received) });

  test("is the latest queue action at the cutoff when it is a failed dequeue or a disabled auto-merge", async () => {
    const rows: PullsRows = {
      credits: credited(20),
      snapshots: [open(20, at("08:00:00"))],
      queue: [
        queue(20, "enqueued", "", "09:00:00", "09:00:05"),
        queue(20, "dequeued", "CI_FAILURE", "09:00:00", "09:30:00"),
        queue(20, "enqueued", "", "11:00:00", "11:00:05"),
        queue(20, "dequeued", "MERGE_CONFLICT", "11:00:00", "11:40:00"),
        queue(20, "auto_merge_enabled", "", "13:00:00", "13:00:05"),
        queue(20, "auto_merge_disabled", "Manually disabled by user", "14:00:00", "14:00:05"),
      ],
    };
    const hold = (label: string, outcome: string, received: string): PullHold => ({
      kind: "queue",
      label,
      outcome,
      at: null,
      receivedAt: iso(at(received)),
      url: pullUrl(20),
    });
    await publishRows(rows, ({ holds }) => {
      expect(holdOf(holds({ observedAt: at("10:00:00") }), 20)).toEqual(
        hold("CI_FAILURE", "dequeued", "09:30:00")
      );
      expect(holdOf(holds({ observedAt: at("11:30:00") }), 20)).toBeNull();
      expect(holdOf(holds({ observedAt: at("12:00:00") }), 20)).toEqual(
        hold("MERGE_CONFLICT", "dequeued", "11:40:00")
      );
      expect(holdOf(holds({ observedAt: at("13:30:00") }), 20)).toBeNull();
      expect(holdOf(holds(), 20)).toEqual(
        hold("Manually disabled by user", "auto_merge_disabled", "14:00:05")
      );
    });
  });

  test("has no native time, so it ranks and sorts by its receipt time", async () => {
    const failedJob = (number: number, minute: string): EventRow => ({
      number,
      id: `job:${number}1`,
      kind: "job",
      label: "build",
      outcome: "failure",
      native: at(`${minute}:00`),
      received: at(`${minute}:10`),
      revision: `h${number}`,
      runId: "9",
    });
    const rows: PullsRows = {
      credits: credited(36, 37),
      snapshots: [36, 37].flatMap((number) => [
        open(number, at("08:00:00"), `h${number}`),
        { ...open(number, at("08:00:00"), `h${number}`), received: at("20:00:00") },
      ]),
      queue: [queue(36, "dequeued", "CI_FAILURE", "09:00:00", "12:00:00")],
      events: [failedJob(36, "11:00"), failedJob(37, "11:30")],
    };
    await publishRows(rows, ({ holds }) => {
      for (const observedAt of [generationTo, at("12:30:00")]) {
        const result = holds({ observedAt });
        expect(holdOf(result, 36)).toEqual({
          kind: "queue",
          label: "CI_FAILURE",
          outcome: "dequeued",
          at: null,
          receivedAt: iso(at("12:00:00")),
          url: pullUrl(36),
        });
        expect(result.open.rows.map(({ number }) => number)).toEqual([36, 37]);
      }
    });
  });

  test("names only the dequeue reasons and auto-merge changes that stop a merge", async () => {
    const reasons: [number, string, string][] = [
      [21, "dequeued", "MANUAL"],
      [22, "dequeued", "MERGE"],
      [23, "auto_merge_disabled", "Pull request was closed"],
      [24, "dequeued", "CI_TIMEOUT"],
      [25, "dequeued", "INVALID_MERGE_COMMIT"],
      [26, "auto_merge_disabled", "Pull request was converted to draft"],
      [27, "dequeued", "CI_FAILURE"],
      [28, "dequeued", "MERGE_CONFLICT"],
    ];
    const rows: PullsRows = {
      credits: credited(...reasons.map(([number]) => number)),
      snapshots: reasons.map(([number]) => open(number, at("08:00:00"))),
      queue: reasons.map(([number, action, reason]) =>
        queue(number, action, reason, "10:00:00", "10:00:05")
      ),
    };
    await publishRows(rows, ({ holds }) => {
      const now = holds();
      expect(reasons.map(([number]) => [number, holdOf(now, number)?.label ?? null])).toEqual([
        [21, null],
        [22, null],
        [23, null],
        [24, "CI_TIMEOUT"],
        [25, "INVALID_MERGE_COMMIT"],
        [26, "Pull request was converted to draft"],
        [27, "CI_FAILURE"],
        [28, "MERGE_CONFLICT"],
      ]);
    });
  });
});

describe("c-holds", () => {
  const rows: PullsRows = {
    credits: credited(35),
    snapshots: [open(35, at("08:00:00"), "h35")],
    queue: [
      {
        number: 35,
        action: "dequeued",
        reason: "MERGE_CONFLICT",
        native: at("10:00:00"),
        received: at("10:00:07"),
      },
    ],
    events: [
      {
        number: 35,
        id: "job:351",
        kind: "job",
        label: "integration",
        outcome: "timed_out",
        native: at("12:00:00"),
        received: at("12:00:11"),
        revision: "h35",
        runId: "9",
      },
    ],
  };
  const older: PullHold = {
    kind: "queue",
    label: "MERGE_CONFLICT",
    outcome: "dequeued",
    at: null,
    receivedAt: iso(at("10:00:07")),
    url: pullUrl(35),
  };
  const newer: PullHold = {
    kind: "check",
    label: "integration",
    outcome: "timed_out",
    at: iso(at("12:00:00")),
    receivedAt: iso(at("12:00:11")),
    url: jobUrl(351),
  };

  test("the reader returns every field of the one record that holds, at each cutoff", async () => {
    await publishRows(rows, ({ holds }) => {
      expect(holdOf(holds(), 35)).toEqual(newer);
      expect(holdOf(holds({ observedAt: at("13:00:00") }), 35)).toEqual(newer);
      expect(holdOf(holds({ observedAt: at("11:00:00") }), 35)).toEqual(older);
      expect(holdOf(holds({ observedAt: at("09:00:00") }), 35)).toBeNull();
    });
  });

  test.each([
    ["all pull requests", false],
    ["each pull request by name", true],
  ])(
    "with both records removed, a new preparation of %s holds it by nothing",
    async (_, prepareEach) => {
      await publishRows(rows, async ({ holds, republish }) => {
        expect(holdOf(holds(), 35)).toEqual(newer);
        await republish({ ...rows, queue: [], events: [], prepareEach });
        for (const observedAt of [generationTo, at("13:00:00"), at("11:00:00")])
          expect(holdOf(holds({ observedAt }), 35)).toBeNull();
      });
    }
  );

  test.each([
    ["all pull requests", false],
    ["each pull request by name", true],
  ])("a new preparation of %s prepares the hold its records give", async (_, prepareEach) => {
    await publishRows({ ...rows, prepareEach }, async ({ db, holds }) => {
      expect(holdOf(holds(), 35)).toEqual(newer);
      db.run("DELETE FROM pulls_event; DELETE FROM pulls_queue");
      expect(holdOf(holds(), 35)).toEqual(newer);
    });
  });
});

test("several holds show the one with the latest native time, or receipt time when it has none", async () => {
  const rows: PullsRows = {
    credits: credited(30, 31),
    snapshots: [open(30, at("08:00:00"), "h30"), open(31, at("08:00:00"), "h31")],
    events: [
      {
        number: 30,
        id: "job:301",
        kind: "job",
        label: "build",
        outcome: "failure",
        native: at("10:00:00"),
        received: at("10:05:00"),
        revision: "h30",
        runId: "9",
      },
      {
        number: 30,
        id: "decision:3001",
        kind: "decision",
        label: "eve",
        outcome: "changes_requested",
        native: at("12:00:00"),
        received: at("12:00:05"),
      },
      {
        number: 31,
        id: "job:311",
        kind: "job",
        label: "undated",
        outcome: "failure",
        native: null,
        received: at("13:00:00"),
        revision: "h31",
        runId: "9",
      },
      {
        number: 31,
        id: "decision:3101",
        kind: "decision",
        label: "eve",
        outcome: "changes_requested",
        native: at("12:00:00"),
        received: at("12:00:05"),
      },
    ],
    queue: [
      {
        number: 30,
        action: "dequeued",
        reason: "CI_FAILURE",
        native: at("11:00:00"),
        received: at("11:30:00"),
      },
    ],
  };
  await publishRows(rows, ({ holds }) => {
    const now = holds();
    expect(holdOf(now, 30)).toEqual({
      kind: "review",
      label: "eve",
      outcome: "changes_requested",
      at: iso(at("12:00:00")),
      receivedAt: iso(at("12:00:05")),
      url: reviewUrl(30, 3001),
    });
    expect(holdOf(now, 31)).toEqual({
      kind: "check",
      label: "undated",
      outcome: "failure",
      at: null,
      receivedAt: iso(at("13:00:00")),
      timeReason: expect.stringMatching(/completion/i),
      url: jobUrl(311),
    });
    expect(holdOf(holds({ observedAt: at("11:45:00") }), 30)).toMatchObject({
      kind: "queue",
      label: "CI_FAILURE",
    });
  });
});

test("a pull request with no record after the cutoff takes its prepared hold, and one with a later record reads its records", async () => {
  const rows: PullsRows = {
    credits: credited(38),
    snapshots: [
      open(38, at("08:00:00"), "h38"),
      { ...open(38, at("08:00:00"), "h38"), received: at("14:00:00") },
    ],
    events: [
      {
        number: 38,
        id: "job:381",
        kind: "job",
        label: "build",
        outcome: "failure",
        native: at("12:00:00"),
        received: at("12:00:10"),
        revision: "h38",
        runId: "9",
      },
    ],
  };
  await publishRows(rows, ({ db, holds }) => {
    const prepared = holdOf(holds(), 38);
    expect(prepared).toMatchObject({ kind: "check", label: "build" });
    expect(holdOf(holds({ observedAt: at("13:00:00") }), 38)).toEqual(prepared);
    db.run("DELETE FROM pulls_event");
    expect(holdOf(holds(), 38)).toEqual(prepared);
    expect(holdOf(holds({ observedAt: at("15:00:00") }), 38)).toEqual(prepared);
    expect(holdOf(holds({ observedAt: at("13:00:00") }), 38)).toBeNull();
  });
});

test("a pull request the census merges after an earlier cutoff is open there with its hold", async () => {
  const rows: PullsRows = {
    credits: [{ number: 39, terminal: "merged", terminalAt: at("20:00:00") }],
    snapshots: [open(39, at("08:00:00"), "h39")],
    events: [
      {
        number: 39,
        id: "job:391",
        kind: "job",
        label: "build",
        outcome: "failure",
        native: at("12:00:00"),
        received: at("12:00:10"),
        revision: "h39",
        runId: "9",
      },
    ],
  };
  await publishRows(rows, ({ holds }) => {
    expect(holds().merged.rows.map(({ number }) => number)).toEqual([39]);
    expect(holdOf(holds({ observedAt: at("13:00:00") }), 39)).toEqual({
      kind: "check",
      label: "build",
      outcome: "failure",
      at: iso(at("12:00:00")),
      receivedAt: iso(at("12:00:10")),
      url: jobUrl(391),
    });
  });
});

test("a call with a limit above the default page returns every row with no continuation", async () => {
  const numbers = Array.from({ length: 60 }, (_, i) => 100 + i);
  const rows: PullsRows = {
    credits: credited(...numbers),
    snapshots: numbers.map((number) => open(number, at("08:00:00"), `h${number}`)),
  };
  await publishRows(rows, ({ holds }) => {
    const paged = holds();
    expect(paged.open.rows).toHaveLength(pageSize);
    expect(paged.open.next).not.toBeNull();
    const all = holds({ limit: Number.MAX_SAFE_INTEGER });
    expect(all.open.rows.map(({ number }) => number).sort()).toEqual(numbers);
    expect(all.open.next).toBeNull();
  });
});

test("each open row carries the newest review decision at the cutoff, and null when none is recorded", async () => {
  const decision = (outcome: string, minute: string, id: number): EventRow => ({
    number: 70,
    id: `decision:${id}`,
    kind: "decision",
    label: "reviewer",
    outcome,
    native: at(minute),
    received: at(minute) + 5_000,
  });
  const rows: PullsRows = {
    credits: credited(70, 71),
    snapshots: [open(70, at("08:00:00"), "h70"), open(71, at("08:00:00"), "h71")],
    events: [decision("changes_requested", "09:00:00", 701), decision("approved", "10:00:00", 702)],
  };
  await publishRows(rows, ({ holds }) => {
    const decisionOf = (list: ReturnType<typeof holds>, number: number) =>
      list.open.rows.find((row) => row.number === number)?.decision;
    expect(decisionOf(holds(), 70)).toBe("approved");
    expect(decisionOf(holds({ observedAt: at("09:30:00") }), 70)).toBe("changes_requested");
    expect(decisionOf(holds(), 71)).toBeNull();
  });
});
