import type { Database } from "bun:sqlite";
import assert from "node:assert/strict";
import { type Recording, recordSql, replaySql } from "../../sources/sql-workload";
import type { SurfaceModule } from "../../surface-modules";
import { pullsDetailSchema, pullsListSchema } from "./contract";
import { routes } from "./index";
import { queries } from "./source";
import {
  at,
  fillPullsPerRead,
  fillSizes,
  freshSteps,
  historyCut,
  incrementalCases,
  incrementalSteps,
  storageSequences,
  storageStates,
} from "./sql-fixture-scenarios";
import {
  checksDelivery,
  credit,
  fixtureRepo,
  jobRow,
  type PullsWriter,
  publishSteps,
  pullDelivery,
  pullsTables,
  pullsWriter,
  type ReadSql,
  type RunRow,
  repo,
  reviewDelivery,
  runRow,
  type States,
  type Step,
  StoreRefusal,
  type StoreRows,
  syntheticQuery,
  type Time,
} from "./sql-fixture-store";

const clock = (time: string, date = "2026-12-23") => Date.parse(`${date}T${time}Z`);
const fixtureCuts = {
  first: { from: clock("00:00:00.000"), to: clock("21:00:00.000") },
  second: { from: clock("00:00:00.000"), to: clock("21:03:51.187") },
};
const run = "9007199254740993";
const runJob = "9007199254740994";
const checkJob = "9007199254740995";
const checkRun = "9007199254740996";
const otherPullJob = "9007199254741001";
const onFixture = { repo: fixtureRepo };
const fixtureRun = (id: string, rank: number, received: Time, rest: Partial<RunRow>) =>
  runRow(id, received, {
    ...onFixture,
    rank,
    status: "completed",
    pulls: [],
    created: clock("16:10:36.400"),
    started: clock("16:10:36.400"),
    ...rest,
  });

function fixtureRows(): StoreRows {
  const day22 = (time: string) => clock(time, "2026-12-22");
  const pull = (number: number, received: Time, fields: Record<string, string>, updated: Time) =>
    pullDelivery(number, received, fields, { ...onFixture, updated });
  const review = (
    number: number,
    id: string,
    received: Time,
    state: string,
    submitted: Time,
    action = "submitted"
  ) => reviewDelivery(number, id, received, state, { ...onFixture, submitted, action });
  const draft = { draft: "true" };
  return {
    credits: [
      credit(7, onFixture),
      credit(8, { ...onFixture, merged: clock("15:00:00.000") }),
      credit(10, { ...onFixture, issue: "DEMO-3" }),
      credit(11, { ...onFixture, issue: "DEMO-3" }),
      ...Array.from({ length: 51 }, (_, index) =>
        credit(200 + index, { ...onFixture, issue: "DEMO-4" })
      ),
    ],
    deliveries: [
      pull(7, day22("22:00:00.000"), { ...draft, action: "opened" }, day22("22:00:00.000")),
      pull(7, day22("23:00:00.000"), draft, day22("23:00:00.000")),
      pull(7, day22("22:10:00.000"), { ...draft, action: "enqueued" }, day22("22:10:00.000")),
      pull(
        7,
        day22("22:30:00.000"),
        { ...draft, action: "auto_merge_enabled" },
        day22("22:30:00.000")
      ),
      pull(7, clock("16:20:00.000"), { ...draft, action: "enqueued" }, clock("16:20:00.000")),
      pull(
        7,
        clock("21:01:00.000"),
        { ...draft, action: "dequeued", head_sha: "d4e5f6", reason: "CI_FAILURE" },
        clock("16:20:00.000")
      ),
      pull(7, clock("16:10:30.000"), draft, clock("16:10:29.000")),
      review(7, "104", day22("20:00:01.000"), "changes_requested", day22("20:00:00.000")),
      review(7, "104", day22("21:00:00.000"), "dismissed", day22("20:00:00.000"), "dismissed"),
      review(7, "102", clock("16:10:39.827"), "approved", clock("16:10:35.000")),
      review(7, "102", clock("17:00:00.000"), "approved", clock("16:10:35.000"), "edited"),
      review(7, "105", clock("16:30:01.000"), "commented", clock("16:30:00.000")),
      review(7, "103", clock("21:30:00.000"), "changes_requested", clock("21:29:59.000")),
      checksDelivery(
        7,
        clock("16:10:39.827"),
        [
          [checkJob, "Example job", "failure"],
          ["555", "Other repository job", "failure"],
        ],
        onFixture
      ),
      checksDelivery(
        7,
        clock("16:10:50.000"),
        [
          [checkJob, "Example job", "failure"],
          ["555", "Other repository job", "success"],
        ],
        onFixture
      ),
      pull(8, clock("15:00:01.000"), { action: "closed", state: "closed" }, clock("15:00:00.000")),
      reviewDelivery(8, "112", clock("21:03:40.000"), "approved", {
        ...onFixture,
        submitted: clock("21:03:39.000"),
        written: clock("21:04:00.000"),
      }),
      checksDelivery(
        10,
        clock("16:11:00.000"),
        [[otherPullJob, "Other pull job", "success"]],
        onFixture
      ),
      review(10, "110", clock("21:02:00.000"), "changes_requested", clock("21:01:59.000")),
      review(10, "110", clock("21:03:00.000"), "dismissed", clock("21:01:59.000"), "dismissed"),
      pullDelivery(
        11,
        clock("14:00:01.000"),
        { action: "closed", merged: "true", merged_at: "2026-12-23T14:00:00Z", state: "closed" },
        { repo: "Demo/Pull-Receipts", updated: clock("14:00:00.000") }
      ),
      pull(99, clock("16:00:00.000"), { action: "opened" }, clock("16:00:00.000")),
    ],
    runs: [
      fixtureRun(run, 1, clock("16:10:36.500"), {
        status: "queued",
        pulls: [7],
        written: clock("16:10:37.000"),
      }),
      fixtureRun(run, 2, clock("16:10:38.000"), {
        status: "in_progress",
        pulls: [7],
        written: clock("16:10:38.500"),
      }),
      fixtureRun(run, 3, clock("16:10:40.000"), {
        conclusion: "failure",
        pulls: [7],
        written: clock("16:10:40.500"),
      }),
      fixtureRun("9007199254740997", 3, clock("16:10:42.000"), {
        conclusion: "success",
        label: "Same head without a link",
        event: "push",
        written: clock("16:10:42.500"),
      }),
      fixtureRun(checkRun, 3, clock("16:10:41.000"), {
        conclusion: "failure",
        label: "Merge queue",
        event: "merge_group",
        written: clock("16:10:41.500"),
      }),
    ],
    jobs: [
      jobRow(runJob, run, clock("16:10:39.000"), {
        ...onFixture,
        label: "Linked job",
        started: clock("16:10:38.700"),
        completed: clock("16:10:38.700"),
        written: clock("16:10:39.500"),
      }),
      jobRow(checkJob, checkRun, clock("16:10:41.000"), {
        ...onFixture,
        label: "Example job",
        conclusion: "failure",
        started: clock("16:10:38.900"),
        completed: clock("16:10:39.600"),
        written: clock("21:01:00.000"),
      }),
      jobRow("9007199254740999", "9007199254740997", clock("16:10:43.000"), {
        ...onFixture,
        label: "Unlinked job",
        started: clock("16:10:42.900"),
        written: clock("16:10:43.500"),
      }),
      jobRow(otherPullJob, "9007199254741002", clock("16:12:00.000"), {
        ...onFixture,
        label: "Other pull job",
        started: clock("16:11:59.000"),
        completed: clock("16:11:59.000"),
        written: clock("16:12:00.500"),
      }),
      jobRow("555", "556", clock("16:10:44.000"), {
        repo: "demo/other-repo",
        label: "Other repository job",
        conclusion: "failure",
        started: clock("16:10:43.900"),
        written: clock("16:10:44.500"),
      }),
    ],
  };
}

const fixtureState = "fixture";

/**
 * Records a pull request of the two-refresh fixture as behind in the published read model, as a
 * refresh does when it cannot read a changed pull request again within its budget.
 */
export function markBehind(db: Database, number: number, changedAt: number) {
  db.query(
    "INSERT INTO pulls_behind (repo, number, changed_at) VALUES (?, ?, ?) ON CONFLICT (repo, number) DO UPDATE SET changed_at = min(changed_at, excluded.changed_at)"
  ).run(fixtureRepo, number, changedAt);
}

export interface PullsFixture {
  db: Database;
  generation: string;
  /** The pull requests the second, incremental refresh read from the store. */
  listed: number[];
  fetch: (request: Request) => Promise<Response>;
}

/**
 * Serve `read` as the store, publish a full refresh and then an incremental one through the real
 * reader and writer, and give the published read model to `use`. The fixture's store rows hold a
 * negative case for each exact join: a run of the same head without a pull request link, a job
 * whose ID another repository's check lists, a check whose job belongs to another pull request, a
 * review received after the cutoff, an uncredited pull request and a repository name in mixed
 * case; and workflow rows not yet merged into their newest, a commented, an edited and a dismissed
 * review, and a dismissal received before the window.
 */
export async function runPullsSqlFixture<T>(
  read: ReadSql,
  use: (fixture: PullsFixture) => T | Promise<T>,
  routes: SurfaceModule["routes"] = () => []
) {
  const listed = new Set<number>();
  let second = false;
  const writer = pullsWriter(
    () => (sql, params) => {
      const numbers = params.find(([key]) => key === "numbers")?.[1];
      if (second && numbers)
        for (const number of numbers.slice(1, -1).split(",")) listed.add(Number(number));
      return read(sql, params);
    },
    routes
  );
  try {
    await writer.publish({ state: fixtureState, cut: fixtureCuts.first });
    second = true;
    const { id } = await writer.publish({ state: fixtureState, cut: fixtureCuts.second });
    return await use({
      db: writer.db,
      generation: id,
      listed: [...listed].sort((a, b) => a - b),
      fetch: writer.fetch,
    });
  } finally {
    await writer.close();
  }
}

let saved: Promise<Record<string, Recording[]>> | undefined;
const savedRecordings = () => {
  saved ??= Bun.file(new URL("./recorded-sql.json", import.meta.url)).json();
  return saved;
};

/** The recorded store answers of one state; the two-refresh fixture's by default. */
export async function replayPullsSql(state = fixtureState) {
  const recordings = (await savedRecordings())[state];
  assert(recordings, `No recorded Pulls SQL for the state ${state}`);
  return replaySql(recordings);
}

/** The recorded store answers of every state. */
export async function replayStates(): Promise<States> {
  const all = await savedRecordings();
  const replays = new Map<string, ReturnType<typeof replaySql>>();
  return (state) => {
    let replay = replays.get(state);
    if (!replay) {
      const recordings = all[state];
      assert(recordings, `No recorded Pulls SQL for the state ${state}`);
      replay = replaySql(recordings);
      replays.set(state, replay);
    }
    return replay.read;
  };
}

function eventsOf(db: Database, number: number) {
  return db
    .query(
      "SELECT id, kind, outcome, CASE WHEN undated = 0 THEN timeline END AS native, visible, until, unknown_from AS unknownFrom FROM pulls_event WHERE repo = ? AND number = ? ORDER BY id, visible"
    )
    .all(fixtureRepo, number);
}

const version = (
  id: string,
  kind: string,
  outcome: string | null,
  native: Time | null,
  visible: Time,
  { until = null, unknownFrom = null }: { until?: Time | null; unknownFrom?: Time | null } = {}
) => ({ id, kind, outcome, native, visible, until, unknownFrom });

/** The Pulls tables the two refreshes publish from the fixture's store rows. */
export function checkRefresh({ db, listed }: PullsFixture) {
  assert.deepEqual(listed, [7, 8, 10, 11]);
  const attempt = `attempt:${run}:1`;
  const started = clock("16:10:36.400");
  const day22 = (time: string) => clock(time, "2026-12-22");
  assert.deepEqual(eventsOf(db, 7), [
    version(attempt, "attempt", "failure", started, clock("16:10:40.000"), {
      unknownFrom: started,
    }),
    version("check:555", "unresolved", "failure", null, clock("16:10:40.327"), {
      until: clock("16:10:50.500"),
    }),
    version("check:555", "unresolved", "success", null, clock("16:10:50.500")),
    version(`check:${checkJob}`, "job", "failure", null, clock("16:10:40.327"), {
      until: clock("16:10:50.500"),
    }),
    version(`check:${checkJob}`, "job", "failure", null, clock("16:10:50.500"), {
      until: clock("21:01:00.000"),
    }),
    version("decision:102", "decision", "approved", clock("16:10:35.000"), clock("16:10:40.327")),
    version(
      "decision:104",
      "decision",
      "changes_requested",
      day22("20:00:00.000"),
      day22("20:00:01.500")
    ),
    version("dismissal:104", "decision", "dismissed", null, day22("21:00:00.500")),
    version(`job:${runJob}`, "job", "success", clock("16:10:38.700"), clock("16:10:39.500"), {
      unknownFrom: clock("16:10:38.700"),
    }),
    version(`job:${checkJob}`, "job", "failure", clock("16:10:39.600"), clock("21:01:00.000"), {
      unknownFrom: clock("16:10:40.327"),
    }),
    version("review:102", "review", "approved", clock("16:10:35.000"), clock("16:10:40.327")),
    version(
      "review:104",
      "review",
      "changes_requested",
      day22("20:00:00.000"),
      day22("20:00:01.500")
    ),
    version("review:105", "review", "commented", clock("16:30:00.000"), clock("16:30:01.500")),
  ]);
  assert.deepEqual(eventsOf(db, 8), []);
  assert.deepEqual(
    db.query("SELECT newest FROM pulls_newest WHERE repo = ? AND number = ?").get(fixtureRepo, 8),
    { newest: clock("15:00:01.000") }
  );
  assert.deepEqual(eventsOf(db, 10), [
    version(`check:${otherPullJob}`, "job", "success", null, clock("16:11:00.500"), {
      until: clock("16:12:00.500"),
    }),
    version(
      "decision:110",
      "decision",
      "changes_requested",
      clock("21:01:59.000"),
      clock("21:02:00.500")
    ),
    version("dismissal:110", "decision", "dismissed", null, clock("21:03:00.500")),
    version(`job:${otherPullJob}`, "job", "success", clock("16:11:59.000"), clock("16:12:00.500"), {
      unknownFrom: clock("16:11:59.000"),
    }),
    version(
      "review:110",
      "review",
      "changes_requested",
      clock("21:01:59.000"),
      clock("21:02:00.500")
    ),
  ]);
  assert.deepEqual(
    db
      .query(
        "SELECT number, state, received, head_sha FROM pulls_snapshot ORDER BY number, received"
      )
      .all(),
    [
      { number: 7, state: "draft", received: day22("22:30:00.000"), head_sha: "a1b2c3" },
      { number: 7, state: "draft", received: day22("23:00:00.000"), head_sha: "a1b2c3" },
      { number: 7, state: "draft", received: clock("16:10:30.000"), head_sha: "a1b2c3" },
      { number: 7, state: "draft", received: clock("16:20:00.000"), head_sha: "a1b2c3" },
      { number: 7, state: "draft", received: clock("21:01:00.000"), head_sha: "d4e5f6" },
      { number: 8, state: "closed", received: clock("15:00:01.000"), head_sha: "a1b2c3" },
      { number: 11, state: "merged", received: clock("14:00:01.000"), head_sha: "a1b2c3" },
    ]
  );
  assert.deepEqual(
    db
      .query(
        "SELECT number, action, reason, native, received FROM pulls_queue ORDER BY number, received"
      )
      .all(),
    [
      {
        number: 7,
        action: "auto_merge_enabled",
        reason: "",
        native: day22("22:30:00.000"),
        received: day22("22:30:00.000"),
      },
      {
        number: 7,
        action: "enqueued",
        reason: "",
        native: clock("16:20:00.000"),
        received: clock("16:20:00.000"),
      },
      {
        number: 7,
        action: "dequeued",
        reason: "CI_FAILURE",
        native: clock("16:20:00.000"),
        received: clock("21:01:00.000"),
      },
    ]
  );
  assert.deepEqual(
    db
      .query(
        "SELECT number, state, decision, github_head FROM pulls_pull WHERE number < 200 ORDER BY number"
      )
      .all(),
    [
      { number: 7, state: "draft", decision: "approved", github_head: "d4e5f6" },
      { number: 8, state: "merged", decision: null, github_head: "a1b2c3" },
      { number: 10, state: "unknown", decision: "unknown", github_head: null },
      { number: 11, state: "merged", decision: null, github_head: "a1b2c3" },
    ]
  );
  assert.deepEqual(
    db
      .query(
        "SELECT count(*) AS pulls, min(number) AS low, max(number) AS high FROM pulls_pull WHERE number >= 200 AND state = 'unknown'"
      )
      .get(),
    { pulls: 51, low: 200, high: 250 }
  );
}

/** The list, and the detail of a pull request on both sides of its review's store write. */
export async function checkRoutes({ fetch, generation }: PullsFixture) {
  async function get(path: string, params: Record<string, string>) {
    const query = new URLSearchParams({
      root: "DEMO-1",
      from: new Date(clock("16:10:34.000")).toISOString(),
      to: new Date(clock("16:10:37.000")).toISOString(),
      ...params,
    });
    const response = await fetch(
      new Request(`http://localhost${path}?${query}`, {
        headers: { "Tailscale-User-Login": "fixture@example.com" },
      })
    );
    const body: unknown = await response.json();
    assert.equal(response.status, 200, JSON.stringify(body));
    return body;
  }
  const observedAt = new Date(fixtureCuts.second.to).toISOString();
  const list = pullsListSchema.parse(await get("/api/pulls", { observedAt }));
  assert.deepEqual(list.rows.map(({ number, state, issues }) => [number, state, issues]).sort(), [
    [10, "unknown", ["DEMO-3"]],
    [11, "merged", ["DEMO-3"]],
    [7, "draft", ["DEMO-2"]],
    [8, "merged", ["DEMO-2"]],
  ]);
  const detail = async (cutoff: string) =>
    pullsDetailSchema.parse(
      await get("/api/pulls/detail", {
        repo: fixtureRepo,
        number: "7",
        generation,
        observedAt: new Date(clock(cutoff)).toISOString(),
      })
    );
  const beforeReview = await detail("16:10:40.326");
  assert.equal(beforeReview.pull.decision, "unknown");
  assert(!beforeReview.events.some(({ id }) => id === "review:102" || id === "decision:102"));
  const atReview = await detail("16:10:40.327");
  assert.equal(atReview.pull.decision, "approved");
  const review = atReview.events.find(({ id }) => id === "review:102");
  assert.deepEqual(
    [review?.at, review?.receivedAt, review?.availableAt],
    ["2026-12-23T16:10:35.000Z", "2026-12-23T16:10:39.827Z", "2026-12-23T16:10:40.327Z"]
  );

  const checkFinding = async (observedAt: string) => {
    const result = pullsDetailSchema.parse(
      await get("/api/pulls/detail", {
        repo: fixtureRepo,
        number: "7",
        generation,
        from: "2026-12-23T16:10:38.000Z",
        to: "2026-12-23T16:11:00.000Z",
        view: "findings",
        observedAt,
      })
    );
    return result.events.find(
      ({ id }) => id === "check:9007199254740995" || id === "job:9007199254740995"
    );
  };
  assert.equal(await checkFinding("2026-12-23T16:10:40.326Z"), undefined);
  const beforeWrite = await checkFinding("2026-12-23T21:00:59.999Z");
  assert.deepEqual(
    [beforeWrite?.outcome, beforeWrite?.at, beforeWrite?.receivedAt, beforeWrite?.availableAt],
    ["failure", null, "2026-12-23T16:10:50.000Z", "2026-12-23T16:10:50.500Z"]
  );
  const afterWrite = await checkFinding("2026-12-23T21:01:00.000Z");
  assert.deepEqual(
    [
      afterWrite?.outcome,
      afterWrite?.at,
      afterWrite?.startedAt,
      afterWrite?.receivedAt,
      afterWrite?.availableAt,
    ],
    [
      "failure",
      "2026-12-23T16:10:39.600Z",
      "2026-12-23T16:10:38.900Z",
      "2026-12-23T16:10:41.000Z",
      "2026-12-23T21:01:00.000Z",
    ]
  );
}

const loadedOf = (writer: PullsWriter) =>
  writer.db
    .query<{ number: number }, []>("SELECT number FROM pulls_load ORDER BY number")
    .all()
    .map(({ number }) => number);

const longWaitMs = 120_000;

async function listPage(writer: PullsWriter, extra: Record<string, string> = {}) {
  const query = new URLSearchParams({
    root: "DEMO-1",
    from: new Date(historyCut.from).toISOString(),
    to: new Date(historyCut.to).toISOString(),
    ...extra,
  });
  const response = await writer.fetch(
    new Request(`http://localhost/api/pulls?${query}`, {
      headers: { "Tailscale-User-Login": "fixture@example.com" },
    })
  );
  const body: unknown = await response.json();
  return { status: response.status, body };
}

/**
 * The history fills the storage tests check, run the same way by the tests and by the recorder.
 * Each starts from a foreground refresh that loads nothing and goes on in the writer's wait.
 */
export const historyFills = {
  /** The whole fill in one wait, counting its parts by their reads of listed pull requests. */
  async parts(states: States) {
    let parts = 0;
    const counted: States = (state) => (sql, params) => {
      if (sql === queries.listed.github) parts++;
      return states(state)(sql, params);
    };
    const writer = pullsWriter(counted, undefined, fillSizes);
    try {
      await writer.publish({ state: "history", cut: historyCut, history: false });
      const before = {
        completeFrom: writer.kept()?.completeFrom ?? null,
        loaded: loadedOf(writer),
      };
      await writer.wait(longWaitMs);
      return {
        parts,
        loads: writer.loads(),
        before,
        after: { completeFrom: writer.kept()?.completeFrom ?? null, loaded: loadedOf(writer) },
        tables: pullsTables(writer.db),
      };
    } finally {
      await writer.close();
    }
  },
  /** One part in a wait the reads fill, then a refresh that finds newer unloaded receipts. */
  async keeps(states: States) {
    const writer = pullsWriter(states, undefined, fillSizes);
    try {
      await writer.publish({ state: "history", cut: historyCut, history: false, readSeconds: 20 });
      await writer.wait(30_000);
      const part = { completeFrom: writer.kept()?.completeFrom ?? null, loaded: loadedOf(writer) };
      await writer.publish({
        state: "fifteen new credits",
        cut: { ...historyCut, to: at(125) },
        history: false,
      });
      const refreshed = writer.kept()?.completeFrom ?? null;
      await writer.wait(longWaitMs);
      return {
        part,
        refreshed,
        after: writer.kept()?.completeFrom ?? null,
        tables: pullsTables(writer.db),
      };
    } finally {
      await writer.close();
    }
  },
  /** A list read before and after the wait completes the fill, in one generation. */
  async reread(states: States) {
    const writer = pullsWriter(states, routes, fillSizes);
    try {
      await writer.publish({ state: "history", cut: historyCut, history: false });
      const records = async () =>
        pullsListSchema.parse((await listPage(writer)).body).rows.map(({ record }) => record);
      const before = await records();
      await writer.wait(longWaitMs);
      return { before, after: await records() };
    } finally {
      await writer.close();
    }
  },
  /** A list's next page asked for after a history part moved the checkpoint. */
  async cursor(states: States) {
    const writer = pullsWriter(states, routes, fillSizes);
    try {
      const generation = await writer.publish({
        state: "sixty pull requests",
        cut: historyCut,
        history: false,
        readSeconds: 20,
      });
      const first = pullsListSchema.parse((await listPage(writer)).body);
      await writer.wait(30_000);
      const next =
        first.next === null
          ? null
          : await listPage(writer, {
              cursor: first.next,
              generation: generation.id,
            });
      return { next: next?.status ?? null, body: next?.body ?? null };
    } finally {
      await writer.close();
    }
  },
  /**
   * A refresh that can read again only part of the changed pull requests, then the wait after it,
   * and one fill at that refresh's cut.
   */
  async behind(states: States) {
    const [filled, partial] = storageSequences["more changes than one budget"];
    assert(filled && partial);
    const writer = pullsWriter(states, undefined, { pullsPerRead: fillPullsPerRead });
    try {
      const rowsOf = (number: number) =>
        writer.db
          .query("SELECT * FROM pulls_event WHERE repo = ? AND number = ? ORDER BY id, visible")
          .all(repo, number);
      const reviewed = (number: number) =>
        writer.db
          .query("SELECT 1 FROM pulls_event WHERE repo = ? AND number = ? AND id = ?")
          .get(repo, number, `review:${8000 + number}`) !== null;
      const behindRows = () =>
        writer.db
          .query<{ number: number; changedAt: number }, []>(
            "SELECT number, changed_at AS changedAt FROM pulls_behind ORDER BY number"
          )
          .all();
      await writer.publish(filled);
      const credited = loadedOf(writer);
      const before = new Map(credited.map((number) => [number, rowsOf(number)]));
      await writer.publish(partial);
      const unread = credited.filter((number) => !reviewed(number));
      const halfway = {
        loaded: loadedOf(writer),
        reread: credited.filter(reviewed),
        behind: behindRows(),
        unchanged: unread.every(
          (number) => JSON.stringify(rowsOf(number)) === JSON.stringify(before.get(number))
        ),
        unread,
      };
      await writer.wait(longWaitMs);
      const after = {
        behind: behindRows(),
        reread: credited.filter(reviewed),
        completeFrom: writer.kept()?.completeFrom ?? null,
        tables: pullsTables(writer.db),
      };
      const fresh = await publishSteps(
        states,
        [{ state: partial.state, cut: partial.cut }],
        (other) => pullsTables(other.db)
      );
      return { credited, changedAt: filled.cut.to, halfway, after, fresh };
    } finally {
      await writer.close();
    }
  },
  /**
   * A part loads every pull request with a receipt in the window, leaving one earlier pull
   * for a wait after the next foreground refresh.
   */
  async pastWindow(states: States) {
    const writer = pullsWriter(states, undefined, {
      pullsPerRead: 14,
      historyPulls: 14,
      historyUnits: 100_000,
    });
    try {
      await writer.publish({ state: "history", cut: historyCut, history: false, readSeconds: 20 });
      await writer.wait(30_000);
      const part = { completeFrom: writer.kept()?.completeFrom ?? null, loaded: loadedOf(writer) };
      await writer.publish({
        state: "history",
        cut: { ...historyCut, to: at(121) },
        history: false,
      });
      const refreshed = {
        completeFrom: writer.kept()?.completeFrom ?? null,
        loaded: loadedOf(writer),
      };
      await writer.wait(longWaitMs);
      return {
        part,
        refreshed,
        after: { completeFrom: writer.kept()?.completeFrom ?? null, loaded: loadedOf(writer) },
      };
    } finally {
      await writer.close();
    }
  },
  /** A wait whose reads the store refuses, then a wait it answers. */
  async refused(states: States) {
    let refusing = false;
    const refusals: States = (state) => (sql, params) => {
      if (refusing && sql === queries.listed.checks) throw new StoreRefusal("241");
      return states(state)(sql, params);
    };
    const writer = pullsWriter(refusals, undefined, fillSizes);
    try {
      await writer.publish({ state: "history", cut: historyCut, history: false });
      const before = { kept: writer.kept(), tables: pullsTables(writer.db) };
      refusing = true;
      await writer.wait(longWaitMs);
      const failed = { kept: writer.kept(), tables: pullsTables(writer.db) };
      refusing = false;
      await writer.wait(longWaitMs);
      return {
        before,
        failed,
        after: writer.kept()?.completeFrom ?? null,
        tables: pullsTables(writer.db),
      };
    } finally {
      await writer.close();
    }
  },
};

async function readClickHouse(tq: string, sql: string) {
  const settings = /\n\s+SETTINGS\b/.test(sql) ? ", " : "\nSETTINGS ";
  const child = Bun.spawn([tq, "sql", "--format", "JSONEachRow", "-"], {
    stdin: new Blob([`${sql}${settings}max_execution_time = 30, max_memory_usage = 1503238553`]),
    stdout: "pipe",
    stderr: "pipe",
    timeout: 60_000,
  });
  const [stdout, stderr, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  assert(code === 0, `Synthetic ClickHouse read failed (${code}): ${stderr}`);
  return stdout;
}

function stateRows(state: string) {
  if (state === fixtureState) return fixtureRows();
  const rows = storageStates[state];
  assert(rows, `No store rows for the state ${state}`);
  return rows();
}

/** Record the exact SQL of each Pulls scenario against a ClickHouse fixture runner. */
export async function recordPullsSql(run: (sql: string) => Promise<string>) {
  const recorders = new Map<string, ReturnType<typeof recordSql>>();
  const live: States = (state) => {
    let recorder = recorders.get(state);
    if (!recorder) {
      const rows = stateRows(state);
      recorder = recordSql((sql, params) => run(syntheticQuery(sql, params, rows)));
      recorders.set(state, recorder);
    }
    return recorder.read;
  };
  const sequences: (readonly Step[])[] = [];
  for (const name of Object.keys(incrementalCases)) {
    const { incremental, full } = incrementalSteps(name);
    sequences.push(incremental, full);
  }
  for (const name of Object.keys(storageSequences) as (keyof typeof storageSequences)[])
    sequences.push(storageSequences[name], freshSteps(name));
  const tasks = [
    () => runPullsSqlFixture(live(fixtureState), checkRefresh),
    ...sequences.map((steps) => () => publishSteps(live, steps, () => undefined)),
    ...(["more changes than one budget", "new credits beyond one budget"] as const).map(
      (name) => () =>
        publishSteps(live, storageSequences[name], () => undefined, {
          pullsPerRead: fillPullsPerRead,
        })
    ),
    () =>
      publishSteps(
        live,
        storageSequences["new credits beyond one budget"],
        () => undefined,
        fillSizes
      ),
    ...Object.values(historyFills).map((fill) => () => fill(live)),
  ];
  await Promise.all(
    Array.from({ length: 8 }, async () => {
      for (let task = tasks.shift(); task; task = tasks.shift()) await task();
    })
  );
  return Object.fromEntries(
    [...recorders].sort(([a], [b]) => (a < b ? -1 : 1)).map(([state, r]) => [state, r.recordings()])
  );
}

if (import.meta.main) {
  const tq = Bun.which("tq");
  assert(
    tq,
    "Install tq and sign in to the transcript store, then run `bun server/surfaces/pulls/sql-fixture.ts` from packages/activity to re-record recorded-sql.json."
  );
  const recorded = await recordPullsSql((sql) => readClickHouse(tq, sql));
  await Bun.write(
    new URL("./recorded-sql.json", import.meta.url),
    `${JSON.stringify(recorded, null, 2)}\n`
  );
  const count = Object.values(recorded).reduce((total, rows) => total + rows.length, 0);
  console.log(`${count} synthetic ClickHouse responses recorded for the Pulls refresh.`);
}
