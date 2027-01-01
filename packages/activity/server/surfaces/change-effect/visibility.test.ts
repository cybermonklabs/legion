import { expect, test } from "bun:test";
import { mkdtempSync } from "node:fs";
import { mkdir } from "node:fs/promises";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { openModel } from "../../model";
import type { StoreReader } from "../../sources/store";
import type { Sources } from "../../sources/types";
import { visibleRepositoriesSql } from "../../sources/visibility";
import { type Git, mirrorPath } from "./mirror";
import { migrations, mirrorStep } from "./storage";

// Each row makes its folders in one folder of the file, which is removed once after the last
// row: each removal starts a process, and one after each row took seconds of the file's time.
const tempRoot = temporaryDirectory("activity-change-effect-visibility", {
  root: memoryRoot({ need: 1024 * 1024 }),
});
const temp = (suffix?: string) => mkdtempSync(join(tempRoot, `${suffix ?? "row"}-`));
const signal = new AbortController().signal;
const minute = 60_000;
const day = 24 * 60 * minute;
const sha = (n: number) => n.toString(16).padStart(40, "a");
const t0 = Date.parse("2026-02-01T00:00:00Z");
const shown = "example/project";
const changing = "example/changing";
const repositories = [changing, shown];
const empty: Sources = {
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

type Row = {
  repository: string;
  table: "push" | "merge" | "run";
  revision: string;
  received: number;
  written: number;
  fact?: string;
  attempt?: string;
  rank?: number;
};

type Store = { rows: Row[]; hidden: Set<string> };

type SliceParams = {
  repositories: string[];
  since: number;
  to: number;
  recentFrom: number;
  windowStarts: number[];
  windowEnds: number[];
};

function storeOf(store: Store, reads: { kind: string; since: number }[]): StoreReader {
  return async function* (sql, params, decode) {
    const asked = (params.repositories ?? []) as readonly string[];
    const inView = (row: Row) =>
      asked.includes(row.repository) && !store.hidden.has(row.repository);
    if (sql === visibleRepositoriesSql) {
      const visible = new Set(store.rows.filter((row) => row.table === "run" && inView(row)));
      for (const repository of new Set([...visible].map((row) => row.repository)))
        yield decode({ repository });
      return;
    }
    const kind = sql.match(/^\/\* change-effect: (heads|run-heads|targets) \*\//)?.[1];
    if (kind === undefined) throw new Error(`Unexpected store query: ${sql}`);
    const read = params as unknown as SliceParams;
    reads.push({ kind, since: read.since });
    const rows = store.rows.filter((row) => inView(row) && row.written < read.to);
    const inSlice = (row: Row) => row.received >= read.recentFrom;
    if (kind === "run-heads") {
      const runs = rows.filter((row) => row.table === "run");
      const touched = new Set(
        runs
          .filter((row) => row.written >= read.since)
          .map((row) => `${row.repository} ${row.attempt}`)
      );
      for (const attempt of touched) {
        const winner = runs
          .filter((row) => `${row.repository} ${row.attempt}` === attempt)
          .reduce((a, b) =>
            (b.rank ?? 0) > (a.rank ?? 0) ||
            ((b.rank ?? 0) === (a.rank ?? 0) && b.written > a.written)
              ? b
              : a
          );
        if (read.since === 0 && !inSlice(winner)) continue;
        const [run_id, run_attempt] = String(winner.attempt).split("/");
        yield decode({
          repository: winner.repository,
          run_id,
          run_attempt: Number(run_attempt),
          revision: winner.revision,
          received_ms: String(winner.received),
          windowed: 0,
        });
      }
      return;
    }
    const table = kind === "heads" ? "push" : "merge";
    const copies = new Map<string, Row>();
    for (const row of rows) {
      if (row.table !== table || row.written < read.since || !inSlice(row)) continue;
      const key = `${row.repository} ${row.fact}`;
      const before = copies.get(key);
      if (!before || row.written > before.written) copies.set(key, row);
    }
    for (const row of copies.values())
      yield decode({
        repository: row.repository,
        fact: row.fact,
        revision: row.revision,
        received_ms: String(row.received),
        windowed: 0,
      });
  };
}

function askingGit(root: string) {
  const asked = new Map<string, { heads: string[]; revisions: string[] }>();
  const answer = (stdout: string) => ({ code: 0, stdout, stderr: "" });
  const repositoryAt = (args: readonly string[]) => {
    const directory = args[args.indexOf("-C") + 1];
    return repositories.find((repository) => mirrorPath(root, repository) === directory) ?? "";
  };
  const git: Git = async (args, _signal, input = "") => {
    const lines = input.split("\n").filter((line) => line !== "");
    if (args.includes("clone")) {
      await mkdir(args.at(-1) ?? "", { recursive: true });
      return answer("");
    }
    if (args.includes("symbolic-ref")) return answer("main\n");
    if (args.includes("cat-file")) {
      asked.set(repositoryAt(args), { heads: [], revisions: lines.toSorted() });
      return answer(lines.map((commit) => `${commit} commit\n`).join(""));
    }
    if (args.includes("--stdin")) {
      const last = asked.get(repositoryAt(args));
      if (last) last.heads = lines.toSorted();
      return answer(lines.map((commit) => `${commit}\n`).join(""));
    }
    return answer("");
  };
  return { git, asked };
}

async function sliceModel(store: Store) {
  const model = openModel(":memory:", migrations);
  const root = await temp();
  const { git, asked } = askingGit(root);
  const reads: { kind: string; since: number }[] = [];
  return {
    reads,
    async refreshAt(at: number) {
      asked.clear();
      const step = mirrorStep({
        store: storeOf(store, reads),
        git,
        root,
        repositories,
        windows: [],
      });
      await model.refresh(empty, { from: 1, to: 2, observedAt: at }, signal, [step]);
      return {
        asked: Object.fromEntries(
          [...asked].map(([repository, { heads, revisions }]) => [
            repository,
            { heads, targets: revisions.filter((revision) => !heads.includes(revision)) },
          ])
        ),
        receipts: model.db
          .query("SELECT repository, kind, revision FROM change_effect_received ORDER BY 1, 2, 3")
          .all(),
        runHeads: model.db
          .query(
            "SELECT repository, run, attempt, revision FROM change_effect_run_heads ORDER BY 1, 2, 3"
          )
          .all(),
      };
    },
    close: () => model.close(),
  };
}

async function fullAt(store: Store, at: number) {
  const fresh = await sliceModel(store);
  try {
    return await fresh.refreshAt(at);
  } finally {
    fresh.close();
  }
}

const rows = (): Row[] => [
  {
    repository: shown,
    table: "run",
    attempt: "1/1",
    rank: 3,
    revision: sha(1),
    received: t0 - day,
    written: t0 - day,
  },
  {
    repository: shown,
    table: "push",
    fact: "github.p1",
    revision: sha(2),
    received: t0 - day,
    written: t0 - day,
  },
  {
    repository: changing,
    table: "run",
    attempt: "2/1",
    rank: 3,
    revision: sha(3),
    received: t0 - 2 * day,
    written: t0 - 2 * day,
  },
  {
    repository: changing,
    table: "push",
    fact: "github.c1",
    revision: sha(4),
    received: t0 - 2 * day,
    written: t0 - 2 * day,
  },
  {
    repository: changing,
    table: "merge",
    fact: "github.c2",
    revision: sha(5),
    received: t0 - 2 * day,
    written: t0 - 2 * day,
  },
];

test("the Change Effect refresh only retains receipts written before its observation cut", async () => {
  const fixture = rows();
  fixture.push({
    repository: shown,
    table: "push",
    fact: "github.after-cut",
    revision: sha(8),
    received: t0 - day,
    written: t0 + 1,
  });
  const state = await sliceModel({ rows: fixture, hidden: new Set() });
  try {
    const result = await state.refreshAt(t0);
    expect(result.receipts).toContainEqual({ repository: shown, kind: "head", revision: sha(2) });
    expect(result.receipts).not.toContainEqual({
      repository: shown,
      kind: "head",
      revision: sha(8),
    });
  } finally {
    state.close();
  }
});

async function visibilityChange(hiddenBefore: boolean) {
  const store: Store = { rows: rows(), hidden: new Set(hiddenBefore ? [changing] : []) };
  const kept = await sliceModel(store);
  try {
    const before = await kept.refreshAt(t0);
    store.hidden = new Set(hiddenBefore ? [] : [changing]);
    const cutoff = t0 + 15 * minute;
    const after = await kept.refreshAt(cutoff);
    return { before, after, full: await fullAt(store, cutoff) };
  } finally {
    kept.close();
  }
}

test("a repository made private with nothing else changed loses its heads, merged revisions and run heads at the next refresh, as a full read has none", async () => {
  const { before, after, full } = await visibilityChange(false);
  expect(before.asked[changing]).toEqual({ heads: [sha(3), sha(4)], targets: [sha(5)] });
  expect(full.receipts.concat(full.runHeads).map((row) => (row as Row).repository)).not.toContain(
    changing
  );
  expect(after).toEqual(full);
});

test("a repository made public with nothing else changed gains its older heads, merged revisions and run heads at the next refresh, as a full read has them", async () => {
  const { before, after, full } = await visibilityChange(true);
  expect(before.asked[changing]).toEqual({ heads: [], targets: [] });
  expect(full.asked[changing]).toEqual({ heads: [sha(3), sha(4)], targets: [sha(5)] });
  expect(after).toEqual(full);
});

test("a repository with no workflow run, which the store never shows visible, is read whole at each refresh", async () => {
  const store: Store = {
    rows: rows().filter((row) => !(row.table === "run" && row.repository === changing)),
    hidden: new Set(),
  };
  const kept = await sliceModel(store);
  try {
    await kept.refreshAt(t0);
    const after = await kept.refreshAt(t0 + 15 * minute);
    expect(after).toEqual(await fullAt(store, t0 + 15 * minute));
    expect(kept.reads.filter(({ kind }) => kind === "heads").map(({ since }) => since)).toEqual([
      0, 0,
    ]);
  } finally {
    kept.close();
  }
});

test("a push or merge delivery read again replaces the revision its earlier copy named, as a full read keeps the newest copy alone", async () => {
  const store: Store = { rows: rows(), hidden: new Set() };
  const kept = await sliceModel(store);
  try {
    expect((await kept.refreshAt(t0)).asked[shown]).toEqual({
      heads: [sha(1), sha(2)],
      targets: [],
    });
    store.rows.push(
      {
        repository: shown,
        table: "push",
        fact: "github.p1",
        revision: sha(6),
        received: t0 - day,
        written: t0 + 5 * minute,
      },
      {
        repository: changing,
        table: "merge",
        fact: "github.c2",
        revision: sha(7),
        received: t0 - 2 * day,
        written: t0 + 5 * minute,
      }
    );
    const cutoff = t0 + 15 * minute;
    const after = await kept.refreshAt(cutoff);
    const full = await fullAt(store, cutoff);
    expect(full.asked).toEqual({
      [changing]: { heads: [sha(3), sha(4)], targets: [sha(7)] },
      [shown]: { heads: [sha(1), sha(6)], targets: [] },
    });
    expect(after).toEqual(full);
    expect(kept.reads.filter(({ kind }) => kind === "heads").map(({ since }) => since > 0)).toEqual(
      [false, true]
    );
  } finally {
    kept.close();
  }
});
