import { expect, test } from "bun:test";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { z } from "zod";
import { pageSize, type Selection } from "../shared/contract";
import { openModel, openReadModel } from "./model";
import { readPage } from "./pages";
import { readSelection, type SelectionRead } from "./selection";
import { TimelineRead } from "./surfaces/timeline/read";

const temp = temporaryDirectories("activity-selection");
const selection: Selection = {
  scope: { kind: "roots", roots: ["DEMO-1"] },
  window: { from: "1970-01-01T00:00:00.010Z", to: "1970-01-01T00:00:00.090Z" },
};
const url = new URL("http://localhost/api/timeline");
const position = z.string();

async function fixture() {
  const path = join(await temp(), "activity.sqlite");
  const writer = openModel(path);
  writer.db.exec(`
    UPDATE generation SET id = 'first', start_at = 0, end_at = 100, observed_at = 100, published_at = 100;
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
  const reader = openReadModel(path);
  return {
    writer,
    reader,
    close() {
      reader.close();
      writer.close();
    },
  };
}

for (const kind of ["selection", "page"]) {
  test(`${kind} reads one scoped snapshot despite a publication after current()`, async () => {
    const { writer, reader, close } = await fixture();
    try {
      expect(reader.db.query("PRAGMA journal_mode").get()).toEqual({ journal_mode: "wal" });
      const racingReader = {
        ...reader,
        current() {
          const generation = reader.current();
          writer.db.transaction(() => {
            writer.db.exec(`
              UPDATE generation SET id = 'second';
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
        return { receipt: new TimelineRead(reader.db, read).coverage(), issues: readIssues(read) };
      }
      const result =
        kind === "selection"
          ? readSelection(racingReader, selection, response)
          : readPage(racingReader, { url, selection }, position, [], (page) => response(page.read));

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
        detail: null,
      });
      expect(result.receipt.coverage.find((row) => row.source === "read model")).not.toHaveProperty(
        "classifierVersions"
      );
      expect(result.issues).toEqual([
        { issue_key: "DEMO-1", title: "Root" },
        { issue_key: "DEMO-2", title: "Before publish" },
      ]);
      const latest = readSelection(reader, selection, response);
      expect(latest.receipt.coverage.find((row) => row.source === "intervals")).toEqual({
        source: "intervals",
        host: "later-worker",
        through: null,
        state: "unknown",
        detail: null,
      });
    } finally {
      close();
    }
  });
}

test("a rolling cursor pins the original window and rejects a different exact scope", async () => {
  const { reader, close } = await fixture();
  try {
    const rows = Array.from({ length: pageSize + 1 }, (_, i) => String(i));
    const { next } = readPage(reader, { url, selection }, position, [], ({ page }) =>
      page(
        rows,
        (row) => row,
        (row) => row
      )
    );
    if (next === null) throw new Error("Expected a cursor for the second page.");
    const nextUrl = new URL(url);
    nextUrl.searchParams.set("cursor", next);
    const moved: Selection = {
      ...selection,
      window: { from: "1970-01-01T00:00:00.020Z", to: "1970-01-01T00:00:00.100Z" },
    };
    const second = readPage(
      reader,
      { url: nextUrl, selection: moved },
      position,
      [],
      ({ read, after }) => ({ receipt: read.receipt, after })
    );
    expect(second.receipt.window).toEqual(selection.window);
    expect(second.receipt.scope).toEqual({ kind: "roots", roots: ["DEMO-1"] });
    expect(second.after).toBe(String(pageSize - 1));
    const other: Selection = { ...moved, scope: { kind: "roots", roots: ["DEMO-2"] } };
    expect(() =>
      readPage(reader, { url: nextUrl, selection: other }, position, [], () => null)
    ).toThrow(expect.objectContaining({ code: "invalid_cursor" }));
  } finally {
    close();
  }
});

test("a selection callback cannot hand back a promise", async () => {
  const { reader, close } = await fixture();
  try {
    expect(() =>
      readSelection(reader, selection, () => Promise.resolve("not a sync read"))
    ).toThrow(TypeError);
    expect(reader.db.inTransaction).toBe(false);
  } finally {
    close();
  }
});

test("an explicit current generation does not make an older cursor valid", async () => {
  const { writer, reader, close } = await fixture();
  try {
    const rows = Array.from({ length: pageSize + 1 }, (_, i) => String(i));
    const { next } = readPage(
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
      readPage(reader, { url: nextUrl, selection }, position, [], ({ after }) => after, "first")
    ).toBe(String(pageSize - 1));
    writer.db.run("UPDATE generation SET id = 'second'");
    expect(() =>
      readPage(reader, { url: nextUrl, selection }, position, [], () => null, "second")
    ).toThrow(expect.objectContaining({ code: "stale_generation" }));
  } finally {
    close();
  }
});
