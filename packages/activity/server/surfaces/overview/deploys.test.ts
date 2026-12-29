import { Database } from "bun:sqlite";
import { beforeAll, expect, test } from "bun:test";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import {
  versionControlEnvironment,
  versionControlIdentity,
} from "@legion/test-fixtures/version-control-environment";
import { migrate } from "../../model";
import type { StoreReader } from "../../sources/store";
import type { ReadCut } from "../../sources/types";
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

const tempRoot = memoryRoot({ need: 8 * 1024 * 1024 });
const mirrorRoot = temporaryDirectory("activity-overview-mirrors", { root: tempRoot });
const temp = temporaryDirectories("activity-overview-deploys", { root: tempRoot });
const setupTimeoutMs = 20_000;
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
  commits: Record<string, string | undefined>;
};

/**
 * One repository with two Pulumi programs in folders, `alpha/` and `nested/beta/`, and shared
 * `docs/`, mirrored bare as the Change effect mirrors hold it.
 */
async function build(
  root: string,
  repository: string,
  folders: readonly string[],
  setupSignal: AbortSignal
): Promise<Built> {
  const home = join(root, "home", repository.replace("/", "-"));
  const env = { ...process.env, ...versionControlEnvironment(home) };
  const git = systemGit(env);
  const run = async (args: readonly string[], input?: string) => {
    setupSignal.throwIfAborted();
    const result = await git(args, setupSignal, input);
    if (result.code !== 0) throw new Error(`git ${args.join(" ")}: ${result.stderr}`);
    return result.stdout.trim();
  };
  const mirrors = join(root, "data", "change-effect-mirrors");
  const directory = mirrorPath(mirrors, repository);
  await run(["init", "-q", "--bare", "-b", "main", directory]);

  const history = [
    ["start", "start", ["docs/readme.md"]],
    ["alphaOnly", "alpha only", ["alpha/main.go"]],
    ["betaOnly", "beta only", ["nested/beta/main.go"]],
    ["both", "both", ["alpha/second.go", "nested/beta/second.go"]],
    ["docsOnly", "docs only", ["docs/widget-notes.md"]],
    ["newest", "both again", ["alpha/third.go", "nested/beta/third.go"]],
  ] as const;
  const data = (text: string) => `data ${Buffer.byteLength(text)}\n${text}\n`;
  const { JJ_USER: name, JJ_EMAIL: email } = versionControlIdentity;
  const seconds = Math.floor(Date.now() / 1000);
  const stream = history.map(([, subject, paths], index) => {
    const mark = `:${index + 1}`;
    const files = paths.map<{ path: string; text: string }>((path) => ({
      path,
      text: `${subject}\n`,
    }));
    if (index === 0) {
      for (const folder of folders) {
        files.push({ path: `${folder}/Pulumi.yaml`, text: "name: any\n" });
      }
    }
    return [
      "commit refs/heads/main\n",
      `mark ${mark}\n`,
      `committer ${name} <${email}> ${seconds} +0000\n`,
      data(`${subject}\n`),
      ...files.map(({ path, text }) => `M 100644 inline ${path}\n${data(text)}`),
      `\nget-mark ${mark}\n`,
    ].join("");
  });
  stream.push("done\n");
  const ids = (
    await run(["-C", directory, "fast-import", "--quiet", "--done"], stream.join(""))
  ).split("\n");
  if (ids.length !== history.length || ids.some((id) => !/^[0-9a-f]{40}$/.test(id))) {
    throw new Error("git fast-import did not return an ID for each fixture commit");
  }
  return { mirrors, commits: Object.fromEntries(history.map(([key], index) => [key, ids[index]])) };
}

let widgetsMirror: Built;
let oneAppMirror: Built;
beforeAll(async () => {
  const setupSignal = AbortSignal.timeout(setupTimeoutMs);
  [widgetsMirror, oneAppMirror] = await Promise.all([
    build(mirrorRoot, widgets, ["alpha", "nested/beta"], setupSignal),
    build(mirrorRoot, oneApp, ["alpha"], setupSignal),
  ]);
}, setupTimeoutMs);

const systemMirrorRead = systemGit(process.env);
const mirrorReadResults = new Map<string, Awaited<ReturnType<Git>>>();
const readImmutableMirror: Git = async (args, signal, input) => {
  signal.throwIfAborted();
  const key = JSON.stringify([args, input]);
  const cached = mirrorReadResults.get(key);
  if (cached !== undefined) return cached;
  const result = await systemMirrorRead(args, signal, input);
  if (result.code === 0) mirrorReadResults.set(key, result);
  return result;
};

type Deploy = { repo: string; program: string; commit: string; deployedAt: number };
type Merge = { repo: string; number: number; commit: string; receivedAt: number };

function storeOf(deploys: readonly Deploy[], merges: readonly Merge[]): StoreReader {
  return async function* read<T>(sql: string, _params: unknown, decode: (raw: unknown) => T) {
    const rows =
      sql === currentDeploysSql
        ? deploys.map((row) => ({ ...row, deployedAt: String(row.deployedAt) }))
        : sql === mergeCommitsSql
          ? merges.map((row) => ({ ...row, receivedAt: String(row.receivedAt) }))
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
  }
) {
  const step = deploysStep({
    store: storeOf(options.deploys, options.merges),
    git: readImmutableMirror,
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
  const write = await step.prepare(cut, signal, {
    db,
    last: null,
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
  const { mirrors, commits } = widgetsMirror;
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
      [commits.docsOnly ?? ""]: ["docs/widget-notes.md"],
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
  const { mirrors, commits } = widgetsMirror;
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
  const { mirrors, commits } = oneAppMirror;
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
  const { mirrors, commits } = widgetsMirror;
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
  const { mirrors, commits } = widgetsMirror;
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
  const { mirrors, commits } = widgetsMirror;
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
  const { mirrors, commits } = widgetsMirror;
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
  const { mirrors, commits } = widgetsMirror;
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
  const byFolder = widgetsMirror;
  const whole = oneAppMirror;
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
  const { mirrors, commits } = widgetsMirror;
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
