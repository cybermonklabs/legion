import type { Database } from "bun:sqlite";
import { describe, expect, test } from "bun:test";
import assert from "node:assert/strict";
import type { Coverage, Selection } from "../../../shared/contract";
import { createHandler, HttpError } from "../../http";
import type { RefreshStep } from "../../model";
import { withSelection } from "../../selection";
import type { StoreReader } from "../../sources/store";
import type { Sources } from "../../sources/types";
import { registerSurfaces } from "../../surface-registry";
import { pullsListSchema } from "./contract";
import { type PullHold, type PullHolds, readPullHolds } from "./holds";
import { migrations, routes } from "./index";
import { preparePulls } from "./schema";

const ms = Date.parse;
const repo = "cybermonklabs/legion";
const alpha = "cybermonklabs/alpha";
const generationFrom = ms("2026-12-22T21:03:41.187Z");
const generationTo = ms("2026-12-23T21:03:41.187Z");
const at = (clock: string) => ms(`2026-12-23T${clock}Z`);
const iso = (time: number) => new Date(time).toISOString();
const pullUrl = (number: number, name = repo) => `https://github.com/${name}/pull/${number}`;
const jobUrl = (id: number) => `https://github.com/${repo}/actions/runs/9/job/${id}`;
const reviewUrl = (number: number, id: number) =>
  `https://github.com/${repo}/pull/${number}#pullrequestreview-${id}`;
const headers = { "Tailscale-User-Login": "tester@example.com" };
const root: Selection = { scope: { kind: "roots", roots: ["INFRA-8087"] }, window: { hours: 24 } };

type Credit = {
  repo?: string;
  number: number;
  issue?: string;
  project?: string;
  terminal?: "merged" | "closed";
  terminalAt?: number;
};
type Snapshot = {
  repo?: string;
  number: number;
  title?: string | null;
  state: string;
  updated: number | null;
  received: number;
  head?: string | null;
};
type Event = {
  number: number;
  id: string;
  kind: string;
  label?: string;
  outcome: string | null;
  native: number | null;
  received: number;
  visible?: number;
  until?: number | null;
  revision?: string | null;
  runId?: string;
  attempt?: number;
  unknownFrom?: number;
};
type Queue = {
  repo?: string;
  number: number;
  action: string;
  reason?: string;
  native: number | null;
  received: number;
};
type Rows = { credits: Credit[]; snapshots?: Snapshot[]; events?: Event[]; queue?: Queue[] };
type Options = Parameters<typeof readPullHolds>[2];

const sources: Sources = {
  async *issues() {
    yield {
      key: "INFRA-8087",
      project: "INFRA",
      title: "Known issue",
      status: "in_progress",
      ancestors: ["INFRA-20"],
    };
  },
  async *memberships() {},
  async *activity() {},
  async *intervals() {},
  async *markers() {},
  async coverage() {
    return [];
  },
  async transcript() {
    return [];
  },
};

const store: StoreReader = async function* () {
  yield* [];
  throw new Error("Holds tests read only the read model.");
};

const credited = (...numbers: number[]): Credit[] => numbers.map((number) => ({ number }));
const open = (number: number, updated: number | null, head: string | null = null): Snapshot => ({
  number,
  state: "open",
  updated,
  received: (updated ?? at("08:00:00")) + 5_000,
  head,
});

function write(rows: Rows): RefreshStep {
  return {
    surface: "pulls",
    async prepare(cut) {
      return (db, generation) => {
        db.run(
          "DELETE FROM pulls_credit; DELETE FROM pulls_snapshot; DELETE FROM pulls_event; DELETE FROM pulls_queue;"
        );
        const credit = db.query(`INSERT INTO pulls_credit
          (repo, number, issue_key, project, terminal, terminal_at) VALUES (?, ?, ?, ?, ?, ?)`);
        for (const row of rows.credits)
          credit.run(
            row.repo ?? repo,
            row.number,
            row.issue ?? "INFRA-8087",
            row.project ?? "INFRA",
            row.terminal ?? null,
            row.terminalAt ?? null
          );
        const snapshot = db.query(`INSERT INTO pulls_snapshot
          (repo, number, id, title, search, state, updated, received, head_sha)
          VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`);
        for (const row of rows.snapshots ?? []) {
          const name = row.repo ?? repo;
          snapshot.run(
            name,
            row.number,
            `fact-${row.number}-${row.received}`,
            row.title ?? null,
            `${name}#${row.number} ${row.title ?? ""}`.toLowerCase(),
            row.state,
            row.updated,
            row.received,
            row.head ?? null
          );
        }
        const event = db.query(`INSERT INTO pulls_event
          (repo, number, undated, timeline, id, visible, received, until, unknown_from, kind, label,
            outcome, revision, run_id, attempt)
          VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`);
        for (const row of rows.events ?? [])
          event.run(
            repo,
            row.number,
            row.native === null ? 1 : 0,
            row.native ?? row.received,
            row.id,
            row.visible ?? row.received,
            row.received,
            row.until ?? null,
            row.unknownFrom ?? null,
            row.kind,
            row.label ?? "label",
            row.outcome,
            row.revision ?? null,
            row.runId ?? null,
            row.attempt ?? null
          );
        const queue = db.query(`INSERT INTO pulls_queue
          (repo, number, id, action, reason, native, received) VALUES (?, ?, ?, ?, ?, ?, ?)`);
        for (const row of rows.queue ?? [])
          queue.run(
            row.repo ?? repo,
            row.number,
            `fact-queue-${row.number}-${row.received}`,
            row.action,
            row.reason ?? "",
            row.native,
            row.received
          );
        const observedAt = cut.observedAt ?? cut.to;
        preparePulls(db, { generation, captured: observedAt, observedAt }, "all");
        return undefined;
      };
    },
  };
}

type Fixture = {
  generation: string;
  db: Database;
  holds(options?: Partial<Options>, selection?: Selection): PullHolds;
  /** The coverage the selection itself reports, then the holds. */
  withBase(options?: Partial<Options>): [Coverage[], PullHolds];
  pullsCoverage(params?: Record<string, string>): Promise<Coverage[]>;
  republish(): Promise<void>;
};

async function fixture(rows: Rows, use: (fixture: Fixture) => Promise<void> | void) {
  const registry = registerSurfaces([{ routes, migrations, refresh: () => [write(rows)] }], store);
  const writer = registry.openWriter(":memory:");
  const publish = () =>
    writer.refresh(
      sources,
      { from: generationFrom, to: generationTo, observedAt: generationTo },
      new AbortController().signal
    );
  try {
    const { id: generation } = await publish();
    const handler = createHandler(registry.routes({ model: writer, sources }));
    const withBase = (
      options: Partial<Options> = {},
      selection: Selection = root
    ): [Coverage[], PullHolds] =>
      withSelection(writer, selection, (read) => [
        read.receipt.coverage,
        readPullHolds(writer.db, read, { observedAt: read.observedAt, ...options }),
      ]);
    await use({
      generation,
      db: writer.db,
      holds: (options, selection) => withBase(options, selection)[1],
      withBase,
      async pullsCoverage(params = {}) {
        const search = new URLSearchParams({ root: "INFRA-8087", hours: "24", ...params });
        const response = await handler(
          new Request(`http://localhost/api/pulls?${search}`, { headers })
        );
        const body: unknown = await response.json();
        assert.equal(response.status, 200, JSON.stringify(body));
        return pullsListSchema.parse(body).receipt.coverage;
      },
      async republish() {
        await publish();
      },
    });
  } finally {
    writer.close();
  }
}

function holdOf(result: PullHolds, number: number, name = repo): PullHold | null {
  const row = result.open.rows.find((pull) => pull.repo === name && pull.number === number);
  assert(row, `${name}#${number} is not an open pull request at this cutoff.`);
  return row.hold;
}

function refusal(read: () => unknown) {
  try {
    read();
  } catch (error) {
    if (error instanceof HttpError) return [error.status, error.code];
    throw error;
  }
  throw new Error("The read was not refused.");
}

describe("a check hold", () => {
  const rows: Rows = {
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
    await fixture(rows, ({ holds }) => {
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
    await fixture(rows, ({ holds }) => {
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
  const rows: Rows = {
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
  await fixture(rows, ({ holds }) => {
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
  const attempt = (number: number, n: number, outcome: string, minute: string): Event => ({
    number,
    id: `attempt:${number}0:${n}`,
    kind: outcome === "queued" ? "request" : "attempt",
    label: "ci",
    outcome,
    native: at(`${minute}:00`),
    received: at(`${minute}:30`),
    revision: `h${number}`,
    runId: `${number}0`,
    attempt: n,
  });
  const job = (number: number, n: number, outcome: string, minute: string): Event => ({
    number,
    id: `job:${number}${n}`,
    kind: "job",
    label: "build",
    outcome,
    native: at(`${minute}:00`),
    received: at(`${minute}:30`),
    revision: `h${number}`,
    runId: `${number}0`,
    attempt: n,
  });
  const rows: Rows = {
    credits: credited(60, 61, 62),
    snapshots: [60, 61, 62].map((number) => open(number, at("08:00:00"), `h${number}`)),
    events: [
      attempt(60, 1, "failure", "09:00"),
      job(60, 1, "failure", "09:05"),
      attempt(60, 2, "success", "10:00"),
      job(60, 2, "success", "10:05"),
      attempt(61, 1, "success", "09:00"),
      attempt(61, 2, "failure", "10:00"),
      attempt(62, 1, "failure", "09:00"),
      attempt(62, 2, "queued", "10:00"),
    ],
  };
  await fixture(rows, ({ holds }) => {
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
  });
});

test("a change request holds until its reviewer approves later or the review is dismissed", async () => {
  const decision = (
    id: number,
    label: string,
    outcome: string,
    native: number | null,
    received: number
  ): Event => ({
    number: 10,
    id: `${outcome === "dismissed" ? "dismissal" : "decision"}:${id}`,
    kind: "decision",
    label,
    outcome,
    native,
    received,
  });
  const rows: Rows = {
    credits: credited(10),
    snapshots: [open(10, at("08:00:00"), "h10")],
    events: [
      decision(100, "alice", "changes_requested", at("10:00:00"), at("10:00:05")),
      decision(101, "alice", "approved", at("12:00:00"), at("12:00:05")),
      decision(200, "bob", "changes_requested", at("13:00:00"), at("13:00:05")),
      decision(200, "bob", "dismissed", null, at("14:00:00")),
      decision(302, "carol", "approved", at("14:00:00"), at("14:00:05")),
      decision(300, "carol", "changes_requested", at("15:00:00"), at("15:00:05")),
      decision(301, "dave", "approved", at("16:00:00"), at("16:00:05")),
    ],
  };
  const review = (label: string, id: number, native: string): PullHold => ({
    kind: "review",
    label,
    outcome: "changes_requested",
    at: iso(at(native)),
    receivedAt: iso(at(native) + 5_000),
    url: reviewUrl(10, id),
  });
  await fixture(rows, ({ holds }) => {
    expect(holdOf(holds(), 10)).toEqual(review("carol", 300, "15:00:00"));
    expect(holdOf(holds({ observedAt: at("11:00:00") }), 10)).toEqual(
      review("alice", 100, "10:00:00")
    );
    expect(holdOf(holds({ observedAt: at("13:30:00") }), 10)).toEqual(
      review("bob", 200, "13:00:00")
    );
    expect(holdOf(holds({ observedAt: at("14:30:00") }), 10)).toBeNull();
  });
});

describe("a queue hold", () => {
  const queue = (
    number: number,
    action: string,
    reason: string,
    native: string,
    received: string
  ) => ({ number, action, reason, native: at(native), received: at(received) }) satisfies Queue;

  test("is the latest queue action at the cutoff when it is a failed dequeue or a disabled auto-merge", async () => {
    const rows: Rows = {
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
    await fixture(rows, ({ holds }) => {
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
    const rows: Rows = {
      credits: credited(36, 37),
      snapshots: [
        open(36, at("08:00:00"), "h36"),
        open(37, at("08:00:00"), "h37"),
        { ...open(36, at("08:00:00"), "h36"), received: at("20:00:00") },
        { ...open(37, at("08:00:00"), "h37"), received: at("20:00:00") },
      ],
      queue: [
        {
          number: 36,
          action: "dequeued",
          reason: "CI_FAILURE",
          native: at("09:00:00"),
          received: at("12:00:00"),
        },
      ],
      events: [
        {
          number: 36,
          id: "job:361",
          kind: "job",
          label: "build",
          outcome: "failure",
          native: at("11:00:00"),
          received: at("11:00:10"),
          revision: "h36",
          runId: "9",
        },
        {
          number: 37,
          id: "job:371",
          kind: "job",
          label: "build",
          outcome: "failure",
          native: at("11:30:00"),
          received: at("11:30:10"),
          revision: "h37",
          runId: "9",
        },
      ],
    };
    await fixture(rows, ({ holds }) => {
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
    const rows: Rows = {
      credits: credited(...reasons.map(([number]) => number)),
      snapshots: reasons.map(([number]) => open(number, at("08:00:00"))),
      queue: reasons.map(([number, action, reason]) =>
        queue(number, action, reason, "10:00:00", "10:00:05")
      ),
    };
    await fixture(rows, ({ holds }) => {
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

test("c-holds: the reader returns every field of the one record that holds, at each cutoff", async () => {
  const rows: Rows = {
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
  await fixture(rows, ({ holds }) => {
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
    expect(holdOf(holds(), 35)).toEqual(newer);
    expect(holdOf(holds({ observedAt: at("13:00:00") }), 35)).toEqual(newer);
    expect(holdOf(holds({ observedAt: at("11:00:00") }), 35)).toEqual(older);
    expect(holdOf(holds({ observedAt: at("09:00:00") }), 35)).toBeNull();
  });
});

describe("several holds", () => {
  const rows: Rows = {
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

  test("show the one with the latest native time, or receipt time when it has none", async () => {
    await fixture(rows, ({ holds }) => {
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
        url: jobUrl(311),
      });
      expect(holdOf(holds({ observedAt: at("11:45:00") }), 30)).toMatchObject({
        kind: "queue",
        label: "CI_FAILURE",
      });
    });
  });
});

describe("the open list", () => {
  const rows: Rows = {
    credits: [...credited(40, 41, 42, 43, 44, 45, 46, 47, 48), { repo: alpha, number: 99 }],
    snapshots: [
      open(40, at("08:00:00")),
      { ...open(41, at("08:00:00"), "h41"), state: "draft", title: "Draft change" },
      open(42, at("15:00:00")),
      open(43, at("13:00:00")),
      open(44, at("15:00:00")),
      { ...open(45, at("09:00:00")), state: "merged" },
      { ...open(46, at("09:00:00")), state: "closed" },
      open(47, at("08:00:00")),
      open(48, null),
      { ...open(99, at("08:00:00")), repo: alpha },
    ],
    events: [
      {
        number: 41,
        id: "job:411",
        kind: "job",
        label: "build",
        outcome: "failure",
        native: at("12:00:00"),
        received: at("12:00:05"),
        revision: "h41",
        runId: "9",
      },
    ],
    queue: [
      {
        number: 40,
        action: "dequeued",
        reason: "CI_FAILURE",
        native: at("10:00:00"),
        received: at("10:00:05"),
      },
      {
        number: 47,
        action: "dequeued",
        reason: "MERGE_CONFLICT",
        native: at("10:00:00"),
        received: at("10:00:05"),
      },
      {
        repo: alpha,
        number: 99,
        action: "dequeued",
        reason: "CI_FAILURE",
        native: at("10:00:00"),
        received: at("10:00:05"),
      },
    ],
  };

  test("puts held pull requests first by hold time, then the rest by last update", async () => {
    await fixture(rows, ({ holds }) => {
      const { open: list } = holds();
      expect(list.rows.map((row) => `${row.repo}#${row.number}`)).toEqual([
        `${repo}#41`,
        `${alpha}#99`,
        `${repo}#40`,
        `${repo}#47`,
        `${repo}#42`,
        `${repo}#44`,
        `${repo}#43`,
        `${repo}#48`,
      ]);
      expect([list.total, list.held, list.next]).toEqual([8, 4, null]);
      expect(list.rows[0]).toEqual({
        repo,
        number: 41,
        title: "Draft change",
        draft: true,
        issueKeys: ["INFRA-8087"],
        updatedAt: iso(at("08:00:00")),
        url: pullUrl(41),
        hold: {
          kind: "check",
          label: "build",
          outcome: "failure",
          at: iso(at("12:00:00")),
          receivedAt: iso(at("12:00:05")),
          url: jobUrl(411),
        },
      });
      expect(list.rows.find((row) => row.number === 48)).toMatchObject({
        draft: false,
        updatedAt: null,
        hold: null,
      });
    });
  });

  test("reads the same lists at an earlier cutoff, from the receipts of pull requests changed after it, as at the generation cutoff", async () => {
    const repeats = (rows.snapshots ?? []).map((row) => ({ ...row, received: generationTo }));
    await fixture({ ...rows, snapshots: [...(rows.snapshots ?? []), ...repeats] }, ({ holds }) => {
      const prepared = holds();
      const computed = holds({ observedAt: generationTo - 1 });
      expect(computed.open).toEqual(prepared.open);
      expect(computed.merged).toEqual(prepared.merged);
    });
  });
});

describe("the merged list", () => {
  const rows: Rows = {
    credits: [
      { number: 60, terminal: "merged", terminalAt: at("12:00:00") },
      { number: 61 },
      { number: 62, terminal: "merged", terminalAt: at("11:00:00") },
      { number: 63, terminal: "merged", terminalAt: ms("2026-12-22T20:00:00Z") },
      { number: 64, terminal: "merged", terminalAt: generationTo },
      { number: 66, terminal: "closed", terminalAt: at("10:00:00") },
      { number: 67 },
    ],
    snapshots: [
      open(60, at("09:00:00")),
      { ...open(60, at("12:00:30")), state: "merged" },
      { ...open(60, at("13:00:00")), state: "merged" },
      { ...open(61, at("10:00:00")), title: "Merge me" },
      { ...open(61, at("11:00:00")), state: "merged", title: "Merge me" },
      { ...open(61, at("12:00:00")), state: "merged", title: "Merge me" },
      { ...open(61, at("14:00:00")), state: "merged", title: "Merge me" },
      { ...open(66, at("10:00:00")), state: "closed" },
      open(67, at("10:00:00")),
    ],
  };
  const merged = (result: PullHolds) =>
    result.merged.rows.map(({ number, mergedAt }) => [number, mergedAt]);

  test("lists merges in [since, window end) by census time, else the first merged snapshot's update", async () => {
    await fixture(rows, ({ holds }) => {
      const now = holds();
      expect(merged(now)).toEqual([
        [61, iso(at("11:00:00"))],
        [62, iso(at("11:00:00"))],
        [60, iso(at("12:00:00"))],
      ]);
      expect([now.merged.total, now.merged.next]).toEqual([3, null]);
      expect(now.merged.rows[0]).toEqual({
        repo,
        number: 61,
        title: "Merge me",
        issueKeys: ["INFRA-8087"],
        mergedAt: iso(at("11:00:00")),
        url: pullUrl(61),
      });
      expect(merged(holds({ since: at("11:00:00") })).map(([number]) => number)).toEqual([
        61, 62, 60,
      ]);
      expect(merged(holds({ since: at("11:00:00") + 1 })).map(([number]) => number)).toEqual([60]);
      expect(
        merged(holds({ since: ms("2026-12-22T19:00:00Z") })).map(([number]) => number)
      ).toEqual([63, 61, 62, 60]);
    });
  });

  test("uses only GitHub pull states at an earlier cutoff", async () => {
    await fixture(rows, ({ holds }) => {
      const before = holds({ observedAt: at("11:30:00") });
      expect(merged(before)).toEqual([[61, iso(at("11:00:00"))]]);
      expect(before.open.rows.map(({ number }) => number).sort()).toEqual([60, 67]);
      expect(merged(holds({ observedAt: at("13:00:00") }))).toEqual([
        [61, iso(at("11:00:00"))],
        [60, iso(at("12:00:30"))],
      ]);
      expect(merged(holds({ observedAt: at("14:30:00") }))).toEqual([
        [61, iso(at("11:00:00"))],
        [60, iso(at("12:00:30"))],
      ]);
    });
  });
});

describe("pages", () => {
  const openNumbers = Array.from({ length: 54 }, (_, i) => 100 + i);
  const mergedNumbers = Array.from({ length: 53 }, (_, i) => 200 + i);
  const updated = (number: number) =>
    number === 153 ? null : at("08:00:00") + Math.floor((number - 100) / 2) * 60_000;
  const holdAt: Record<number, number> = {
    100: at("07:00:00"),
    101: at("07:00:00"),
    102: at("07:30:00"),
  };
  const mergedAt = (number: number) => at("09:00:00") + Math.floor((number - 200) / 2) * 60_000;
  const rows: Rows = {
    credits: [
      ...credited(...openNumbers),
      ...mergedNumbers.map((number) => ({
        number,
        terminal: "merged" as const,
        terminalAt: mergedAt(number),
      })),
    ],
    snapshots: openNumbers.map((number) => open(number, updated(number))),
    queue: Object.entries(holdAt).map(([number, time]) => ({
      number: Number(number),
      action: "dequeued",
      reason: "CI_FAILURE",
      native: time,
      received: time + 5_000,
    })),
  };
  const openOrder = [...openNumbers].sort((a, b) => {
    const held = Number(b in holdAt) - Number(a in holdAt);
    if (held !== 0) return held;
    const ta = holdAt[a] ?? updated(a);
    const tb = holdAt[b] ?? updated(b);
    if (ta !== tb) return ta === null ? 1 : tb === null ? -1 : tb - ta;
    return a - b;
  });
  const mergedOrder = [...mergedNumbers].sort((a, b) => mergedAt(a) - mergedAt(b) || a - b);

  test("hold 50 rows by default and at most, and continue one list at a time", async () => {
    await fixture(rows, ({ holds }) => {
      const first = holds();
      expect(first.open.rows.map(({ number }) => number)).toEqual(openOrder.slice(0, 50));
      expect(first.merged.rows.map(({ number }) => number)).toEqual(mergedOrder.slice(0, 50));
      expect([first.open.total, first.open.held, first.merged.total]).toEqual([54, 3, 53]);
      expect(holds({ limit: 500 }).open.rows).toHaveLength(50);
      assert(first.open.next && first.merged.next, "Both lists must continue.");
      const opened = holds({ openAfter: first.open.next });
      expect(opened.open.rows.map(({ number }) => number)).toEqual(openOrder.slice(50));
      expect(opened.open.next).toBeNull();
      expect(opened.merged).toEqual({ rows: [], next: null, total: 53 });
      const merged = holds({ mergedAfter: first.merged.next });
      expect(merged.merged.rows.map(({ number }) => number)).toEqual(mergedOrder.slice(50));
      expect(merged.merged.next).toBeNull();
      expect(merged.open).toEqual({ rows: [], next: null, total: 54, held: 3 });
    });
  });

  test("walk each whole list in small pages across ties, the held boundary and an unknown update", async () => {
    await fixture(rows, ({ holds }) => {
      const walk = (list: "open" | "merged", limit: number) => {
        const seen: number[] = [];
        let after: string | null | undefined;
        do {
          const page = holds({ limit, ...(after ? { [`${list}After`]: after } : {}) })[list];
          seen.push(...page.rows.map(({ number }) => number));
          after = page.next;
        } while (after);
        return seen;
      };
      for (const limit of [2, 3]) {
        expect(walk("open", limit)).toEqual(openOrder);
        expect(walk("merged", limit)).toEqual(mergedOrder);
      }
    });
  });

  test("refuse a continuation from another generation with 409 and from another selection with 400", async () => {
    await fixture(rows, async ({ holds, republish }) => {
      const first = holds({ limit: 2 });
      const openNext = first.open.next;
      const mergedNext = first.merged.next;
      assert(openNext && mergedNext, "Both lists must continue.");
      const invalid = [400, "invalid_cursor"];
      expect(refusal(() => holds({ openAfter: "not-a-token" }))).toEqual(invalid);
      expect(refusal(() => holds({ mergedAfter: openNext }))).toEqual(invalid);
      expect(refusal(() => holds({ openAfter: openNext, mergedAfter: mergedNext }))).toEqual(
        invalid
      );
      expect(refusal(() => holds({ openAfter: openNext, since: at("10:00:00") }))).toEqual(invalid);
      expect(refusal(() => holds({ openAfter: openNext, observedAt: at("20:00:00") }))).toEqual(
        invalid
      );
      expect(
        refusal(() =>
          holds(
            { openAfter: openNext },
            { scope: { kind: "project", project: "INFRA" }, window: { hours: 24 } }
          )
        )
      ).toEqual(invalid);
      const since = at("10:00:00");
      const sinceNext = holds({ limit: 2, since }).open.next;
      assert(sinceNext, "The open list must continue.");
      expect(
        refusal(() =>
          holds(
            { openAfter: sinceNext, since },
            { ...root, window: { from: iso(at("00:00:00")), to: iso(at("20:00:00")) } }
          )
        )
      ).toEqual(invalid);
      expect(holds({ openAfter: openNext, limit: 2 }).open.rows).toHaveLength(2);
      await republish();
      expect(refusal(() => holds({ openAfter: openNext }))).toEqual([409, "stale_generation"]);
      expect(refusal(() => holds({ mergedAfter: mergedNext }))).toEqual([409, "stale_generation"]);
    });
  });
});

test("scope selects the credited pull requests and their credited issues in scope", async () => {
  const rows: Rows = {
    credits: [
      { number: 70 },
      { number: 70, issue: "VLX-1", project: "VLX" },
      { number: 71, issue: "VLX-2", project: "VLX" },
    ],
    snapshots: [open(70, at("08:00:00")), open(71, at("09:00:00"))],
  };
  const keys = (result: PullHolds) =>
    result.open.rows.map(({ number, issueKeys }) => [number, issueKeys]);
  await fixture(rows, ({ holds }) => {
    expect(keys(holds())).toEqual([[70, ["INFRA-8087"]]]);
    const project: Selection = {
      scope: { kind: "project", project: "VLX" },
      window: { hours: 24 },
    };
    expect(keys(holds({}, project))).toEqual([
      [71, ["VLX-2"]],
      [70, ["VLX-1"]],
    ]);
    const ancestor: Selection = { ...root, scope: { kind: "roots", roots: ["INFRA-20"] } };
    expect(keys(holds({}, ancestor))).toEqual([[70, ["INFRA-8087"]]]);
    const other: Selection = { ...root, scope: { kind: "roots", roots: ["INFRA-6331"] } };
    expect(holds({}, other).open.total).toBe(0);
  });
});

test("coverage is the Pulls coverage /api/pulls adds to its receipt at the same cutoff", async () => {
  const rows: Rows = {
    credits: credited(80, 81),
    snapshots: [open(80, at("09:00:00"), "h80"), open(81, at("15:00:00"), "h81")],
    events: [
      {
        number: 80,
        id: "review:1",
        kind: "review",
        outcome: "approved",
        native: at("10:00:00"),
        received: at("10:00:05"),
      },
      {
        number: 81,
        id: "review:2",
        kind: "review",
        outcome: "approved",
        native: at("16:00:00"),
        received: at("16:00:05"),
      },
      {
        number: 80,
        id: "job:3",
        kind: "job",
        outcome: "failure",
        native: at("11:00:00"),
        received: at("11:00:05"),
        revision: "h80",
      },
    ],
  };
  await fixture(rows, async ({ withBase, pullsCoverage }) => {
    for (const observedAt of [generationTo, at("12:00:00")]) {
      const [base, holds] = withBase({ observedAt });
      expect(holds.coverage.length).toBeGreaterThan(0);
      expect([...base, ...holds.coverage]).toEqual(
        await pullsCoverage({ observedAt: iso(observedAt) })
      );
    }
  });
});

test("a cutoff after the generation's, an invalid since or an invalid limit is refused", async () => {
  await fixture({ credits: credited(90), snapshots: [open(90, at("08:00:00"))] }, ({ holds }) => {
    expect(refusal(() => holds({ observedAt: generationTo + 1 }))).toEqual([
      400,
      "invalid_observation",
    ]);
    expect(refusal(() => holds({ since: Number.NaN }))).toEqual([400, "invalid_parameter"]);
    expect(refusal(() => holds({ limit: 0 }))).toEqual([400, "invalid_parameter"]);
    expect(refusal(() => holds({ limit: 1.5 }))).toEqual([400, "invalid_parameter"]);
  });
});
