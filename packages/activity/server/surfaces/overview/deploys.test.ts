import { Database } from "bun:sqlite";
import { beforeAll, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { mkdirSync, writeFileSync } from "node:fs";
import { delimiter, join } from "node:path";
import { deflateSync } from "node:zlib";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { versionControlIdentity } from "@legion/test-fixtures/version-control-environment";
import { eventReplicaStatusSources } from "../../../shared/contract";
import { migrate, surfacePreparation } from "../../model";
import { createReader, type Params, type StoreReader } from "../../sources/store";
import {
  readyReplicaProjection,
  replicaStatusRows,
  storeAnswer,
} from "../../sources/store.fixture";
import type { ReadCut, Sources } from "../../sources/types";
import { visibleRepositoriesSql } from "../../sources/visibility";
import { registerSurfaces } from "../../surface-registry";
import { type Git, mirrorPath, systemGit } from "../change-effect/mirror";
import { migrations as pullsMigrations } from "../pulls/schema";
import { queries as pullsQueries } from "../pulls/source";
import { pullsStep } from "../pulls/storage";
import {
  currentDeploysSql,
  deploysMigrations,
  deploysStep,
  deploysSurface,
  inFolder,
  mergeCommitsByNumberSql,
  mergeCommitsSql,
  type RepositoryReader,
  readAncestry,
  readProduction,
} from "./deploys";
import { githubRepository, nextPage } from "./deploys-github";

const tempRoot = memoryRoot({ need: 8 * 1024 * 1024 });
/**
 * The file's one directory: the mirrors `build` writes, and a directory for each row that needs
 * one. Its afterAll removes it once, so no row waits for a process that removes its files.
 */
const fileRoot = temporaryDirectory("activity-overview-deploys", { root: tempRoot });
let rowDirectories = 0;
/** A new, empty directory for one row, inside the file's directory. */
function rowDirectory(name: string) {
  rowDirectories += 1;
  const directory = join(fileRoot, `${name}-${rowDirectories}`);
  mkdirSync(directory);
  return directory;
}
const setupTimeoutMs = 20_000;
/**
 * The environment of the rows' git. The code under test runs the `git` that PATH names. A machine
 * may put a wrapper script first on PATH; git runs the binary in its own exec path for its child
 * processes, and beforeAll puts that one first, so no row pays a shell start before its git.
 */
let gitEnvironment: Record<string, string | undefined> = process.env;
const signal = new AbortController().signal;
const widgets = "example/widgets";
const oneApp = "example/one-app";
const at = (clock: string) => Date.parse(`2026-12-20T${clock}Z`);
const currentDeploymentsReason = /(?:current|latest|newer) (?:deploy|build)/i;
const outsideProgramFolderReason = /outside.*program folder/i;
const cut: ReadCut = {
  from: at("00:00:00"),
  to: at("23:00:00"),
  observedAt: at("23:30:00"),
  previous: null,
};

type Built = {
  readonly mirrors: string;
  readonly commits: Readonly<Record<string, string | undefined>>;
};
/** The parents of each commit that `build` wrote, by the directory of its mirror. */
const histories = new Map<string, ReadonlyMap<string, readonly string[]>>();

/**
 * Writes the history below into a new bare mirror of `repository`, object by object with no git
 * process: each commit's one parent is the commit before it, and its tree holds every file written
 * so far, the first commit's also a Pulumi.yaml in each of `folders`. Starting git for this took
 * four processes, a quarter second or more each on a loaded machine.
 */
function build(root: string, repository: string, folders: readonly string[]): Built {
  const mirrors = join(root, "data", "change-effect-mirrors");
  const directory = mirrorPath(mirrors, repository);
  const commit = looseRepository(directory);
  const history = [
    ["start", "start", ["docs/readme.md"]],
    ["alphaOnly", "alpha only", ["alpha/main.go"]],
    ["betaOnly", "beta only", ["nested/beta/main.go"]],
    ["both", "both", ["alpha/second.go", "nested/beta/second.go"]],
    ["docsOnly", "docs only", ["docs/widget-notes.md"]],
    ["newest", "both again", ["alpha/third.go", "nested/beta/third.go"]],
  ] as const;
  const files = new Map(folders.map((folder) => [`${folder}/Pulumi.yaml`, "name: any\n"]));
  const commits: Record<string, string> = {};
  const parents = new Map<string, readonly string[]>();
  let previous: readonly string[] = [];
  for (const [index, [name, message, paths]] of history.entries()) {
    for (const path of paths) files.set(path, `${message}\n`);
    const id = commit(previous, message, { tree: writeTree(directory, files), time: index + 1 });
    commits[name] = id;
    parents.set(id, previous);
    previous = [id];
  }
  mkdirSync(join(directory, "refs", "heads"), { recursive: true });
  writeFileSync(join(directory, "refs", "heads", "main"), `${previous[0]}\n`);
  histories.set(directory, parents);
  return { mirrors, commits };
}

let widgetsMirror: Built;
let oneAppMirror: Built;
beforeAll(async () => {
  const setupSignal = AbortSignal.timeout(setupTimeoutMs);
  const execPath = await systemGit(process.env)(["--exec-path"], setupSignal);
  if (execPath.code !== 0) throw new Error(`git --exec-path: ${execPath.stderr}`);
  const path = [execPath.stdout.trim(), process.env.PATH].filter((part) => part).join(delimiter);
  gitEnvironment = { ...process.env, PATH: path };
  widgetsMirror = build(fileRoot, widgets, ["alpha", "nested/beta"]);
  oneAppMirror = build(fileRoot, oneApp, ["alpha"]);
}, 20_000);

const systemMirrorRead: Git = (args, signal, input) =>
  systemGit(gitEnvironment)(args, signal, input);

/**
 * A git for the step's rows: each mirror holds the history `build` wrote and nothing else, so the
 * walk the step asks for is answered from that history, with no process. It throws on any other
 * command, so a changed walk fails its rows instead of running the real git. The `readAncestry`
 * rows check the real git's walk against the same history.
 */
const walkWrittenHistory: Git = async (args, signal, input) => {
  signal.throwIfAborted();
  const [option, directory = "", ...command] = args;
  const parents = option === "-C" ? histories.get(directory) : undefined;
  if (parents === undefined || command.join(" ") !== "rev-list --parents --ignore-missing --stdin")
    throw new Error(`the written history answers only the step's walk, not: git ${args.join(" ")}`);
  const listed = new Set<string>();
  const next = (input ?? "").split("\n").filter((id) => parents.has(id));
  for (let id = next.pop(); id !== undefined; id = next.pop())
    if (!listed.has(id)) {
      listed.add(id);
      next.push(...(parents.get(id) ?? []));
    }
  const stdout = [...listed].map((id) => `${[id, ...(parents.get(id) ?? [])].join(" ")}\n`);
  return { code: 0, stdout: stdout.join(""), stderr: "" };
};

/** A Git that keeps each command it is given, then has `git` run it. */
function recorded(git: Git) {
  const calls: string[][] = [];
  const record: Git = (args, signal, input) => {
    calls.push([...args]);
    return git(args, signal, input);
  };
  return { git: record, calls };
}

/** The bytes git keeps, before compression, for an object of `type` that holds `body`. */
const objectBytes = (type: string, body: string | Uint8Array) =>
  Buffer.concat([Buffer.from(`${type} ${Buffer.byteLength(body)}\0`), Buffer.from(body)]);

/** The ID git gives an object of `type` that holds `body`. */
const objectId = (type: string, body: string | Uint8Array) =>
  createHash("sha1").update(objectBytes(type, body)).digest("hex");

/** Writes a loose object of `type` that holds `body` into the bare repository at `directory`. */
function writeObject(directory: string, type: string, body: string | Uint8Array) {
  const id = objectId(type, body);
  mkdirSync(join(directory, "objects", id.slice(0, 2)), { recursive: true });
  writeFileSync(
    join(directory, "objects", id.slice(0, 2), id.slice(2)),
    deflateSync(objectBytes(type, body))
  );
  return id;
}

/** Writes the tree of `files` (path to text) and each blob and tree in it; returns its ID. */
function writeTree(directory: string, files: ReadonlyMap<string, string>): string {
  const folders = new Map<string, Map<string, string>>();
  const entries: { name: string; order: string; mode: string; id: string }[] = [];
  for (const [path, text] of files) {
    const [name = "", ...rest] = path.split("/");
    if (rest.length === 0)
      entries.push({ name, order: name, mode: "100644", id: writeObject(directory, "blob", text) });
    else folders.set(name, (folders.get(name) ?? new Map()).set(rest.join("/"), text));
  }
  for (const [name, inner] of folders)
    entries.push({ name, order: `${name}/`, mode: "40000", id: writeTree(directory, inner) });
  // Git orders a tree's entries by name, a folder's name with a slash after it.
  entries.sort((a, b) => (a.order < b.order ? -1 : a.order > b.order ? 1 : 0));
  const body = Buffer.concat(
    entries.map(({ name, mode, id }) =>
      Buffer.concat([Buffer.from(`${mode} ${name}\0`), Buffer.from(id, "hex")])
    )
  );
  return writeObject(directory, "tree", body);
}

/**
 * A bare repository written file by file, with no git process. It returns a writer of loose
 * commit objects whose parents need not exist, so a mirror can hold a commit whose history it
 * lacks. A commit has the empty tree, which git knows without an object, unless it names a tree.
 */
function looseRepository(directory: string) {
  mkdirSync(join(directory, "objects"), { recursive: true });
  mkdirSync(join(directory, "refs"), { recursive: true });
  writeFileSync(join(directory, "HEAD"), "ref: refs/heads/main\n");
  const { JJ_USER: name, JJ_EMAIL: email } = versionControlIdentity;
  return (
    parents: readonly string[],
    message: string,
    { tree = objectId("tree", ""), time = 1 }: { tree?: string; time?: number } = {}
  ) =>
    writeObject(
      directory,
      "commit",
      [
        `tree ${tree}`,
        ...parents.map((parent) => `parent ${parent}`),
        `author ${name} <${email}> ${time} +0000`,
        `committer ${name} <${email}> ${time} +0000`,
        "",
        `${message}\n`,
      ].join("\n")
    );
}

type Deploy = { repo: string; program: string; commit: string; deployedAt: number };
type Merge = {
  repo: string;
  number: number;
  commit: string;
  receivedAt: number;
  written?: number;
  visible?: number;
};
type Read = { sql: string; params: Params; merges?: number[] };

function storeOf(
  deploys: readonly Deploy[],
  merges: readonly Merge[],
  reads: Read[] = []
): StoreReader {
  return async function* read<T>(sql: string, params: Params, decode: (raw: unknown) => T) {
    const read: Read = { sql, params };
    reads.push(read);
    const lower = Number(params.lower ?? 0);
    const keyed = sql === mergeCommitsByNumberSql;
    const repositories = (params.repositories ??
      (keyed ? [params.repository] : [])) as readonly string[];
    const numbers = params.numbers as readonly number[] | undefined;
    const written = merges.filter(
      (row) =>
        repositories.includes(row.repo) &&
        (numbers === undefined || numbers.includes(row.number)) &&
        (row.written ?? row.receivedAt) >= lower &&
        (row.visible ?? row.written ?? row.receivedAt) <= Number(params.observedAt)
    );
    if (sql === mergeCommitsSql || keyed) read.merges = written.map(({ number }) => number);
    const rows =
      sql === currentDeploysSql
        ? deploys.map((row) => ({ ...row, deployedAt: String(row.deployedAt) }))
        : sql === mergeCommitsSql || keyed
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
    omittedDelivery?: Merge;
    at?: ReadCut;
    last?: number;
    reads?: Read[];
    /** The git the step runs; by default each mirror's walk is answered from its written history. */
    git?: Git;
  }
) {
  const step = deploysStep({
    store: storeOf(
      options.deploys,
      options.merges.filter((row) => row !== options.omittedDelivery),
      options.reads
    ),
    git: options.git ?? walkWrittenHistory,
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

test.each(["raw lag", "lost parts", "projection refusal", "other replica"] as const)(
  "a Pulls history preflight with %s keeps ordinary Pulls and Deploys refreshes",
  async (fault) => {
    const pull = { repo: widgets, number: 7 };
    const openedAt = at("01:00:00");
    const commit = "a".repeat(40);
    const headers = { "X-ClickHouse-Server-Display-Name": "deploys-fixture" };
    const historyRange = { from: cut.from, to: at("03:00:00"), observedAt: at("04:00:00") };
    let phase: "initial" | "history" | "next" = "initial";
    let checkingOwner = false;
    let faultReplies = 0;
    const upstream = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(request) {
        const sql = String((await request.formData()).get("query")).replaceAll("\r\n", "\n");
        let rows: readonly object[] = [];
        if (sql.includes("FROM system.replicas")) {
          const owner = sql.includes("'github_deliveries'");
          if (phase === "next" && owner) checkingOwner = true;
          rows = replicaStatusRows(
            sql,
            (name): Readonly<Record<string, string>> => {
              if (phase !== "next" || !owner || name !== "events.github_deliveries") return {};
              if (fault === "raw lag" && sql.includes("log_pointer")) {
                faultReplies++;
                return { log_pointer: "19" };
              }
              if (fault === "lost parts" && sql.includes("lost_part_count")) {
                faultReplies++;
                return { lost_part_count: "1" };
              }
              return {};
            },
            eventReplicaStatusSources.filter((name) => name !== "events.session_invalidations")
          );
        } else if (sql.includes("FROM events.activity_replica_status_v1")) {
          if (checkingOwner && (fault === "projection refusal" || fault === "other replica")) {
            faultReplies++;
            const missing = fault === "other replica";
            return new Response(missing ? "Code: 60. UNKNOWN_TABLE" : "Code: 497. ACCESS_DENIED", {
              status: missing ? 404 : 403,
              headers: {
                ...headers,
                ...(missing && { "X-ClickHouse-Server-Display-Name": "different-replica" }),
                "X-ClickHouse-Exception-Code": missing ? "60" : "497",
              },
            });
          }
          rows = [
            { ...readyReplicaProjection, github_ci: phase === "initial" ? "ready" : "unknown" },
          ];
        } else if (sql === pullsQueries.credits) {
          rows = [
            {
              ...pull,
              issueKey: phase === "next" ? "DEMO-2" : "DEMO-1",
              project: "DEMO",
              terminal: null,
              terminalAt: null,
            },
          ];
        } else if (sql === pullsQueries.newest) {
          rows = [{ ...pull, newest: openedAt }];
        } else if (sql === pullsQueries.listed.github) {
          rows = [
            {
              ...pull,
              kind: "pr",
              id: "pull-opened",
              action: "opened",
              label: "Fixture pull request",
              outcome: "open",
              revision: commit,
              reason: "",
              at: openedAt,
              mergedAt: null,
              receivedAt: openedAt,
            },
          ];
        } else if (sql === currentDeploysSql) {
          rows = [
            {
              repo: widgets,
              program: "fixture",
              commit,
              deployedAt: phase === "next" ? openedAt + 1 : openedAt,
            },
          ];
        } else if (sql === visibleRepositoriesSql) {
          rows = [{ repository: widgets }];
        }
        return storeAnswer(rows.map((row) => JSON.stringify(row)).join("\n"), { headers });
      },
    });
    const store = createReader({ ACTIVITY_TRANSCRIPT_STORE_URL: upstream.url.href });
    const root = rowDirectory("preflight");
    const model = registerSurfaces(
      [
        {
          migrations: [...pullsMigrations, ...deploysMigrations],
          refresh: () => [
            pullsStep(store),
            deploysStep({ store, git: walkWrittenHistory, root, repository: reader([], {}) }),
          ],
          routes: () => [],
        },
      ],
      store
    ).openWriter(join(root, "pulls-and-deploys.sqlite"));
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
      proveReplica: store.proveReplica,
    };
    const credits = model.db.query("SELECT issue_key FROM pulls_credit");
    const deploys = model.db.query("SELECT newest_deploy FROM overview_deploy_repo");
    const historyWarnings = model.db.query(
      "SELECT source FROM replica_coverage_notices WHERE surface = 'pulls' ORDER BY source"
    );
    const proof = model.db.query("SELECT replica_proof_generation_id AS stamp FROM generation");
    try {
      await model.refresh(sources, historyRange, signal);
      expect(credits.values()).toEqual([["DEMO-1"]]);
      expect(deploys.values()).toEqual([[openedAt]]);
      phase = "history";
      await model.fillHistory(Date.now() + 30_000, signal);
      const savedWarnings = historyWarnings.values();
      expect(savedWarnings).toContainEqual(["events.github_deliveries"]);
      expect(proof.get()).toEqual({ stamp: null });

      phase = "next";
      const after = await model.refresh(
        sources,
        { ...historyRange, observedAt: historyRange.observedAt + 1 },
        signal
      );
      expect(faultReplies).toBeGreaterThan(0);
      expect({
        pulls: surfacePreparation(model.db, "pulls")?.generation,
        deploys: surfacePreparation(model.db, deploysSurface)?.generation,
        credits: credits.values(),
        deployPayload: deploys.values(),
      }).toEqual({
        pulls: after.id,
        deploys: after.id,
        credits: [["DEMO-2"]],
        deployPayload: [[openedAt + 1]],
      });
      expect(historyWarnings.values()).toEqual(savedWarnings);
      expect(proof.get()).toEqual({ stamp: null });
    } finally {
      model.close();
      await upstream.stop(true);
    }
  }
);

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
  expect(production?.rows.get(`${widgets}#4`)).toEqual({
    deployed: null,
    affected: null,
    reason: expect.stringMatching(currentDeploymentsReason),
  });
  expect(production?.rows.get(`${widgets}#5`)).toEqual({
    deployed: null,
    affected: null,
    reason: expect.stringMatching(outsideProgramFolderReason),
  });
  expect(production?.counts).toEqual({ inProduction: 2, partly: 1, waiting: 0, notKnown: 2 });
  expect(production?.reasons).toHaveLength(2);
  expect(production?.reasons).toEqual(
    expect.arrayContaining([
      { reason: expect.stringMatching(outsideProgramFolderReason), merges: 1 },
      { reason: expect.stringMatching(currentDeploymentsReason), merges: 1 },
    ])
  );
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
    deployed: null,
    affected: null,
    reason: expect.stringMatching(currentDeploymentsReason),
  });
  expect(production?.rows.get(`${oneApp}#12`)).toEqual({
    deployed: 2,
    affected: 2,
    reason: null,
  });
  expect(production?.counts).toEqual({ inProduction: 1, partly: 0, waiting: 0, notKnown: 1 });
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
    reason: expect.stringMatching(/no deploy(?:ment)? records/i),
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
  expect(production?.rows.get(`${widgets}#9`)).toEqual({
    deployed: null,
    affected: null,
    reason: expect.stringMatching(/deployment evidence.*merge/i),
  });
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
  const { git, calls } = recorded(async () => ({ code: 0, stdout: "", stderr: "" }));
  await readAncestry(git, "/mirror", ["a".repeat(40)], ["b".repeat(40)], signal);
  const revList = calls.find((args) => args.includes("rev-list"));
  expect(revList).toBeDefined();
  expect(revList?.some((arg) => arg.startsWith("--since"))).toBe(false);
});

test("a git that exits with an error leaves every merge of the repository not known", async () => {
  const { mirrors, commits } = widgetsMirror;
  const failing: Git = async () => ({ code: 128, stdout: "", stderr: "fatal: not a repository" });
  expect(
    await readAncestry(
      failing,
      mirrorPath(mirrors, widgets),
      [commits.both ?? ""],
      [commits.alphaOnly ?? ""],
      signal
    )
  ).toBeNull();
  const db = model();
  await refresh(db, {
    mirrors,
    deploys: [
      { repo: widgets, program: "alpha", commit: commits.both ?? "", deployedAt: at("09:00:00") },
    ],
    merges: [merge(widgets, 1, commits.alphaOnly ?? "")],
    repository: reader(["alpha"], { [commits.alphaOnly ?? ""]: ["alpha/main.go"] }),
    git: failing,
  });
  expect(
    readProduction(db, [{ repository: widgets, number: 1 }])?.rows.get(`${widgets}#1`)
  ).toEqual({
    deployed: null,
    affected: null,
    reason: "git could not walk the repository's history in the mirror",
  });
  db.close();
});

test("one git process reads each running build's history and which merges the mirror holds", async () => {
  const { mirrors, commits } = widgetsMirror;
  const id = (name: string) => commits[name] ?? expect.unreachable();
  const directory = mirrorPath(mirrors, widgets);
  // A build or merge the mirror lacks, or holds as a blob, has no history and is not held; a ref
  // name is not a commit ID, and an option changes nothing the command walks. No input names
  // betaOnly, so only a walk through the history finds it in the second build.
  const builds = [id("alphaOnly"), id("both"), "e".repeat(40), objectId("blob", "start\n")];
  const merges = [
    id("alphaOnly"),
    id("newest"),
    "f".repeat(40),
    objectId("blob", "start\n"),
    "main",
    "--not",
    id("docsOnly"),
  ];
  const real = recorded(systemMirrorRead);
  const answer = await readAncestry(real.git, directory, builds, merges, signal);
  expect(real.calls).toHaveLength(1);
  expect(answer).toEqual({
    reach: new Map([
      [id("alphaOnly"), new Set([id("start"), id("alphaOnly")])],
      [id("both"), new Set([id("start"), id("alphaOnly"), id("betaOnly"), id("both")])],
    ]),
    held: new Set([id("alphaOnly"), id("newest"), id("docsOnly")]),
  });
  // The written history the other rows walk gives the real git's answer.
  expect(await readAncestry(walkWrittenHistory, directory, builds, merges, signal)).toEqual(answer);
});

test("a running build the mirror does not hold leaves every merge of its repository not known", async () => {
  const { mirrors, commits } = widgetsMirror;
  const db = model();
  await refresh(db, {
    mirrors,
    deploys: [
      { repo: widgets, program: "alpha", commit: commits.both ?? "", deployedAt: at("09:00:00") },
      { repo: widgets, program: "nested-beta", commit: "e".repeat(40), deployedAt: at("10:00:00") },
    ],
    merges: [merge(widgets, 1, commits.alphaOnly ?? "")],
    repository: reader(["alpha", "nested/beta"], { [commits.alphaOnly ?? ""]: ["alpha/main.go"] }),
  });
  expect(
    readProduction(db, [{ repository: widgets, number: 1 }])?.rows.get(`${widgets}#1`)
  ).toEqual({
    deployed: null,
    affected: null,
    reason: "the mirror does not hold the running build of a program",
  });
  db.close();
});

test("a walk that reaches a commit whose parent the mirror lacks leaves the repository not known", async () => {
  const directory = join(rowDirectory("damaged"), "damaged.git");
  const commit = looseRepository(directory);
  const root = commit([], "root");
  const build = commit([root], "build");
  // Only a merge's own history reaches the missing parent; the real git still fails the walk.
  const missing = "d".repeat(40);
  const broken = commit([missing], "a merge whose parent the mirror lacks");
  const answers: { code: number; stderr: string }[] = [];
  const real = recorded(async (args, rowSignal, input) => {
    const answer = await systemMirrorRead(args, rowSignal, input);
    answers.push(answer);
    return answer;
  });
  expect(await readAncestry(real.git, directory, [build], [root, broken], signal)).toBeNull();
  expect(real.calls).toHaveLength(1);
  // The walk failed on the missing parent, not on an unreadable repository.
  expect(answers[0]?.code).not.toBe(0);
  expect(answers[0]?.stderr).toContain(missing);
});

test("a running build contains a commit it reaches only through a merge's second parent", async () => {
  const directory = join(rowDirectory("second-parent"), "second-parent.git");
  const commit = looseRepository(directory);
  const root = commit([], "root");
  // The merge the step asks about lies behind the build's second parent, and only there, so a
  // walk that follows first parents alone does not reach it.
  const merge = commit([root], "side work");
  const side = commit([merge], "more side work");
  const main = commit([root], "main work");
  const build = commit([main, side], "merge side work into main");
  histories.set(
    directory,
    new Map([
      [root, []],
      [merge, [root]],
      [side, [merge]],
      [main, [root]],
      [build, [main, side]],
    ])
  );
  const real = recorded(systemMirrorRead);
  const answer = await readAncestry(real.git, directory, [build], [merge], signal);
  expect(real.calls).toHaveLength(1);
  expect(answer).toEqual({
    reach: new Map([[build, new Set([build, main, side, merge, root])]]),
    held: new Set([merge]),
  });
  // The written history the other rows walk follows second parents as the real git does.
  expect(await readAncestry(walkWrittenHistory, directory, [build], [merge], signal)).toEqual(
    answer
  );
});

test("the step reads the running builds and merges of a repository with one git command", async () => {
  const { mirrors, commits } = widgetsMirror;
  const walks = recorded(walkWrittenHistory);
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
    merges: [merge(widgets, 1, commits.alphaOnly ?? ""), merge(widgets, 2, commits.betaOnly ?? "")],
    repository: reader(["alpha", "nested/beta"], {
      [commits.alphaOnly ?? ""]: ["alpha/main.go"],
      [commits.betaOnly ?? ""]: ["nested/beta/main.go"],
    }),
    git: walks.git,
  });
  // Two running builds and two merges, one command: each command the step runs is one process.
  expect(walks.calls).toHaveLength(1);
  const production = readProduction(db, [
    { repository: widgets, number: 1 },
    { repository: widgets, number: 2 },
  ]);
  expect(production?.rows.get(`${widgets}#1`)).toEqual({ deployed: 1, affected: 1, reason: null });
  expect(production?.rows.get(`${widgets}#2`)).toEqual({ deployed: 1, affected: 1, reason: null });
  db.close();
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
  expect(none?.unknownReason).toMatch(currentDeploymentsReason);
  expect(none?.counts).toEqual({ inProduction: 0, partly: 0, waiting: 0, notKnown: 2 });
  // The recorded placement is still available when current production is unknown.
  const some = readProduction(db, [
    { repository: widgets, number: 1 },
    { repository: "example/no-deploys", number: 4 },
  ]);
  expect(some?.unknownReason).toMatch(currentDeploymentsReason);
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
  const { mirrors, commits } = widgetsMirror;
  const commit = commits.alphaOnly ?? expect.unreachable();
  const staleDirs = JSON.stringify([]);
  const path = join(rowDirectory("earlier-head"), "earlier-head.sqlite");
  const first = deploysMigrations[0] ?? expect.unreachable();
  // A read model of the head before the reader version: the first migration alone, recorded as
  // applied, with a changed-path row an older reader left behind.
  const earlier = new Database(path);
  earlier.run(first.sql);
  earlier.run("CREATE TABLE schema_migrations (id TEXT PRIMARY KEY) STRICT");
  earlier.run("INSERT INTO schema_migrations (id) VALUES (?)", [first.id]);
  earlier.run("INSERT INTO overview_deploy_change (repo, commit_sha, dirs) VALUES (?,?,?)", [
    widgets,
    commit,
    staleDirs,
  ]);
  earlier.close();
  const db = new Database(path);
  migrate(db, deploysMigrations);
  const cachedPath = db.query<{ dirs: string; reader: number }, [string, string]>(
    "SELECT dirs, reader FROM overview_deploy_change WHERE repo = ? AND commit_sha = ?"
  );
  const migratedPath = cachedPath.get(widgets, commit);
  expect(migratedPath?.dirs).toBe(staleDirs);
  expect(migratedPath?.reader).toBe(0);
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
    merges: [merge(widgets, 1, commit)],
    repository: reader(["alpha", "nested/beta"], { [commit]: ["alpha/main.go"] }, counts),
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
  expect(cachedPath.get(widgets, commit)).toEqual({
    dirs: JSON.stringify(["alpha"]),
    reader: 1,
  });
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
  // #2's commit is an ancestor of both recorded builds. Neither build contains #3.
  expect(production?.rows.get(`${oneApp}#2`)).toEqual({ deployed: 2, affected: 2, reason: null });
  expect(production?.rows.get(`${oneApp}#3`)).toEqual({
    deployed: null,
    affected: null,
    reason: expect.stringMatching(currentDeploymentsReason),
  });
  expect(production?.rows.get(`${widgets}#1`)?.affected).toBe(1);
  expect(production?.counts).toEqual({ inProduction: 2, partly: 0, waiting: 0, notKnown: 1 });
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

test("a selection with no recorded merge leaves current production unknown", async () => {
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
  const production = readProduction(db, []);
  expect(production?.counts).toEqual({ inProduction: 0, partly: 0, waiting: 0, notKnown: 0 });
  expect(production?.unknownReason).toMatch(/verify.*pull request credit/);
  expect(production?.rows.size).toBe(0);
  expect(production?.reasons).toEqual([]);

  const unplaced = readProduction(db, [{ repository: widgets, number: 2 }]);
  expect(unplaced?.counts).toEqual({ inProduction: 0, partly: 0, waiting: 0, notKnown: 1 });
  expect(unplaced?.rows.get(`${widgets}#2`)).toEqual({
    deployed: null,
    affected: null,
    reason: expect.stringMatching(/verify deployment evidence/),
  });

  const placed = readProduction(db, [{ repository: widgets, number: 1 }]);
  expect(placed?.counts).toEqual({ inProduction: 1, partly: 0, waiting: 0, notKnown: 0 });
  expect(placed?.rows.get(`${widgets}#1`)).toEqual({ deployed: 1, affected: 1, reason: null });
  expect(placed?.unknownReason).toMatch(currentDeploymentsReason);
  db.close();
});

const minute = 60_000;
const laterObserved = at("23:45:00");
const later: ReadCut = { ...cut, to: at("23:40:00"), observedAt: laterObserved };
const kept = cut.observedAt ?? cut.to;
const mergesRead = (reads: readonly Read[]) =>
  reads
    .filter((read) => read.sql === mergeCommitsSql)
    .map(({ params, merges }) => [params.repositories, merges])
    .sort();
const mergeLookups = (reads: readonly Read[]) =>
  reads
    .filter(({ sql }) => sql === mergeCommitsByNumberSql)
    .map(({ params, merges }) => [params.repository, params.numbers, merges]);

test("stock discovery starts recent and a cold cache looks up only missing credited merge keys", async () => {
  const { mirrors, commits } = widgetsMirror;
  const historical = Array.from({ length: 10 }, (_, index) =>
    merge(widgets, 100 + index, commits.alphaOnly ?? "")
  );
  const options = {
    mirrors,
    deploys: [
      { repo: widgets, program: "app", commit: commits.both ?? "", deployedAt: at("09:00:00") },
    ],
    merges: [merge(widgets, 1, commits.alphaOnly ?? ""), ...historical],
    uncredited: historical.map(({ number }) => number),
    repository: reader([], {}),
  };
  const db = model();
  const key = { repository: widgets, number: 1 };
  try {
    const cold: Read[] = [];
    await refresh(db, { ...options, reads: cold });
    expect(cold.filter(({ params }) => params.lower === 0)).toEqual([]);
    expect(mergeLookups(cold)).toEqual([[widgets, [1], [1]]]);
    expect(cold.flatMap(({ merges }) => merges ?? [])).toEqual([1]);
    expect(readProduction(db, [key])?.rows.get(`${widgets}#1`)).toEqual({
      deployed: 1,
      affected: 1,
      reason: null,
    });
    expect(db.query("SELECT observed FROM overview_deploy_read").get()).toBeNull();

    const warm: Read[] = [];
    await refresh(db, { ...options, at: later, last: kept, reads: warm });
    expect(warm.flatMap(({ merges }) => merges ?? [])).toEqual([]);
    expect(warm.filter(({ params }) => params.lower === 0 || params.numbers !== undefined)).toEqual(
      []
    );
    expect(readProduction(db, [key])?.rows.get(`${widgets}#1`)?.deployed).toBe(1);
    expect(db.query("SELECT observed FROM overview_deploy_read").get()).toBeNull();
  } finally {
    db.close();
  }
});

test("a known delivery gap retries only its repository and reads no unrelated history", async () => {
  const { mirrors, commits } = widgetsMirror;
  const prior = merge(widgets, 1, commits.alphaOnly ?? "");
  const missing = {
    ...merge(widgets, 2, commits.betaOnly ?? ""),
    receivedAt: at("23:24:00"),
    written: at("23:25:00"),
    visible: at("23:40:00"),
  };
  const unrelated = Array.from({ length: 10 }, (_, index) =>
    merge(oneApp, 100 + index, oneAppMirror.commits.alphaOnly ?? "")
  );
  const options = {
    mirrors,
    deploys: [
      { repo: widgets, program: "app", commit: commits.both ?? "", deployedAt: at("09:00:00") },
      {
        repo: oneApp,
        program: "app",
        commit: oneAppMirror.commits.both ?? "",
        deployedAt: at("09:00:00"),
      },
    ],
    merges: [prior, missing, ...unrelated],
    repository: reader([], {}),
  };
  const db = model();
  try {
    await refresh(db, { ...options, uncredited: [2] });
    // A model left by an older writer can already contain a saved bound.
    db.run("DELETE FROM overview_deploy_read");
    db.run("INSERT INTO overview_deploy_read VALUES (?, ?)", [
      kept,
      JSON.stringify([oneApp, widgets]),
    ]);
    const next = { ...options, at: later, last: kept };
    await refresh(db, { ...next, omittedDelivery: missing });
    const key = { repository: widgets, number: 2 };
    expect(readProduction(db, [key])?.rows.get(`${widgets}#2`)?.reason).toMatch(/merge delivery/i);
    expect(db.query("SELECT observed FROM overview_deploy_read").get()).toEqual({ observed: kept });
    const retry: Read[] = [];
    await refresh(db, { ...next, last: laterObserved, reads: retry });
    expect(
      retry
        .filter(({ sql, params }) => sql === mergeCommitsSql && params.lower === 0)
        .map(({ params, merges }) => [params.repositories, merges])
    ).toEqual([[[widgets], [1, 2]]]);
    expect(
      retry
        .filter(({ sql, params }) => sql === mergeCommitsSql && params.lower !== 0)
        .map(({ params, merges }) => [params.repositories, params.lower, merges])
    ).toEqual([[[oneApp], at("23:30:00"), []]]);
    expect(retry.flatMap(({ merges }) => merges ?? []).filter((number) => number >= 100)).toEqual(
      []
    );
    expect(readProduction(db, [key])?.rows.get(`${widgets}#2`)?.deployed).toBe(1);
    expect(db.query("SELECT observed FROM overview_deploy_read").get()).toEqual({ observed: kept });
  } finally {
    db.close();
  }
});

const afterKept = (minutes: number) => {
  const observedAt = kept + minutes * minute;
  return { ...cut, to: observedAt - minute, observedAt };
};

async function warmDeliveryCache(db: Database) {
  const { mirrors, commits } = widgetsMirror;
  const otherCommit = oneAppMirror.commits.alphaOnly ?? "";
  const missing = {
    ...merge(widgets, 2, commits.betaOnly ?? ""),
    receivedAt: at("23:24:00"),
    written: at("23:25:00"),
    visible: kept + 60 * minute,
  };
  const history = Array.from({ length: 10 }, (_, index) => ({
    ...merge(oneApp, 100 + index, otherCommit),
    receivedAt: at("23:48:00"),
    written: at("23:49:00"),
  }));
  const options = {
    mirrors,
    deploys: [
      { repo: widgets, program: "app", commit: commits.both ?? "", deployedAt: at("09:00:00") },
      {
        repo: oneApp,
        program: "app",
        commit: oneAppMirror.commits.both ?? "",
        deployedAt: at("09:00:00"),
      },
    ],
    merges: [
      merge(widgets, 1, commits.alphaOnly ?? ""),
      missing,
      merge(oneApp, 99, otherCommit),
      ...history,
    ],
    repository: reader([], {}),
    uncredited: history.map(({ number }) => number),
  };
  await refresh(db, { ...options, uncredited: [2, ...options.uncredited] });
  db.run("DELETE FROM overview_deploy_read");
  db.run("INSERT INTO overview_deploy_read VALUES (?, ?)", [
    kept,
    JSON.stringify([oneApp, widgets]),
  ]);
  const reads: Read[] = [];
  await refresh(db, {
    ...options,
    at: afterKept(40),
    last: kept,
    uncredited: [2, ...options.uncredited],
    reads,
  });
  expect(reads.flatMap(({ merges }) => merges ?? [])).toEqual([
    100, 101, 102, 103, 104, 105, 106, 107, 108, 109,
  ]);
  return { options, missing, otherCommit };
}

test("an aged checkpoint cannot replay unrelated deliveries on three consecutive gap retries", async () => {
  const db = model();
  try {
    const { options, missing } = await warmDeliveryCache(db);
    let previous = afterKept(65);
    await refresh(db, {
      ...options,
      at: previous,
      last: kept + 40 * minute,
      omittedDelivery: missing,
    });
    const unrelatedReads: number[][] = [];
    for (const minutes of [80, 95, 110]) {
      const next = afterKept(minutes);
      const reads: Read[] = [];
      await refresh(db, {
        ...options,
        at: next,
        last: previous.observedAt,
        omittedDelivery: missing,
        reads,
      });
      previous = next;
      expect(mergesRead(reads.filter(({ params }) => params.lower === 0))).toEqual([
        [[widgets], [1]],
      ]);
      unrelatedReads.push(
        reads.flatMap(({ merges }) => merges ?? []).filter((number) => number >= 99)
      );
    }
    expect(unrelatedReads).toEqual([[], [], []]);
    const recovery: Read[] = [];
    await refresh(db, {
      ...options,
      at: afterKept(125),
      last: previous.observedAt,
      reads: recovery,
    });
    expect(mergesRead(recovery.filter(({ params }) => params.lower === 0))).toEqual([
      [[widgets], [1, 2]],
    ]);
    expect(recovery.flatMap(({ merges }) => merges ?? []).filter((number) => number >= 99)).toEqual(
      []
    );
    expect(
      readProduction(db, [{ repository: widgets, number: 2 }])?.rows.get(`${widgets}#2`)
    ).toMatchObject({ deployed: 1, affected: 1 });
    expect(db.query("SELECT observed FROM overview_deploy_read").get()).toEqual({ observed: kept });
  } finally {
    db.close();
  }
});

test("a retry does not replay a repository recovered by an older writer", async () => {
  const db = model();
  try {
    const { mirrors, commits } = widgetsMirror;
    const first = merge(widgets, 1, commits.alphaOnly ?? "");
    const recovered = merge(widgets, 2, commits.betaOnly ?? "");
    const history = Array.from({ length: 10 }, (_, index) =>
      merge(widgets, 100 + index, first.commit)
    );
    const options = {
      mirrors,
      deploys: [
        { repo: widgets, program: "app", commit: commits.both ?? "", deployedAt: at("09:00:00") },
      ],
      merges: [first, recovered, ...history],
      uncredited: history.map(({ number }) => number),
      repository: reader([], {}),
    };
    await refresh(db, { ...options, omittedDelivery: recovered });
    const selection = [{ repository: widgets, number: recovered.number }];
    expect(readProduction(db, selection)?.rows.get(`${widgets}#2`)?.reason).toMatch(
      /merge delivery/i
    );

    // The prototype replaces the publication and updates its cache and checkpoint, leaving
    // the newer writer's discovery and retry state alone.
    db.transaction(() => {
      const insert = db.query("INSERT INTO overview_deploy_merged VALUES (?, ?, ?, ?)");
      for (const row of options.merges.slice(1))
        insert.run(row.repo, row.number, row.commit, row.receivedAt);
      db.run("INSERT INTO overview_deploy_merge VALUES (?, ?, ?, ?, 1, 1, NULL)", [
        recovered.repo,
        recovered.number,
        recovered.commit,
        recovered.receivedAt,
      ]);
      for (const [generation, cut] of [
        ["prototype-recovery", afterKept(20)],
        ["prototype-next", afterKept(40)],
      ] as const) {
        db.run("UPDATE overview_deploy_publication SET generation = ?, observed = ?", [
          generation,
          cut.observedAt,
        ]);
        db.run("DELETE FROM overview_deploy_read");
        db.run("INSERT INTO overview_deploy_read VALUES (?, ?)", [
          cut.observedAt,
          JSON.stringify([widgets]),
        ]);
      }
    }).immediate();
    expect(readProduction(db, selection)?.rows.get(`${widgets}#2`)?.deployed).toBe(1);

    const reads: Read[] = [];
    const resumed = afterKept(60);
    await refresh(db, { ...options, at: resumed, last: afterKept(40).observedAt, reads });
    expect(mergesRead(reads)).toEqual([[[widgets], []]]);
    expect(reads.find(({ sql }) => sql === mergeCommitsSql)?.params.lower).toBe(
      afterKept(45).observedAt
    );
    expect(mergeLookups(reads)).toEqual([]);
    expect(readProduction(db, selection)?.rows.get(`${widgets}#2`)).toEqual({
      deployed: 1,
      affected: 1,
      reason: null,
    });
  } finally {
    db.close();
  }
});

test("a repository returning during another repository's retry starts with recent discovery and exact keys", async () => {
  const db = model();
  try {
    const { options, missing } = await warmDeliveryCache(db);
    const withoutOther = options.deploys.filter(({ repo }) => repo !== oneApp);
    const scopedOptions = { ...options, deploys: withoutOther };
    await refresh(db, {
      ...scopedOptions,
      at: afterKept(55),
      last: kept + 40 * minute,
      uncredited: [2, ...options.uncredited],
    });
    expect(
      db.query("SELECT number FROM overview_deploy_merged WHERE repo = ?").all(oneApp)
    ).toEqual([]);
    await refresh(db, {
      ...scopedOptions,
      at: afterKept(65),
      last: kept + 55 * minute,
      omittedDelivery: missing,
    });
    const reads: Read[] = [];
    await refresh(db, {
      ...options,
      at: afterKept(80),
      last: kept + 65 * minute,
      uncredited: [99, ...options.uncredited.filter((number) => number !== 100)],
      reads,
    });
    expect(mergesRead(reads.filter(({ params }) => params.lower === 0))).toEqual([
      [[widgets], [1, 2]],
    ]);
    expect(reads.flatMap(({ merges }) => merges ?? []).filter((number) => number >= 99)).toEqual([
      100,
    ]);
    expect(mergeLookups(reads)).toEqual([[oneApp, [100], [100]]]);
    expect(
      reads
        .filter(({ sql, params }) => sql === mergeCommitsSql && params.lower !== 0)
        .map(({ params }) => [params.repositories, params.lower])
    ).toEqual([[[oneApp], kept + 65 * minute]]);
    expect(
      readProduction(db, [{ repository: oneApp, number: 100 }])?.rows.get(`${oneApp}#100`)
    ).toMatchObject({ deployed: 1, affected: 1 });
  } finally {
    db.close();
  }
});

test("ordinary discovery continues for an unaffected repository during a persistent gap", async () => {
  const db = model();
  try {
    const { options, missing, otherCommit } = await warmDeliveryCache(db);
    for (const [previous, next] of [
      [40, 65],
      [65, 80],
    ] as const)
      await refresh(db, {
        ...options,
        at: afterKept(next),
        last: kept + previous * minute,
        omittedDelivery: missing,
      });
    const arriving = {
      ...merge(oneApp, 110, otherCommit),
      receivedAt: kept + 81 * minute,
      written: kept + 82 * minute,
    };
    const reads: Read[] = [];
    await refresh(db, {
      ...options,
      at: afterKept(95),
      last: kept + 80 * minute,
      omittedDelivery: missing,
      merges: [...options.merges, arriving],
      reads,
    });
    expect(reads.flatMap(({ merges }) => merges ?? []).filter((number) => number >= 99)).toEqual([
      110,
    ]);
    expect(mergeLookups(reads)).toEqual([]);
    const production = readProduction(db, [
      { repository: widgets, number: 2 },
      { repository: oneApp, number: 110 },
    ]);
    expect(production?.rows.get(`${widgets}#2`)?.reason).toMatch(/merge delivery/i);
    expect(production?.rows.get(`${oneApp}#110`)).toEqual({
      deployed: 1,
      affected: 1,
      reason: null,
    });
  } finally {
    db.close();
  }
});

test("an omitted delivery for a known merge leaves its production unknown and keeps the merge frontier", async () => {
  const { mirrors, commits } = widgetsMirror;
  const deploys = [
    { repo: widgets, program: "app", commit: commits.both ?? "", deployedAt: at("09:00:00") },
  ];
  const earlier = merge(widgets, 1, commits.alphaOnly ?? "");
  const newMerge = {
    ...merge(widgets, 2, commits.betaOnly ?? ""),
    receivedAt: at("23:24:00"),
    written: at("23:25:00"),
    visible: at("23:40:00"),
  };
  const keptLower = kept - 15 * minute;
  const advancedLower = laterObserved - 15 * minute;
  expect(newMerge.written).toBeGreaterThanOrEqual(keptLower);
  expect(newMerge.written).toBeLessThan(advancedLower);

  const options = { mirrors, deploys, merges: [earlier, newMerge], repository: reader([], {}) };
  const key = { repository: widgets, number: 2 };

  const placement = { deployed: 1, affected: 1, reason: null };
  const deliveryReads = (reads: readonly Read[]) =>
    reads
      .filter(({ sql }) => sql === mergeCommitsSql)
      .map(({ params, merges }) => ({ params, merges }));
  const incremental = { repositories: [widgets], lower: keptLower, observedAt: laterObserved };
  const frontier = (db: Database) => db.query("SELECT observed FROM overview_deploy_read").get();
  const healthy = model();
  const omitted = model();
  try {
    for (const db of [healthy, omitted]) {
      await refresh(db, { ...options, uncredited: [2] });
      db.run("INSERT INTO overview_deploy_read VALUES (?, ?)", [kept, JSON.stringify([widgets])]);
    }
    const next = { ...options, at: later, last: kept };

    const healthyReads: Read[] = [];
    await refresh(healthy, { ...next, reads: healthyReads });
    expect(deliveryReads(healthyReads)).toEqual([{ params: incremental, merges: [2] }]);
    expect(readProduction(healthy, [key])?.rows.get(`${widgets}#2`)).toEqual(placement);
    expect(frontier(healthy)).toEqual({ observed: kept });

    const omissionReads: Read[] = [];
    await refresh(omitted, { ...next, omittedDelivery: newMerge, reads: omissionReads });
    expect(deliveryReads(omissionReads)).toEqual([{ params: incremental, merges: [] }]);
    expect(mergeLookups(omissionReads)).toEqual([[widgets, [2], []]]);
    const missing = readProduction(omitted, [key]);
    expect(missing?.rows.get(`${widgets}#2`)).toEqual({
      deployed: null,
      affected: null,
      reason: expect.stringMatching(/merge delivery/i),
    });
    expect(missing?.unknownReason).toMatch(/merge delivery/i);
    expect(frontier(omitted)).toEqual({ observed: kept });
    const earlierKey = { repository: widgets, number: 1 };
    expect(readProduction(omitted, [earlierKey])?.rows.get(`${widgets}#1`)).toEqual(placement);

    const retryReads: Read[] = [];
    await refresh(omitted, {
      ...next,
      last: laterObserved,
      omittedDelivery: earlier,
      reads: retryReads,
    });
    expect(deliveryReads(retryReads)).toEqual([
      { params: { ...incremental, lower: 0 }, merges: [2] },
    ]);
    expect(readProduction(omitted, [key])?.rows.get(`${widgets}#2`)).toEqual(placement);
    expect(readProduction(omitted, [earlierKey])?.rows.get(`${widgets}#1`)).toEqual(placement);
    expect(frontier(omitted)).toEqual({ observed: kept });

    const resumedReads: Read[] = [];
    await refresh(omitted, { ...next, last: laterObserved, reads: resumedReads });
    expect(deliveryReads(resumedReads)).toEqual([
      { params: { ...incremental, lower: advancedLower }, merges: [] },
    ]);
    expect(mergeLookups(resumedReads)).toEqual([]);
    expect(readProduction(omitted, [key])?.rows.get(`${widgets}#2`)).toEqual(placement);
    expect(readProduction(omitted, [earlierKey])?.rows.get(`${widgets}#1`)).toEqual(placement);
  } finally {
    healthy.close();
    omitted.close();
  }
});

test("an omitted newer deployment leaves current production unknown even when an older build is read", async () => {
  const { mirrors, commits } = widgetsMirror;
  const older = {
    repo: widgets,
    program: "app",
    commit: commits.start ?? "",
    deployedAt: at("09:00:00"),
  };
  const newer = { ...older, commit: commits.both ?? "", deployedAt: at("23:35:00") };
  const authoritativeDeploys = [older, newer];
  const options = {
    mirrors,
    merges: [merge(widgets, 1, commits.alphaOnly ?? "")],
    repository: reader([], {}),
  };
  const key = { repository: widgets, number: 1 };

  async function readLatest(deployHistory: readonly Deploy[]) {
    const db = model();
    try {
      await refresh(db, { ...options, deploys: [older] });
      db.run("DELETE FROM overview_deploy_read");
      db.run("INSERT INTO overview_deploy_read VALUES (?, ?)", [kept, JSON.stringify([widgets])]);
      const latest = deployHistory.at(-1) ?? expect.unreachable();
      await refresh(db, { ...options, deploys: [latest], at: later, last: kept });
      expect(db.query("SELECT observed FROM overview_deploy_read").get()).toEqual({
        observed: kept,
      });
      return readProduction(db, [key]);
    } finally {
      db.close();
    }
  }

  const full = await readLatest(authoritativeDeploys);
  const omitted = await readLatest(authoritativeDeploys.filter((deploy) => deploy !== newer));
  const quiet = await readLatest([older]);

  expect(full?.newestDeployAt).toBe(at("23:35:00"));
  expect(full?.rows.get(`${widgets}#1`)).toEqual({ deployed: 1, affected: 1, reason: null });
  expect(omitted).toEqual(quiet);
  expect(omitted).toMatchObject({
    newestDeployAt: at("09:00:00"),
    unknownReason: expect.stringMatching(currentDeploymentsReason),
  });
  expect(omitted?.rows.get(`${widgets}#1`)).toMatchObject({
    deployed: null,
    affected: null,
    reason: expect.stringMatching(currentDeploymentsReason),
  });
  expect(full?.unknownReason).toMatch(currentDeploymentsReason);
});

test("a newly returned deployment recovers its credited delivery outside recent discovery", async () => {
  const { mirrors, commits } = widgetsMirror;
  const earlier = {
    repo: widgets,
    program: "app",
    commit: commits.both ?? "",
    deployedAt: at("09:00:00"),
  };
  const missedDeploy = {
    repo: oneApp,
    program: "app",
    commit: oneAppMirror.commits.both ?? "",
    deployedAt: at("23:35:00"),
  };
  const delivery = {
    ...merge(oneApp, 2, oneAppMirror.commits.alphaOnly ?? ""),
    receivedAt: at("23:24:00"),
    written: at("23:25:00"),
    visible: at("23:40:00"),
  };
  const options = {
    mirrors,
    merges: [merge(widgets, 1, commits.alphaOnly ?? ""), delivery],
    repository: reader([], {}),
  };
  const db = model();
  const requested = [{ repository: oneApp, number: 2 }];
  try {
    await refresh(db, { ...options, deploys: [earlier], uncredited: [2] });
    db.run("DELETE FROM overview_deploy_read");
    db.run("INSERT INTO overview_deploy_read VALUES (?, ?)", [kept, JSON.stringify([widgets])]);
    const fault: Read[] = [];
    await refresh(db, { ...options, deploys: [earlier], at: later, last: kept, reads: fault });
    expect(mergesRead(fault)).toEqual([[[widgets], []]]);
    expect(mergeLookups(fault)).toEqual([]);
    expect(readProduction(db, requested)?.rows.get(`${oneApp}#2`)).toMatchObject({
      affected: null,
      deployed: null,
      reason: expect.stringMatching(/no deploy records/i),
    });
    expect(db.query("SELECT observed FROM overview_deploy_read").get()).toEqual({ observed: kept });

    const retry: Read[] = [];
    await refresh(db, {
      ...options,
      deploys: [earlier, missedDeploy],
      at: later,
      last: laterObserved,
      reads: retry,
    });
    expect(mergesRead(retry)).toEqual([[[oneApp, widgets], []]]);
    expect(mergeLookups(retry)).toEqual([[oneApp, [2], [2]]]);
    expect(readProduction(db, requested)?.rows.get(`${oneApp}#2`)).toEqual({
      affected: 1,
      deployed: 1,
      reason: null,
    });
    expect(readProduction(db, requested)?.unknownReason).toMatch(currentDeploymentsReason);
    expect(db.query("SELECT observed FROM overview_deploy_read").get()).toEqual({ observed: kept });
  } finally {
    db.close();
  }
});

test("a refresh after a kept one reads the running builds whole and only the merges written since it, and keeps the rest", async () => {
  const { mirrors, commits } = widgetsMirror;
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
  await refresh(db, { mirrors, deploys, merges, repository, uncredited: [4] });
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
  expect(readProduction(db, keys)?.rows.get(`${widgets}#3`)).toEqual({
    deployed: 2,
    affected: 2,
    reason: null,
  });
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

test("a merge newly credited after recent discovery is looked up by number", async () => {
  const { mirrors, commits } = widgetsMirror;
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
  await refresh(db, { mirrors, deploys, merges, repository, uncredited: [5, 9] });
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
  expect(mergeLookups(reads)).toEqual([[widgets, [9], [9]]]);
  expect(
    readProduction(db, [{ repository: widgets, number: 9 }])?.rows.get(`${widgets}#9`)
  ).toEqual({ deployed: 1, affected: 1, reason: null });
  expect(
    readProduction(db, [{ repository: widgets, number: 5 }])?.rows.get(`${widgets}#5`)
  ).toEqual({ deployed: 2, affected: 2, reason: null });
  db.close();
});

test("an empty cache and a newly followed repository look up only their credited historical deliveries", async () => {
  const byFolder = widgetsMirror;
  const whole = oneAppMirror;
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
  const first: Read[] = [];
  await refresh(db, {
    mirrors: byFolder.mirrors,
    deploys: widgetsBuilds,
    merges,
    repository,
    uncredited: [6],
    last: kept - 15 * minute,
    reads: first,
  });
  expect(
    first
      .filter(({ sql }) => sql === mergeCommitsSql)
      .map(({ params }) => [params.repositories, params.lower])
  ).toEqual([[[widgets], at("23:15:00")]]);
  expect(mergeLookups(first)).toEqual([[widgets, [1], [1]]]);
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
    [[oneApp], []],
    [[widgets], [6]],
  ]);
  expect(
    reads
      .filter(({ sql }) => sql === mergeCommitsSql)
      .map(({ params }) => [params.repositories, params.lower])
      .sort()
  ).toEqual([
    [[oneApp], at("23:30:00")],
    [[widgets], at("23:15:00")],
  ]);
  expect(mergeLookups(reads)).toEqual([[oneApp, [11], [11]]]);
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
