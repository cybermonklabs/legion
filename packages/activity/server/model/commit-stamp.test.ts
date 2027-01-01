import type { Database } from "bun:sqlite";
import { expect, spyOn, test } from "bun:test";
import { mkdtempSync } from "node:fs";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import type { Sources } from "../sources/types";
import { registerSurfaces } from "../surface-registry";
import * as stamps from "./commit-stamp";
import { commitStamp, stampCommit } from "./commit-stamp";
import { openReadModel, type RefreshStep } from "./index";
import { holdIssueTimelineVisibility } from "./issue-timeline";

// Each row makes its folders in one folder of the file, which is removed once after the last
// row: a removal starts a process, and one after each row took much of this file's time.
const directoriesRoot = temporaryDirectory("activity-commit-stamp", {
  root: memoryRoot({ need: 1024 * 1024 }),
});
const directories = (suffix?: string) => mkdtempSync(join(directoriesRoot, `${suffix ?? "row"}-`));
const hour = 3_600_000;
const range = { from: 0, to: 3 * hour, observedAt: 4 * hour };
const signal = new AbortController().signal;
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
const failingSources: Sources = {
  ...sources,
  // biome-ignore lint/correctness/useYield: the refresh fails at its first read.
  async *issues() {
    throw new Error("The fixture store refused the issues.");
  },
};

type History = "part" | "refused" | "none";

/**
 * A writer with one surface, `probe`, whose history gives one older part, refuses, or gives
 * nothing, as `history` says at the time of each fill. Its history stays partial after the part.
 */
function probeWriter(path: string, history: () => History) {
  const step: RefreshStep = {
    surface: "probe",
    async prepare() {
      return {
        completeFrom: 2 * hour,
        write(db) {
          db.run("DELETE FROM probe_parts");
          db.run("INSERT INTO probe_parts VALUES (?)", [2 * hour]);
          return undefined;
        },
      };
    },
    async prepareHistory(_cut, _signal, { last }) {
      const mode = history();
      if (mode === "refused") throw new Error("The fixture store refused the older part.");
      if (mode === "none" || last?.completeFrom !== 2 * hour) return null;
      return {
        completeFrom: hour,
        write(db) {
          db.run("INSERT INTO probe_parts VALUES (?)", [hour]);
          return undefined;
        },
      };
    },
  };
  return registerSurfaces(
    [
      {
        migrations: [
          {
            id: "stamp-probe.001",
            sql: "CREATE TABLE probe_parts (at INTEGER PRIMARY KEY) STRICT",
          },
        ],
        refresh: () => [step],
        routes: () => [],
      },
    ],
    () => {
      throw new Error("No store reads in the commit stamp fixture.");
    }
  ).openWriter(path);
}

/** Every row of every table, as a reader of `db` sees them in one read. */
function contents(db: Database) {
  return db.transaction(() => {
    const tables = db
      .query<{ name: string }, []>(
        "SELECT name FROM sqlite_schema WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name"
      )
      .all();
    return JSON.stringify(
      tables.map(({ name }) => [
        name,
        db
          .query(`SELECT * FROM "${name}"`)
          .values()
          .map((row) => JSON.stringify(row))
          .sort(),
      ])
    );
  })();
}

/**
 * Each writer path that commits rows readers see: a publication, a history part and the turn's
 * record after it, a refused history turn, a failed refresh's record, a visibility hold, and the
 * saved generation's Timeline indexes. `step` runs before each, with its name.
 */
async function writerPaths(path: string, step: (name: string) => void) {
  let history: History = "part";
  const model = probeWriter(path, () => history);
  using errors = spyOn(console, "error").mockImplementation(() => undefined);
  try {
    step("publication");
    const published = await model.refresh(sources, range, signal);
    step("history part");
    await model.fillHistory(Date.now() + 5_000, signal);
    history = "refused";
    step("refused history");
    await model.fillHistory(Date.now() + 5_000, signal);
    history = "none";
    step("failed refresh");
    await expect(
      model.refresh(failingSources, { ...range, observedAt: range.observedAt + 1 }, signal)
    ).rejects.toThrow();
    step("visibility hold");
    holdIssueTimelineVisibility(model.db, published.id, ["DEMO"]);
    step("lost timeline indexes");
    model.db.transaction(() => {
      model.db.run("DELETE FROM timeline_index_generation");
      stampCommit(model.db);
    })();
    step("timeline indexes");
    expect(model.ensureTimelineIndexes()).toBe(true);
    step("next publication");
    await model.refresh(sources, { ...range, observedAt: range.observedAt + 2 }, signal);
    step("end");
    expect(errors).toHaveBeenCalled();
  } finally {
    model.close();
  }
}

test("each writer commit moves the commit stamp, and only a publication gives a new generation", async () => {
  const path = join(await directories(), "model.sqlite");
  const seen: [string, string | null, string | null][] = [];
  let reader: ReturnType<typeof openReadModel> | undefined;
  try {
    await writerPaths(path, (name) => {
      reader ??= name === "publication" ? undefined : openReadModel(path, { preload: false });
      if (reader) seen.push([name, reader.current()?.id ?? null, commitStamp(reader.db)]);
    });
  } finally {
    reader?.close();
  }
  const [first] = seen;
  expect(seen.map(([name]) => name)).toEqual([
    "history part",
    "refused history",
    "failed refresh",
    "visibility hold",
    "lost timeline indexes",
    "timeline indexes",
    "next publication",
    "end",
  ]);
  // Each path's commit shows as a new stamp before the next path starts.
  expect(new Set(seen.map(([, , stamp]) => stamp)).size).toBe(seen.length);
  expect(seen.slice(0, -1).every(([, generation]) => generation === first?.[1])).toBe(true);
  expect(seen.at(-1)?.[1]).not.toBe(first?.[1]);
});

test("a reader never sees a writer's rows without the stamp that marks them, nor the stamp without them", async () => {
  const path = join(await directories(), "model.sqlite");
  // Each stamp a reader saw, with the rows it saw beside it.
  const states = new Map<string, Set<string>>();
  let reader: ReturnType<typeof openReadModel> | undefined;
  const look = () => {
    if (!reader) return;
    const db = reader.db;
    const [stamp, rows] = db.transaction(
      () => [commitStamp(db) ?? "none", contents(db)] as const
    )();
    states.set(stamp, (states.get(stamp) ?? new Set()).add(rows));
  };
  const stamp = stamps.stampCommit;
  // At each stamp, inside the writer's transaction, a reader looks: it must see the rows the
  // last stamp marked. A change committed in an earlier transaction would show beside the old
  // stamp.
  using atStamp = spyOn(stamps, "stampCommit").mockImplementation((db) => {
    look();
    stamp(db);
  });
  try {
    await writerPaths(path, (name) => {
      reader ??= openReadModel(path, { preload: false });
      if (name !== "publication") look();
    });
  } finally {
    reader?.close();
  }
  expect(atStamp.mock.calls.length).toBeGreaterThanOrEqual(7);
  expect(states.size).toBeGreaterThanOrEqual(7);
  expect([...states.entries()].filter(([, rows]) => rows.size > 1).map(([key]) => key)).toEqual([]);
});
