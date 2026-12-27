import type { Database } from "bun:sqlite";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { z } from "zod";
import type { Migration, RefreshStep, WriteGeneration } from "../../model";
import { nextPage } from "../overview/deploys-github";

/**
 * The CI grades of the repository experiments: each `experiment` workflow run on `main`, with what
 * its grader checked. These are the experiment's own measures of what its agents delivered, from
 * outside the agents; the page reads them and computes none of them. Two result forms exist:
 * a function grade (`linux-grade-result-*`: functions whose proof and link both built, and boot
 * points) and a target grade (`<arch>-proof-<commit>-<attempt>`: the fixed boot points proved and
 * still open). A run whose result cannot be read keeps a row with its reason, so the next refresh
 * does not fetch it again.
 */
export const gradesSurface = "experiment-grades";

export const gradeMigrations: readonly Migration[] = [
  {
    id: "experiment.002",
    sql: `
      CREATE TABLE experiment_grades (
        repo TEXT NOT NULL, run_id INTEGER NOT NULL, commit_sha TEXT NOT NULL,
        started_at INTEGER NOT NULL, finished_at INTEGER NOT NULL,
        pushed_at INTEGER, graded_at INTEGER,
        functions INTEGER, proofs INTEGER, links INTEGER, points INTEGER, open_points INTEGER,
        verified_bytes INTEGER, unread TEXT,
        PRIMARY KEY (repo, run_id)
      ) WITHOUT ROWID, STRICT;
      CREATE INDEX experiment_grades_started ON experiment_grades (repo, started_at);
      CREATE TABLE experiment_grade_repos (
        repo TEXT PRIMARY KEY, read_at INTEGER NOT NULL, unread TEXT
      ) WITHOUT ROWID, STRICT;
    `,
  },
];

const dayMs = 86_400_000;
/** The grade results one refresh downloads at most; older runs wait for the next refresh. */
const downloadsPerRefresh = 30;
const workflow = "experiment.yml";
const functionGradePrefix = "linux-grade-result-";
const targetGradeName = /^[a-z0-9_]+-proof-[0-9a-f]{40}-\d+$/;

const workflowRun = z.object({
  id: z.number().int(),
  head_sha: z.string(),
  status: z.string(),
  conclusion: z.string().nullable(),
  created_at: z.string(),
  updated_at: z.string(),
});
type WorkflowRun = z.output<typeof workflowRun>;
const runsPage = z.object({ workflow_runs: z.array(workflowRun) });
const artifactsPage = z.object({
  artifacts: z.array(
    z.object({
      id: z.number().int(),
      name: z.string(),
      expired: z.boolean(),
      archive_download_url: z.string(),
    })
  ),
});
const count = z.number().int().nonnegative();
const functionGrade = z.object({
  pushed_at: z.string().optional(),
  graded_at: z.string().optional(),
  checked: z.object({
    "built.functions": count,
    "built.proofs": count,
    "built.links": count,
    "built.verified_bytes": count,
    points: count,
  }),
});
const targetGrade = z.object({ proved: z.array(z.string()), open: z.array(z.string()) });

export interface GradeRow {
  repo: string;
  runId: number;
  commit: string;
  startedAt: number;
  finishedAt: number;
  pushedAt: number | null;
  gradedAt: number | null;
  functions: number | null;
  proofs: number | null;
  links: number | null;
  points: number | null;
  openPoints: number | null;
  verifiedBytes: number | null;
  unread: string | null;
}

type Counts = Pick<
  GradeRow,
  | "pushedAt"
  | "gradedAt"
  | "functions"
  | "proofs"
  | "links"
  | "points"
  | "openPoints"
  | "verifiedBytes"
>;

type Fetch = (url: string, init?: RequestInit) => Promise<Response>;

async function githubJson<T>(
  fetcher: Fetch,
  url: string,
  token: string,
  schema: z.ZodType<T>,
  signal: AbortSignal
) {
  const response = await fetcher(url, {
    headers: { Authorization: `Bearer ${token}`, Accept: "application/vnd.github+json" },
    signal,
  });
  if (!response.ok)
    throw new Error(`GitHub answered ${response.status} for ${new URL(url).pathname}`);
  return {
    value: schema.parse(await response.json()),
    next: nextPage(response.headers.get("Link")),
  };
}

async function runTool(command: string[], input: Uint8Array | null, signal: AbortSignal) {
  const child = Bun.spawn(command, {
    stdin: input ?? "ignore",
    stdout: "pipe",
    stderr: "pipe",
    signal,
  });
  const [out, err, code] = await Promise.all([
    new Response(child.stdout).arrayBuffer(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  if (code !== 0) throw new Error(`${command[0]} exited ${code}: ${err.trim().slice(0, 200)}`);
  return new Uint8Array(out);
}

const decode = (bytes: Uint8Array) => JSON.parse(new TextDecoder().decode(bytes));

/** The counts of a grade artifact: a function grade's zip holds `result.tar`, a target grade's one JSON file. */
export async function gradeCounts(
  zip: Uint8Array,
  form: "function" | "target",
  signal: AbortSignal
): Promise<Counts> {
  const folder = await mkdtemp(join(tmpdir(), "activity-grade-"));
  try {
    const file = join(folder, "artifact.zip");
    await writeFile(file, zip);
    if (form === "target") {
      const parsed = targetGrade.parse(
        decode(await runTool(["unzip", "-p", file, "*.json"], null, signal))
      );
      return {
        pushedAt: null,
        gradedAt: null,
        functions: null,
        proofs: null,
        links: null,
        points: parsed.proved.length,
        openPoints: parsed.open.length,
        verifiedBytes: null,
      };
    }
    const tar = await runTool(["unzip", "-p", file, "result.tar"], null, signal);
    const parsed = functionGrade.parse(
      decode(await runTool(["tar", "-xOf", "-", "./result.json"], tar, signal))
    );
    const at = (text: string | undefined) => (text ? Date.parse(text) : null);
    return {
      pushedAt: at(parsed.pushed_at),
      gradedAt: at(parsed.graded_at),
      functions: parsed.checked["built.functions"],
      proofs: parsed.checked["built.proofs"],
      links: parsed.checked["built.links"],
      points: parsed.checked.points,
      openPoints: null,
      verifiedBytes: parsed.checked["built.verified_bytes"],
    };
  } finally {
    await rm(folder, { recursive: true, force: true });
  }
}

/** The `experiment` runs of `repo` on `main` created at or after `since`, newest first. */
async function runsSince(
  fetcher: Fetch,
  api: string,
  repo: string,
  token: string,
  since: number,
  signal: AbortSignal
) {
  const runs: WorkflowRun[] = [];
  let url: string | null =
    `${api}/repos/${repo}/actions/workflows/${workflow}/runs?branch=main&per_page=100`;
  while (url) {
    const page: { value: z.output<typeof runsPage>; next: string | null } = await githubJson(
      fetcher,
      url,
      token,
      runsPage,
      signal
    );
    for (const each of page.value.workflow_runs)
      if (Date.parse(each.created_at) >= since) runs.push(each);
    const oldest: WorkflowRun | undefined = page.value.workflow_runs.at(-1);
    url = oldest && Date.parse(oldest.created_at) >= since ? page.next : null;
  }
  return runs;
}

async function readGrade(
  fetcher: Fetch,
  api: string,
  repo: string,
  each: WorkflowRun,
  token: string,
  signal: AbortSignal
): Promise<GradeRow> {
  const row = (counts: Counts | null, unread: string | null): GradeRow => ({
    repo,
    runId: each.id,
    commit: each.head_sha,
    startedAt: Date.parse(each.created_at),
    finishedAt: Date.parse(each.updated_at),
    pushedAt: counts?.pushedAt ?? null,
    gradedAt: counts?.gradedAt ?? null,
    functions: counts?.functions ?? null,
    proofs: counts?.proofs ?? null,
    links: counts?.links ?? null,
    points: counts?.points ?? null,
    openPoints: counts?.openPoints ?? null,
    verifiedBytes: counts?.verifiedBytes ?? null,
    unread,
  });
  if (each.conclusion !== "success")
    return row(null, `the run ended ${each.conclusion ?? "without a conclusion"}`);
  const artifacts = await githubJson(
    fetcher,
    `${api}/repos/${repo}/actions/runs/${each.id}/artifacts?per_page=100`,
    token,
    artifactsPage,
    signal
  );
  const functionResult = artifacts.value.artifacts.find((a) =>
    a.name.startsWith(functionGradePrefix)
  );
  const targetResult = artifacts.value.artifacts.find((a) => targetGradeName.test(a.name));
  const artifact = functionResult ?? targetResult;
  if (!artifact) return row(null, "the run kept no grade result");
  if (artifact.expired) return row(null, "its grade result expired");
  // The archive's address redirects to a signed blob URL, which takes no Authorization header.
  const redirect = await fetcher(artifact.archive_download_url, {
    headers: { Authorization: `Bearer ${token}` },
    redirect: "manual",
    signal,
  });
  const location = redirect.headers.get("Location");
  const archive = location ? await fetcher(location, { signal }) : redirect;
  if (!archive.ok) return row(null, `its grade result answered ${archive.status}`);
  try {
    const form = artifact === functionResult ? "function" : "target";
    return row(await gradeCounts(new Uint8Array(await archive.arrayBuffer()), form, signal), null);
  } catch (error) {
    if (signal.aborted) throw error;
    return row(
      null,
      `its grade result could not be read: ${String((error as Error).message).slice(0, 160)}`
    );
  }
}

/** The full names of the repository experiments that have members: `<owner>/linux-exp-…`. */
function experimentRepositories(db: Database) {
  return db
    .query<{ repo: string }, []>(
      `SELECT DISTINCT c.repo FROM pulls_credit c
       WHERE substr(c.repo, instr(c.repo, '/') + 1) IN (
         SELECT experiment_id FROM experiment_memberships WHERE experiment_id LIKE 'linux-exp-%')
       ORDER BY c.repo`
    )
    .all()
    .map(({ repo }) => repo);
}

export function gradesRefresh(
  token: () => Promise<string>,
  fetcher: Fetch = fetch,
  api = "https://api.github.com"
): readonly RefreshStep[] {
  return [
    {
      surface: gradesSurface,
      async prepare(cut, signal, { db, budgetEndsAt }): Promise<WriteGeneration> {
        const secret = await token();
        if (!secret)
          throw new Error("no GitHub token: ACTIVITY_GIT_TOKEN_FILE names no readable token");
        const since = cut.from - dayMs;
        const known = new Set(
          db
            .query<{ key: string }, []>(
              "SELECT repo || '#' || run_id AS key FROM experiment_grades"
            )
            .all()
            .map(({ key }) => key)
        );
        const rows: GradeRow[] = [];
        const repositories: { repo: string; unread: string | null }[] = [];
        let downloads = 0;
        for (const repo of experimentRepositories(db)) {
          let runs: WorkflowRun[];
          try {
            runs = await runsSince(fetcher, api, repo, secret, since, signal);
          } catch (error) {
            if (signal.aborted) throw error;
            // GitHub answers 404 both for a repository the token does not cover and for one with
            // no experiment workflow; the reason keeps its words, and the read names it.
            repositories.push({ repo, unread: String((error as Error).message).slice(0, 200) });
            continue;
          }
          repositories.push({ repo, unread: null });
          for (const each of runs) {
            if (each.status !== "completed" || known.has(`${repo}#${each.id}`)) continue;
            if (downloads >= downloadsPerRefresh || Date.now() > budgetEndsAt) break;
            downloads++;
            rows.push(await readGrade(fetcher, api, repo, each, secret, signal));
          }
        }
        const readAt = Date.now();
        return (writer) => {
          writer.run("DELETE FROM experiment_grade_repos");
          const repository = writer.query(
            "INSERT INTO experiment_grade_repos (repo, read_at, unread) VALUES (?, ?, ?)"
          );
          for (const each of repositories) repository.run(each.repo, readAt, each.unread);
          writer.run("DELETE FROM experiment_grades WHERE started_at < ?", [since]);
          const insert = writer.query(
            `INSERT OR REPLACE INTO experiment_grades (repo, run_id, commit_sha, started_at, finished_at,
               pushed_at, graded_at, functions, proofs, links, points, open_points, verified_bytes, unread)
             VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
          );
          for (const row of rows)
            insert.run(
              row.repo,
              row.runId,
              row.commit,
              row.startedAt,
              row.finishedAt,
              row.pushedAt,
              row.gradedAt,
              row.functions,
              row.proofs,
              row.links,
              row.points,
              row.openPoints,
              row.verifiedBytes,
              row.unread
            );
          return undefined;
        };
      },
    },
  ];
}
