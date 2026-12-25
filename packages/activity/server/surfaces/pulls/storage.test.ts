import type { Database } from "bun:sqlite";
import { describe, expect, test } from "bun:test";
import type { TimeRange as Cut, RefreshStep } from "../../model";
import type { Params, StoreReader } from "../../sources/store";
import type { Sources } from "../../sources/types";
import { registerSurfaces } from "../../surface-registry";
import { migrations } from "./schema";
import { type Credit, queueActions } from "./source";
import { refresh } from "./storage";

const repo = "example/widgets";
const start = Date.parse("2026-12-20T00:00:00.000Z");
const minute = 60_000;
const hour = 60 * minute;
const at = (minutes: number) => start + minutes * minute;

type Row = { repo: string; receivedAt: number; writtenAt?: number } & Record<string, unknown>;
type Data = { credits: Credit[]; github: Row[]; runs: Row[]; checks: Row[]; jobs: Row[] };

const empty = (): Data => ({ credits: [], github: [], runs: [], checks: [], jobs: [] });
const credit = (number: number, overrides: Partial<Credit> = {}): Credit => ({
  repo,
  number,
  issueKey: `DEMO-${number}`,
  project: "DEMO",
  terminal: null,
  terminalAt: null,
  ...overrides,
});
const pr = (number: number, receivedAt: number, outcome: string, overrides: object = {}): Row => ({
  repo,
  number,
  kind: "pr",
  id: `delivery-${number}-${receivedAt}`,
  action: "edited",
  label: `Change ${number}`,
  outcome,
  revision: "a1",
  reason: "",
  at: receivedAt - 1_000,
  receivedAt,
  ...overrides,
});
const review = (number: number, id: string, receivedAt: number, outcome: string): Row => ({
  repo,
  number,
  kind: "review",
  id,
  action: "submitted",
  label: "reviewer",
  outcome,
  revision: "a1",
  reason: "",
  at: receivedAt - 500,
  receivedAt,
});
const run = (
  id: string,
  rank: number,
  receivedAt: number,
  outcome: string,
  pulls: number[],
  attempt = 1
): Row => ({
  repo,
  id,
  attempt,
  pulls,
  label: "CI",
  outcome,
  revision: "a1",
  at: at(0),
  receivedAt,
  version: `${rank}:${id}-${rank}-${receivedAt}`,
});
const job = (id: string, runId: string, receivedAt: number, outcome: string, rank = 3): Row => ({
  repo,
  id,
  runId,
  attempt: 1,
  label: `job ${id}`,
  outcome,
  revision: "a1",
  at: receivedAt - 100,
  receivedAt,
  version: `${rank}:${id}-${receivedAt}`,
});
const check = (number: number, id: string, receivedAt: number, outcome = "success"): Row => ({
  repo,
  number,
  id,
  label: `check ${id}`,
  outcome,
  revision: "a1",
  receivedAt,
});

const pullKey = (name: unknown, number: unknown) => `${name}#${number}`;

function hash(text: string) {
  let value = 7;
  for (const char of text) value = (value * 31 + char.charCodeAt(0)) >>> 0;
  return value;
}

/** Answers each Pulls query from in-memory receipts with the semantics of its ClickHouse text. */
function answer(data: Data, name: string, params: Params): unknown[] {
  const number = (field: string) => Number(params[field]);
  const observedAt = number("observedAt");
  const from = number("from");
  const credited = new Set(data.credits.map((row) => pullKey(row.repo, row.number)));
  const listed = (params.repos ?? []) as string[];
  const selected =
    "parts" in params
      ? new Set([...credited].filter((key) => hash(key) % number("parts") === number("part")))
      : new Set(listed.map((name, i) => pullKey(name, (params.numbers as number[])[i])));
  const inWindow = (row: Row) => row.receivedAt >= from && row.receivedAt <= observedAt;
  const linkedAttempts = (pulls: Set<string>) =>
    new Set(
      data.runs
        .filter(inWindow)
        .filter((row) => (row.pulls as number[]).some((n) => pulls.has(pullKey(row.repo, n))))
        .map((row) => `${row.repo}#${row.id}:${row.attempt}`)
    );
  switch (name) {
    case "credits":
      return data.credits;
    case "github": {
      const isQueue = (row: Row) =>
        row.kind === "pr" && (queueActions as readonly unknown[]).includes(row.action);
      const rows = data.github
        .filter(
          (row) =>
            selected.has(pullKey(row.repo, row.number)) &&
            row.receivedAt <= observedAt &&
            (row.kind === "pr" || /^[1-9]\d*$/.test(String(row.id)))
        )
        .map((row): Row => ({ ...row, reason: isQueue(row) ? row.reason : "" }));
      const earlier = new Map<string, Row>();
      for (const row of rows.filter((row) => row.receivedAt < from)) {
        const key =
          row.kind === "pr"
            ? `${pullKey(row.repo, row.number)}:${isQueue(row)}`
            : `${pullKey(row.repo, row.number)}:${row.id}:${row.outcome}`;
        if (
          row.kind === "review" &&
          !["approved", "changes_requested", "dismissed"].includes(String(row.outcome))
        )
          continue;
        const kept = earlier.get(key);
        const newer =
          kept === undefined ||
          (row.kind === "pr"
            ? Number(row.at ?? -Infinity) > Number(kept.at ?? -Infinity) ||
              (row.at === kept.at && row.receivedAt > kept.receivedAt)
            : row.receivedAt < kept.receivedAt);
        if (newer) earlier.set(key, row);
      }
      return [...rows.filter((row) => row.receivedAt >= from), ...earlier.values()];
    }
    case "runs": {
      const linked = linkedAttempts(selected);
      return data.runs
        .filter((row) => inWindow(row) && linked.has(`${row.repo}#${row.id}:${row.attempt}`))
        .map((row) => ({
          ...row,
          pulls: (row.pulls as number[]).filter((n) => selected.has(pullKey(row.repo, n))),
        }));
    }
    case "checks": {
      const first = new Map<string, Row>();
      for (const row of data.checks) {
        if (!inWindow(row) || !selected.has(pullKey(row.repo, row.number))) continue;
        const key = `${pullKey(row.repo, row.number)}:${row.id}`;
        const kept = first.get(key);
        if (kept === undefined || row.receivedAt < kept.receivedAt) first.set(key, row);
      }
      return [...first.values()];
    }
    case "jobs": {
      const linked = linkedAttempts(selected);
      const ids = new Set(
        data.checks
          .filter((row) => inWindow(row) && selected.has(pullKey(row.repo, row.number)))
          .map((row) => `${row.repo}#${row.id}`)
      );
      return data.jobs.filter(
        (row) =>
          inWindow(row) &&
          (linked.has(`${row.repo}#${row.runId}:${row.attempt}`) ||
            ids.has(`${row.repo}#${row.id}`))
      );
    }
    case "changed": {
      const since = number("since");
      const fresh = (row: Row) =>
        row.receivedAt <= observedAt &&
        ((row.writtenAt ?? row.receivedAt) > since || row.receivedAt > since);
      const pulls = new Set<string>();
      for (const row of [...data.github, ...data.checks])
        if (fresh(row)) pulls.add(pullKey(row.repo, row.number));
      const attempts = new Set<string>();
      const jobIds = new Set<string>();
      for (const row of data.runs)
        if (inWindow(row) && fresh(row)) attempts.add(`${row.repo}#${row.id}:${row.attempt}`);
      for (const row of data.jobs) {
        if (!inWindow(row) || !fresh(row)) continue;
        attempts.add(`${row.repo}#${row.runId}:${row.attempt}`);
        jobIds.add(`${row.repo}#${row.id}`);
      }
      for (const row of data.runs.filter(inWindow))
        if (attempts.has(`${row.repo}#${row.id}:${row.attempt}`))
          for (const n of row.pulls as number[]) pulls.add(pullKey(row.repo, n));
      for (const row of data.checks.filter(inWindow))
        if (jobIds.has(`${row.repo}#${row.id}`)) pulls.add(pullKey(row.repo, row.number));
      return [...pulls]
        .filter((key) => credited.has(key))
        .map((key) => {
          const split = key.lastIndexOf("#");
          return { repo: key.slice(0, split), number: Number(key.slice(split + 1)) };
        });
    }
  }
  throw new Error(`Unexpected Pulls query ${name}.`);
}

const sources: Sources = {
  async *issues() {},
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

/** A surface whose write fails while `fail()` holds, so the publish transaction rolls back. */
function laterSurface(fail: () => boolean): RefreshStep {
  return {
    async prepare() {
      return () => {
        if (fail()) throw new Error("Another surface failed to write.");
        return undefined;
      };
    },
  };
}

function writer(data: Data, fail = () => false) {
  const log: string[] = [];
  const store: StoreReader = async function* (sql, params, decode) {
    const name = /^\s*\/\* pulls:(\w+) \*\//.exec(sql)?.[1];
    if (!name) throw new Error("Unexpected Pulls source query.");
    const selection = "parts" in params ? "partition" : "listed";
    log.push(name === "credits" || name === "changed" ? name : `${name}:${selection}`);
    for (const row of answer(data, name, params)) yield decode(row);
  };
  const registry = registerSurfaces(
    [
      { routes: () => [], migrations, refresh },
      { routes: () => [], refresh: () => [laterSurface(fail)] },
    ],
    store
  );
  const model = registry.openWriter(":memory:");
  return {
    log,
    db: model.db,
    publish: (cut: Cut) =>
      model.refresh(
        sources,
        { ...cut, observedAt: cut.observedAt ?? cut.to },
        AbortSignal.timeout(20_000)
      ),
    close: () => model.close(),
  };
}

const tables = [
  "pulls_credit",
  "pulls_snapshot",
  "pulls_queue",
  "pulls_event",
  "pulls_pull",
  "pulls_bucket",
  "pulls_window",
] as const;

function dump(db: Database) {
  const rows = Object.fromEntries(
    tables.map((table) => [
      table,
      db
        .query(`SELECT * FROM ${table}`)
        .all()
        .map((row) => JSON.stringify(row))
        .sort(),
    ])
  );
  return { ...rows, window: db.query("SELECT window_to FROM pulls_cut").all() };
}

function events(db: Database, number: number) {
  return db
    .query(
      "SELECT id, kind, outcome, native, received, visible, until, url FROM pulls_event WHERE number = ? ORDER BY id, visible"
    )
    .all(number);
}

const pullState = (db: Database, number: number) =>
  db.query("SELECT state FROM pulls_pull WHERE repo = ? AND number = ?").get(repo, number);

describe("one refresh", () => {
  test("keeps merged and draft snapshots with their search text", async () => {
    const data = empty();
    data.credits.push(credit(1), credit(2));
    data.github.push(
      pr(1, at(10), "draft", { label: "Add Ünïcode Title" }),
      pr(1, at(20), "merged", { label: "Add Ünïcode Title" }),
      pr(2, at(15), "draft", { label: "" })
    );
    const model = writer(data);
    try {
      await model.publish({ from: at(0), to: at(60) });
      expect(
        model.db
          .query(
            "SELECT number, title, search, state, updated, received FROM pulls_snapshot ORDER BY number, received"
          )
          .all()
      ).toEqual([
        {
          number: 1,
          title: "Add Ünïcode Title",
          search: "example/widgets#1 add ünïcode title",
          state: "draft",
          updated: at(10) - 1_000,
          received: at(10),
        },
        {
          number: 1,
          title: "Add Ünïcode Title",
          search: "example/widgets#1 add ünïcode title",
          state: "merged",
          updated: at(20) - 1_000,
          received: at(20),
        },
        {
          number: 2,
          title: null,
          search: "example/widgets#2 ",
          state: "draft",
          updated: at(15) - 1_000,
          received: at(15),
        },
      ]);
      expect(pullState(model.db, 1)).toEqual({ state: "merged" });
      expect(pullState(model.db, 2)).toEqual({ state: "draft" });
    } finally {
      model.close();
    }
  });

  test("writes the census terminal state on each credit, where it wins a tie and loses to a newer reopening", async () => {
    const data = empty();
    data.credits.push(
      credit(3, { terminal: "merged", terminalAt: at(30) }),
      credit(4, { terminal: "closed", terminalAt: at(30) })
    );
    data.github.push(
      pr(3, at(31), "closed", { at: at(30) }),
      pr(4, at(31), "closed", { at: at(30) }),
      pr(4, at(41), "open", { at: at(40) })
    );
    const model = writer(data);
    try {
      await model.publish({ from: at(0), to: at(60) });
      expect(
        model.db
          .query("SELECT number, terminal, terminal_at FROM pulls_credit ORDER BY number")
          .all()
      ).toEqual([
        { number: 3, terminal: "merged", terminal_at: at(30) },
        { number: 4, terminal: "closed", terminal_at: at(30) },
      ]);
      expect(
        model.db.query("SELECT count(*) AS n FROM pulls_snapshot WHERE id = ''").get()
      ).toEqual({ n: 0 });
      expect(pullState(model.db, 3)).toEqual({ state: "merged" });
      expect(pullState(model.db, 4)).toEqual({ state: "open" });
    } finally {
      model.close();
    }
  });

  test("counts a queued attempt as a request until a started receipt, then as an attempt", async () => {
    const data = empty();
    data.credits.push(credit(5));
    data.runs.push(
      run("700", 1, at(10), "queued", [5]),
      run("700", 2, at(12), "in_progress", [5]),
      run("700", 3, at(14), "success", [])
    );
    const model = writer(data);
    try {
      await model.publish({ from: at(0), to: at(60) });
      const url = `https://github.com/${repo}/actions/runs/700/attempts/1`;
      expect(events(model.db, 5)).toEqual([
        {
          id: "attempt:700:1",
          kind: "request",
          outcome: "queued",
          native: at(0),
          received: at(10),
          visible: at(10),
          until: at(12),
          url,
        },
        {
          id: "attempt:700:1",
          kind: "attempt",
          outcome: "in_progress",
          native: at(0),
          received: at(12),
          visible: at(12),
          until: at(14),
          url,
        },
        {
          id: "attempt:700:1",
          kind: "attempt",
          outcome: "success",
          native: at(0),
          received: at(14),
          visible: at(14),
          until: null,
          url,
        },
      ]);
    } finally {
      model.close();
    }
  });

  test("links a job through its run or through a check ID, and keeps a check unresolved until its job is visible", async () => {
    const data = empty();
    data.credits.push(credit(6), credit(7));
    data.runs.push(
      run("800", 1, at(10), "in_progress", [6]),
      run("801", 1, at(10), "in_progress", []),
      run("802", 1, at(10), "in_progress", [])
    );
    data.jobs.push(
      job("9001", "800", at(11), "success"),
      job("9002", "801", at(15), "failure"),
      job("9003", "802", at(16), "success"),
      job("9004", "802", at(16), "success")
    );
    data.checks.push(
      check(6, "9002", at(12), "failure"),
      check(7, "9003", at(13)),
      check(6, "9005", at(14), "")
    );
    const model = writer(data);
    try {
      await model.publish({ from: at(0), to: at(60) });
      const jobUrl = (run: string, id: string) =>
        `https://github.com/${repo}/actions/runs/${run}/job/${id}`;
      expect(events(model.db, 6)).toEqual([
        {
          id: "attempt:800:1",
          kind: "attempt",
          outcome: "in_progress",
          native: at(0),
          received: at(10),
          visible: at(10),
          until: null,
          url: `https://github.com/${repo}/actions/runs/800/attempts/1`,
        },
        {
          id: "check:9002",
          kind: "unresolved",
          outcome: "failure",
          native: null,
          received: at(12),
          visible: at(12),
          until: at(15),
          url: `https://github.com/${repo}/runs/9002`,
        },
        {
          id: "check:9005",
          kind: "unresolved",
          outcome: null,
          native: null,
          received: at(14),
          visible: at(14),
          until: null,
          url: `https://github.com/${repo}/runs/9005`,
        },
        {
          id: "job:9001",
          kind: "job",
          outcome: "success",
          native: at(11) - 100,
          received: at(11),
          visible: at(11),
          until: null,
          url: jobUrl("800", "9001"),
        },
        {
          id: "job:9002",
          kind: "job",
          outcome: "failure",
          native: at(15) - 100,
          received: at(15),
          visible: at(15),
          until: null,
          url: jobUrl("801", "9002"),
        },
      ]);
      expect(events(model.db, 7)).toEqual([
        {
          id: "check:9003",
          kind: "unresolved",
          outcome: "success",
          native: null,
          received: at(13),
          visible: at(13),
          until: at(16),
          url: `https://github.com/${repo}/runs/9003`,
        },
        {
          id: "job:9003",
          kind: "job",
          outcome: "success",
          native: at(16) - 100,
          received: at(16),
          visible: at(16),
          until: null,
          url: jobUrl("802", "9003"),
        },
      ]);
      expect(
        model.db.query("SELECT count(*) AS n FROM pulls_event WHERE id = 'job:9004'").get()
      ).toEqual({ n: 0 });
    } finally {
      model.close();
    }
  });

  test("writes each pull state's head and each queue action, keeping the latest of each before the window", async () => {
    const data = empty();
    data.credits.push(credit(50));
    data.github.push(
      pr(50, at(-40), "open", { action: "enqueued", revision: "h0" }),
      pr(50, at(-30), "open", { action: "dequeued", reason: "CI_FAILURE", revision: "h0" }),
      pr(50, at(-20), "open", { revision: "h1" }),
      pr(50, at(10), "open", { action: "enqueued", revision: "h1" }),
      pr(50, at(20), "open", {
        action: "auto_merge_disabled",
        reason: "Manually disabled by user",
        revision: "h2",
      })
    );
    const model = writer(data);
    try {
      await model.publish({ from: at(0), to: at(60) });
      expect(
        model.db.query("SELECT received, head_sha FROM pulls_snapshot ORDER BY received").all()
      ).toEqual([
        { received: at(-30), head_sha: "h0" },
        { received: at(-20), head_sha: "h1" },
        { received: at(10), head_sha: "h1" },
        { received: at(20), head_sha: "h2" },
      ]);
      expect(
        model.db
          .query("SELECT id, action, reason, native, received FROM pulls_queue ORDER BY received")
          .all()
      ).toEqual([
        {
          id: `delivery-50-${at(-30)}`,
          action: "dequeued",
          reason: "CI_FAILURE",
          native: at(-30) - 1_000,
          received: at(-30),
        },
        {
          id: `delivery-50-${at(10)}`,
          action: "enqueued",
          reason: "",
          native: at(10) - 1_000,
          received: at(10),
        },
        {
          id: `delivery-50-${at(20)}`,
          action: "auto_merge_disabled",
          reason: "Manually disabled by user",
          native: at(20) - 1_000,
          received: at(20),
        },
      ]);
      expect(
        model.db
          .query(
            "SELECT github_head, hold_kind, hold_label, hold_outcome, hold_at, hold_received, hold_url FROM pulls_pull"
          )
          .get()
      ).toEqual({
        github_head: "h2",
        hold_kind: "queue",
        hold_label: "Manually disabled by user",
        hold_outcome: "auto_merge_disabled",
        hold_at: null,
        hold_received: at(20),
        hold_url: `https://github.com/${repo}/pull/50`,
      });
    } finally {
      model.close();
    }
  });
});

function history(): Data {
  const data = empty();
  for (let number = 10; number < 22; number++) {
    data.credits.push(
      credit(number, number === 11 ? { terminal: "merged", terminalAt: at(50) } : {})
    );
    data.github.push(pr(number, at(number), number % 3 === 0 ? "draft" : "open"));
    data.github.push(
      review(
        number,
        `${5000 + number}`,
        at(30 + number),
        number % 2 ? "approved" : "changes_requested"
      )
    );
    data.runs.push(run(`${100 + number}`, 1, at(40 + number), "queued", [number]));
    data.runs.push(run(`${100 + number}`, 2, at(42 + number), "success", []));
    data.jobs.push(job(`${7000 + number}`, `${100 + number}`, at(43 + number), "success"));
    data.checks.push(check(number, `${7000 + number}`, at(41 + number)));
  }
  data.github.push(pr(12, at(-120), "open", { at: at(-121) }));
  data.github.push(review(12, "6012", at(-100), "approved"));
  data.credits.push(credit(25));
  data.github.push(pr(25, at(100), "open"));
  data.runs.push(run("125", 1, at(30), "in_progress", [25]), run("125", 2, at(32), "success", []));
  data.jobs.push(job("7025", "125", at(33), "success"));
  data.checks.push(check(25, "7025", at(31)));
  data.jobs.push(job("7112", "112", at(56), "failure"));
  data.github.push(
    pr(13, at(5), "open", { action: "enqueued" }),
    pr(13, at(8), "open", { action: "dequeued", reason: "CI_FAILURE", at: at(5) - 1_000 }),
    pr(14, at(-100), "open", { action: "enqueued" }),
    pr(14, at(-95), "open", { action: "dequeued", reason: "MERGE_CONFLICT" }),
    pr(14, at(-90), "open")
  );
  return data;
}

async function compare(
  change: (data: Data) => void,
  second: Cut,
  first: Cut = { from: at(-60), to: at(120) }
) {
  const data = history();
  const incremental = writer(data);
  try {
    await incremental.publish(first);
    change(data);
    incremental.log.length = 0;
    await incremental.publish(second);
    const fresh = writer(data);
    try {
      await fresh.publish(second);
      expect(dump(incremental.db)).toEqual(dump(fresh.db));
      return incremental.log;
    } finally {
      fresh.close();
    }
  } finally {
    incremental.close();
  }
}

describe("an incremental refresh writes the tables a full refresh writes at the same cut", () => {
  const next: Cut = { from: at(-60), to: at(125) };

  test("after a new receipt on one pull request", async () => {
    const log = await compare((data) => {
      data.jobs.push(job("7099", "113", at(122), "failure", 4));
      data.github.push(pr(14, at(123), "closed"));
    }, next);
    expect(log).toEqual([
      "credits",
      "changed",
      "github:listed",
      "runs:listed",
      "checks:listed",
      "jobs:listed",
    ]);
  });

  test("after a late receipt written since the last refresh with an earlier receipt time", async () => {
    await compare((data) => {
      data.github.push({ ...review(15, "6015", at(100), "changes_requested"), writtenAt: at(124) });
    }, next);
  });

  test("after a pull request with earlier receipts gains its first credit", async () => {
    await compare((data) => {
      data.credits.push(credit(30));
      data.github.push(pr(30, at(20), "open"));
      data.runs.push(run("130", 1, at(21), "success", [30]));
    }, next);
  });

  test("after a new run links two pull requests", async () => {
    await compare((data) => {
      data.runs.push({ ...run("131", 1, at(110), "success", [10, 11]), writtenAt: at(124) });
    }, next);
  });

  test("after a pull request loses its credit", async () => {
    await compare((data) => {
      data.credits = data.credits.filter((row) => row.number !== 16);
    }, next);
  });

  test("after the census records a merge", async () => {
    await compare((data) => {
      const row = data.credits.find((row) => row.number === 17);
      if (row) Object.assign(row, { terminal: "merged", terminalAt: at(124) });
    }, next);
  });

  test("after the window start moves past a pull request's receipts", async () => {
    const log = await compare(() => {}, { from: at(45), to: at(126) });
    expect(log).toContain("changed");
  });

  test("after the window start moves past a pull request's workflow receipts only", async () => {
    const log = await compare(() => {}, { from: at(34), to: at(126) });
    expect(log).toContain("jobs:listed");
  });

  test("after a queue receipt arrives", async () => {
    await compare((data) => {
      data.github.push(
        pr(15, at(122), "open", { action: "dequeued", reason: "MERGE_CONFLICT", at: at(110) })
      );
    }, next);
  });

  test("after the window start moves past a pull request's queue receipts", async () => {
    const log = await compare(() => {}, { from: at(9), to: at(126) });
    expect(log).toContain("github:listed");
  });
});

describe("a full refresh", () => {
  async function matchesFresh(data: Data, db: Database, cut: Cut) {
    const fresh = writer(data);
    try {
      await fresh.publish(cut);
      expect(dump(db)).toEqual(dump(fresh.db));
    } finally {
      fresh.close();
    }
  }

  test("runs when the published cut is not the one the last write prepared", async () => {
    const data = history();
    let fail = false;
    const model = writer(data, () => fail);
    try {
      await model.publish({ from: at(-60), to: at(120) });
      fail = true;
      data.github.push(pr(13, at(121), "closed"));
      await expect(model.publish({ from: at(-60), to: at(121) })).rejects.toThrow();
      fail = false;
      model.log.length = 0;
      await model.publish({ from: at(-60), to: at(122) });
      expect(model.log).toContain("github:partition");
      expect(model.log).not.toContain("changed");
      await matchesFresh(data, model.db, { from: at(-60), to: at(122) });
    } finally {
      model.close();
    }
  });

  test("follows a refused incremental write when a rolled-back write had the same observation time", async () => {
    const data = history();
    let fail = false;
    const model = writer(data, () => fail);
    const cut = { from: at(-60), to: at(120) };
    try {
      await model.publish(cut);
      fail = true;
      data.credits.push(credit(40));
      const publishing = "Activity refresh failed while publishing the generation.";
      await expect(model.publish(cut)).rejects.toThrow(publishing);
      fail = false;
      model.log.length = 0;
      await expect(model.publish(cut)).rejects.toThrow(publishing);
      expect(model.log).toContain("changed");
      model.log.length = 0;
      await model.publish(cut);
      expect(model.log).toContain("runs:partition");
      await matchesFresh(data, model.db, cut);
    } finally {
      model.close();
    }
  });

  test("runs at least every six hours", async () => {
    const model = writer(history());
    try {
      await model.publish({ from: at(-60), to: at(120) });
      model.log.length = 0;
      await model.publish({ from: at(-60), to: at(121) });
      expect(model.log).toContain("changed");
      model.log.length = 0;
      await model.publish({ from: at(-60), to: at(120) + 6 * hour });
      expect(model.log).not.toContain("changed");
      expect(model.log).toContain("jobs:partition");
    } finally {
      model.close();
    }
  });

  test("runs when the changed pull requests are too many to send as a list", async () => {
    const data = empty();
    for (let number = 1; number <= 600; number++) data.credits.push(credit(number));
    const model = writer(data);
    try {
      await model.publish({ from: at(-60), to: at(120) });
      for (let number = 1; number <= 600; number++) data.github.push(pr(number, at(121), "open"));
      model.log.length = 0;
      await model.publish({ from: at(-60), to: at(122) });
      expect(model.log).toContain("changed");
      expect(model.log).toContain("github:partition");
      expect(model.log).not.toContain("github:listed");
    } finally {
      model.close();
    }
  });
});
