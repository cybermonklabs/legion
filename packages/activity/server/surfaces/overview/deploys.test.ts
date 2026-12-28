import { Database } from "bun:sqlite";
import { expect, test } from "bun:test";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { migrate } from "../../model";
import type { Params, StoreReader } from "../../sources/store";
import type { ReadCut } from "../../sources/types";
import { visibleRepositoriesSql } from "../../sources/visibility";
import { type Git, mirrorPath, systemGit } from "../change-effect/mirror";
import {
  containedIn,
  currentDeploysSql,
  deploysMigrations,
  deploysStep,
  inFolder,
  mergeCommitsSql,
  type RepositoryReader,
  readProduction,
} from "./deploys";
import { githubRepository, nextPage } from "./deploys-github";

// Each row builds a small repository and runs a few git processes over it.
const temp = temporaryDirectories("activity-overview-deploys", {
  root: memoryRoot({ need: 8 * 1024 * 1024 }),
});
const signal = new AbortController().signal;
const widgets = "example/widgets";
const oneApp = "example/one-app";
const at = (clock: string) => Date.parse(`2026-12-20T${clock}Z`);
const cut: ReadCut = {
  from: at("00:00:00"),
  to: at("23:00:00"),
  observedAt: at("23:30:00"),
  previous: null,
};

type Built = {
  mirrors: string;
  commits: Record<string, string>;
};

/**
 * One repository with two Pulumi programs in folders, `alpha/` and `nested/beta/`, and shared
 * `docs/`, mirrored bare as the Change effect mirrors hold it.
 */
async function build(root: string, repository: string, folders: readonly string[]): Promise<Built> {
  const env = { ...process.env, ...versionControlEnvironment(join(root, "home")) };
  const git = systemGit(env);
  const work = join(root, repository.replace("/", "-"));
  const run = async (...args: string[]) => {
    const result = await git(["-C", work, ...args], signal);
    if (result.code !== 0) throw new Error(`git ${args.join(" ")}: ${result.stderr}`);
    return result.stdout.trim();
  };
  const init = await git(["init", "-q", "-b", "main", work], signal);
  if (init.code !== 0) throw new Error(init.stderr);
  await run("config", "user.name", "Legion Test");
  await run("config", "user.email", "legion-test@example.invalid");
  const commit = async (message: string, paths: readonly string[]) => {
    for (const path of paths) await Bun.write(join(work, path), `${message}\n`);
    await run("add", "-A");
    await run("commit", "-q", "-m", message);
    return run("rev-parse", "HEAD");
  };
  for (const folder of folders) await Bun.write(join(work, folder, "Pulumi.yaml"), "name: any\n");
  const commits: Record<string, string> = {
    start: await commit("start", ["docs/readme.md"]),
    alphaOnly: await commit("alpha only", ["alpha/main.go"]),
    betaOnly: await commit("beta only", ["nested/beta/main.go"]),
    both: await commit("both", ["alpha/second.go", "nested/beta/second.go"]),
    docsOnly: await commit("docs only", ["docs/guide.md"]),
    newest: await commit("both again", ["alpha/third.go", "nested/beta/third.go"]),
  };
  const mirrors = join(root, "data", "change-effect-mirrors");
  const clone = await git(["clone", "-q", "--bare", work, mirrorPath(mirrors, repository)], signal);
  if (clone.code !== 0) throw new Error(clone.stderr);
  return { mirrors, commits };
}

type Deploy = { repo: string; program: string; commit: string; deployedAt: number };
/**
 * A merge commit as the delivery that closed its pull request gave it, written at `written` (by
 * default its receipt) and seen by a read observed from `visible` (by default its write).
 */
type Merge = {
  repo: string;
  number: number;
  commit: string;
  receivedAt: number;
  written?: number;
  visible?: number;
};
type Read = { sql: string; params: Params; merges?: number[] };

/**
 * The store: the deploy view's rows, the merge deliveries written from each read's `lower` that a
 * read observed at its `observedAt` sees, with their numbers kept in its `merges`, and every
 * repository asked about as one the views show.
 */
function storeOf(
  deploys: readonly Deploy[],
  merges: readonly Merge[],
  reads: Read[] = []
): StoreReader {
  return async function* read<T>(sql: string, params: Params, decode: (raw: unknown) => T) {
    const read: Read = { sql, params };
    reads.push(read);
    const lower = Number(params.lower ?? 0);
    const repositories = (params.repositories ?? []) as readonly string[];
    const written = merges.filter(
      (row) =>
        repositories.includes(row.repo) &&
        (row.written ?? row.receivedAt) >= lower &&
        (row.visible ?? row.written ?? row.receivedAt) <= Number(params.observedAt)
    );
    if (sql === mergeCommitsSql) read.merges = written.map(({ number }) => number);
    const rows =
      sql === currentDeploysSql
        ? deploys.map((row) => ({ ...row, deployedAt: String(row.deployedAt) }))
        : sql === mergeCommitsSql
          ? written.map(({ written: _, visible: __, ...row }) => ({
              ...row,
              receivedAt: String(row.receivedAt),
            }))
          : sql === visibleRepositoriesSql
            ? repositories.map((repository) => ({ repository }))
            : [];
    for (const row of rows) yield decode(row);
  };
}

function reader(
  folders: readonly string[],
  paths: Record<string, readonly string[]>,
  counts = { folders: 0, paths: 0 }
): RepositoryReader & { counts: { folders: number; paths: number } } {
  return {
    counts,
    async programFolders() {
      counts.folders++;
      return folders;
    },
    async changedPaths(_repository, commit) {
      counts.paths++;
      return paths[commit] ?? [];
    },
  };
}

function model() {
  const db = new Database(":memory:");
  for (const migration of deploysMigrations) db.run(migration.sql);
  // The Pull requests surface's credited-merge table, which the step reads for its merge universe.
  db.run(
    "CREATE TABLE pulls_credit (repo TEXT, number INTEGER, issue_key TEXT, project TEXT, terminal TEXT, terminal_at INTEGER)"
  );
  return db;
}

async function refresh(
  db: Database,
  options: {
    mirrors: string;
    deploys: readonly Deploy[];
    merges: readonly Merge[];
    repository: RepositoryReader;
    pathReads?: number;
    /** Merges the Pull requests surface credits to no issue, so no check-in shows them. */
    uncredited?: readonly number[];
    /** The refresh's cut, by default `cut`. */
    at?: ReadCut;
    /** The observation of the step's kept preparation, if it has one. */
    last?: number;
    /** Each store read the refresh makes. */
    reads?: Read[];
  }
) {
  const step = deploysStep({
    store: storeOf(options.deploys, options.merges, options.reads),
    git: systemGit(process.env),
    root: options.mirrors,
    repository: options.repository,
    ...(options.pathReads === undefined ? {} : { pathReads: options.pathReads }),
  });
  // Every merge the test names is a credited merge, the universe the step reads.
  db.run("DELETE FROM pulls_credit");
  const credit = db.query(
    "INSERT INTO pulls_credit (repo, number, issue_key, project, terminal, terminal_at) VALUES (?,?,?,?,?,?)"
  );
  for (const row of options.merges)
    if (!options.uncredited?.includes(row.number))
      credit.run(row.repo, row.number, `KEY-${row.number}`, "DEMO", "merged", 0);
  const last =
    options.last === undefined
      ? null
      : {
          generation: "kept",
          observedAt: options.last,
          completeFrom: null,
          failedAt: null,
          reason: null,
        };
  const write = await step.prepare(options.at ?? cut, signal, {
    db,
    generation: { experimentHosts: () => [], hasExperimentMembers: () => false },
    last,
    budgetEndsAt: Date.now() + 60_000,
  });
  db.transaction(() => {
    if (typeof write === "function") write(db, "generation-1");
    else write.write(db, "generation-1");
  }).immediate();
}

const merge = (repo: string, number: number, commit: string): Merge => ({
  repo,
  number,
  commit,
  receivedAt: at("12:00:00"),
});

test("says which of the programs a merge affects run it, and leaves shared changes not known", async () => {
  const root = await temp();
  const { mirrors, commits } = await build(root, widgets, ["alpha", "nested/beta"]);
  const db = model();
  await refresh(db, {
    mirrors,
    deploys: [
      {
        repo: widgets,
        program: "alpha",
        commit: commits.alphaOnly ?? "",
        deployedAt: at("09:00:00"),
      },
      {
        repo: widgets,
        program: "nested-beta",
        commit: commits.both ?? "",
        deployedAt: at("10:00:00"),
      },
    ],
    merges: [
      merge(widgets, 1, commits.alphaOnly ?? ""),
      merge(widgets, 2, commits.betaOnly ?? ""),
      merge(widgets, 3, commits.both ?? ""),
      merge(widgets, 4, commits.newest ?? ""),
      merge(widgets, 5, commits.docsOnly ?? ""),
    ],
    repository: reader(["alpha", "nested/beta"], {
      [commits.alphaOnly ?? ""]: ["alpha/main.go"],
      [commits.betaOnly ?? ""]: ["nested/beta/main.go"],
      [commits.both ?? ""]: ["alpha/second.go", "nested/beta/second.go"],
      [commits.newest ?? ""]: ["alpha/third.go", "nested/beta/third.go"],
      [commits.docsOnly ?? ""]: ["docs/guide.md"],
    }),
  });
  const production = readProduction(
    db,
    [1, 2, 3, 4, 5].map((number) => ({ repository: "Example/Widgets", number }))
  );
  expect(production?.rows.get(`${widgets}#1`)).toEqual({ deployed: 1, affected: 1, reason: null });
  expect(production?.rows.get(`${widgets}#2`)).toEqual({ deployed: 1, affected: 1, reason: null });
  expect(production?.rows.get(`${widgets}#3`)).toEqual({ deployed: 1, affected: 2, reason: null });
  expect(production?.rows.get(`${widgets}#4`)).toEqual({ deployed: 0, affected: 2, reason: null });
  expect(production?.rows.get(`${widgets}#5`)).toEqual({
    deployed: null,
    affected: null,
    reason: "a changed path lies outside every program folder",
  });
  expect(production?.counts).toEqual({ inProduction: 2, partly: 1, waiting: 1, notKnown: 1 });
  expect(production?.reasons).toEqual([
    { reason: "a changed path lies outside every program folder", merges: 1 },
  ]);
  expect(production?.repositories).toEqual([
    { repository: widgets, programs: 2, newestDeployAt: at("10:00:00") },
  ]);
  expect(production?.newestDeployAt).toBe(at("10:00:00"));
  db.close();
});

test("leaves a merge whose commit the mirror does not hold not known", async () => {
  const root = await temp();
  const { mirrors, commits } = await build(root, widgets, ["alpha", "nested/beta"]);
  const db = model();
  const absent = "f".repeat(40);
  await refresh(db, {
    mirrors,
    deploys: [
      { repo: widgets, program: "alpha", commit: commits.both ?? "", deployedAt: at("09:00:00") },
      {
        repo: widgets,
        program: "nested-beta",
        commit: commits.both ?? "",
        deployedAt: at("09:00:00"),
      },
    ],
    merges: [merge(widgets, 7, absent), merge(widgets, 8, commits.alphaOnly ?? "")],
    repository: reader(["alpha", "nested/beta"], {
      [commits.alphaOnly ?? ""]: ["alpha/main.go"],
    }),
  });
  const production = readProduction(db, [
    { repository: widgets, number: 7 },
    { repository: widgets, number: 8 },
  ]);
  expect(production?.rows.get(`${widgets}#7`)?.reason).toBe(
    "the mirror does not hold the merge commit"
  );
  expect(production?.rows.get(`${widgets}#8`)).toEqual({
    deployed: 1,
    affected: 1,
    reason: null,
  });
  expect(production?.counts.notKnown).toBe(1);
  db.close();
});

test("counts every program of a repository whose programs are not its folders", async () => {
  const root = await temp();
  const { mirrors, commits } = await build(root, oneApp, ["alpha"]);
  const db = model();
  await refresh(db, {
    mirrors,
    deploys: [
      { repo: oneApp, program: "blue", commit: commits.both ?? "", deployedAt: at("09:00:00") },
      { repo: oneApp, program: "green", commit: commits.start ?? "", deployedAt: at("08:00:00") },
    ],
    merges: [merge(oneApp, 11, commits.docsOnly ?? ""), merge(oneApp, 12, commits.start ?? "")],
    repository: reader([], {}),
  });
  const production = readProduction(db, [
    { repository: oneApp, number: 11 },
    { repository: oneApp, number: 12 },
  ]);
  // Nothing of the repository is a program folder, so each merge affects both deployments, and a
  // change to the documentation is placed like any other.
  expect(production?.rows.get(`${oneApp}#11`)).toEqual({
    deployed: 0,
    affected: 2,
    reason: null,
  });
  expect(production?.rows.get(`${oneApp}#12`)).toEqual({
    deployed: 2,
    affected: 2,
    reason: null,
  });
  expect(production?.counts).toEqual({ inProduction: 1, partly: 0, waiting: 1, notKnown: 0 });
  db.close();
});

test("leaves the merges of a repository with no deploy records not known", async () => {
  const root = await temp();
  const { mirrors, commits } = await build(root, widgets, ["alpha", "nested/beta"]);
  const db = model();
  await refresh(db, {
    mirrors,
    deploys: [
      { repo: widgets, program: "alpha", commit: commits.both ?? "", deployedAt: at("09:00:00") },
      {
        repo: widgets,
        program: "nested-beta",
        commit: commits.both ?? "",
        deployedAt: at("09:00:00"),
      },
    ],
    merges: [merge(widgets, 1, commits.alphaOnly ?? "")],
    repository: reader(["alpha", "nested/beta"], {
      [commits.alphaOnly ?? ""]: ["alpha/main.go"],
    }),
  });
  const production = readProduction(db, [
    { repository: widgets, number: 1 },
    { repository: "example/no-deploys", number: 4 },
  ]);
  expect(production?.rows.get("example/no-deploys#4")).toEqual({
    deployed: null,
    affected: null,
    reason: "the repository has no deploy records",
  });
  // An unknown merge never counts as waiting for a deploy.
  expect(production?.counts).toEqual({ inProduction: 1, partly: 0, waiting: 0, notKnown: 1 });
  expect(production?.repositories.map(({ repository }) => repository)).toEqual([widgets]);
  db.close();
});

test("keeps each merge's changed paths by commit and reads no commit's paths twice", async () => {
  const root = await temp();
  const { mirrors, commits } = await build(root, widgets, ["alpha", "nested/beta"]);
  const db = model();
  const counts = { folders: 0, paths: 0 };
  const repository = reader(
    ["alpha", "nested/beta"],
    {
      [commits.alphaOnly ?? ""]: ["alpha/main.go"],
      [commits.betaOnly ?? ""]: ["nested/beta/main.go"],
    },
    counts
  );
  const deploys = [
    { repo: widgets, program: "alpha", commit: commits.both ?? "", deployedAt: at("09:00:00") },
    {
      repo: widgets,
      program: "nested-beta",
      commit: commits.both ?? "",
      deployedAt: at("09:00:00"),
    },
  ];
  const merges = [
    merge(widgets, 1, commits.alphaOnly ?? ""),
    merge(widgets, 2, commits.betaOnly ?? ""),
  ];
  await refresh(db, { mirrors, deploys, merges, repository, pathReads: 1 });
  // One read in the first refresh: the second merge waits, and says so rather than reading waiting.
  expect(counts.paths).toBe(1);
  const first = readProduction(db, [
    { repository: widgets, number: 1 },
    { repository: widgets, number: 2 },
  ]);
  expect(first?.rows.get(`${widgets}#2`)?.reason).toBe(
    "the changed paths of the merge are not read yet"
  );
  await refresh(db, { mirrors, deploys, merges, repository, pathReads: 1 });
  // The kept paths of the first merge are not read again, so the budget reads the second merge's.
  expect(counts.paths).toBe(2);
  expect(counts.folders).toBe(1);
  const second = readProduction(db, [
    { repository: widgets, number: 1 },
    { repository: widgets, number: 2 },
  ]);
  expect(second?.rows.get(`${widgets}#1`)?.affected).toBe(1);
  expect(second?.rows.get(`${widgets}#2`)?.affected).toBe(1);
  expect(second?.counts.notKnown).toBe(0);
  db.close();
});

test("reads only the merges a check-in credits, and never a merge no selection shows", async () => {
  const root = await temp();
  const { mirrors, commits } = await build(root, widgets, ["alpha", "nested/beta"]);
  const db = model();
  const counts = { folders: 0, paths: 0 };
  await refresh(db, {
    mirrors,
    deploys: [
      { repo: widgets, program: "alpha", commit: commits.both ?? "", deployedAt: at("09:00:00") },
      {
        repo: widgets,
        program: "nested-beta",
        commit: commits.both ?? "",
        deployedAt: at("09:00:00"),
      },
    ],
    merges: [merge(widgets, 1, commits.alphaOnly ?? ""), merge(widgets, 9, commits.betaOnly ?? "")],
    repository: reader(
      ["alpha", "nested/beta"],
      { [commits.alphaOnly ?? ""]: ["alpha/main.go"] },
      counts
    ),
    uncredited: [9],
  });
  // Only the credited merge 1 had its changed paths read; the uncredited merge 9 is never read.
  expect(counts.paths).toBe(1);
  const production = readProduction(db, [
    { repository: widgets, number: 1 },
    { repository: widgets, number: 9 },
  ]);
  expect(production?.rows.get(`${widgets}#1`)?.affected).toBe(1);
  // A merge the step never read, though its repository has deploys, reads as not known, not waiting.
  expect(production?.rows.get(`${widgets}#9`)?.reason).toBe(
    "the production data does not cover this merge"
  );
  expect(production?.counts.waiting).toBe(0);
  db.close();
});
test("has no production state before a refresh prepares one", () => {
  const db = model();
  expect(readProduction(db, [{ repository: widgets, number: 1 }])).toBeNull();
  db.close();
});

test("inFolder counts a path only inside the folder, never a sibling that shares its prefix", () => {
  expect(inFolder("app", "app")).toBe(true);
  expect(inFolder("app/main.go", "app")).toBe(true);
  expect(inFolder("app/sub/x", "app")).toBe(true);
  // A sibling folder whose name starts with the program's name is not inside it.
  expect(inFolder("app-extra", "app")).toBe(false);
  expect(inFolder("application", "app")).toBe(false);
  expect(inFolder("other/app", "app")).toBe(false);
});

test("the ancestry walk never limits the walk by commit date (no --since)", async () => {
  const seen: string[][] = [];
  const git: Git = async (args) => {
    seen.push([...args]);
    return { code: 0, stdout: "", stderr: "" };
  };
  await containedIn(git, "/mirror", "a".repeat(40), signal);
  const revList = seen.find((args) => args.includes("rev-list"));
  expect(revList).toBeDefined();
  expect(revList?.some((arg) => arg.startsWith("--since"))).toBe(false);
});

test("the whole figure is unknown, not a shown zero, when no merge can be placed", async () => {
  const root = await temp();
  const { mirrors, commits } = await build(root, widgets, ["alpha", "nested/beta"]);
  const db = model();
  await refresh(db, {
    mirrors,
    deploys: [
      { repo: widgets, program: "alpha", commit: commits.both ?? "", deployedAt: at("09:00:00") },
      {
        repo: widgets,
        program: "nested-beta",
        commit: commits.both ?? "",
        deployedAt: at("09:00:00"),
      },
    ],
    merges: [merge(widgets, 1, commits.alphaOnly ?? "")],
    repository: reader(["alpha", "nested/beta"], { [commits.alphaOnly ?? ""]: ["alpha/main.go"] }),
  });
  // Every merge of this selection is in a repository with no deploy records.
  const none = readProduction(db, [
    { repository: "example/no-deploys", number: 4 },
    { repository: "example/no-deploys", number: 5 },
  ]);
  expect(none?.unknownReason).toBe("the repository has no deploy records");
  expect(none?.counts).toEqual({ inProduction: 0, partly: 0, waiting: 0, notKnown: 2 });
  // When one merge is placed, the figure is not blanked: the counts stand over the placed set.
  const some = readProduction(db, [
    { repository: widgets, number: 1 },
    { repository: "example/no-deploys", number: 4 },
  ]);
  expect(some?.unknownReason).toBeNull();
  expect(some?.counts).toEqual({ inProduction: 1, partly: 0, waiting: 0, notKnown: 1 });
});

test("the changed-path reader follows the Link header and leaves a 300-file merge not known", async () => {
  const original = globalThis.fetch;
  const page = (files: number, link: string | null) =>
    new Response(
      JSON.stringify({ files: Array.from({ length: files }, (_, i) => ({ filename: `f${i}` })) }),
      {
        status: 200,
        headers: link ? { Link: link } : {},
      }
    );
  try {
    // A full 300-file page with no next page may be the endpoint's cap, so the read is not known.
    globalThis.fetch = (async () => page(300, null)) as unknown as typeof fetch;
    const reader = githubRepository(async () => "t");
    expect(await reader.changedPaths("x/y", "a".repeat(40), signal)).toBeNull();
    // A short page is complete.
    globalThis.fetch = (async () => page(5, null)) as unknown as typeof fetch;
    expect((await reader.changedPaths("x/y", "a".repeat(40), signal))?.length).toBe(5);
    // A Link to a next page is followed to its end.
    let call = 0;
    globalThis.fetch = (async () => {
      call++;
      return call === 1 ? page(300, '<https://api.github.com/next>; rel="next"') : page(2, null);
    }) as unknown as typeof fetch;
    expect((await reader.changedPaths("x/y", "a".repeat(40), signal))?.length).toBe(302);
  } finally {
    globalThis.fetch = original;
  }
});

test("nextPage reads the rel=next URL from a GitHub Link header", () => {
  expect(
    nextPage('<https://api.github.com/p2>; rel="next", <https://api.github.com/p9>; rel="last"')
  ).toBe("https://api.github.com/p2");
  expect(nextPage('<https://api.github.com/p9>; rel="last"')).toBeNull();
  expect(nextPage(null)).toBeNull();
});

test("a read model built by the first schema takes the new column and the step prepares against it", async () => {
  const root = await temp();
  const { mirrors, commits } = await build(root, widgets, ["alpha", "nested/beta"]);
  const path = join(root, "earlier-head.sqlite");
  const first = deploysMigrations[0] ?? expect.unreachable();
  // A read model of the head before the reader version: the first migration alone, recorded as
  // applied, with a changed-path row an older reader left behind.
  const earlier = new Database(path);
  earlier.run(first.sql);
  earlier.run("CREATE TABLE schema_migrations (id TEXT PRIMARY KEY) STRICT");
  earlier.run("INSERT INTO schema_migrations (id) VALUES (?)", [first.id]);
  earlier.run("INSERT INTO overview_deploy_change (repo, commit_sha, dirs) VALUES (?,?,?)", [
    widgets,
    commits.alphaOnly ?? "",
    JSON.stringify(["alpha"]),
  ]);
  earlier.close();
  const db = new Database(path);
  migrate(db, deploysMigrations);
  db.run(
    "CREATE TABLE pulls_credit (repo TEXT, number INTEGER, issue_key TEXT, project TEXT, terminal TEXT, terminal_at INTEGER)"
  );
  const counts = { folders: 0, paths: 0 };
  await refresh(db, {
    mirrors,
    deploys: [
      { repo: widgets, program: "alpha", commit: commits.both ?? "", deployedAt: at("09:00:00") },
      {
        repo: widgets,
        program: "nested-beta",
        commit: commits.both ?? "",
        deployedAt: at("09:00:00"),
      },
    ],
    merges: [merge(widgets, 1, commits.alphaOnly ?? "")],
    repository: reader(
      ["alpha", "nested/beta"],
      { [commits.alphaOnly ?? ""]: ["alpha/main.go"] },
      counts
    ),
  });
  // The step prepared, where before this migration every refresh of an existing model failed on
  // the missing column.
  const production = readProduction(db, [{ repository: widgets, number: 1 }]);
  expect(production?.rows.get(`${widgets}#1`)).toEqual({
    deployed: 1,
    affected: 1,
    reason: null,
  });
  // The row the older reader left carries no reader version, so its paths are read again.
  expect(counts.paths).toBe(1);
  expect(
    db
      .query<{ reader: number }, [string]>(
        "SELECT reader FROM overview_deploy_change WHERE commit_sha = ?"
      )
      .get(commits.alphaOnly ?? "")?.reader
  ).toBe(1);
  db.close();
});

test("reads changed paths only for a repository placed by folder, never for one deployed whole", async () => {
  const root = await temp();
  const byFolder = await build(root, widgets, ["alpha", "nested/beta"]);
  const whole = await build(root, oneApp, ["alpha"]);
  expect(byFolder.mirrors).toBe(whole.mirrors);
  const db = model();
  const read: Record<string, string[]> = {};
  const counts = { folders: 0, paths: 0 };
  const repository: RepositoryReader = {
    async programFolders(repo) {
      counts.folders++;
      // Only the first repository's programs are folders of it.
      return repo === widgets ? ["alpha", "nested/beta"] : [];
    },
    async changedPaths(repo, commit) {
      counts.paths++;
      read[repo] = [...(read[repo] ?? []), commit];
      return ["alpha/main.go"];
    },
  };
  await refresh(db, {
    mirrors: byFolder.mirrors,
    deploys: [
      {
        repo: widgets,
        program: "alpha",
        commit: byFolder.commits.both ?? "",
        deployedAt: at("09:00:00"),
      },
      {
        repo: widgets,
        program: "nested-beta",
        commit: byFolder.commits.both ?? "",
        deployedAt: at("09:00:00"),
      },
      {
        repo: oneApp,
        program: "blue",
        commit: whole.commits.both ?? "",
        deployedAt: at("08:00:00"),
      },
      {
        repo: oneApp,
        program: "green",
        commit: whole.commits.both ?? "",
        deployedAt: at("08:00:00"),
      },
    ],
    merges: [
      merge(widgets, 1, byFolder.commits.alphaOnly ?? ""),
      merge(oneApp, 2, whole.commits.alphaOnly ?? ""),
      merge(oneApp, 3, whole.commits.docsOnly ?? ""),
    ],
    repository,
  });
  // One read, for the folder-placed repository alone: the repository deployed whole needs none.
  expect(counts.paths).toBe(1);
  expect(read[widgets]).toEqual([byFolder.commits.alphaOnly ?? ""]);
  expect(read[oneApp]).toBeUndefined();
  const production = readProduction(db, [
    { repository: widgets, number: 1 },
    { repository: oneApp, number: 2 },
    { repository: oneApp, number: 3 },
  ]);
  // The whole-repository merges are placed with no path read at all, over every program.
  // #2's commit is an ancestor of the deploy, so both programs run it; #3's is not, so neither.
  expect(production?.rows.get(`${oneApp}#2`)).toEqual({ deployed: 2, affected: 2, reason: null });
  expect(production?.rows.get(`${oneApp}#3`)).toEqual({ deployed: 0, affected: 2, reason: null });
  expect(production?.rows.get(`${widgets}#1`)?.affected).toBe(1);
  expect(production?.counts).toEqual({ inProduction: 2, partly: 0, waiting: 1, notKnown: 0 });
  // No changed-path row is kept for the repository deployed whole.
  expect(
    db
      .query<{ n: number }, [string]>(
        "SELECT count(*) AS n FROM overview_deploy_change WHERE repo = ?"
      )
      .get(oneApp)?.n
  ).toBe(0);
  db.close();
});

test("a merge set that is not complete with nothing placed is unknown, and a complete one is a zero", async () => {
  const root = await temp();
  const { mirrors, commits } = await build(root, widgets, ["alpha", "nested/beta"]);
  const db = model();
  await refresh(db, {
    mirrors,
    deploys: [
      { repo: widgets, program: "alpha", commit: commits.both ?? "", deployedAt: at("09:00:00") },
      {
        repo: widgets,
        program: "nested-beta",
        commit: commits.both ?? "",
        deployedAt: at("09:00:00"),
      },
    ],
    merges: [merge(widgets, 1, commits.alphaOnly ?? "")],
    repository: reader(["alpha", "nested/beta"], { [commits.alphaOnly ?? ""]: ["alpha/main.go"] }),
  });
  // A selection whose merge set is itself incomplete, with no merge placed: no zero to show.
  const partial = readProduction(db, [], false);
  expect(partial?.counts).toEqual({ inProduction: 0, partly: 0, waiting: 0, notKnown: 0 });
  expect(partial?.unknownReason).toBe(
    "none of this selection's merges could be placed in a running build"
  );
  // The same with a complete merge set is a true zero: the selection simply merged nothing.
  const complete = readProduction(db, [], true);
  expect(complete?.counts).toEqual({ inProduction: 0, partly: 0, waiting: 0, notKnown: 0 });
  expect(complete?.unknownReason).toBeNull();
  // One placed merge is a figure either way, incomplete set or not.
  expect(readProduction(db, [{ repository: widgets, number: 1 }], false)?.unknownReason).toBeNull();
  db.close();
});

const minute = 60_000;
/** A refresh fifteen minutes after `cut`. */
const laterObserved = at("23:45:00");
const later: ReadCut = { ...cut, to: at("23:40:00"), observedAt: laterObserved };
/** The observation of the first refresh, which the later ones keep. */
const kept = cut.observedAt ?? cut.to;
const mergesRead = (reads: readonly Read[]) =>
  reads
    .filter((read) => read.sql === mergeCommitsSql)
    .map(({ params, merges }) => [params.repositories, merges])
    .sort();

test("a refresh after a kept one reads the running builds whole and only the merges written since it, and keeps the rest", async () => {
  const root = await temp();
  const { mirrors, commits } = await build(root, widgets, ["alpha", "nested/beta"]);
  const repository = reader(["alpha", "nested/beta"], {
    [commits.alphaOnly ?? ""]: ["alpha/main.go"],
    [commits.betaOnly ?? ""]: ["nested/beta/main.go"],
    [commits.both ?? ""]: ["alpha/second.go", "nested/beta/second.go"],
    [commits.newest ?? ""]: ["alpha/third.go", "nested/beta/third.go"],
  });
  const deploys: Deploy[] = [
    {
      repo: widgets,
      program: "alpha",
      commit: commits.alphaOnly ?? "",
      deployedAt: at("09:00:00"),
    },
    {
      repo: widgets,
      program: "nested-beta",
      commit: commits.both ?? "",
      deployedAt: at("10:00:00"),
    },
  ];
  const merges: Merge[] = [
    merge(widgets, 1, commits.alphaOnly ?? ""),
    merge(widgets, 2, commits.betaOnly ?? ""),
    {
      ...merge(widgets, 4, commits.newest ?? ""),
      receivedAt: at("23:25:00"),
      visible: at("23:40:00"),
    },
  ];
  const db = model();
  await refresh(db, { mirrors, deploys, merges, repository });
  // After the kept read alpha runs a newer build, and the store writes one more merge.
  deploys[0] = {
    repo: widgets,
    program: "alpha",
    commit: commits.newest ?? "",
    deployedAt: at("23:35:00"),
  };
  merges.push({ ...merge(widgets, 3, commits.both ?? ""), receivedAt: at("23:37:00") });
  const reads: Read[] = [];
  await refresh(db, {
    mirrors,
    deploys,
    merges,
    repository,
    at: later,
    last: cut.observedAt,
    reads,
  });
  expect(reads.filter(({ sql }) => sql === currentDeploysSql).map(({ params }) => params)).toEqual([
    { observedAt: laterObserved },
  ]);
  expect(mergesRead(reads)).toEqual([[[widgets], [4, 3]]]);
  const full = model();
  await refresh(full, { mirrors, deploys, merges, repository, at: later });
  const keys = [1, 2, 3, 4].map((number) => ({ repository: widgets, number }));
  expect(readProduction(db, keys)).toEqual(readProduction(full, keys));
  // Alpha runs the new build, which holds merge 3; beta still runs its kept build, which holds it too.
  expect(readProduction(db, keys)?.rows.get(`${widgets}#3`)).toEqual({
    deployed: 2,
    affected: 2,
    reason: null,
  });
  // Merge 2 was read only by the first refresh, and is placed from the kept merges.
  expect(readProduction(db, keys)?.rows.get(`${widgets}#2`)).toEqual({
    deployed: 1,
    affected: 1,
    reason: null,
  });
  expect(readProduction(db, keys)?.rows.get(`${widgets}#4`)).toEqual({
    deployed: 1,
    affected: 2,
    reason: null,
  });
  // A third refresh, with nothing written since the second, places every merge as before.
  const placed = (model: Database) => {
    const production = readProduction(model, keys);
    return production && { ...production, readThrough: null };
  };
  const latest: ReadCut = { ...later, to: at("23:55:00"), observedAt: at("23:59:00") };
  await refresh(db, { mirrors, deploys, merges, repository, at: latest, last: later.observedAt });
  expect(placed(db)).toEqual(placed(full));
  db.close();
  full.close();
});

test("a merge first credited after the kept read is placed from the kept merges, with no read of its own", async () => {
  const root = await temp();
  const { mirrors, commits } = await build(root, widgets, ["alpha", "nested/beta"]);
  const repository = reader(["alpha", "nested/beta"], {
    [commits.alphaOnly ?? ""]: ["alpha/main.go"],
    [commits.betaOnly ?? ""]: ["nested/beta/main.go"],
    [commits.both ?? ""]: ["alpha/second.go", "nested/beta/second.go"],
  });
  const deploys = [
    { repo: widgets, program: "alpha", commit: commits.both ?? "", deployedAt: at("09:00:00") },
    {
      repo: widgets,
      program: "nested-beta",
      commit: commits.both ?? "",
      deployedAt: at("09:00:00"),
    },
  ];
  const merges: Merge[] = [
    merge(widgets, 1, commits.alphaOnly ?? ""),
    merge(widgets, 9, commits.betaOnly ?? ""),
    {
      ...merge(widgets, 5, commits.both ?? ""),
      receivedAt: at("23:20:00"),
      visible: at("23:40:00"),
    },
  ];
  const db = model();
  await refresh(db, { mirrors, deploys, merges, repository, uncredited: [9] });
  const reads: Read[] = [];
  await refresh(db, {
    mirrors,
    deploys,
    merges,
    repository,
    at: later,
    last: cut.observedAt,
    reads,
  });
  expect(mergesRead(reads)).toEqual([[[widgets], [5]]]);
  expect(
    readProduction(db, [{ repository: widgets, number: 9 }])?.rows.get(`${widgets}#9`)
  ).toEqual({ deployed: 1, affected: 1, reason: null });
  expect(
    readProduction(db, [{ repository: widgets, number: 5 }])?.rows.get(`${widgets}#5`)
  ).toEqual({ deployed: 2, affected: 2, reason: null });
  db.close();
});

test("a repository the kept merges do not cover has its merges read whole, and a kept preparation with no kept read reads every repository whole", async () => {
  const root = await temp();
  const byFolder = await build(root, widgets, ["alpha", "nested/beta"]);
  const whole = await build(root, oneApp, ["alpha"]);
  const repository = reader(["alpha", "nested/beta"], {
    [byFolder.commits.alphaOnly ?? ""]: ["alpha/main.go"],
    [byFolder.commits.betaOnly ?? ""]: ["nested/beta/main.go"],
  });
  const widgetsBuilds = [
    {
      repo: widgets,
      program: "alpha",
      commit: byFolder.commits.both ?? "",
      deployedAt: at("09:00:00"),
    },
    {
      repo: widgets,
      program: "nested-beta",
      commit: byFolder.commits.both ?? "",
      deployedAt: at("09:00:00"),
    },
  ];
  const merges: Merge[] = [
    merge(widgets, 1, byFolder.commits.alphaOnly ?? ""),
    merge(oneApp, 11, whole.commits.start ?? ""),
    {
      ...merge(widgets, 6, byFolder.commits.betaOnly ?? ""),
      receivedAt: at("23:20:00"),
      visible: at("23:40:00"),
    },
  ];
  const db = model();
  // A kept preparation of the surface with no read of the step's own: every repository is read whole.
  const first: Read[] = [];
  await refresh(db, {
    mirrors: byFolder.mirrors,
    deploys: widgetsBuilds,
    merges,
    repository,
    last: kept - 15 * minute,
    reads: first,
  });
  expect(
    first
      .filter(({ sql }) => sql === mergeCommitsSql)
      .map(({ params }) => [params.repositories, params.lower])
  ).toEqual([[[widgets], 0]]);
  // oneApp gets its first deploy after the kept read; its merge 11 was received long before.
  const deploys = [
    ...widgetsBuilds,
    { repo: oneApp, program: "blue", commit: whole.commits.both ?? "", deployedAt: at("23:35:00") },
  ];
  const reads: Read[] = [];
  await refresh(db, {
    mirrors: byFolder.mirrors,
    deploys,
    merges,
    repository,
    at: later,
    last: cut.observedAt,
    reads,
  });
  expect(mergesRead(reads)).toEqual([
    [[oneApp], [11]],
    [[widgets], [6]],
  ]);
  expect(
    readProduction(db, [{ repository: widgets, number: 6 }])?.rows.get(`${widgets}#6`)
  ).toEqual({ deployed: 1, affected: 1, reason: null });
  expect(
    readProduction(db, [{ repository: oneApp, number: 11 }])?.rows.get(`${oneApp}#11`)
  ).toEqual({
    deployed: 1,
    affected: 1,
    reason: null,
  });
  db.close();
});
