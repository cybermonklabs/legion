import { expect, spyOn, test } from "bun:test";
import { mkdtempSync } from "node:fs";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { z } from "zod";
import { type Coverage, pageSize, type Selection } from "../shared/contract";
import { openModel, openReadModel, type SurfacePreparation, surfacePreparation } from "./model";
import { StaleSessionSpansError } from "./model/session-spans";
import { withPage } from "./pages";
import {
  experimentScopeSql,
  readHostCoverage,
  type SelectionRead,
  scopeFilter,
  surfaceSource,
  withSelection,
} from "./selection";
import { StoreResponseError } from "./sources/store";
import { registerSurfaces } from "./surface-registry";
import { TimelineRead } from "./surfaces/timeline/read";

// Each row migrates and publishes a SQLite file, so a busy shared disk would set its time;
// one row holds about 200 KB.
// Each row makes its folders in one folder of the file, which is removed once after the last
// row: a removal starts a process, and one after each row took much of this file's time.
const tempRoot = temporaryDirectory("activity-selection", {
  root: memoryRoot({ need: 4 * 1024 * 1024 }),
});
const temp = (suffix?: string) => mkdtempSync(join(tempRoot, `${suffix ?? "row"}-`));
const selection: Selection = {
  scope: { kind: "roots", roots: ["DEMO-1"] },
  window: { from: "1970-01-01T00:00:00.010Z", to: "1970-01-01T00:00:00.090Z" },
};
const url = new URL("http://localhost/api/timeline");
const position = z.string();

async function fixture(fileBacked = false) {
  const path = fileBacked ? join(await temp(), "activity.sqlite") : ":memory:";
  const writer = openModel(path);
  writer.db.exec(`
    UPDATE generation SET id = 'first', start_at = 0, end_at = 100, observed_at = 100, published_at = 100,
      uncounted_work_generation_id = 'first', session_spans_generation_id = 'first';
    INSERT INTO session_spans VALUES ('worker', 's', 0, 100), ('later-worker', 's', 0, 100);
    INSERT INTO coverage VALUES ('intervals', 'worker', 100, 'complete', 'First coverage.', 100);
    INSERT INTO classifier_coverage VALUES ('worker', 'v2, v1');
    INSERT INTO issues VALUES ('DEMO-1', 'DEMO', 'Root', NULL),
      ('DEMO-2', 'DEMO', 'Before publish', NULL), ('DEMO-3', 'DEMO', 'Outside scope', NULL);
    INSERT INTO issue_ancestors VALUES ('DEMO-1', 'DEMO-2');
    INSERT INTO memberships VALUES ('DEMO-2', 'worker', 's', NULL, NULL, 0, 100, '["title"]');
    INSERT INTO coverage VALUES ('transcripts', 'later-worker', 100, 'complete', NULL, 100);
    INSERT INTO classifier_coverage VALUES ('later-worker', 'v4');
    INSERT INTO memberships VALUES ('DEMO-3', 'later-worker', 's', NULL, NULL, 0, 100, '["title"]');
  `);
  const reader = fileBacked ? openReadModel(path) : writer;
  return {
    writer,
    reader,
    close() {
      if (reader !== writer) reader.close();
      writer.close();
    },
  };
}

for (const kind of ["selection", "page"]) {
  test(`${kind} reads one scoped snapshot despite a publication after current()`, async () => {
    const { writer, reader, close } = await fixture(true);
    try {
      expect(reader.db.query("PRAGMA journal_mode").get()).toEqual({ journal_mode: "wal" });
      const racingReader = {
        ...reader,
        current() {
          const generation = reader.current();
          writer.db.transaction(() => {
            writer.db.exec(`
              UPDATE generation SET id = 'second', uncounted_work_generation_id = 'second',
                session_spans_generation_id = 'second';
              UPDATE coverage SET detail = 'Second coverage.';
              UPDATE classifier_coverage SET versions = 'v3';
              UPDATE issues SET title = 'After publish' WHERE issue_key = 'DEMO-2';
              UPDATE memberships SET host = 'later-worker' WHERE issue_key = 'DEMO-2';
            `);
          })();
          return generation;
        },
      };
      function readIssues({ scoped, bindings }: SelectionRead) {
        return reader.db
          .query<{ issue_key: string; title: string }, [Record<string, string>]>(
            `WITH ${scoped} SELECT issue_key, title FROM scoped ORDER BY issue_key`
          )
          .all({ roots: String(bindings.roots) });
      }
      function response(read: SelectionRead) {
        return { receipt: new TimelineRead(reader, read).coverage(), issues: readIssues(read) };
      }
      const result =
        kind === "selection"
          ? withSelection(racingReader, selection, response)
          : withPage(racingReader, { url, selection }, position, [], (page) => response(page.read));

      expect(reader.current()?.id).toBe("second");
      expect(reader.db.query("SELECT title FROM issues WHERE issue_key = 'DEMO-2'").get()).toEqual({
        title: "After publish",
      });
      expect(result.receipt.generation).toBe("first");
      expect(result.receipt.coverage.flatMap(({ host }) => (host === null ? [] : [host]))).toEqual([
        "worker",
        "worker",
      ]);
      const intervals = result.receipt.coverage.find((row) => row.source === "intervals");
      expect(intervals?.detail).toBe(
        "First coverage. Classifier versions in this generation: v2, v1."
      );
      expect(intervals).toHaveProperty("classifierVersions", ["v1", "v2"]);
      expect(result.receipt.coverage.find((row) => row.source === "transcripts")).toEqual({
        source: "transcripts",
        host: "worker",
        through: null,
        state: "unknown",
        detail: "No coverage record for this host.",
        code: "no_coverage_record",
      });
      expect(result.receipt.coverage.find((row) => row.source === "read model")).not.toHaveProperty(
        "classifierVersions"
      );
      expect(result.issues).toEqual([
        { issue_key: "DEMO-1", title: "Root" },
        { issue_key: "DEMO-2", title: "Before publish" },
      ]);
      expect(
        withSelection(reader, selection, response).receipt.coverage.find(
          (row) => row.source === "intervals"
        )
      ).toEqual({
        source: "intervals",
        host: "later-worker",
        through: null,
        state: "unknown",
        detail: "No coverage record for this host.",
        code: "no_coverage_record",
      });
    } finally {
      close();
    }
  });
}

test("a rolling cursor keeps clipped coverage and rejects changed selectors", async () => {
  const { reader, close } = await fixture();
  try {
    const rolling: Selection = { scope: selection.scope, window: { hours: 24 } };
    const rows = Array.from({ length: pageSize + 1 }, (_, i) => String(i));
    const { next } = withPage(reader, { url, selection: rolling }, position, [], ({ page }) =>
      page(
        rows,
        (row) => row,
        (row) => row
      )
    );
    if (next === null) throw new Error("Expected a cursor for the second page.");
    const nextUrl = new URL(url);
    nextUrl.searchParams.set("cursor", next);
    const second = withPage(
      reader,
      { url: nextUrl, selection: rolling },
      position,
      [],
      ({ read, after }) => ({ receipt: read.receipt, after })
    );
    expect(second.receipt.window).toEqual({
      from: "1970-01-01T00:00:00.000Z",
      to: "1970-01-01T00:00:00.100Z",
    });
    expect(second.receipt.coverage).toContainEqual(
      expect.objectContaining({ source: "read model", state: "partial" })
    );
    expect(second.receipt.scope).toEqual({ kind: "roots", roots: ["DEMO-1"] });
    expect(second.after).toBe(String(pageSize - 1));
    for (const other of [
      { ...rolling, scope: { kind: "roots", roots: ["DEMO-2"] } },
      { ...rolling, window: { hours: 168 } },
      { ...rolling, window: second.receipt.window },
    ] satisfies Selection[]) {
      expect(() =>
        withPage(reader, { url: nextUrl, selection: other }, position, [], () => null)
      ).toThrow(expect.objectContaining({ code: "invalid_cursor" }));
    }
  } finally {
    close();
  }
});

test("a selection callback cannot hand back a promise", async () => {
  const { reader, close } = await fixture();
  try {
    expect(() =>
      withSelection(reader, selection, () => Promise.resolve("not a sync read"))
    ).toThrow(TypeError);
    expect(reader.db.inTransaction).toBe(false);
  } finally {
    close();
  }
});

test("a selection reads its bounds as the routes' parser does, and refuses one it would have to cut", async () => {
  const { reader, close } = await fixture();
  const window = (to: string) => ({
    ...selection,
    window: { from: "1970-01-01T00:00:00.010Z", to },
  });
  const read = (to: string) => withSelection(reader, window(to), ({ from, to }) => [from, to]);
  try {
    // The same instant in other forms the parser reads.
    for (const to of ["1970-01-01t00:00:00.09z", "1970-01-01T01:00:00.090000000+01:00"])
      expect([to, read(to)]).toEqual([to, [10, 90]]);
    // Text that a lenient parser reads as 90 ms: a fraction finer than a nanosecond, and a bound
    // inside the millisecond after it.
    for (const [to, refusal] of [
      ["1970-01-01T00:00:00.0900000001Z", "is not a time"],
      ["1970-01-01T00:00:00.090000001Z", "falls inside a millisecond"],
    ] as const)
      expect(() => read(to)).toThrow(refusal);
    expect(reader.db.inTransaction).toBe(false);
  } finally {
    close();
  }
});

// The caller passes the sessions that belong in the window. Fails if a member without activity
// points in the window, such as `quiet`, drops out of the count.
test("a host interval receipt counts each member session once, by cause, activity or not", () => {
  const model = openModel(":memory:");
  try {
    model.db.exec(`
      UPDATE generation SET id = 'g', uncounted_work_generation_id = 'g',
        session_spans_generation_id = 'g';
      INSERT INTO coverage VALUES ('intervals', 'covered', 100, 'complete', NULL, 100),
        ('transcripts', 'covered', 100, 'complete', NULL, 100);
      INSERT INTO uncounted_work VALUES ('covered', 'waiting', 'waiting'),
        ('covered', 'refused', 'refused'), ('covered', 'unmeasured', 'unmeasured'),
        ('covered', 'quiet', 'waiting'), ('bare', 'waiting', 'waiting');
      INSERT INTO activity VALUES ('covered', 'measured', 50, 1), ('covered', 'refused', 50, 1),
        ('covered', 'unmeasured', 50, 1), ('covered', 'waiting', 50, 1), ('covered', 'quiet', 5, 1),
        ('bare', 'waiting', 89, 1);
    `);
    const sessions = [
      ["covered", "measured"],
      ["covered", "refused"],
      ["covered", "unmeasured"],
      ["covered", "waiting"],
      ["covered", "waiting"],
      ["covered", "quiet"],
      ["bare", "waiting"],
    ];
    const read = () =>
      readHostCoverage(
        model.db,
        { from: 10, to: 90 },
        {
          sql: "SELECT value ->> 0 AS host, value ->> 1 AS session_id FROM json_each($sessions)",
          bindings: { sessions: JSON.stringify(sessions) },
        }
      );
    const transcripts: Coverage[] = [
      {
        source: "transcripts",
        host: "bare",
        through: null,
        state: "unknown",
        detail: "No coverage record for this host.",
        code: "no_coverage_record",
      },
      {
        source: "transcripts",
        host: "covered",
        through: new Date(100).toISOString(),
        state: "complete",
        detail: null,
      },
    ];
    expect(read()).toEqual([
      {
        source: "intervals",
        host: "bare",
        through: null,
        state: "unknown",
        detail: "1 session waiting for the classifier. No coverage record for this host.",
        code: "no_coverage_record",
      },
      {
        source: "intervals",
        host: "covered",
        through: new Date(100).toISOString(),
        state: "partial",
        detail:
          "2 sessions waiting for the classifier. 1 session refused by the classifier. 1 session classified but not measured.",
      },
      ...transcripts,
    ]);
    // Counted work of another generation, with current spans: the counted work is unknown.
    model.db.run(
      "UPDATE generation SET id = 'from-a-rolled-back-writer', session_spans_generation_id = 'from-a-rolled-back-writer'"
    );
    const unknown = "Sessions without counted work are not known for this generation.";
    expect(read()).toEqual([
      {
        source: "intervals",
        host: "bare",
        through: null,
        state: "unknown",
        detail: `${unknown} No coverage record for this host.`,
        code: "no_coverage_record",
      },
      {
        source: "intervals",
        host: "covered",
        through: new Date(100).toISOString(),
        state: "partial",
        detail: unknown,
      },
      ...transcripts,
    ]);
    // Spans that describe another generation are refused, not read for the idle-host rule.
    model.db.run("UPDATE generation SET session_spans_generation_id = 'older'");
    expect(read).toThrow(StaleSessionSpansError);
  } finally {
    model.close();
  }
});

const experimentScope = { kind: "experiments" as const, ids: ["trial-a", "trial-b"] };

// Fails if a member's stored start or end, not its session's observed span, decides the window.
test("experiment scope selects the members whose sessions belong in the window", () => {
  const model = openModel(":memory:");
  try {
    model.db.run(`INSERT INTO experiment_memberships
      (experiment_id, host, session_id, started_at, ended_at, evidence) VALUES
      ('trial-a', 'modern', 'ends-at-from', 5, 10, '["experiment_path"]'),
      ('trial-b', 'legacy', 'start-only-before', 9, NULL, '["trial_folder"]'),
      ('trial-a', 'modern', 'starts-at-to', 20, NULL, '["experiment_path"]'),
      ('trial-b', 'legacy', 'stored-end-before', 1, 2, '["trial_folder"]'),
      ('trial-a', 'modern', 'no-span', 10, 15, '["experiment_path"]'),
      ('unrelated', 'modern', 'overlaps', 10, 15, '["experiment_path"]')`);
    model.db.run(`INSERT INTO session_spans VALUES ('modern', 'ends-at-from', 5, 10),
      ('legacy', 'start-only-before', 9, 12), ('modern', 'starts-at-to', 20, 25),
      ('legacy', 'stored-end-before', 1, 15), ('modern', 'overlaps', 10, 15)`);
    model.db.run("UPDATE generation SET id = 'g', session_spans_generation_id = 'g'");
    const { members, bindings } = experimentScopeSql(model.db, "g", experimentScope, 10, 20);
    expect(
      model.db
        .query(`WITH ${members} SELECT experiment_id, host, session_id, from_at, to_at
        FROM scoped_experiment_members ORDER BY experiment_id, session_id`)
        .all(bindings)
    ).toEqual([
      {
        experiment_id: "trial-b",
        host: "legacy",
        session_id: "start-only-before",
        from_at: 9,
        to_at: 12,
      },
      {
        experiment_id: "trial-b",
        host: "legacy",
        session_id: "stored-end-before",
        from_at: 1,
        to_at: 15,
      },
    ]);
  } finally {
    model.close();
  }
});

// Two labels whose launches share one repository: the launcher's rows and every title name it.
// Fails if a label scope selects by the repository, by its project alone, or by the experiment ID.
test("each of two labels that share one repository selects only its own sessions", async () => {
  const { writer, close } = await fixture();
  try {
    writer.db.run(`INSERT INTO experiment_memberships
      (experiment_id, host, session_id, title, started_at, ended_at, evidence) VALUES
      ('ACME/experiment:exp-a', 'box', 'a-root', 'acme/shared', 10, 50, '["issue_label"]'),
      ('ACME/experiment:exp-a', 'box', 'a-sub', 'acme/shared', 20, 60, '["issue_label"]'),
      ('ACME/experiment:exp-b', 'box', 'b-root', 'acme/shared', 10, 50, '["issue_label"]'),
      ('OTHER/experiment:exp-a', 'box', 'other-project', 'acme/shared', 10, 50, '["issue_label"]'),
      ('exp-a', 'box', 'launched-a', 'acme/shared', 10, 50, '["experiment_path"]'),
      ('acme/shared', 'box', 'folder-only', 'acme/shared', 10, 50, '["experiment_path"]')`);
    writer.db.run(`INSERT INTO session_spans VALUES ('box', 'a-root', 10, 50), ('box', 'a-sub', 20, 60),
      ('box', 'b-root', 10, 50), ('box', 'other-project', 10, 50), ('box', 'launched-a', 10, 50),
      ('box', 'folder-only', 10, 50)`);
    writer.db.run(`INSERT INTO coverage VALUES
      ('experiment membership', 'box', NULL, 'complete', NULL, 100),
      ('memberships', NULL, NULL, 'complete', NULL, 100)`);
    const read = (label: string) =>
      withSelection(
        writer,
        { ...selection, scope: { kind: "label", project: "ACME", label } },
        ({ receipt, from, to, scoped, bindings }) => {
          if (receipt.scope.kind !== "label") throw new Error("The receipt lost the label scope.");
          const { members, bindings: memberBindings } = experimentScopeSql(
            writer.db,
            receipt.generation,
            receipt.scope,
            from,
            to
          );
          return {
            label: receipt.label,
            coverage: receipt.coverage.map(({ source }) => source),
            sessions: writer.db
              .query(`WITH ${members} SELECT experiment_id, session_id FROM scoped_experiment_members
                ORDER BY session_id`)
              .all(memberBindings),
            issues: writer.db.query(`WITH ${scoped} SELECT issue_key FROM scoped`).all(bindings),
          };
        }
      );
    expect(read("experiment:exp-a")).toEqual({
      label: "ACME/experiment:exp-a",
      coverage: ["experiment membership", "read model"],
      sessions: [
        { experiment_id: "ACME/experiment:exp-a", session_id: "a-root" },
        { experiment_id: "ACME/experiment:exp-a", session_id: "a-sub" },
      ],
      issues: [],
    });
    expect(read("experiment:exp-b")).toEqual({
      label: "ACME/experiment:exp-b",
      coverage: ["experiment membership", "read model"],
      sessions: [{ experiment_id: "ACME/experiment:exp-b", session_id: "b-root" }],
      issues: [],
    });
  } finally {
    close();
  }
});

test("issue scope SQL does not widen an experiment scope to all issues", async () => {
  const { reader, close } = await fixture();
  try {
    const readIssues = ({ scoped }: SelectionRead) =>
      reader.db.query(`WITH ${scoped} SELECT issue_key FROM scoped ORDER BY issue_key`).all();
    expect(withSelection(reader, { ...selection, scope: { kind: "all" } }, readIssues)).toEqual([
      { issue_key: "DEMO-1" },
      { issue_key: "DEMO-2" },
      { issue_key: "DEMO-3" },
    ]);
    expect(withSelection(reader, { ...selection, scope: experimentScope }, readIssues)).toEqual([]);
  } finally {
    close();
  }
});

test("scope-wide receipts keep only relevant issue and experiment coverage", async () => {
  const { writer, reader, close } = await fixture();
  try {
    writer.db.run(`INSERT INTO coverage VALUES
      ('dispatch', NULL, NULL, 'unknown', NULL, NULL),
      ('memberships', NULL, NULL, 'unknown', NULL, NULL),
      ('issue links', NULL, NULL, 'unknown', NULL, NULL),
      ('issue snapshots', NULL, NULL, 'partial', NULL, NULL),
      ('stage_visits', NULL, NULL, 'unknown', NULL, NULL),
      ('pull_requests', NULL, NULL, 'unknown', NULL, NULL),
      ('experiment membership', 'modern', NULL, 'unknown', NULL, NULL),
      ('legacy trial membership', NULL, NULL, 'unknown', NULL, NULL),
      ('experiment membership from spans', 'modern', NULL, 'partial', 'no completeness source', NULL),
      ('shared source', NULL, NULL, 'unknown', NULL, NULL)`);
    const coverage = ({ receipt }: SelectionRead) =>
      receipt.coverage.map(({ source, host }) => [source, host]);
    expect(withSelection(reader, selection, coverage)).toEqual([
      ["dispatch", null],
      ["issue links", null],
      ["issue snapshots", null],
      ["memberships", null],
      ["pull_requests", null],
      ["shared source", null],
      ["stage_visits", null],
      ["read model", null],
    ]);
    expect(withSelection(reader, { ...selection, scope: experimentScope }, coverage)).toEqual([
      ["experiment membership", "modern"],
      ["experiment membership from spans", "modern"],
      ["legacy trial membership", null],
      ["shared source", null],
      ["read model", null],
    ]);
  } finally {
    close();
  }
});

test("an explicit current generation does not make an older cursor valid", async () => {
  const { writer, reader, close } = await fixture();
  try {
    const rows = Array.from({ length: pageSize + 1 }, (_, i) => String(i));
    const { next } = withPage(
      reader,
      { url, selection },
      position,
      [],
      ({ page }) =>
        page(
          rows,
          (row) => row,
          (row) => row
        ),
      "first"
    );
    if (next === null) throw new Error("Expected a cursor for the second page.");
    const nextUrl = new URL(url);
    nextUrl.searchParams.set("cursor", next);
    expect(
      withPage(reader, { url: nextUrl, selection }, position, [], ({ after }) => after, "first")
    ).toBe(String(pageSize - 1));

    writer.db.run("UPDATE generation SET id = 'second'");
    expect(() =>
      withPage(reader, { url: nextUrl, selection }, position, [], () => null, "second")
    ).toThrow(
      // API callers read this message too, so it names the request to repeat, not a screen.
      expect.objectContaining({
        code: "stale_generation",
        message: expect.stringMatching(
          /^(?!.*\bview\b).*without a generation, or with the current one/
        ),
      })
    );
  } finally {
    close();
  }
});

test("a kept surface history checkpoint invalidates a cursor in the same generation", async () => {
  const path = join(await temp(), "activity.sqlite");
  const writer = registerSurfaces(
    [
      {
        migrations: [
          {
            id: "page-probe.001",
            sql: "CREATE TABLE page_parts (at INTEGER PRIMARY KEY) STRICT",
          },
        ],
        routes: () => [],
        refresh: () => [
          {
            surface: "page-probe",
            async prepare() {
              return {
                completeFrom: 99,
                write(db) {
                  for (let i = 0; i < pageSize; i++) {
                    db.run("INSERT INTO page_parts VALUES (?)", [100 + i]);
                  }
                  db.run("INSERT INTO page_parts VALUES (300)");
                  return undefined;
                },
              };
            },
            async prepareHistory(_cut, _signal, { last }) {
              if (last?.completeFrom !== 99) return null;
              return {
                completeFrom: 97,
                write(db) {
                  db.run("INSERT INTO page_parts VALUES (98)");
                  return undefined;
                },
              };
            },
          },
        ],
      },
    ],
    () => {
      throw new Error("The page fixture has no store reads.");
    }
  ).openWriter(path);
  const reader = openReadModel(path, { preload: false });
  try {
    const signal = new AbortController().signal;
    const generation = await writer.refresh(
      {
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
      },
      { from: 0, to: 1_000, observedAt: 2_000 },
      signal
    );
    const rolling: Selection = { scope: selection.scope, window: { hours: 24 } };
    const pageUrl = new URL("http://localhost/api/page-probe");
    let queries = 0;
    const readPage = (request: URL, checkpoint?: string, selected = rolling) =>
      withPage(
        reader,
        { url: request, selection: selected },
        z.number().int(),
        [],
        ({ after, checkpoint, page }) => {
          queries++;
          const rows = reader.db
            .query<{ at: number }, [number, number]>(
              "SELECT at FROM page_parts WHERE at > ? ORDER BY at LIMIT ?"
            )
            .all(after ?? -1, pageSize + 1);
          return {
            ...page(
              rows,
              (row) => row.at,
              (row) => row.at
            ),
            checkpoint,
          };
        },
        generation.id,
        { name: "page-probe", checkpoint }
      );

    const first = readPage(pageUrl);
    expect(first.rows).toHaveLength(pageSize);
    expect(first.rows[0]).toBe(100);
    if (first.next === null) throw new Error("Expected a cursor before filling history.");
    const nextUrl = new URL(pageUrl);
    nextUrl.searchParams.set("cursor", first.next);
    expect(readPage(nextUrl).rows).toEqual([300]);

    await writer.fillHistory(Date.now() + 1_000, signal);
    expect(reader.current()?.id).toBe(generation.id);
    expect(surfacePreparation(reader.db, "page-probe")?.completeFrom).toBe(97);
    const beforeRejected = queries;
    const stale = expect.objectContaining({ status: 409, code: "stale_generation" });
    expect(() => readPage(nextUrl)).toThrow(stale);
    expect(() => readPage(nextUrl, "97")).toThrow(stale);
    expect(() => readPage(nextUrl, undefined, { ...rolling, window: { hours: 168 } })).toThrow(
      expect.objectContaining({ status: 400, code: "invalid_cursor" })
    );
    expect(queries).toBe(beforeRejected);

    const fresh = readPage(pageUrl, "97");
    expect(first.checkpoint).toBe("99");
    expect(fresh.checkpoint).toBe("97");
    expect(fresh.rows).toHaveLength(pageSize);
    expect(fresh.rows[0]).toBe(98);
    if (fresh.next === null) throw new Error("Expected a cursor after filling history.");
    nextUrl.searchParams.set("cursor", fresh.next);
    expect(() => readPage(nextUrl, "99")).toThrow(stale);
    expect(readPage(nextUrl).rows).toEqual([100 + pageSize - 1, 300]);
  } finally {
    reader.close();
    writer.close();
  }
});

test("scopeFilter applies the selection's scope rule to a surface's own rows", async () => {
  const { writer, close } = await fixture();
  try {
    writer.db.exec(`
      CREATE TEMP TABLE surface_rows (issue_key TEXT, project TEXT);
      INSERT INTO surface_rows VALUES ('DEMO-1', 'DEMO'), ('DEMO-2', 'DEMO'), ('DEMO-3', 'DEMO'),
        ('DEMO-9', 'DEMO'), ('OTHER-1', 'OTHER');
    `);
    const keys = (
      scope: Selection["scope"],
      columns: { issue: string; project?: string } = { issue: "issue_key" }
    ) => {
      const { sql, bindings } = scopeFilter(scope, columns);
      return writer.db
        .query<{ issue_key: string }, typeof bindings>(
          `SELECT issue_key FROM surface_rows WHERE ${sql} ORDER BY issue_key`
        )
        .all(bindings)
        .map((row) => row.issue_key);
    };
    expect(keys({ kind: "roots", roots: ["DEMO-1"] })).toEqual(["DEMO-1", "DEMO-2"]);
    // DEMO-9 has no snapshot in `issues`, so only its own project column can place it.
    expect(keys({ kind: "project", project: "DEMO" })).toEqual(["DEMO-1", "DEMO-2", "DEMO-3"]);
    expect(
      keys({ kind: "project", project: "DEMO" }, { issue: "issue_key", project: "project" })
    ).toEqual(["DEMO-1", "DEMO-2", "DEMO-3", "DEMO-9"]);
    expect(keys({ kind: "all" })).toEqual(["DEMO-1", "DEMO-2", "DEMO-3", "DEMO-9", "OTHER-1"]);
  } finally {
    close();
  }
});

test("a project's missing stage marks show only in a selection that can hold its issues", async () => {
  const model = openModel(":memory:");
  const errors = spyOn(console, "error").mockImplementation(() => undefined);
  // The store's answer to a read past its per-query memory limit.
  const refused = () => new StoreResponseError(500, 241);
  try {
    // STARLING's and DEMO's stage marks reads fail; WILLOW's works.
    await model.refresh(
      {
        async *issues() {
          yield {
            key: "STARLING-3",
            project: "STARLING",
            title: null,
            status: null,
            ancestors: [],
          };
          yield {
            key: "STARLING-4",
            project: "STARLING",
            title: null,
            status: null,
            ancestors: ["STARLING-3"],
          };
          yield { key: "DEMO-1", project: "DEMO", title: null, status: null, ancestors: [] };
          yield { key: "WILLOW-1", project: "WILLOW", title: null, status: null, ancestors: [] };
        },
        async *memberships() {},
        async *activity() {},
        async *intervals() {},
        async *markers() {},
        async *stageMarkers(_cut, project) {
          if (project !== "WILLOW") throw refused();
          yield* [];
        },
        async coverage() {
          return [];
        },
        async transcript() {
          return [];
        },
      },
      { from: 0, to: 100, observedAt: 100 },
      new AbortController().signal
    );
    const missingProjects = (scope: Selection["scope"]) =>
      withSelection(model, { ...selection, scope }, ({ receipt }) =>
        receipt.coverage
          .filter(({ source }) => source === "stage marks")
          .map(({ detail }) => detail?.match(/\b(?:DEMO|STARLING|WILLOW)\b/)?.[0])
          .sort()
      );
    expect(missingProjects({ kind: "project", project: "STARLING" })).toEqual(["STARLING"]);
    expect(missingProjects({ kind: "roots", roots: ["STARLING-4"] })).toEqual(["STARLING"]);
    expect(missingProjects({ kind: "roots", roots: ["STARLING-3", "WILLOW-1"] })).toEqual([
      "STARLING",
    ]);
    expect(missingProjects({ kind: "all" })).toEqual(["DEMO", "STARLING"]);
    expect(missingProjects({ kind: "project", project: "WILLOW" })).toEqual([]);
    expect(missingProjects({ kind: "roots", roots: ["WILLOW-1"] })).toEqual([]);
    expect(missingProjects(experimentScope)).toEqual([]);
  } finally {
    errors.mockRestore();
    model.close();
  }
});

const sourceGeneration = "g2";
const sourceObserved = Date.parse("2026-12-26T12:00:00Z");
const kept = (fields: Partial<SurfacePreparation>): SurfacePreparation => ({
  generation: sourceGeneration,
  observedAt: sourceObserved,
  completeFrom: null,
  failedAt: null,
  reason: null,
  ...fields,
});

test("a surface kept in this data set is a source with its read time and no reason", () => {
  expect(surfaceSource(kept({ reason: "an earlier refresh failed" }), sourceGeneration)).toEqual({
    observedAt: new Date(sourceObserved).toISOString(),
    reason: null,
  });
});

test("a surface left behind by the last refresh keeps its read time and its own reason", () => {
  expect(
    surfaceSource(kept({ generation: "g1", reason: "the store was busy" }), sourceGeneration)
  ).toEqual({ observedAt: new Date(sourceObserved).toISOString(), reason: "the store was busy" });
});

test("a surface left behind with no recorded reason still gives one", () => {
  const source = surfaceSource(kept({ generation: "g1" }), sourceGeneration);
  expect(source.observedAt).toBe(new Date(sourceObserved).toISOString());
  expect(source.reason).not.toBeNull();
});

test("a surface with no preparation has no read time and a reason", () => {
  const source = surfaceSource(null, sourceGeneration);
  expect(source.observedAt).toBeNull();
  expect(source.reason).not.toBeNull();
});

test("a surface that never kept a write has no read time and its failure's reason", () => {
  expect(
    surfaceSource(
      kept({ generation: null, observedAt: null, reason: "its refresh failed" }),
      sourceGeneration
    )
  ).toEqual({ observedAt: null, reason: "its refresh failed" });
});
