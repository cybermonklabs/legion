import { Database } from "bun:sqlite";
import {
  afterAll,
  afterEach,
  beforeAll,
  beforeEach,
  describe,
  expect,
  spyOn,
  test,
} from "bun:test";
import { type ApiRoute, apiRoutes } from "../../../shared/routes";
import { openModel, type ReadModel, type SurfacePreparation } from "../../model";
import { readFailureCause } from "../../model/surface-steps";
import { withSelection } from "../../selection";
import { type StoreReader, StoreResponseError } from "../../sources/store";
import { pullsCoverageSources, pullsDetailSchema, pullsListSchema } from "./contract";
import { readPullHolds } from "./holds";
import { routes } from "./index";
import { migrations } from "./schema";
import { decode, queries } from "./source";
import { historyFills, replayStates } from "./sql-fixture";
import {
  at,
  fillSizes,
  freshSteps,
  historyCut,
  incrementalCases,
  incrementalSteps,
  storageSequences,
  storageStates,
} from "./sql-fixture-scenarios";
import {
  type PullsWriter,
  publishSteps,
  pullsTables,
  pullsWriter,
  repo,
  type States,
  type Step,
  StoreRefusal,
} from "./sql-fixture-store";
import { pullsStep } from "./storage";
import { type UnitLink, unitUrl } from "./units";

const states = await replayStates();

function events(db: Database, number: number) {
  return db
    .query(
      `SELECT id, kind, outcome, CASE WHEN undated = 0 THEN timeline END AS native, received,
        visible, until, unknown_from AS unknownFrom
      FROM pulls_event WHERE repo = ? AND number = ? ORDER BY id, visible`
    )
    .all(repo, number);
}

const pullState = (db: Database, number: number) =>
  db.query("SELECT state FROM pulls_pull WHERE repo = ? AND number = ?").get(repo, number);

const hasReview = (db: Database, number: number, review: string) =>
  db
    .query("SELECT 1 FROM pulls_event WHERE repo = ? AND number = ? AND id = ?")
    .get(repo, number, `review:${review}`) !== null;

const loadedPulls = (db: Database) =>
  new Set(
    db
      .query<{ number: number }, []>("SELECT number FROM pulls_load")
      .all()
      .map(({ number }) => number)
  );

const iso = (time: number) => new Date(time).toISOString();

async function pullsRoute(
  writer: PullsWriter,
  path: ApiRoute,
  root: string,
  window: { from: number; to: number },
  extra: Record<string, string> = {}
) {
  const query = new URLSearchParams({ root, from: iso(window.from), to: iso(window.to), ...extra });
  const response = await writer.fetch(
    new Request(`http://localhost${path}?${query}`, {
      headers: { "Tailscale-User-Login": "fixture@example.com" },
    })
  );
  const body: unknown = await response.json();
  expect(response.status).toBe(200);
  return body;
}

const pullsPage = async (writer: PullsWriter, root: string, window: { from: number; to: number }) =>
  pullsListSchema.parse(await pullsRoute(writer, apiRoutes.pulls, root, window));

const only = (name: keyof typeof storageSequences, use: (db: Database) => unknown) =>
  publishSteps(states, storageSequences[name], (writer) => use(writer.db));

describe("one refresh", () => {
  test("keeps merged and draft snapshots with their search text", async () => {
    await only("snapshots", (db) => {
      expect(
        db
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
      expect(pullState(db, 1)).toEqual({ state: "merged" });
      expect(pullState(db, 2)).toEqual({ state: "draft" });
    });
  });

  test("writes the census terminal state on each credit, where it wins a tie and loses to a newer reopening", async () => {
    await only("census", (db) => {
      expect(
        db.query("SELECT number, terminal, terminal_at FROM pulls_credit ORDER BY number").all()
      ).toEqual([
        { number: 3, terminal: "merged", terminal_at: at(30) },
        { number: 4, terminal: "closed", terminal_at: at(30) },
      ]);
      expect(pullState(db, 3)).toEqual({ state: "merged" });
      expect(pullState(db, 4)).toEqual({ state: "open" });
    });
  });

  test("takes a merged pull request's merge time from its receipts' merged_at, not from the update time of a later edit", async () => {
    await only("merge edited later", (db) => {
      expect(
        db
          .query(
            "SELECT number, state, updated, merged_at, github_merged_at FROM pulls_pull ORDER BY number"
          )
          .all()
      ).toEqual([
        {
          number: 70,
          state: "merged",
          updated: at(40) - 1_000,
          merged_at: at(5),
          github_merged_at: at(5),
        },
        {
          number: 71,
          state: "merged",
          updated: at(45) - 1_000,
          merged_at: at(5),
          github_merged_at: at(5),
        },
      ]);
    });
  });

  test("keeps the newest row of each workflow attempt and job, unknown from its start until that row", async () => {
    await only("workflow", (db) => {
      expect(events(db, 5)).toEqual([
        {
          id: "attempt:700:1",
          kind: "attempt",
          outcome: "success",
          native: at(11),
          received: at(14),
          visible: at(14),
          until: null,
          unknownFrom: at(9),
        },
        {
          id: "attempt:701:1",
          kind: "request",
          outcome: "queued",
          native: at(19),
          received: at(20),
          visible: at(20),
          until: null,
          unknownFrom: null,
        },
        {
          id: "job:9101",
          kind: "job",
          outcome: "success",
          native: at(11),
          received: at(13),
          visible: at(13),
          until: null,
          unknownFrom: at(10),
        },
        {
          id: "job:9102",
          kind: "job",
          outcome: "queued",
          native: at(20),
          received: at(21),
          visible: at(21),
          until: null,
          unknownFrom: null,
        },
      ]);
      expect(events(db, 6)).toEqual([
        {
          id: "attempt:702:2",
          kind: "attempt",
          outcome: "failure",
          native: at(25),
          received: at(30),
          visible: at(30),
          until: null,
          unknownFrom: at(25),
        },
        {
          id: "attempt:703:1",
          kind: "attempt",
          outcome: "in_progress",
          native: null,
          received: at(31),
          visible: at(31),
          until: null,
          unknownFrom: null,
        },
      ]);
      expect(events(db, 8)).toEqual([
        {
          id: "attempt:704:1",
          kind: "attempt",
          outcome: "success",
          native: at(38),
          received: at(40),
          visible: at(40),
          until: null,
          unknownFrom: at(38),
        },
      ]);
    });
  });

  test("an attempt and a job that started by the cut, whose rows the store merged into one received after it, are unknown at the cut", async () => {
    const [step] = storageSequences["merged after the cut"];
    if (!step) throw new Error("The sequence has one step.");
    const writer = pullsWriter(states, routes);
    try {
      await writer.publish(step);
      expect(events(writer.db, 80)).toEqual([
        {
          id: "attempt:959:1",
          kind: "attempt",
          outcome: "success",
          native: at(21),
          received: at(30),
          visible: at(30),
          until: null,
          unknownFrom: at(20),
        },
        {
          id: "attempt:960:1",
          kind: "attempt",
          outcome: "success",
          native: at(11),
          received: at(70),
          visible: at(70),
          until: null,
          unknownFrom: at(10),
        },
        {
          id: "job:9959",
          kind: "job",
          outcome: "success",
          native: at(23),
          received: at(31),
          visible: at(31),
          until: null,
          unknownFrom: at(22),
        },
        {
          id: "job:9960",
          kind: "job",
          outcome: "success",
          native: at(13),
          received: at(71),
          visible: at(71),
          until: null,
          unknownFrom: at(12),
        },
      ]);
      const [row] = (await pullsPage(writer, "DEMO-1", step.cut)).rows;
      expect([row?.number, row?.counts.attempts, row?.counts.requests, row?.counts.jobs]).toEqual([
        80,
        null,
        null,
        null,
      ]);
    } finally {
      await writer.close();
    }
  });

  test("an attempt or job whose kept row is waiting or pending has not started: a request, with no unknown time", async () => {
    await only("waiting and pending", (db) => {
      const unstarted = (
        id: string,
        kind: string,
        outcome: string,
        native: number,
        received: number
      ) => ({
        id,
        kind,
        outcome,
        native,
        received,
        visible: received,
        until: null,
        unknownFrom: null,
      });
      expect(events(db, 90)).toEqual([
        unstarted("attempt:990:1", "request", "waiting", at(10), at(12)),
        unstarted("attempt:991:1", "request", "pending", at(10), at(12)),
        unstarted("job:9990", "job", "waiting", at(11), at(13)),
        unstarted("job:9991", "job", "pending", at(11), at(13)),
      ]);
    });
  });

  test("a job linked only through a check bounds the Pulls checkpoint", async () => {
    const steps: Step[] = storageSequences.links.map((step) => ({ ...step, history: false }));
    await publishSteps(states, steps, (writer, kept) => {
      expect(loadedPulls(writer.db).size).toBe(0);
      expect({
        newest: writer.db
          .query("SELECT number, newest FROM pulls_newest WHERE repo = ? ORDER BY number")
          .all(repo),
        completeFrom: kept[0]?.completeFrom,
      }).toEqual({
        newest: [
          { number: 6, newest: at(15) },
          { number: 7, newest: at(16) },
        ],
        completeFrom: at(16) + 1,
      });
    });
  });

  test("a newest receipt saved by an older writer is read again", async () => {
    const writer = pullsWriter(states);
    const [step] = storageSequences.links;
    if (!step) throw new Error("The links fixture has no refresh.");
    try {
      writer.db.run("INSERT INTO pulls_newest (repo, number, newest) VALUES (?, 7, ?)", [
        repo,
        at(13),
      ]);
      writer.db.run("INSERT INTO pulls_newest_cut (singleton, observed_at) VALUES (1, ?)", [
        step.cut.observedAt ?? step.cut.to,
      ]);

      await writer.publish({ ...step, history: false });

      expect(
        writer.db.query("SELECT newest FROM pulls_newest WHERE repo = ? AND number = 7").get(repo)
      ).toEqual({ newest: at(16) });
      expect(writer.kept()?.completeFrom).toBe(at(16) + 1);
    } finally {
      await writer.close();
    }
  });

  test("a window roll and expansion replace loaded check jobs when the newest receipt stays fixed", async () => {
    const observedKeys: number[][] = [];
    const observed: States = (state) => async (sql, params) => {
      const answer = await states(state)(sql, params);
      if (sql === queries.newestListed) {
        observedKeys.push(
          answer
            .trim()
            .split("\n")
            .map((row) => JSON.parse(row).number)
            .sort()
        );
      }
      return answer;
    };
    const steps = storageSequences["same-observation window change"];
    const writer = pullsWriter(observed, routes);
    const captures: unknown[] = [];
    try {
      for (const step of steps) {
        const generation = await writer.publish(step);
        expect(
          writer.db.query("SELECT window_from FROM pulls_load WHERE number = 79").get()
        ).toEqual({ window_from: at(0) });
        const detail = pullsDetailSchema.parse(
          await pullsRoute(writer, apiRoutes.pullsDetail, "DEMO-2", step.cut, {
            repo,
            number: "78",
            generation: generation.id,
          })
        );
        captures.push({
          newest: writer.db.query("SELECT newest FROM pulls_newest WHERE number = 78").get(),
          stored: events(writer.db, 78).some((row) => (row as UnitLink).id === "job:90178"),
          jobs: detail.events.filter((row) => row.kind === "job").map((row) => row.id),
          completed: writer.kept()?.completeFrom,
        });
      }
      expect(captures).toEqual([
        { newest: { newest: at(115) }, stored: true, jobs: ["job:90178"], completed: null },
        { newest: { newest: at(115) }, stored: false, jobs: [], completed: null },
        { newest: { newest: at(115) }, stored: true, jobs: ["job:90178"], completed: null },
      ]);
      expect(observedKeys).toEqual([
        [73, 78],
        [73, 78],
      ]);
    } finally {
      await writer.close();
    }
  });

  test("links a job through its run or a check ID, and resolves a check once its job is known", async () => {
    await only("links", (db) => {
      expect(events(db, 6)).toEqual([
        {
          id: "attempt:800:1",
          kind: "attempt",
          outcome: "in_progress",
          native: at(9),
          received: at(10),
          visible: at(10),
          until: null,
          unknownFrom: at(9),
        },
        {
          id: "check:9005",
          kind: "unresolved",
          outcome: null,
          native: null,
          received: at(14),
          visible: at(14),
          until: null,
          unknownFrom: null,
        },
        {
          id: "job:9001",
          kind: "job",
          outcome: "success",
          native: at(10),
          received: at(11),
          visible: at(11),
          until: null,
          unknownFrom: at(10),
        },
        {
          id: "job:9002",
          kind: "job",
          outcome: "failure",
          native: at(11),
          received: at(15),
          visible: at(15),
          until: null,
          unknownFrom: at(12),
        },
      ]);
      expect(events(db, 7)).toEqual([
        {
          id: "check:9003",
          kind: "unresolved",
          outcome: "success",
          native: null,
          received: at(13),
          visible: at(13),
          until: at(16),
          unknownFrom: null,
        },
        {
          id: "job:9003",
          kind: "job",
          outcome: "success",
          native: at(15),
          received: at(16),
          visible: at(16),
          until: null,
          unknownFrom: null,
        },
      ]);
      expect(db.query("SELECT count(*) AS n FROM pulls_event WHERE id = 'job:9004'").get()).toEqual(
        {
          n: 0,
        }
      );
    });
  });

  describe("a pull_request attempt whose kept row lists no pull request", () => {
    const named = (db: Database, ids: string[]) =>
      db
        .query(
          `SELECT number, id FROM pulls_event WHERE id IN (${ids.map(() => "?").join(", ")}) ORDER BY id`
        )
        .all(...ids);
    // Each row reads the same published scenario and writes nothing, so they share one writer.
    let heads: PullsWriter | undefined;
    beforeAll(async () => {
      const writer = pullsWriter(states);
      try {
        for (const step of storageSequences.heads) await writer.publish(step);
      } catch (error) {
        await writer.close();
        throw error;
      }
      heads = writer;
    });
    afterAll(async () => {
      await heads?.close();
    });
    const onHeads = (use: (db: Database) => void) => {
      if (!heads) throw new Error("The heads scenario was not published.");
      use(heads.db);
    };

    test("counts, with its jobs, for the one pull request whose head was its commit at the run's creation", () => {
      onHeads((db) => {
        expect(events(db, 60)).toEqual([
          {
            id: "attempt:900:1",
            kind: "attempt",
            outcome: "success",
            native: at(11),
            received: at(12),
            visible: at(12),
            until: null,
            unknownFrom: at(10),
          },
          {
            id: "job:9900",
            kind: "job",
            outcome: "success",
            native: at(11),
            received: at(13),
            visible: at(13),
            until: null,
            unknownFrom: at(11),
          },
        ]);
      });
    });

    test("counts for no pull request when its commit was the head of two", () => {
      onHeads((db) => {
        expect(named(db, ["attempt:901:1", "job:9901"])).toEqual([]);
      });
    });

    test("counts for no pull request when GitHub recorded its commit as a head only after the run's creation", () => {
      onHeads((db) => {
        expect(named(db, ["attempt:903:1", "job:9903"])).toEqual([]);
      });
    });

    test("counts from the receipt of the head record when that came after the attempt's own receipt", () => {
      onHeads((db) => {
        expect(events(db, 64)).toEqual([
          {
            id: "attempt:904:1",
            kind: "attempt",
            outcome: "success",
            native: at(11),
            received: at(12),
            visible: at(15),
            until: null,
            unknownFrom: null,
          },
          {
            id: "job:9904",
            kind: "job",
            outcome: "success",
            native: at(11),
            received: at(13),
            visible: at(15),
            until: null,
            unknownFrom: null,
          },
        ]);
      });
    });

    test("a push run on a pull request's head commit counts for no pull request", () => {
      onHeads((db) => {
        expect(named(db, ["attempt:902:1", "job:9902"])).toEqual([]);
      });
    });
  });

  test("writes each pull state's head and each queue action, keeping the latest of each before the window", async () => {
    const deliveries = storageStates.queue?.().deliveries ?? [];
    const key = (received: number) => deliveries.find((row) => row.received === received)?.key;
    await only("queue", (db) => {
      expect(
        db.query("SELECT received, head_sha FROM pulls_snapshot ORDER BY received").all()
      ).toEqual([
        { received: at(-30), head_sha: "h0" },
        { received: at(-20), head_sha: "h1" },
        { received: at(10), head_sha: "h1" },
        { received: at(20), head_sha: "h2" },
      ]);
      expect(
        db
          .query("SELECT id, action, reason, native, received FROM pulls_queue ORDER BY received")
          .all()
      ).toEqual([
        {
          id: key(at(-30)),
          action: "dequeued",
          reason: "CI_FAILURE",
          native: at(-30) - 1_000,
          received: at(-30),
        },
        {
          id: key(at(10)),
          action: "enqueued",
          reason: "",
          native: at(10) - 1_000,
          received: at(10),
        },
        {
          id: key(at(20)),
          action: "auto_merge_disabled",
          reason: "Manually disabled by user",
          native: at(20) - 1_000,
          received: at(20),
        },
      ]);
      expect(db.query("SELECT github_head FROM pulls_pull").get()).toEqual({ github_head: "h2" });
    });
  });
});

describe("a filled window and the refreshes after it write the tables one fill writes at the same cut", () => {
  const writers: PullsWriter[] = [];
  beforeEach(() => {
    writers.push(pullsWriter(states));
    writers.push(pullsWriter(states));
  });
  afterEach(async () => {
    await Promise.all(writers.splice(0).map((writer) => writer.close()));
  });

  test.each(Object.keys(incrementalCases))("after %s", async (name) => {
    const opened = writers.splice(0);
    try {
      const [incrementalWriter, fullWriter] = opened;
      if (!incrementalWriter || !fullWriter) throw new Error("Both Pulls writers must be open.");
      const { incremental, full } = incrementalSteps(name);
      const tables = async (writer: PullsWriter, steps: readonly Step[]) => {
        for (const step of steps) await writer.publish(step);
        return pullsTables(writer.db);
      };
      expect(await tables(incrementalWriter, incremental)).toEqual(await tables(fullWriter, full));
    } finally {
      await Promise.all(opened.map((writer) => writer.close()));
    }
  });
});

describe("the surface step contract", () => {
  // A fresh publish gives the same tables each time, so rows that compare with one share it.
  const freshTables = new Map<string, Promise<ReturnType<typeof pullsTables>>>();
  const fresh = (name: keyof typeof storageSequences) => {
    let tables = freshTables.get(name);
    if (!tables) {
      tables = publishSteps(states, freshSteps(name), (writer) => pullsTables(writer.db));
      freshTables.set(name, tables);
    }
    return tables;
  };

  test("a refresh whose Pulls write was not kept loses nothing: the next reads from the last kept one", async () => {
    const name = "a failed refresh";
    const published = await publishSteps(states, storageSequences[name], (writer, kept) => ({
      kept: kept.map((preparation) => preparation?.observedAt),
      tables: pullsTables(writer.db),
    }));
    expect(published).toEqual({
      kept: [at(120), at(120), at(160)],
      tables: await fresh(name),
    });
  });

  test("a Pulls retry discovers repository names from deliveries since the last kept read", async () => {
    const reads: string[] = [];
    const historical = repo.toUpperCase();
    const latelyWritten = repo.replace(/^[a-z]/, (first) => first.toUpperCase());
    const later = repo.replace(/\/[a-z]/, (prefix) => prefix.toUpperCase());
    using lookup = new Database(":memory:");
    lookup.exec(`
      ATTACH DATABASE ':memory:' AS events;
      CREATE TABLE events.github_deliveries_public (repository TEXT, received_at INTEGER, written_at INTEGER);
      CREATE TABLE pulls (repo TEXT);
    `);
    lookup.run("INSERT INTO pulls VALUES (?)", [repo]);
    const deliver = lookup.query("INSERT INTO events.github_deliveries_public VALUES (?, ?, ?)");
    deliver.run(historical, at(30), at(31));
    deliver.run(latelyWritten, at(30), at(123));
    deliver.run(repo, at(124), at(125));
    deliver.run(later, at(161), at(162));
    const logged: States = (state) => (sql, params) => {
      reads.push(`${state}: ${sql.match(/^\s*\/\* ([\w:-]+) \*\//)?.[1]}`);
      if (state === "new receipt" && sql === queries.changed) {
        const names = sql.match(
          /github_pulls AS \([\s\S]*?repository IN \((SELECT DISTINCT repository[\s\S]*?)\)\s+AND kind/
        )?.[1];
        if (!names)
          throw new Error("The changed-pulls read did not select GitHub repository names.");
        const bound = new Map(params);
        const selection = names
          .replace(/fromUnixTimestamp64Milli\(\{(\w+):Int64\}, 'UTC'\)/g, (_, name: string) => {
            const value = bound.get(name);
            if (value === undefined || !/^\d+$/.test(value))
              throw new Error(`The changed-pulls read did not bind ${name} to a time.`);
            return value;
          })
          .replaceAll("least(", "min(")
          .replaceAll("greatest(", "max(");
        expect(lookup.query(selection).values().flat().toSorted()).toEqual(
          [latelyWritten, repo].toSorted()
        );
        reads.push("new receipt: selected GitHub repository names");
      }
      return states(state)(sql, params);
    };
    await publishSteps(logged, storageSequences["a failed refresh"], () => undefined);
    expect(reads).toContain("history: pulls:newest");
    const after = reads.filter((read) => read.startsWith("new receipt: "));
    expect(after).toContain("new receipt: selected GitHub repository names");
    expect(after).toContain("new receipt: pulls:newest-listed");
    expect(after).not.toContain("new receipt: pulls:newest");
  });

  test("a refresh re-reads the day loaded longest ago, so a receipt the store showed too late for its refresh is repaired", async () => {
    const name = "a change lost to replica lag";
    const published = await publishSteps(states, storageSequences[name], (writer) => ({
      repaired: hasReview(writer.db, 21, "6021"),
      tables: pullsTables(writer.db),
    }));
    expect(published).toEqual({ repaired: true, tables: await fresh(name) });
  });

  const historyRows = () => {
    const rows = storageStates.history?.();
    if (!rows) throw new Error("No history state.");
    const credited = [...new Set(rows.credits.map(({ number }) => number))].sort((a, b) => a - b);
    const receivedSince = (time: number) =>
      [
        ...new Set(
          [
            ...rows.deliveries.filter((row) => row.received >= time).map(({ number }) => number),
            ...rows.runs.filter((row) => row.received >= time).flatMap(({ pulls }) => pulls),
            ...rows.jobs
              .filter((job) => job.received >= time)
              .flatMap(
                (job) =>
                  rows.runs.find((row) => row.run === job.run && row.attempt === job.attempt)
                    ?.pulls ?? []
              ),
          ].filter((number) => credited.includes(number))
        ),
      ].sort((a, b) => a - b);
    return { credited, receivedSince };
  };

  test("a fill larger than one part completes through history parts in the writer's wait", async () => {
    const { credited } = historyRows();
    const filled = await historyFills.parts(states);
    expect(filled.before).toEqual({ completeFrom: expect.any(Number), loaded: [] });
    expect(filled.parts).toBeGreaterThanOrEqual(3);
    const parts = filled.loads.slice(1).map((loaded, index) => loaded - (filled.loads[index] ?? 0));
    expect(parts.every((pulls) => pulls >= 1 && pulls <= fillSizes.historyPulls)).toBe(true);
    expect(parts.slice(0, -1).some((pulls) => pulls < fillSizes.historyPulls)).toBe(true);
    expect(filled.after).toEqual({ completeFrom: null, loaded: credited });
    expect(filled.tables).toEqual(await fresh("a fill in history parts"));
  });

  test("Pulls history keeps its existing values and checkpoint while GitHub parts are queued", async () => {
    const writer = pullsWriter(states, undefined, fillSizes);
    try {
      const generation = await writer.publish({
        state: "history",
        cut: historyCut,
        history: false,
        replicaLagging: true,
      });
      const before = writer.kept();
      if (before?.completeFrom == null) throw new Error("The initial fill is not pending.");
      expect(loadedPulls(writer.db).size).toBe(0);
      await writer.wait(30_000);
      expect(writer.kept()).toEqual({
        ...before,
        generation: generation.id,
        historyError: expect.stringContaining("replication is behind for events.github_deliveries"),
      });
      expect(loadedPulls(writer.db).size).toBe(0);
    } finally {
      await writer.close();
    }
  });

  test("history loads the newest receipts first and a refresh retracts coverage for newer unloaded credits", async () => {
    const { credited, receivedSince } = historyRows();
    const filled = await historyFills.keeps(states);
    const checkpoint = filled.part.completeFrom;
    if (checkpoint === null) throw new Error("One part completed the fill.");
    expect(filled.part.loaded.length).toBeGreaterThan(0);
    expect(filled.part.loaded.length).toBeLessThan(credited.length);
    expect(
      receivedSince(checkpoint).filter((number) => !filled.part.loaded.includes(number))
    ).toEqual([]);
    expect(filled.refreshed).toBe(at(110) + 1);
    expect(filled.refreshed).toBeGreaterThan(checkpoint);
    expect(filled.after).toBeNull();
    expect(filled.tables).toEqual(await fresh("new credits beyond one budget"));
  });

  test("a list read in the generation a history part extended shows the rows it loaded", async () => {
    const { credited } = historyRows();
    const read = await historyFills.reread(states);
    expect(read.before).toEqual(credited.map(() => "not_loaded"));
    expect(read.after).not.toContain("not_loaded");
  });

  test("a list's next page asked for after a history part moved the checkpoint is stale", async () => {
    const paged = await historyFills.cursor(states);
    expect(paged).toEqual({
      next: 409,
      body: expect.objectContaining({
        error: expect.objectContaining({ code: "stale_generation" }),
      }),
    });
  });

  test("keeps the frontier at the window edge while an earlier pull still needs to load", async () => {
    const { credited } = historyRows();
    const filled = await historyFills.pastWindow(states);
    expect(filled.part.completeFrom).toBe(historyCut.from + 1);
    expect(filled.part.loaded.length).toBe(credited.length - 1);
    expect(filled.refreshed.completeFrom).toBe(filled.part.completeFrom);
    expect(filled.refreshed.loaded).toEqual(filled.part.loaded);
    expect(filled.after).toEqual({ completeFrom: null, loaded: credited });
  });

  test("a history part the store refuses loses nothing, and the next wait completes the fill", async () => {
    const filled = await historyFills.refused(states);
    expect(filled.failed).toEqual(filled.before);
    expect(filled.after).toBeNull();
    expect(filled.tables).toEqual(await fresh("a fill in history parts"));
  });

  test("new credits wait for the history fill, after a refresh reads the loaded pull requests that changed", async () => {
    const name = "new credits beyond one budget";
    const added = Array.from({ length: 15 }, (_, index) => 40 + index);
    const published = await publishSteps(
      states,
      storageSequences[name],
      (writer) => {
        const loaded = loadedPulls(writer.db);
        const waiting = added.filter((number) => !loaded.has(number));
        return {
          changedReadFirst: hasReview(writer.db, 21, "8121"),
          partial: writer.kept()?.completeFrom !== null,
          waiting,
          waitingRows: waiting.flatMap((number) =>
            writer.db
              .query("SELECT id FROM pulls_snapshot WHERE repo = ? AND number = ?")
              .all(repo, number)
          ),
        };
      },
      fillSizes
    );
    expect(published).toEqual({
      changedReadFirst: true,
      partial: true,
      waiting: added,
      waitingRows: [],
    });
  });

  test("the list holds every credited pull request while new credits wait for the fill, each not loaded with its units unknown", async () => {
    const steps: readonly Step[] = storageSequences["new credits beyond one budget"];
    const last = steps.at(-1);
    if (!last) throw new Error("The sequence has steps.");
    const credited = [
      ...new Set((storageStates[last.state]?.().credits ?? []).map(({ number }) => number)),
    ].sort((a, b) => a - b);
    const writer = pullsWriter(states, routes, fillSizes);
    try {
      for (const step of steps) await writer.publish(step);
      const loaded = loadedPulls(writer.db);
      const page = await pullsPage(writer, "DEMO-1", last.cut);
      expect(page.rows.map(({ number }) => number).sort((a, b) => a - b)).toEqual(credited);
      const waiting = page.rows.filter(({ number }) => !loaded.has(number));
      expect(waiting.length).toBeGreaterThan(0);
      expect(waiting.flatMap(({ counts }) => Object.values(counts)).every((n) => n === null)).toBe(
        true
      );
    } finally {
      await writer.close();
    }
  });

  test("a page whose Pulls refresh failed scopes the last good pull requests by the current issue tree, and says from when they are", async () => {
    const writer = pullsWriter(states, routes);
    try {
      await writer.publish({ state: "history", cut: historyCut });
      const credited = loadedPulls(writer.db).size;
      await writer.publish({
        state: "history",
        cut: { ...historyCut, to: at(130) },
        pullsFails: true,
        tree: { "DEMO-2": ["DEMO-4"], "DEMO-3": ["DEMO-1"], "DEMO-4": [] },
      });
      const window = { from: at(0), to: at(120) };
      const moved = await pullsPage(writer, "DEMO-4", window);
      expect(moved.rows.length).toBe(credited);
      expect(moved.rows.every((row) => row.issues.includes("DEMO-2"))).toBe(true);
      expect((await pullsPage(writer, "DEMO-1", window)).rows).toEqual([]);
      const behind = {
        dataFrom: iso(at(120)),
        reason: writer.kept()?.reason ?? null,
        completeFrom: null,
      };
      expect(behind.reason).toEqual(expect.any(String));
      expect(moved.receipt.surfaceData).toEqual(behind);
      expect(moved.rows.find(({ number }) => number === 11)?.state).toBe("merged");
      const earlier = pullsListSchema.parse(
        await pullsRoute(writer, apiRoutes.pulls, "DEMO-4", window, {
          observedAt: iso(at(119)),
        })
      );
      expect(earlier.rows.find(({ number }) => number === 11)?.state).toBe("open");
      const detail = pullsDetailSchema.parse(
        await pullsRoute(writer, apiRoutes.pullsDetail, "DEMO-4", window, {
          repo,
          number: "10",
          generation: moved.receipt.generation,
        })
      );
      expect(detail.receipt.surfaceData).toEqual(behind);
    } finally {
      await writer.close();
    }
  });

  test("a refused refresh cannot confirm a stored job on either Pulls route", async () => {
    const [saved] = storageSequences["merged after the cut"];
    const rows = storageStates["merged after the cut"]?.();
    const credit = rows?.credits[0];
    if (!saved || !rows || !credit) throw new Error("The fixture must include a credited pull.");
    const future = rows.jobs.find((job) => job.received > saved.cut.to);
    const received = rows.jobs.find((job) => job.received <= saved.cut.to);
    if (!future || !received)
      throw new Error("The fixture must include jobs on both sides of the cut.");
    const { number } = credit;
    const id = `job:${future.job}`;
    const next = { ...saved.cut, to: future.received + 60_000 };
    let refused = false;
    let model: ReadModel | undefined;
    const writer = pullsWriter(
      (state) => (sql, params) => {
        if (refused && sql === queries.changed) throw new StoreRefusal("241");
        return states(state)(sql, params);
      },
      (deps) => {
        model = deps.model;
        return routes(deps);
      }
    );
    const errors = spyOn(console, "error").mockImplementation(() => undefined);
    try {
      const previous = await writer.publish(saved);
      const stored = events(writer.db, number);
      expect(stored).toContainEqual(
        expect.objectContaining({ id, kind: "job", visible: future.received })
      );
      refused = true;
      await expect(writer.publish({ ...saved, cut: next })).rejects.toThrow("ClickHouse 241");
      const core = writer.db
        .query<{ id: string; observedAt: number }, []>(
          "SELECT id, observed_at AS observedAt FROM generation"
        )
        .get();
      if (!core) throw new Error("The core must publish independently of Pulls.");
      expect(core.observedAt).toBe(next.to);
      expect(core.id).not.toBe(previous.id);
      expect(events(writer.db, number)).toEqual(stored);
      expect(writer.kept()).toMatchObject({
        generation: previous.id,
        observedAt: previous.observedAt,
        completeFrom: null,
        failedAt: core.observedAt,
      });
      expect(
        errors.mock.calls.some((call) => call.some((arg) => arg instanceof StoreResponseError))
      ).toBe(true);
      const surfaceData = {
        dataFrom: iso(previous.observedAt),
        reason: expect.stringContaining("ClickHouse 241"),
        completeFrom: null,
      };
      for (const requested of [undefined, core.observedAt, previous.observedAt - 1]) {
        const params: Record<string, string> =
          requested === undefined ? {} : { observedAt: iso(requested) };
        const effective = Math.min(requested ?? core.observedAt, previous.observedAt);
        const list = pullsListSchema.parse(
          await pullsRoute(writer, apiRoutes.pulls, "DEMO-1", next, params)
        );
        const detail = pullsDetailSchema.parse(
          await pullsRoute(writer, apiRoutes.pullsDetail, "DEMO-1", next, {
            ...params,
            generation: list.receipt.generation,
            repo,
            number: String(number),
          })
        );
        expect([list.observedAt, detail.observedAt]).toEqual([iso(effective), iso(effective)]);
        expect([list.receipt.generation, detail.receipt.generation]).toEqual([core.id, core.id]);
        expect([list.receipt.surfaceData, detail.receipt.surfaceData]).toEqual([
          surfaceData,
          surfaceData,
        ]);
        expect(list.rows).toHaveLength(1);
        expect(list.rows[0]).toMatchObject({ counts: { jobs: null }, failedJobs: null });
        expect(detail.pull).toMatchObject({ counts: { jobs: null }, failedJobs: null });
        expect(detail.events.find((event) => event.id === `job:${received.job}`)).toMatchObject({
          kind: "job",
          outcome: received.conclusion,
        });
        expect(detail.events.find((event) => event.id === id)).toMatchObject({
          kind: "job_unknown",
          outcome: null,
        });
      }
      if (!model) throw new Error("The fixture must register routes with a read model.");
      const holds = withSelection(
        model,
        {
          scope: { kind: "roots", roots: ["DEMO-1"] },
          window: { from: iso(next.from), to: iso(next.to) },
        },
        (read) => readPullHolds(writer.db, read, { observedAt: core.observedAt })
      );
      expect(
        holds.coverage.find(({ source }) => source === pullsCoverageSources.jobs)
      ).toMatchObject({ through: iso(received.received) });
    } finally {
      errors.mockRestore();
      await writer.close();
    }
  });

  test("a refused Pulls refresh clips expanded windows to the saved preparation on both routes", async () => {
    const [wide, kept] = storageSequences["same-observation window change"];
    if (!wide || !kept) throw new Error("The fixture needs a wide and a narrowed preparation.");
    const writer = pullsWriter(states, routes);
    const errors = spyOn(console, "error").mockImplementation(() => undefined);
    try {
      const initial = await writer.publish(wide);
      const pull = { repo, number: "78" };
      const wideDetail = pullsDetailSchema.parse(
        await pullsRoute(writer, apiRoutes.pullsDetail, "DEMO-1", wide.cut, {
          ...pull,
          generation: initial.id,
        })
      );
      expect(wideDetail.pull.counts.jobs).toBe(1);
      expect(wideDetail.events).toContainEqual(expect.objectContaining({ id: "job:90178" }));
      const saved = await writer.publish(kept);
      const savedWindow = { from: iso(kept.cut.from), to: iso(kept.cut.to) };
      const savedList = await pullsPage(writer, "DEMO-1", kept.cut);
      const savedDetail = pullsDetailSchema.parse(
        await pullsRoute(writer, apiRoutes.pullsDetail, "DEMO-1", kept.cut, {
          ...pull,
          generation: saved.id,
        })
      );
      expect(savedList.rows.some(({ number }) => number === 78)).toBe(true);
      expect(savedDetail.events.some(({ id }) => id === "job:90178")).toBe(false);
      const expanded = { from: wide.cut.from, to: at(190) };
      const core = await writer.publish({ ...kept, cut: expanded, pullsFails: true });
      const list = await pullsPage(writer, "DEMO-1", expanded);
      const detail = pullsDetailSchema.parse(
        await pullsRoute(writer, apiRoutes.pullsDetail, "DEMO-1", expanded, {
          ...pull,
          generation: core.id,
        })
      );
      expect([list.receipt.window, detail.receipt.window]).toEqual([savedWindow, savedWindow]);
      for (const receipt of [list.receipt, detail.receipt])
        expect(receipt.coverage).toContainEqual(
          expect.objectContaining({ source: "Pull request window", state: "partial" })
        );
      expect(list.rows).toEqual(savedList.rows);
      expect(detail.pull).toEqual(savedDetail.pull);
      expect(detail.events).toEqual(savedDetail.events);
      for (const path of [apiRoutes.pulls, apiRoutes.pullsDetail]) {
        for (const outside of [
          { from: wide.cut.from, to: kept.cut.from },
          { from: kept.cut.to, to: expanded.to },
        ]) {
          const query = new URLSearchParams({
            root: "DEMO-1",
            from: iso(outside.from),
            to: iso(outside.to),
            ...(path === apiRoutes.pullsDetail ? pull : {}),
            generation: core.id,
          });
          const response = await writer.fetch(
            new Request(`http://localhost${path}?${query}`, {
              headers: { "Tailscale-User-Login": "fixture@example.com" },
            })
          );
          expect(response.status).toBe(416);
          expect(await response.json()).toMatchObject({
            error: {
              code: "window_unavailable",
              message: expect.stringContaining(savedWindow.from),
            },
          });
        }
      }
      writer.db.run("UPDATE pulls_newest_cut SET window_from = NULL, window_to = NULL");
      const unscoped = new URLSearchParams({ root: "DEMO-1", ...savedWindow });
      const response = await writer.fetch(
        new Request(`http://localhost${apiRoutes.pulls}?${unscoped}`, {
          headers: { "Tailscale-User-Login": "fixture@example.com" },
        })
      );
      expect(response.status).toBe(503);
      expect(await response.json()).toMatchObject({ error: { code: "pulls_unavailable" } });
    } finally {
      errors.mockRestore();
      await writer.close();
    }
  });

  test("a pull request not loaded yet shows its units as unknown, and the page says the earlier days are loading", async () => {
    const [first] = storageSequences["a fill in history parts"];
    if (!first) throw new Error("The sequence has a first step.");
    const writer = pullsWriter(states, routes, fillSizes);
    try {
      await writer.publish(first);
      const loaded = loadedPulls(writer.db);
      const page = await pullsPage(writer, "DEMO-1", first.cut);
      const waiting = page.rows.filter((row) => !loaded.has(row.number));
      expect(waiting.length).toBeGreaterThan(0);
      const unknown = {
        counts: {
          reviews: null,
          decisions: null,
          attempts: null,
          requests: null,
          jobs: null,
          unresolved: null,
        },
        failedJobs: null,
        changesRequested: null,
      };
      expect(
        waiting.map(({ counts, failedJobs, changesRequested }) => ({
          counts,
          failedJobs,
          changesRequested,
        }))
      ).toEqual(waiting.map(() => unknown));
      const completeFrom = writer.kept()?.completeFrom ?? null;
      expect(completeFrom).not.toBeNull();
      expect(page.receipt.surfaceData).toEqual({
        dataFrom: null,
        reason: null,
        completeFrom: iso(completeFrom ?? 0),
      });
    } finally {
      await writer.close();
    }
  });

  // Both rows below check the same fill: the first its refresh, the second the wait after it.
  let behind: ReturnType<typeof historyFills.behind> | undefined;
  const behindFill = () => {
    behind ??= historyFills.behind(states);
    return behind;
  };

  test("a refresh that reads again only half of the changed pull requests loses no row, and records the others as behind", async () => {
    const { credited, changedAt, halfway } = await behindFill();
    expect(halfway.loaded).toEqual(credited);
    expect(halfway.reread.length).toBeGreaterThan(0);
    expect(halfway.unread.length).toBeGreaterThan(0);
    expect(halfway.unchanged).toBe(true);
    expect(halfway.behind).toEqual(halfway.unread.map((number) => ({ number, changedAt })));
  });

  test("the wait after it updates the pull requests behind first, and brings all of them up to date", async () => {
    const { credited, after, fresh } = await behindFill();
    expect(after).toEqual({ behind: [], reread: credited, completeFrom: null, tables: fresh });
  });
});

describe("a failed store read", () => {
  const [first, second] = incrementalSteps("a new receipt on one pull request").incremental;
  if (!first || !second) throw new Error("The case has two steps.");
  const filled: Step = first;
  const changed: Step = second;

  async function failOn(fail: (sql: string) => string | undefined) {
    let failing = false;
    const answers: States = (state) => (sql, params) =>
      (failing && fail(sql)) || states(state)(sql, params);
    const logged = spyOn(console, "error").mockImplementation(() => undefined);
    const writer = pullsWriter(answers);
    try {
      const first = await writer.publish(filled);
      const before = pullsTables(writer.db);
      failing = true;
      await writer.publish(changed).catch(() => undefined);
      const cause = logged.mock.calls.flat().find((value) => value instanceof Error);
      return {
        first: first.id,
        kept: writer.kept(),
        unchanged: Bun.deepEquals(pullsTables(writer.db), before),
        failure: writer.failure(),
        cause,
        lines: logged.mock.calls.map(([text]) => String(text)),
      };
    } finally {
      logged.mockRestore();
      await writer.close();
    }
  }
  const refuse = (query: string) => (sql: string) => {
    if (sql === query) throw new StoreRefusal("241");
    return undefined;
  };

  test("keeps the last good tables, says why on the surface, and logs which read failed with the store's text", async () => {
    const checks = await failOn(refuse(queries.listed.checks));
    const jobs = await failOn(refuse(queries.listed.jobs));
    for (const failed of [checks, jobs]) {
      expect(failed.kept?.generation).toBe(failed.first);
      expect(failed.kept?.reason).toContain("241");
      expect(failed.unchanged).toBe(true);
      expect(failed.failure).toBeNull();
      expect(Bun.inspect(failed.cause)).toContain("synthetic refusal");
    }
    const onlyIn = (a: string[], b: string[]) => a.filter((line) => !b.includes(line));
    expect(onlyIn(checks.lines, jobs.lines)).toHaveLength(1);
    expect(onlyIn(jobs.lines, checks.lines)).toHaveLength(1);
  });

  test("an answer the step cannot decode keeps the core's reason for that answer", async () => {
    const invalid = { repo, id: "not-a-run" };
    const decoding = (() => {
      try {
        decode.runs(invalid);
      } catch (error) {
        return error;
      }
      throw new Error("The row must not decode.");
    })();
    const failed = await failOn((sql) =>
      sql === queries.listed.runs ? `${JSON.stringify(invalid)}\n` : undefined
    );
    expect(failed.kept?.generation).toBe(failed.first);
    expect(failed.kept?.reason).toEndWith(readFailureCause(decoding));
    expect(failed.kept?.reason).not.toEndWith(readFailureCause(new Error("A read failed.")));
  });

  test("a truncated listed newest answer keeps the previous preparation and retries", async () => {
    let truncate = false;
    const writer = pullsWriter(
      (state) => (sql, params) =>
        truncate && sql === queries.newestListed ? "" : states(state)(sql, params)
    );
    try {
      await writer.publish(filled);
      const before = writer.kept();
      const newest = () =>
        writer.db.query("SELECT * FROM pulls_newest ORDER BY repo, number").all();
      const saved = newest();
      expect(saved.length).toBeGreaterThan(0);
      truncate = true;
      await writer
        .publish({ ...changed, pullsFails: false, history: false })
        .catch(() => undefined);
      expect(writer.kept()).toMatchObject({
        generation: before?.generation,
        observedAt: before?.observedAt,
        completeFrom: before?.completeFrom,
        reason: expect.any(String),
      });
      expect(newest()).toEqual(saved);
      truncate = false;
      const retry = await writer.publish(changed);
      expect(writer.kept()).toMatchObject({ generation: retry.id, reason: null });
      expect(newest()).not.toEqual(saved);
    } finally {
      await writer.close();
    }
  });
});

test("each unit links to its GitHub page", () => {
  const site = `https://github.com/${repo}`;
  const base = { repo, number: 7, runId: "87042063192", attempt: 2 };
  const units: UnitLink[] = [
    { ...base, id: "review:7301", kind: "review" },
    { ...base, id: "dismissal:7301", kind: "decision" },
    { ...base, id: "attempt:87042063192:2", kind: "attempt" },
    { ...base, id: "attempt:87042063192:2", kind: "attempt_unknown" },
    { ...base, id: "job:9001", kind: "job_unknown" },
    { ...base, id: "check:9005", kind: "unresolved" },
    { ...base, id: "pr-example/widgets-7-1797725100000-enqueued", kind: "queue" },
  ];
  expect(units.map(unitUrl)).toEqual([
    `${site}/pull/7#pullrequestreview-7301`,
    `${site}/pull/7#pullrequestreview-7301`,
    `${site}/actions/runs/87042063192/attempts/2`,
    `${site}/actions/runs/87042063192/attempts/2`,
    `${site}/actions/runs/87042063192/job/9001`,
    `${site}/runs/9005`,
    `${site}/pull/7`,
  ]);
});

describe("a history part's write", () => {
  const credited = [1, 2, 3];
  const received = at(30);
  const cut = { from: at(-60), to: at(60), observedAt: at(60), previous: null };
  const run = (id: number, number: number, outcome: string) => ({
    repo,
    id: String(id),
    attempt: 1,
    label: "build",
    outcome,
    revision: "h1",
    at: received - 1_000,
    start: null,
    receivedAt: received,
    pulls: [number],
    linkedAt: null,
  });
  const pullState = (number: number, title: string) => ({
    repo,
    number,
    kind: "pr",
    id: `pr-${number}`,
    action: "opened",
    label: title,
    outcome: "open",
    revision: "h1",
    reason: "",
    at: received - 1_000,
    mergedAt: null,
    receivedAt: received,
  });
  function storeOf(runs: unknown[], github: unknown[] = []): StoreReader {
    return async function* (sql, _params, decoder) {
      const answers: Record<string, unknown[]> = {
        [queries.credits]: credited.map((number) => ({
          repo,
          number,
          issueKey: "DEMO-2",
          project: "DEMO",
          terminal: null,
          terminalAt: null,
        })),
        [queries.newest]: credited.map((number) => ({ repo, number, newest: received })),
        [queries.listed.github]: github,
        [queries.listed.runs]: runs,
        [queries.listed.checks]: [],
        [queries.listed.jobs]: [],
      };
      const rows = answers[sql];
      if (!rows) throw new Error("The test store has no answer for this Pulls read.");
      for (const row of rows) yield decoder(row);
    };
  }
  async function historyWrite(store: StoreReader, before: (db: Database) => void = () => {}) {
    const model = openModel(":memory:", migrations);
    const step = pullsStep(store, { historyUnits: Number.MAX_SAFE_INTEGER });
    const context = (last: SurfacePreparation | null) => ({
      db: model.db,
      generation: { experimentHosts: () => [], hasExperimentMembers: () => false },
      last,
      budgetEndsAt: Date.now() + 120_000,
    });
    const first = await step.prepare(cut, AbortSignal.timeout(10_000), context(null));
    if (typeof first === "function")
      throw new Error("The first refresh must leave pull requests to load.");
    first.write(model.db, "first");
    before(model.db);
    const last = {
      generation: "first",
      observedAt: cut.observedAt,
      completeFrom: first.completeFrom,
      failedAt: null,
      reason: null,
    };
    const part = await step.prepareHistory?.(cut, AbortSignal.timeout(10_000), context(last));
    if (!part) throw new Error("The history step read no part.");
    const write = typeof part === "function" ? part : part.write;
    const sql: string[] = [];
    write(recording(model.db, sql), "first");
    return { model, sql };
  }

  test("replaces an event row by the last unit read with its key and keeps the first snapshot with its key", async () => {
    const { model } = await historyWrite(
      storeOf(
        [run(101, 1, "failure"), run(101, 1, "success"), run(102, 2, "success")],
        [pullState(1, "First title"), pullState(1, "Second title")]
      ),
      (db) => {
        for (const number of [1, 9])
          db.run(
            `INSERT INTO pulls_event (repo, number, undated, timeline, id, visible, received, kind, label)
            VALUES (?, ?, 0, ?, 'attempt:999:1', ?, ?, 'attempt', 'stale')`,
            [repo, number, at(0), at(0), at(0)]
          );
      }
    );
    try {
      expect(
        model.db
          .query("SELECT number, id, outcome, label FROM pulls_event ORDER BY number, id")
          .all()
      ).toEqual([
        { number: 1, id: "attempt:101:1", outcome: "success", label: "build" },
        { number: 2, id: "attempt:102:1", outcome: "success", label: "build" },
        { number: 9, id: "attempt:999:1", outcome: null, label: "stale" },
      ]);
      expect(
        model.db.query("SELECT number, title FROM pulls_snapshot ORDER BY number").all()
      ).toEqual([{ number: 1, title: "First title" }]);
    } finally {
      model.close();
    }
  });

  test("writes its event rows in at most one statement per bounded chunk of rows, plus one delete", async () => {
    const units = 4_373;
    const runs = Array.from({ length: units }, (_, i) =>
      run(1_000 + i, credited[i % credited.length] ?? 1, "success")
    );
    const { model, sql } = await historyWrite(storeOf(runs));
    try {
      expect(model.db.query("SELECT count(*) AS n FROM pulls_event").get()).toEqual({ n: units });
      const eventWrites = sql.filter((text) =>
        /^\s*(?:INSERT(?:\s+OR\s+\w+)?\s+INTO|DELETE\s+FROM)\s+pulls_event\b/i.test(text)
      );
      expect(eventWrites.length).toBeLessThanOrEqual(4);
    } finally {
      model.close();
    }
  });
});

function recording(db: Database, sql: string[]): Database {
  const runs: Record<string, true> = {
    run: true,
    all: true,
    get: true,
    values: true,
    iterate: true,
  };
  const statement = (prepared: object, text: string) =>
    new Proxy(prepared, {
      get(target, key) {
        const value: unknown = Reflect.get(target, key, target);
        if (typeof value !== "function") return value;
        return (...args: unknown[]) => {
          if (runs[String(key)]) sql.push(text);
          return value.apply(target, args);
        };
      },
    });
  return new Proxy(db, {
    get(target, key) {
      const value: unknown = Reflect.get(target, key, target);
      if (typeof value !== "function") return value;
      return (text: string, ...rest: unknown[]) => {
        if (key === "run" || key === "exec") sql.push(text);
        const result = value.call(target, text, ...rest);
        return key === "query" || key === "prepare" ? statement(result, text) : result;
      };
    },
  });
}
