import type { Database } from "bun:sqlite";
import { existsSync } from "node:fs";
import { join } from "node:path";
import { z } from "zod";
import type { Migration, RefreshStep } from "../../model";
import {
  type Params,
  partsWithinFieldLimit,
  type StoreReader,
  visibleSince,
} from "../../sources/store";
import { visibleRepositories } from "../../sources/visibility";
import { type Git, mirrorPath } from "../change-effect/mirror";
import { pullCreditCoverageReason } from "../pulls/contract";

/**
 * The surface name of the production step. It is its own surface, so a refresh that cannot read
 * the deploys, the mirror or the changed paths leaves the check-in's own tables as they are.
 */
export const deploysSurface = "overview-deploys";

export const deploysMigrations: readonly Migration[] = [
  {
    id: "overview.deploys.001",
    sql: `
      CREATE TABLE overview_deploy_repo (
        repo TEXT PRIMARY KEY, programs INTEGER NOT NULL, newest_deploy INTEGER NOT NULL,
        folders INTEGER NOT NULL, reason TEXT
      ) STRICT;
      CREATE TABLE overview_deploy_program (
        repo TEXT NOT NULL, program TEXT NOT NULL, commit_sha TEXT NOT NULL,
        deployed_at INTEGER NOT NULL, folder TEXT, PRIMARY KEY (repo, program)
      ) STRICT;
      CREATE TABLE overview_deploy_merge (
        repo TEXT NOT NULL, number INTEGER NOT NULL, commit_sha TEXT NOT NULL,
        merged_at INTEGER NOT NULL, affected INTEGER, deployed INTEGER, reason TEXT,
        PRIMARY KEY (repo, number)
      ) STRICT;
      CREATE TABLE overview_deploy_change (
        repo TEXT NOT NULL, commit_sha TEXT NOT NULL, dirs TEXT NOT NULL,
        PRIMARY KEY (repo, commit_sha)
      ) STRICT;
      CREATE TABLE overview_deploy_folder (
        repo TEXT NOT NULL, commit_sha TEXT NOT NULL, folders TEXT NOT NULL,
        PRIMARY KEY (repo, commit_sha)
      ) STRICT;
      CREATE TABLE overview_deploy_publication (
        generation TEXT PRIMARY KEY NOT NULL, observed INTEGER NOT NULL, covers_from INTEGER NOT NULL
      ) STRICT;
    `,
  },
  // A model built by the first schema holds the changed paths of commits without the version of
  // the reader that read them, and one of those readers could store a short answer. The column
  // arrives with 0, which no reader version is, so every row an older reader left is read again.
  // A model an earlier build of this change migrated has the column inside 001 already.
  {
    id: "overview.deploys.002",
    sql: "ALTER TABLE overview_deploy_change ADD COLUMN reader INTEGER NOT NULL DEFAULT 0;",
    presentWhen: "SELECT 1 FROM pragma_table_info('overview_deploy_change') WHERE name = 'reader'",
  },
  {
    id: "overview.deploys.003",
    sql: `
      CREATE TABLE overview_deploy_merged (
        repo TEXT NOT NULL, number INTEGER NOT NULL, commit_sha TEXT NOT NULL,
        received_at INTEGER NOT NULL, PRIMARY KEY (repo, number)
      ) STRICT;
      CREATE TABLE overview_deploy_read (
        observed INTEGER NOT NULL, repositories TEXT NOT NULL
      ) STRICT;
    `,
  },
  {
    id: "overview.deploys.004",
    sql: "CREATE TABLE overview_deploy_retry (repo TEXT PRIMARY KEY) STRICT;",
  },
  {
    id: "overview.deploys.005",
    sql: `CREATE TABLE overview_deploy_discovery (
      repo TEXT PRIMARY KEY, observed INTEGER NOT NULL, generation TEXT NOT NULL
    ) STRICT;`,
  },
  {
    id: "overview.deploys.006",
    sql: `ALTER TABLE overview_deploy_discovery
      ADD COLUMN retry INTEGER NOT NULL DEFAULT 0 CHECK (retry IN (0, 1));`,
  },
];

/**
 * The version of the reader whose answers the permanent caches hold. A reader that could store a
 * short answer — the one before it followed GitHub's `Link` header to the last page of a merge's
 * files — leaves rows a later refresh must not trust, so raising this drops them and reads again.
 */
export const pathReaderVersion = 1;

/** Why one merge cannot be placed in the running builds. The reader shows these words. */
export const notKnownReasons = {
  noDeploys: "no deploy records were read for the repository",
  noMirror: "the mirror holds no copy of the repository",
  mirrorLacksMerge: "the mirror does not hold the merge commit",
  mirrorLacksBuild: "the mirror does not hold the running build of a program",
  historyUnread: "git could not walk the repository's history in the mirror",
  noFolder: "a program of the repository is in no folder of it",
  foldersUnread: "the program folders could not be read at the deploy commit",
  outside: "a changed path lies outside every program folder",
  pathsUnread: "the changed paths of the merge are not read yet",
  mergeDelivery: "the merge delivery for this credited pull request was not available",
  mergeUnverified: "the store could not verify deployment evidence for this merge",
  currentDeploys: "the store could not verify the current deployments",
} as const;

const observedParam = "fromUnixTimestamp64Milli({observedAt:Int64}, 'UTC')";

/**
 * The running build of each program. `project_deploys_public` repeats one deploy once per Dispatch
 * project, so rows are never counted: each program keeps the commit of its newest current deploy.
 * The view's `written_at` is Dispatch's append time, which the view computes after it groups every
 * deploy, so a bound on it reads as much as this read does; the step reads it whole each refresh.
 */
export const currentDeploysSql = `/* overview: current deploys */
SELECT repo, program, argMax(commit_sha, (deployed_at, deploy_id)) AS commit,
  toUnixTimestamp64Milli(max(deployed_at)) AS deployedAt
FROM events.project_deploys_public
WHERE current = 1 AND commit_sha != '' AND written_at < ${observedParam}
GROUP BY repo, program`;

const mergeDeliveryRows = `SELECT lower(repository) AS repo, number,
  argMax(JSONExtractString(payload, 'merge_commit_sha'), received_at) AS commit,
  toUnixTimestamp64Milli(max(received_at)) AS receivedAt
FROM events.github_deliveries_public
WHERE kind = 'pr' AND action = 'closed' AND JSONExtractString(payload, 'merged') = 'true'`;

const observedMergeDelivery = `AND JSONExtractString(payload, 'merge_commit_sha') != ''
  AND received_at < ${observedParam}`;

/**
 * The merge commit of each merged pull request of `repositories` that a delivery the store wrote
 * from `lower` until the observation closed. The Pull requests surface keeps the head commit, not
 * the merge commit, so it comes from the delivery that closed the pull request.
 */
export const mergeCommitsSql = `/* overview: merge commits */
${mergeDeliveryRows}
  AND lower(repository) IN {repositories:Array(String)}
  ${observedMergeDelivery}
  AND written_at >= fromUnixTimestamp64Milli({lower:Int64}, 'UTC') AND written_at < ${observedParam}
GROUP BY repo, number`;

export const mergeCommitsByNumberSql = `/* overview: merge commits by number */
${mergeDeliveryRows}
  AND lower(repository) = {repository:String} AND number IN {numbers:Array(UInt64)}
  ${observedMergeDelivery}
  AND written_at < ${observedParam}
GROUP BY repo, number`;

/** The credited merged pull requests the Pull requests surface prepared, which the Done lists show. */
export const creditedMergesSql =
  "SELECT DISTINCT repo, number FROM pulls_credit WHERE terminal = 'merged'";

const deployRow = z.object({
  repo: z.string().min(1),
  program: z.string().min(1),
  commit: z.string().regex(/^[0-9a-f]{40}$/),
  deployedAt: z.coerce.number().int(),
});
const mergeRow = z.object({
  repo: z.string().min(1),
  number: z.coerce.number().int().positive(),
  commit: z.string().regex(/^[0-9a-f]{40}$/),
  receivedAt: z.coerce.number().int(),
});
export type CurrentDeploy = z.infer<typeof deployRow>;
export type MergeCommit = z.infer<typeof mergeRow>;

/**
 * What the rule needs from the repository itself, which a treeless mirror cannot answer: a
 * merge's changed paths, and the folders that hold a Pulumi program at a deploy's commit.
 * Each call may throw; the step records the failure as a reason and keeps its last answer.
 */
export interface RepositoryReader {
  /** Every directory that holds a `Pulumi.yaml` at `commit`, deepest path first or any order. */
  programFolders(
    repository: string,
    commit: string,
    signal: AbortSignal
  ): Promise<readonly string[]>;
  /** The paths a merge commit changed against its first parent, or null when they are truncated. */
  changedPaths(
    repository: string,
    commit: string,
    signal: AbortSignal
  ): Promise<readonly string[] | null>;
}

/** The directory of each changed path; a path at the root of the repository has `""`. */
export function changedDirectories(paths: readonly string[]): string[] {
  const dirs = new Set<string>();
  for (const path of paths) {
    const cut = path.lastIndexOf("/");
    dirs.add(cut < 0 ? "" : path.slice(0, cut));
  }
  return [...dirs].sort();
}

/** Whether a changed directory is inside the program folder `folder`. */
export function inFolder(dir: string, folder: string) {
  return dir === folder || dir.startsWith(`${folder}/`);
}

/**
 * The deployment record uses the folder path with `/` replaced by `-`. For example, `tools/lantern`
 * maps to `tools-lantern`. A folder maps to a program only if the store has that program.
 */
export function folderProgram(folder: string) {
  return folder.replaceAll("/", "-");
}

type ProgramRow = CurrentDeploy & { folder: string | null };
type RepoState = {
  repo: string;
  programs: ProgramRow[];
  newestDeploy: number;
  /** Whether the repository's programs are its folders; false when one deploy covers it whole. */
  folders: boolean;
  reason: string | null;
};
type MergeState = {
  repo: string;
  number: number;
  commit: string;
  mergedAt: number;
  affected: number | null;
  deployed: number | null;
  reason: string | null;
};

async function collect<T>(rows: AsyncIterable<T>) {
  const all: T[] = [];
  for await (const row of rows) all.push(row);
  return all;
}

const commitId = /^[0-9a-f]{40}$/;

/** What the mirror of one repository says about its running builds and the merges to place. */
export type Ancestry = {
  /** The commits each running build contains, itself included; a build the mirror holds no
   * commit for has no entry. */
  reach: Map<string, Set<string>>;
  /** The merges the mirror holds as commits. */
  held: Set<string>;
};

/** The commits `build` contains in the walked history `parents`, itself included. */
function history(parents: ReadonlyMap<string, readonly string[]>, build: string) {
  const reached = new Set([build]);
  const next = [build];
  for (let commit = next.pop(); commit !== undefined; commit = next.pop())
    for (const parent of parents.get(commit) ?? [])
      if (!reached.has(parent)) {
        reached.add(parent);
        next.push(parent);
      }
  return reached;
}

/**
 * Which commits each running build contains, and which merges the mirror holds, or null when git
 * cannot walk the history. One `git rev-list --parents` walks the builds and the merges together,
 * so a refresh starts one process for each repository, not one for each build and one more for
 * the merges. Each build's history is the ancestry `git merge-base --is-ancestor` tests, with no
 * date limit on the walk, which can prune a merge reachable only through older commits.
 *
 * `--ignore-missing` leaves out an ID the mirror does not hold, and the walk lists no ID of a
 * tree, blob or tag, so neither is a build or a held merge. Only commit IDs go to the command: a
 * ref name or a line such as `--not` on its `--stdin` would change what it walks. The walk fails
 * when a commit it reaches lacks a parent in the mirror or cannot be read, which only a damaged
 * mirror can hold, since a fetch stores connected history; the repository is then not known.
 */
export async function readAncestry(
  git: Git,
  directory: string,
  builds: readonly string[],
  merges: readonly string[],
  signal: AbortSignal
): Promise<Ancestry | null> {
  signal.throwIfAborted();
  const walked = await git(
    ["-C", directory, "rev-list", "--parents", "--ignore-missing", "--stdin"],
    signal,
    [...new Set([...builds, ...merges])]
      .filter((commit) => commitId.test(commit))
      .map((commit) => `${commit}\n`)
      .join("")
  );
  if (walked.code !== 0) return null;
  const parents = new Map<string, string[]>();
  for (const line of walked.stdout.split("\n")) {
    const [commit = "", ...rest] = line.split(" ");
    if (commitId.test(commit)) parents.set(commit, rest);
  }
  const reach = new Map<string, Set<string>>();
  for (const build of builds) if (parents.has(build)) reach.set(build, history(parents, build));
  return { reach, held: new Set(merges.filter((merge) => parents.has(merge))) };
}

export type DeploysOptions = {
  store: StoreReader;
  git: Git;
  /** The root of the Change effect mirrors. */
  root: string;
  repository: RepositoryReader;
  /** A cap on the changed-path reads of one refresh, for a test; by default the budget decides. */
  pathReads?: number;
  now?: () => number;
};

/** The step leaves this much of its budget for the ancestry walks and its write. */
export const pathReadMarginMs = 20_000;

/**
 * Prepares, at each refresh, how far each credited merged pull request has reached the running
 * builds. The merges are the ones the Pull requests surface credits to issues, which the Done
 * lists show — tens, not every merge of the window; a merge no check-in shows is never placed.
 *
 * A merge affects the programs whose folder holds one of its changed paths; a repository whose
 * programs are not folders has every merge affecting every program. A merge is in production for a
 * program when the program's running build contains its merge commit. The step runs git on the
 * Change effect mirror only here, never in a request, and keeps each merge's changed paths and
 * each deploy commit's program folders by commit, permanently, because neither ever changes, so a
 * later reader of the same tree pays nothing.
 *
 * The cache holds observed deliveries. The stock views cannot verify that the credit census or
 * the set of current builds is complete, so the step does not advance `overview_deploy_read`.
 * Recent discovery fills the cache, and credited numbers still missing get a direct read.
 * A whole retry requires a known gap and a reusable cache from the same saved publication.
 * A retry can return an incomplete set, so observed deliveries stay cached while the repository
 * is followed and visible. The retry flag and recent discovery position belong to that cache.
 * A cold or returning repository starts at the current observation.
 */
export function deploysStep({
  store,
  git,
  root,
  repository,
  pathReads = Number.POSITIVE_INFINITY,
  now = Date.now,
}: DeploysOptions): RefreshStep {
  return {
    surface: deploysSurface,
    needsPullCredits: true,
    async prepare(cut, signal, { db, last, budgetEndsAt, pullCredits }) {
      const observedAt = cut.observedAt ?? cut.to;
      const deploys = await collect(
        store(currentDeploysSql, { observedAt }, (raw) => deployRow.parse(raw), signal, 30)
      );
      const repositories = [...new Set(deploys.map(({ repo }) => repo.toLowerCase()))].sort();
      const visible = await visibleRepositories(store, repositories, signal);
      const credited = pullCredits
        ? await pullCredits
        : db.query<{ repo: string; number: number }, []>(creditedMergesSql).all();
      signal.throwIfAborted();
      const keys = new Map(
        credited.map(({ repo, number }) => {
          const repository = repo.toLowerCase();
          return [`${repository}#${number}`, { repository, number }];
        })
      );
      const creditedRepositories = new Set([...keys.values()].map(({ repository }) => repository));
      const keptRepositories =
        last === null ? [] : repositories.filter((repo) => visible.has(repo));
      const merged = keptMerges(db, keptRepositories);
      const cached = new Set(Array.from(merged.values(), ({ repo }) => repo));
      const previousReads = new Map(
        db
          .query<{ repo: string; observed: number; retry: number }, []>(
            `SELECT d.repo, d.observed, d.retry FROM overview_deploy_discovery d
             JOIN overview_deploy_publication p ON p.generation = d.generation`
          )
          .all()
          .map(({ repo, observed, retry }) => [repo, { observed, retry }])
      );
      const whole = repositories.filter(
        (repo) =>
          cached.has(repo) && previousReads.get(repo)?.retry === 1 && creditedRepositories.has(repo)
      );
      const wholeSet = new Set(whole);
      const recent = new Map<number, string[]>();
      for (const repo of repositories) {
        if (wholeSet.has(repo)) continue;
        const position = cached.has(repo) ? previousReads.get(repo)?.observed : undefined;
        const lower = visibleSince(Math.min(position ?? observedAt, observedAt));
        const group = recent.get(lower) ?? [];
        group.push(repo);
        recent.set(lower, group);
      }
      const readMerges = (sql: string, params: Params) =>
        collect(store(sql, params, (raw) => mergeRow.parse(raw), signal, 30));
      const discover = (repositories: string[], lower: number) =>
        repositories.length === 0
          ? []
          : readMerges(mergeCommitsSql, { repositories, lower, observedAt });
      const freshMerges = (
        await Promise.all([
          discover(whole, 0),
          ...Array.from(recent, ([lower, repositories]) => discover(repositories, lower)),
        ])
      ).flat();
      const keep = (merge: MergeCommit) => {
        const key = `${merge.repo}#${merge.number}`;
        if (merge.receivedAt >= (merged.get(key)?.receivedAt ?? 0)) merged.set(key, merge);
      };
      for (const merge of freshMerges) keep(merge);
      const followedRepositories = new Set(repositories);
      const unresolved = new Map<string, number[]>();
      for (const [key, { repository, number }] of keys) {
        if (!followedRepositories.has(repository) || wholeSet.has(repository) || merged.has(key))
          continue;
        const numbers = unresolved.get(repository) ?? [];
        numbers.push(number);
        unresolved.set(repository, numbers);
      }
      for (const [repository, missing] of unresolved)
        for (const numbers of partsWithinFieldLimit(missing, (number) => number)) {
          const recovered = await readMerges(mergeCommitsByNumberSql, {
            repository,
            numbers,
            observedAt,
          });
          for (const merge of recovered) {
            keep(merge);
            freshMerges.push(merge);
          }
        }
      const deliveryGaps = new Set<string>();
      for (const [key, { repository }] of keys)
        if (followedRepositories.has(repository) && !merged.has(key)) deliveryGaps.add(repository);
      const merges = [...keys.keys()]
        .flatMap((key) => merged.get(key) ?? [])
        .sort((a, b) => (a.repo < b.repo ? -1 : a.repo > b.repo ? 1 : a.number - b.number));
      const known = keptPaths(db, repositories);
      const kept = keptFolders(db, repositories);
      const states = new Map<string, RepoState>();
      const results: MergeState[] = [];
      const fresh = new Map<string, string[]>();
      const freshFolders = new Map<string, string[]>();
      let budget = pathReads;
      for (const repo of repositories) {
        const rows = deploys.filter((row) => row.repo.toLowerCase() === repo);
        const directory = mirrorPath(root, repo);
        const mirrored = existsSync(join(directory, "HEAD"));
        const state: RepoState = {
          repo,
          programs: rows.map((row) => ({ ...row, folder: null })),
          newestDeploy: Math.max(...rows.map(({ deployedAt }) => deployedAt)),
          folders: false,
          reason: mirrored ? null : notKnownReasons.noMirror,
        };
        states.set(repo, state);
        const mine = merges.filter((merge) => merge.repo === repo);
        if (!mirrored) {
          for (const merge of mine) results.push(notKnown(merge, state.reason ?? ""));
          continue;
        }
        await placePrograms(state, repository, kept, freshFolders, signal);
        const builds = [...new Set(state.programs.map(({ commit }) => commit))];
        const ancestry = await readAncestry(
          git,
          directory,
          builds,
          mine.map(({ commit }) => commit),
          signal
        );
        if (ancestry === null) state.reason ??= notKnownReasons.historyUnread;
        else if (!builds.every((build) => ancestry.reach.has(build)))
          state.reason ??= notKnownReasons.mirrorLacksBuild;
        const reach = ancestry?.reach ?? new Map<string, Set<string>>();
        for (const merge of mine) {
          if (state.reason !== null) {
            results.push(notKnown(merge, state.reason));
            continue;
          }
          if (!ancestry?.held.has(merge.commit)) {
            results.push(notKnown(merge, notKnownReasons.mirrorLacksMerge));
            continue;
          }
          // A repository deployed whole affects every program whatever a merge changed, so its
          // paths are never read: the budget belongs to the repositories placed by folder.
          if (!state.folders) {
            results.push(place(state, merge, null, reach));
            continue;
          }
          let dirs = known.get(`${repo}\n${merge.commit}`) ?? fresh.get(merge.commit);
          const timeLeft = budgetEndsAt - now() > pathReadMarginMs;
          if (dirs === undefined && budget > 0 && timeLeft) {
            budget--;
            try {
              const paths = await repository.changedPaths(repo, merge.commit, signal);
              if (paths !== null) {
                dirs = changedDirectories(paths);
                fresh.set(merge.commit, dirs);
              }
            } catch {
              signal.throwIfAborted();
              dirs = undefined;
            }
          }
          results.push(place(state, merge, dirs ?? null, reach));
        }
      }
      const coversFrom = cut.from;
      const preparedAt = now();
      return (db, generation) => {
        db.run("DELETE FROM overview_deploy_repo");
        db.run("DELETE FROM overview_deploy_merge");
        db.run("DELETE FROM overview_deploy_publication");
        const writeRepo = db.query(
          "INSERT INTO overview_deploy_repo (repo, programs, newest_deploy, folders, reason) VALUES (?,?,?,?,?)"
        );
        for (const state of states.values())
          writeRepo.run(
            state.repo,
            state.programs.length,
            state.newestDeploy,
            Number(state.folders),
            state.reason
          );
        const writeMerge = db.query(
          `INSERT INTO overview_deploy_merge
             (repo, number, commit_sha, merged_at, affected, deployed, reason)
           VALUES (?,?,?,?,?,?,?)`
        );
        for (const row of results)
          writeMerge.run(
            row.repo,
            row.number,
            row.commit,
            row.mergedAt,
            row.affected,
            row.deployed,
            row.reason
          );
        const writeChange = db.query(
          `INSERT INTO overview_deploy_change (repo, commit_sha, dirs, reader) VALUES (?,?,?,?)
           ON CONFLICT(repo, commit_sha) DO UPDATE SET dirs = excluded.dirs, reader = excluded.reader`
        );
        for (const row of results) {
          const dirs = fresh.get(row.commit);
          if (dirs) writeChange.run(row.repo, row.commit, JSON.stringify(dirs), pathReaderVersion);
        }
        // The changed paths of a commit never change, so the cache is permanent: a row is never
        // deleted, and a later reader of the same tree pays nothing.
        const writeFolders = db.query(
          `INSERT INTO overview_deploy_folder (repo, commit_sha, folders) VALUES (?,?,?)
           ON CONFLICT(repo, commit_sha) DO UPDATE SET folders = excluded.folders`
        );
        for (const [key, folders] of freshFolders) {
          const [repo = "", commit = ""] = key.split("\n");
          writeFolders.run(repo, commit, JSON.stringify(folders));
        }
        // The program folders at a commit never change either, so this cache is permanent too.
        db.run("INSERT INTO overview_deploy_publication VALUES (?,?,?)", [
          generation,
          Math.min(observedAt, preparedAt),
          coversFrom,
        ]);
        db.query(
          "DELETE FROM overview_deploy_merged WHERE repo NOT IN (SELECT value FROM json_each(?))"
        ).run(JSON.stringify(keptRepositories));
        const writeMerged = db.query(
          `INSERT INTO overview_deploy_merged (repo, number, commit_sha, received_at) VALUES (?,?,?,?)
           ON CONFLICT(repo, number) DO UPDATE SET commit_sha = excluded.commit_sha,
             received_at = excluded.received_at
           WHERE excluded.received_at >= overview_deploy_merged.received_at`
        );
        for (const merge of freshMerges)
          if (visible.has(merge.repo))
            writeMerged.run(merge.repo, merge.number, merge.commit, merge.receivedAt);
        db.run("DELETE FROM overview_deploy_discovery");
        db.run(
          `INSERT INTO overview_deploy_discovery (repo, observed, generation, retry)
           SELECT DISTINCT repo, ?, ?, repo IN (SELECT value FROM json_each(?))
           FROM overview_deploy_merged`,
          [observedAt, generation, JSON.stringify([...deliveryGaps])]
        );
        // Clear the old retry list for writers that still read it after a downgrade.
        db.run("DELETE FROM overview_deploy_retry");
        return undefined;
      };
    },
  };
}

function notKnown(merge: MergeCommit, reason: string): MergeState {
  return {
    repo: merge.repo,
    number: merge.number,
    commit: merge.commit,
    mergedAt: merge.receivedAt,
    affected: null,
    deployed: null,
    reason,
  };
}

/**
 * The folder of each program of `state`, read from the repository at that program's own deploy
 * commit. A repository none of whose programs is a folder is deployed whole, so every merge in it
 * affects every program; one where a program has no folder cannot say which programs a merge
 * affects at all.
 */
async function placePrograms(
  state: RepoState,
  repository: RepositoryReader,
  kept: ReadonlyMap<string, string[]>,
  fresh: Map<string, string[]>,
  signal: AbortSignal
): Promise<void> {
  const folders = new Map<string, Set<string>>();
  for (const program of state.programs) {
    let held = folders.get(program.commit);
    if (held === undefined) {
      const saved = kept.get(`${state.repo}\n${program.commit}`);
      if (saved) held = new Set(saved);
      else {
        try {
          const read = await repository.programFolders(state.repo, program.commit, signal);
          held = new Set(read);
          fresh.set(`${state.repo}\n${program.commit}`, [...held]);
        } catch {
          signal.throwIfAborted();
          state.reason ??= notKnownReasons.foldersUnread;
          return;
        }
      }
      folders.set(program.commit, held);
    }
    const folder = [...held].find((entry) => folderProgram(entry) === program.program);
    program.folder = folder ?? null;
  }
  const placed = state.programs.filter(({ folder }) => folder !== null).length;
  // Every program a folder is the folder rule; none a folder is a repository deployed whole.
  // One of each cannot say which programs a merge affects, so nothing in it is known.
  state.folders = placed > 0;
  if (placed > 0 && placed < state.programs.length) state.reason ??= notKnownReasons.noFolder;
}

/** Which programs a merge affects, and how many of them run it. */
function place(
  state: RepoState,
  merge: MergeCommit,
  dirs: readonly string[] | null,
  reach: ReadonlyMap<string, ReadonlySet<string>>
): MergeState {
  const row = notKnown(merge, "");
  if (!state.folders) {
    row.affected = state.programs.length;
    row.deployed = state.programs.filter((program) =>
      reach.get(program.commit)?.has(merge.commit)
    ).length;
    row.reason = null;
    return row;
  }
  if (dirs === null) return notKnown(merge, notKnownReasons.pathsUnread);
  const folders = state.programs.flatMap(({ folder }) => (folder === null ? [] : [folder]));
  const outside = dirs.some((dir) => !folders.some((folder) => inFolder(dir, folder)));
  if (outside) return notKnown(merge, notKnownReasons.outside);
  const affected = state.programs.filter(
    ({ folder }) => folder !== null && dirs.some((dir) => inFolder(dir, folder))
  );
  if (affected.length === 0) return notKnown(merge, notKnownReasons.outside);
  row.affected = affected.length;
  row.deployed = affected.filter((program) => reach.get(program.commit)?.has(merge.commit)).length;
  row.reason = null;
  return row;
}

/** The changed directories each merge commit of these repositories already has, by commit. */
function keptPaths(db: Database, repositories: readonly string[]) {
  const kept = new Map<string, string[]>();
  if (repositories.length === 0) return kept;
  const rows = db
    .query<{ repo: string; commit_sha: string; dirs: string }, [number, string]>(
      "SELECT repo, commit_sha, dirs FROM overview_deploy_change WHERE reader = ? AND repo IN (SELECT value FROM json_each(?))"
    )
    .all(pathReaderVersion, JSON.stringify(repositories));
  for (const row of rows) kept.set(`${row.repo}\n${row.commit_sha}`, JSON.parse(row.dirs));
  return kept;
}

function keptMerges(db: Database, repositories: readonly string[]) {
  const kept = new Map<string, MergeCommit>();
  if (repositories.length === 0) return kept;
  const rows = db
    .query<MergeCommit, [string]>(
      `SELECT repo, number, commit_sha AS "commit", received_at AS receivedAt
      FROM overview_deploy_merged WHERE repo IN (SELECT value FROM json_each(?))`
    )
    .all(JSON.stringify(repositories));
  for (const row of rows) kept.set(`${row.repo}#${row.number}`, row);
  return kept;
}

/** The program folders each deploy commit of these repositories already has, by commit. */
function keptFolders(db: Database, repositories: readonly string[]) {
  const kept = new Map<string, string[]>();
  if (repositories.length === 0) return kept;
  const rows = db
    .query<{ repo: string; commit_sha: string; folders: string }, [string]>(
      "SELECT repo, commit_sha, folders FROM overview_deploy_folder WHERE repo IN (SELECT value FROM json_each(?))"
    )
    .all(JSON.stringify(repositories));
  for (const row of rows) kept.set(`${row.repo}\n${row.commit_sha}`, JSON.parse(row.folders));
  return kept;
}

/** Placement in the builds returned by the saved deployment read. */
export type MergeProduction = {
  /** The affected programs whose running build contains the merge; null when it is not known. */
  deployed: number | null;
  /** The programs the merge affects; null when it is not known. */
  affected: number | null;
  /** Why it is not known; null when it is known. */
  reason: string | null;
};

/** The production state of the merges of one check-in. */
export type Production = {
  /** Each merge by `<repository>#<number>`, lower case. */
  rows: Map<string, MergeProduction>;
  counts: { inProduction: number; partly: number; waiting: number; notKnown: number };
  /** Each reason some merge is not known, the commonest first, with how many merges have it. */
  reasons: { reason: string; merges: number }[];
  /** The repositories of these merges that have deploy records, by name. */
  repositories: { repository: string; programs: number; newestDeployAt: number }[];
  /** The newest deploy among those repositories' programs; null when none has one. */
  newestDeployAt: number | null;
  /** Why current production is unknown for the selection. */
  unknownReason: string | null;
  /** When the step read the deploys, and the window start its merges cover. */
  readThrough: number;
  coversFrom: number;
};

export type ProductionReader = typeof readProduction;

/**
 * Placement in the deployments the store returned. Missing or unverified evidence is unknown.
 */
export function readProduction(
  db: Database,
  merges: readonly { repository: string; number: number }[]
): Production | null {
  const publication = db
    .query<{ observed: number; covers_from: number }, []>(
      "SELECT observed, covers_from FROM overview_deploy_publication"
    )
    .get();
  if (!publication) return null;
  const repositories = db
    .query<{ repo: string; programs: number; newest_deploy: number }, []>(
      "SELECT repo, programs, newest_deploy FROM overview_deploy_repo ORDER BY repo"
    )
    .all();
  const known = new Map(repositories.map((row) => [row.repo, row]));
  const requested = JSON.stringify(
    merges.map(({ repository, number }) => [repository.toLowerCase(), number])
  );
  const placed = new Map(
    db
      .query<
        {
          repo: string;
          number: number;
          affected: number | null;
          deployed: number | null;
          reason: string | null;
        },
        [string]
      >(
        `SELECT repo, number, affected, deployed, reason FROM overview_deploy_merge
         WHERE (repo, number) IN (SELECT json_extract(value, '$[0]'), json_extract(value, '$[1]')
           FROM json_each(?))`
      )
      .all(requested)
      .map((row) => [`${row.repo}#${row.number}`, row])
  );
  const missingDeliveries = new Set(
    db
      .query<{ repo: string; number: number }, [string]>(
        `SELECT DISTINCT c.repo, c.number FROM pulls_credit c
         WHERE c.terminal = 'merged'
           AND (c.repo, c.number) IN (SELECT json_extract(value, '$[0]'), json_extract(value, '$[1]')
             FROM json_each(?))
           AND NOT EXISTS (SELECT 1 FROM overview_deploy_merged m
             WHERE m.repo = c.repo AND m.number = c.number)`
      )
      .all(requested)
      .map(({ repo, number }) => `${repo}#${number}`)
  );
  const rows = new Map<string, MergeProduction>();
  const counts = { inProduction: 0, partly: 0, waiting: 0, notKnown: 0 };
  const reasons = new Map<string, number>();
  const used = new Set<string>();
  for (const { repository, number } of merges) {
    const repo = repository.toLowerCase();
    const key = `${repo}#${number}`;
    const row = placed.get(key);
    const reason =
      row?.reason ??
      (row !== undefined
        ? row.deployed === 0
          ? notKnownReasons.currentDeploys
          : null
        : !known.has(repo)
          ? notKnownReasons.noDeploys
          : missingDeliveries.has(key)
            ? notKnownReasons.mergeDelivery
            : notKnownReasons.mergeUnverified);
    const production: MergeProduction =
      reason === null
        ? { deployed: row?.deployed ?? null, affected: row?.affected ?? null, reason: null }
        : { deployed: null, affected: null, reason };
    rows.set(key, production);
    used.add(repo);
    if (production.reason !== null || production.affected === null) {
      counts.notKnown++;
      reasons.set(production.reason ?? "", (reasons.get(production.reason ?? "") ?? 0) + 1);
    } else if (production.deployed === production.affected) counts.inProduction++;
    else counts.partly++;
  }
  const shown = repositories.filter(({ repo }) => used.has(repo));
  return {
    rows,
    counts,
    reasons: [...reasons]
      .map(([reason, merges]) => ({ reason, merges }))
      .sort((a, b) => b.merges - a.merges || (a.reason < b.reason ? -1 : 1)),
    repositories: shown.map((row) => ({
      repository: row.repo,
      programs: row.programs,
      newestDeployAt: row.newest_deploy,
    })),
    unknownReason:
      merges.length === 0
        ? pullCreditCoverageReason
        : reasons.has(notKnownReasons.mergeDelivery)
          ? notKnownReasons.mergeDelivery
          : notKnownReasons.currentDeploys,
    newestDeployAt:
      shown.length > 0 ? Math.max(...shown.map(({ newest_deploy }) => newest_deploy)) : null,
    readThrough: publication.observed,
    coversFrom: publication.covers_from,
  };
}
