import { harnessPorts } from "./harness-ports";

// Minimal GitHub App API for the architecture-source access check, the
// architecture importer, the delivery reconcile, the issue header's GitHub link and a
// reference card: the installation lookup, the installation-token mint, the repository read
// that proves the minted token works, the exact branch read a source's save makes, the
// commit/tree/blob reads a sync walks, the commits read whose 422 says a repository
// holds no such commit, empty delivery listings, and a seeded pull request, read as a pull
// request and as the issue GitHub also answers it as, with its head's check runs and workflow
// runs, and the GraphQL read of a GitHub snippet. Tests seed per-repository state through
// /__fixture/repos and read how many times the server asked for each commit's check runs, and
// for each snippet's file, through /__fixture/requests; the server reaches this via
// DISPATCH_GITHUB_API_BASE.

const ARCHITECTURE_DIR = ".dispatch/architecture";

/** A pull request the GitHub link reads: its title, state and head commit, and the branch,
 *  base and body Dispatch's pull-request head tracking attributes it by. */
interface FakePull {
  readonly head_sha: string;
  readonly merged?: boolean;
  readonly state: string;
  readonly title: string;
  readonly body?: string;
  readonly head_ref?: string;
  /** The repository the head branch lives in, as GitHub's `head.repo.full_name`; the pull
   *  request's own repository when unset. Dispatch compares a check's results with a pull
   *  request's head only when the two are the same, so a fork's name here is how a fixture
   *  describes a pull request that attributes nobody. */
  readonly head_repo?: string;
  readonly base_ref?: string;
  readonly updated_at?: string;
  readonly merge_commit_sha?: string;
  readonly merged_at?: string;
}

/** One check run of a commit, in the check suite `check_suite_id` names. GitHub always answers
 *  `completed_at`, `html_url` and `output`, so the fake does too: a run that leaves
 *  `completed_at` unset answers null, as a run not yet completed does, one that leaves
 *  `html_url` unset answers the run's page on github.com, and one that leaves `output` unset
 *  answers a null title and summary, as a GitHub Actions job does. */
interface FakeCheckRun {
  readonly app_id?: number;
  readonly check_suite_id: number;
  readonly completed_at?: string | null;
  readonly conclusion: string | null;
  readonly html_url?: string;
  readonly id: number;
  readonly name: string;
  readonly output?: { readonly title: string | null; readonly summary: string | null };
  readonly status: string;
}

/** What the check-runs read of one commit does in place of answering at once: answers `status`
 *  with GitHub's error body, or waits `hold_ms` milliseconds and then answers as it would have. */
type FakeCheckRunFault = { readonly status: number } | { readonly hold_ms: number };

/** One workflow run of a commit: its workflow's name, its triggering event and its check suite. */
interface FakeWorkflowRun {
  readonly check_suite_id: number;
  readonly event: string;
  readonly id: number;
  readonly name: string;
}

/** GitHub's page of a list: `per_page` (default 30, at most 100) items from page `page`. */
function pageOf<T>(items: readonly T[], url: URL): T[] {
  const perPage = Math.min(Number(url.searchParams.get("per_page") ?? 30), 100);
  const page = Number(url.searchParams.get("page") ?? 1);
  return items.slice((page - 1) * perPage, page * perPage);
}

interface FakeRepo {
  /** Contents permission the installation reports: "read", "write", "none". */
  readonly contents: string;
  /** Actions and Pull-requests permissions a delivery reconcile needs. */
  readonly actions?: string;
  readonly pull_requests?: string;
  readonly installation_id: number;
  /** Markdown files inside .dispatch/architecture/, keyed by file name. The
   *  branch commit is derived from their content, so a re-seed with different
   *  files moves the commit exactly like a push would. */
  readonly files?: Record<string, string>;
  /** The repository's branches, every one at the commit `files` derives; `["main"]` when
   *  unset, GitHub's default branch. The exact branch read answers 404 for any other name. */
  readonly branches?: readonly string[];
  /** Pull requests keyed by number; a number not here answers a server error, as before. */
  readonly pulls?: Record<string, FakePull>;
  /** Check runs keyed by commit sha, in any order. The read pages them as GitHub does
   *  (`pageOf`), so a commit of 101 runs answers 100 on page 1 and one on page 2. */
  readonly check_runs?: Record<string, readonly FakeCheckRun[]>;
  /** What the check-runs read of a commit does instead of answering at once, keyed by commit
   *  sha; a commit not here answers at once. */
  readonly check_run_faults?: Record<string, FakeCheckRunFault>;
  /** Workflow runs keyed by head sha. */
  readonly workflow_runs?: Record<string, readonly FakeWorkflowRun[]>;
  /** The repository's default branch; "main" when unset. */
  readonly default_branch?: string;
  /** The pull request numbers GitHub names for a commit, keyed by commit sha: what
   *  `GET /repos/{o}/{r}/commits/{sha}/pulls` answers, read from `pulls`. */
  readonly commit_pulls?: Record<string, readonly number[]>;
  /** The commits each branch holds, keyed by branch name: what the compare read answers
   *  `behind` (or `identical`, for the last of them) about, and `diverged` about any other. */
  readonly branch_commits?: Record<string, readonly string[]>;
  /** Commits the repository holds with nothing else attached to them: what the commits read
   *  answers 200 for beside the commits the fields above imply. A fixture that wants a commit
   *  refused simply leaves it out of every one of them. */
  readonly commits?: readonly string[];
  /** A repository Dispatch's App is not installed on: every read of it answers, but the
   *  installation lookup is GitHub's 404, so the server can reach no token for it. */
  readonly installation_missing?: boolean;
  /** Files of the repository by path, which a GitHub snippet's GraphQL read
   *  (`query GitHubSnippet`) answers in each commit a ref of it names: a commit the repository
   *  holds, or a branch of `branches`, at the repository's head. Any other ref names nothing, as
   *  on GitHub, so Dispatch can tell a branch whose name holds a `/` from the path after it. */
  readonly source_files?: Record<string, string>;
}

/** Deterministic commit sha for a repository's current files. */
function commitFor(repo: FakeRepo): string {
  const hasher = new Bun.CryptoHasher("sha1");
  hasher.update(JSON.stringify(repo.files ?? {}));
  return hasher.digest("hex");
}

/** Every commit a repository holds, which the commits read answers 200 for: each commit the
 *  fixture attaches something to — the pull requests GitHub names for a commit, each pull
 *  request's head, the commits a branch holds, and the commits check runs and workflow runs
 *  hang off — the commit `files` derives, and the bare `commits` the fixture names. */
function heldCommits(repo: FakeRepo): Set<string> {
  return new Set([
    commitFor(repo),
    ...Object.keys(repo.commit_pulls ?? {}),
    ...Object.values(repo.pulls ?? {}).map((pull) => pull.head_sha),
    ...Object.values(repo.branch_commits ?? {}).flat(),
    ...Object.keys(repo.check_runs ?? {}),
    ...Object.keys(repo.workflow_runs ?? {}),
    ...(repo.commits ?? []),
  ]);
}

/** The permissions an installation reports for a repository, in both installation answers. */
function permissionsOf(repo: FakeRepo): Record<string, string | undefined> {
  return { actions: repo.actions, contents: repo.contents, pull_requests: repo.pull_requests };
}

// "owner/repo" → its installation; a missing repository answers 404 (App not
// installed).
let repos = new Map<string, FakeRepo>();

// "owner/repo" → commit sha → how many check-runs reads (one a page) the fake has answered for
// that commit since the last seed, faulted ones included. GET /__fixture/requests answers it as
// `{check_runs: {"owner/repo": {"<sha>": <count>}}}`, and every PUT /__fixture/repos empties it.
let checkRunReads = new Map<string, Map<string, number>>();

function countCheckRunRead(repo: string, sha: string): void {
  const commits = checkRunReads.get(repo) ?? new Map<string, number>();
  commits.set(sha, (commits.get(sha) ?? 0) + 1);
  checkRunReads.set(repo, commits);
}

// "owner/repo" → blob → how many GraphQL reads of a GitHub snippet the fake has answered or
// forwarded for that blob (what a link names after `blob/`, its first candidate's ref and path
// joined) since the last seed. GET /__fixture/requests answers it as `snippets`, and every PUT
// /__fixture/repos empties it.
let snippetReads = new Map<string, Map<string, number>>();

function countSnippetRead(variables: Record<string, string>): void {
  const repo = `${variables.owner}/${variables.name}`;
  const blob = `${variables.e0}/${variables.p0}`;
  const blobs = snippetReads.get(repo) ?? new Map<string, number>();
  blobs.set(blob, (blobs.get(blob) ?? 0) + 1);
  snippetReads.set(repo, blobs);
}

function readsOf(reads: Map<string, Map<string, number>>): Record<string, Record<string, number>> {
  return Object.fromEntries([...reads].map(([repo, counts]) => [repo, Object.fromEntries(counts)]));
}

/** `DISPATCH_E2E_GITHUB_READ_THROUGH_URL`: where a GitHub snippet's GraphQL read goes in place
 *  of the fixture's `source_files`, for an observation that must read real GitHub through the
 *  App on a harness whose sign-in stays the dev one. It is accepted only as
 *  `http://127.0.0.1:<port>/graphql`, a loopback endpoint that its runner starts beside the
 *  harness and that holds the App's credential itself; any other value stops the fake as it
 *  starts. The fake holds no credential: it forwards the read's JSON as the server sent it, with
 *  no Authorization header, and answers the endpoint's status and body. The read's variables
 *  `owner` and `name` name the repository, so the endpoint can refuse any other. The
 *  installation lookup, the token mint and every other route answer from the fixture as
 *  before. Unset or empty, the fake answers the read itself (`snippetAnswer`). */
const readThroughURL = readThroughEndpoint(process.env.DISPATCH_E2E_GITHUB_READ_THROUGH_URL);

function readThroughEndpoint(value: string | undefined): string | null {
  if (value === undefined || value === "") return null;
  const port = /^http:\/\/127\.0\.0\.1:(\d{1,5})\/graphql$/.exec(value)?.[1];
  if (port === undefined || Number(port) < 1 || Number(port) > 65_535) {
    const wanted = "http://127.0.0.1:<port>/graphql";
    throw new Error(
      `DISPATCH_E2E_GITHUB_READ_THROUGH_URL must be ${wanted}, got ${JSON.stringify(value)}`
    );
  }
  return value;
}

/** Forwards a snippet's GraphQL read, `body` as the server sent it, to `endpoint`, and answers
 *  its status and body. The forward ends when the server's own request does (`signal`). */
async function readThrough(endpoint: string, body: string, signal: AbortSignal): Promise<Response> {
  const answer = await fetch(endpoint, {
    body,
    headers: { "Content-Type": "application/json" },
    method: "POST",
    signal,
  });
  return new Response(await answer.arrayBuffer(), {
    headers: { "Content-Type": answer.headers.get("Content-Type") ?? "application/json" },
    status: answer.status,
  });
}

/** The commit `ref` names in `repo` for a snippet's read: a commit it holds, or a branch of
 *  `branches` at its head; null for any other ref. */
function snippetCommit(repo: FakeRepo, ref: string): string | null {
  if (/^[0-9a-f]{40}$/.test(ref)) return heldCommits(repo).has(ref) ? ref : null;
  return (repo.branches ?? ["main"]).includes(ref) ? commitFor(repo) : null;
}

/** The answer to a GitHub snippet's GraphQL read (githubapp's FileAtRefs), as GitHub gave it for
 *  cybermonklabs/legion: each alias c<i> the commit its ref $e<i> names, null for none, with the
 *  file at $p<i> in that commit, and a null file with a NOT_FOUND error for a path it does not
 *  hold. A repository nobody seeded is GitHub's null repository with a NOT_FOUND error. */
function snippetAnswer(variables: Record<string, string>): Response {
  const repo = repos.get(`${variables.owner}/${variables.name}`);
  if (repo === undefined) {
    return Response.json({
      data: { repository: null },
      errors: [
        { message: "Could not resolve to a Repository", path: ["repository"], type: "NOT_FOUND" },
      ],
    });
  }
  const found: Record<string, unknown> = {};
  const errors: unknown[] = [];
  for (let index = 0; `e${index}` in variables; index++) {
    const alias = `c${index}`;
    const commit = snippetCommit(repo, variables[`e${index}`] ?? "");
    if (commit === null) {
      found[alias] = null;
      continue;
    }
    const path = variables[`p${index}`] ?? "";
    const text = repo.source_files?.[path];
    if (text === undefined) {
      errors.push({
        message: `Could not resolve file for path '${path}'.`,
        path: ["repository", alias, "file"],
        type: "NOT_FOUND",
      });
    }
    found[alias] = {
      file:
        text === undefined
          ? null
          : {
              object: {
                byteSize: Buffer.byteLength(text),
                isBinary: false,
                isTruncated: false,
                text,
              },
            },
      oid: commit,
    };
  }
  return Response.json(
    errors.length === 0 ? { data: { repository: found } } : { data: { repository: found }, errors }
  );
}

// FAKE_GITHUB_PORT, or with it unset port 0, so the OS chooses; the line at the end reports the
// port bound, which e2e/harness-start.ts reads.
const server = Bun.serve({
  hostname: "127.0.0.1",
  port: harnessPorts().fakeGithub.port,
  async fetch(request, server) {
    const url = new URL(request.url);
    if (request.method === "PUT" && url.pathname === "/__fixture/repos") {
      const seeded = (await request.json()) as Record<string, FakeRepo>;
      repos = new Map(Object.entries(seeded));
      checkRunReads = new Map();
      snippetReads = new Map();
      return Response.json({ ok: true });
    }

    if (request.method === "GET" && url.pathname === "/__fixture/requests") {
      return Response.json({
        check_runs: readsOf(checkRunReads),
        snippets: readsOf(snippetReads),
      });
    }

    const installation = url.pathname.match(/^\/repos\/([^/]+)\/([^/]+)\/installation$/);
    if (request.method === "GET" && installation !== null) {
      const repo = repos.get(`${installation[1]}/${installation[2]}`);
      // A repository nobody seeded, and one seeded as not installed on: both are GitHub's 404,
      // the answer the Go client reads as ErrNoInstallation.
      if (repo === undefined || repo.installation_missing === true) {
        return Response.json({ message: "Not Found" }, { status: 404 });
      }
      return Response.json({
        app_slug: "dispatch-e2e",
        id: repo.installation_id,
        permissions: permissionsOf(repo),
      });
    }

    if (
      request.method === "POST" &&
      /^\/app\/installations\/\d+\/access_tokens$/.test(url.pathname)
    ) {
      return Response.json(
        {
          expires_at: new Date(Date.now() + 60 * 60 * 1000).toISOString(),
          token: `ghs_fake_${url.pathname.split("/")[3]}`,
        },
        { status: 201 }
      );
    }

    if (request.method === "GET" && url.pathname === "/app/installations") {
      const installations = new Map<number, FakeRepo>();
      for (const repo of repos.values()) installations.set(repo.installation_id, repo);
      return Response.json(
        [...installations.values()].map((repo) => ({
          account: { login: "acme" },
          app_slug: "dispatch-e2e",
          id: repo.installation_id,
          permissions: permissionsOf(repo),
        }))
      );
    }

    if (request.method === "GET" && url.pathname === "/installation/repositories") {
      const installationId = Number(
        request.headers.get("Authorization")?.replace("Bearer ghs_fake_", "")
      );
      return Response.json({
        repositories: [...repos]
          .filter(([, repo]) => repo.installation_id === installationId)
          .map(([fullName]) => ({ full_name: fullName })),
      });
    }

    if (request.method === "POST" && url.pathname === "/graphql") {
      const body = await request.text();
      const read = JSON.parse(body) as { query?: string; variables?: Record<string, string> };
      if (read.query?.startsWith("query GitHubSnippet(") === true) {
        const variables = read.variables ?? {};
        countSnippetRead(variables);
        return readThroughURL === null
          ? snippetAnswer(variables)
          : readThrough(readThroughURL, body, request.signal);
      }
      return Response.json({
        data: {
          search: { issueCount: 0, nodes: [], pageInfo: { endCursor: "", hasNextPage: false } },
        },
      });
    }

    const workflowRuns = url.pathname.match(
      /^\/repos\/([^/]+)\/([^/]+)\/actions\/workflows\/[^/]+\/runs$/
    );
    if (request.method === "GET" && workflowRuns !== null) {
      if (!repos.has(`${workflowRuns[1]}/${workflowRuns[2]}`)) {
        return Response.json({ message: "Not Found" }, { status: 404 });
      }
      return Response.json({ total_count: 0, workflow_runs: [] });
    }

    // A commit's workflow runs (`actions/runs?head_sha=`), which the GitHub link joins to the
    // check runs by check suite for each run's workflow name and event.
    const commitWorkflowRuns = url.pathname.match(/^\/repos\/([^/]+)\/([^/]+)\/actions\/runs$/);
    if (request.method === "GET" && commitWorkflowRuns !== null) {
      const repo = repos.get(`${commitWorkflowRuns[1]}/${commitWorkflowRuns[2]}`);
      if (repo === undefined) {
        return Response.json({ message: "Not Found" }, { status: 404 });
      }
      const headSHA = url.searchParams.get("head_sha") ?? "";
      const runs = repo.workflow_runs?.[headSHA] ?? [];
      return Response.json({
        total_count: runs.length,
        workflow_runs: pageOf(runs, url).map((run) => ({ ...run, head_sha: headSHA })),
      });
    }

    // A seeded pull request answers as GitHub does. A stored pull request's attribution read is
    // skipped on a server error, leaving the row as seeded, so an unseeded one answers 500: a 404
    // would mark it unfetchable and change the delivery data under the test.
    const pull = url.pathname.match(/^\/repos\/([^/]+)\/([^/]+)\/pulls\/(\d+)$/);
    if (request.method === "GET" && pull !== null) {
      const seeded = repos.get(`${pull[1]}/${pull[2]}`)?.pulls?.[pull[3] ?? ""];
      if (seeded === undefined) {
        return Response.json({ message: "fixture has no pull request" }, { status: 500 });
      }
      return Response.json({
        base: { ref: seeded.base_ref ?? "main" },
        body: seeded.body ?? "",
        head: {
          ref: seeded.head_ref ?? `branch-${pull[3]}`,
          repo: { full_name: seeded.head_repo ?? `${pull[1]}/${pull[2]}` },
          sha: seeded.head_sha,
        },
        merged: seeded.merged ?? false,
        merge_commit_sha: seeded.merge_commit_sha ?? null,
        merged_at: seeded.merged_at ?? null,
        number: Number(pull[3]),
        state: seeded.state,
        title: seeded.title,
        updated_at: seeded.updated_at ?? "2026-01-01T00:00:00Z",
      });
    }

    // GitHub's issues read answers for a pull request too, as the issue every pull request is,
    // with a `pull_request` member that says so: a reference card asks it for a pull request's
    // address (`web/src/features/refs/Unfurl.tsx`) and reads its title and body. A seeded pull
    // request answers here; any other number falls through to the 404 at the end.
    const issue = url.pathname.match(/^\/repos\/([^/]+)\/([^/]+)\/issues\/(\d+)$/);
    if (request.method === "GET" && issue !== null) {
      const fullName = `${issue[1]}/${issue[2]}`;
      const seeded = repos.get(fullName)?.pulls?.[issue[3] ?? ""];
      if (seeded !== undefined) {
        const page = `https://github.com/${fullName}/pull/${issue[3]}`;
        return Response.json({
          body: seeded.body ?? null,
          html_url: page,
          number: Number(issue[3]),
          pull_request: {
            html_url: page,
            merged_at: seeded.merged_at ?? null,
            url: `https://api.github.com/repos/${fullName}/pulls/${issue[3]}`,
          },
          state: seeded.state,
          title: seeded.title,
          updated_at: seeded.updated_at ?? "2026-01-01T00:00:00Z",
        });
      }
    }

    const checkRuns = url.pathname.match(
      /^\/repos\/([^/]+)\/([^/]+)\/commits\/([^/]+)\/check-runs$/
    );
    if (request.method === "GET" && checkRuns !== null) {
      const fullName = `${checkRuns[1]}/${checkRuns[2]}`;
      const sha = checkRuns[3] ?? "";
      const repo = repos.get(fullName);
      if (repo === undefined) {
        return Response.json({ message: "Not Found" }, { status: 404 });
      }
      countCheckRunRead(fullName, sha);
      const fault = repo.check_run_faults?.[sha];
      if (fault !== undefined && "status" in fault) {
        return Response.json({ message: "Server Error" }, { status: fault.status });
      }
      if (fault !== undefined) {
        // Bun.serve closes a connection idle for 10 s, as long as Dispatch's own read deadline:
        // a held request lifts that bound, so Dispatch's deadline is what ends the wait.
        server.timeout(request, 0);
        await Bun.sleep(fault.hold_ms);
      }
      const runs = repo.check_runs?.[sha] ?? [];
      return Response.json({
        check_runs: pageOf(runs, url).map(
          ({ app_id, check_suite_id, completed_at, html_url, output, ...run }) => ({
            ...run,
            app: { id: app_id ?? 15368, slug: "github-actions" },
            check_suite: { id: check_suite_id },
            completed_at: completed_at ?? null,
            html_url: html_url ?? `https://github.com/${fullName}/runs/${run.id}`,
            output: output ?? { summary: null, title: null },
          })
        ),
        total_count: runs.length,
      });
    }

    // The pull requests GitHub names for a commit, which Dispatch reads through when a result
    // names a commit that is the head of no pull request it has an event for. It must match
    // before the bare `commits/{ref}` route below.
    const commitPulls = url.pathname.match(/^\/repos\/([^/]+)\/([^/]+)\/commits\/([^/]+)\/pulls$/);
    if (request.method === "GET" && commitPulls !== null) {
      const repo = repos.get(`${commitPulls[1]}/${commitPulls[2]}`);
      if (repo === undefined) {
        return Response.json({ message: "Not Found" }, { status: 404 });
      }
      const numbers = repo.commit_pulls?.[commitPulls[3] ?? ""] ?? [];
      return Response.json(
        numbers.flatMap((number) => {
          const seeded = repo.pulls?.[String(number)];
          if (seeded === undefined) return [];
          return [
            {
              base: { ref: seeded.base_ref ?? "main" },
              body: seeded.body ?? "",
              head: {
                ref: seeded.head_ref ?? `branch-${number}`,
                repo: { full_name: seeded.head_repo ?? `${commitPulls[1]}/${commitPulls[2]}` },
                sha: seeded.head_sha,
              },
              html_url: `https://github.com/${commitPulls[1]}/${commitPulls[2]}/pull/${number}`,
              merged: seeded.merged ?? false,
              merge_commit_sha: seeded.merge_commit_sha ?? null,
              merged_at: seeded.merged_at ?? null,
              number,
              state: seeded.state,
              title: seeded.title,
              updated_at: seeded.updated_at ?? "2026-01-01T00:00:00Z",
            },
          ];
        })
      );
    }

    // `compare/{base}...{head}`, of which Dispatch decodes only `status`: a branch that holds
    // the commit is `behind` it (`identical` when it is the branch's last commit), and one that
    // does not is `diverged`.
    const compare = url.pathname.match(/^\/repos\/([^/]+)\/([^/]+)\/compare\/(.+)$/);
    if (request.method === "GET" && compare !== null) {
      const repo = repos.get(`${compare[1]}/${compare[2]}`);
      const [base, head] = decodeURIComponent(compare[3] ?? "").split("...", 2);
      if (repo === undefined || base === undefined || head === undefined) {
        return Response.json({ message: "Not Found" }, { status: 404 });
      }
      const commits = repo.branch_commits?.[base] ?? [];
      const held = commits.indexOf(head);
      return Response.json({
        status: held === -1 ? "diverged" : held === commits.length - 1 ? "identical" : "behind",
      });
    }

    // The exact branch read a source's save makes (`git/ref/heads/{branch}`, a `/` in the name
    // percent-encoded by the Go client): a branch the repository was seeded with answers its ref
    // at the commit the commits read answers, and any other name 404, as GitHub does.
    const branchRef = url.pathname.match(/^\/repos\/([^/]+)\/([^/]+)\/git\/ref\/heads\/([^/]+)$/);
    if (request.method === "GET" && branchRef !== null) {
      const repo = repos.get(`${branchRef[1]}/${branchRef[2]}`);
      const branch = decodeURIComponent(branchRef[3] ?? "");
      if (repo === undefined || !(repo.branches ?? ["main"]).includes(branch)) {
        return Response.json({ message: "Not Found" }, { status: 404 });
      }
      return Response.json({
        object: { sha: commitFor(repo), type: "commit" },
        ref: `refs/heads/${branch}`,
      });
    }

    // As GitHub does: the bare sha for `Accept: application/vnd.github.sha` (what the Go
    // client's Ref asks for), the commit's JSON otherwise, and `422 No commit found for SHA`
    // for a commit the repository does not hold — the one answer HasCommit reads as absence.
    // Only a 40-hex ref can be refused: any other ref is a commit-ish, which a branch read asks
    // this route for, and answers the repository's head as it always has.
    const commit = url.pathname.match(/^\/repos\/([^/]+)\/([^/]+)\/commits\/([^/]+)$/);
    if (request.method === "GET" && commit !== null) {
      const repo = repos.get(`${commit[1]}/${commit[2]}`);
      if (repo === undefined) {
        return Response.json({ message: "Not Found" }, { status: 404 });
      }
      const ref = decodeURIComponent(commit[3] ?? "");
      const isSHA = /^[0-9a-f]{40}$/.test(ref);
      if (isSHA && !heldCommits(repo).has(ref)) {
        return Response.json({ message: `No commit found for SHA: ${ref}` }, { status: 422 });
      }
      const sha = isSHA ? ref : commitFor(repo);
      if (request.headers.get("Accept") === "application/vnd.github.sha") {
        return new Response(sha, { headers: { "Content-Type": "application/vnd.github.sha" } });
      }
      return Response.json({ sha });
    }

    // The architecture directory's subtree at a commit
    // (`git/trees/{sha}:.dispatch/architecture`, the ":" and "/" percent-encoded
    // by the Go client); a repository without the directory is GitHub's 404.
    const tree = url.pathname.match(/^\/repos\/([^/]+)\/([^/]+)\/git\/trees\/([^/]+)$/);
    if (request.method === "GET" && tree !== null) {
      const repo = repos.get(`${tree[1]}/${tree[2]}`);
      const dir = decodeURIComponent(tree[3] ?? "").split(":", 2)[1];
      if (repo === undefined || dir !== ARCHITECTURE_DIR) {
        return Response.json({ message: "Not Found" }, { status: 404 });
      }
      const files = repo.files ?? {};
      return Response.json({
        sha: `tree-${commitFor(repo)}`,
        truncated: false,
        tree: Object.keys(files).map((name) => ({
          path: name,
          mode: "100644",
          type: "blob",
          sha: `blob-${name}`,
          size: Buffer.byteLength(files[name] ?? ""),
        })),
      });
    }

    const blob = url.pathname.match(/^\/repos\/([^/]+)\/([^/]+)\/git\/blobs\/blob-(.+)$/);
    if (request.method === "GET" && blob !== null) {
      const content = repos.get(`${blob[1]}/${blob[2]}`)?.files?.[blob[3] ?? ""];
      if (content === undefined) {
        return Response.json({ message: "Not Found" }, { status: 404 });
      }
      return Response.json({
        content: Buffer.from(content).toString("base64"),
        encoding: "base64",
      });
    }

    const repository = url.pathname.match(/^\/repos\/([^/]+)\/([^/]+)$/);
    if (request.method === "GET" && repository !== null) {
      if (!request.headers.get("Authorization")?.startsWith("Bearer ghs_fake_")) {
        return Response.json({ message: "Requires authentication" }, { status: 401 });
      }
      if (!repos.has(`${repository[1]}/${repository[2]}`)) {
        return Response.json({ message: "Not Found" }, { status: 404 });
      }
      return Response.json({
        default_branch: repos.get(`${repository[1]}/${repository[2]}`)?.default_branch ?? "main",
        full_name: `${repository[1]}/${repository[2]}`,
      });
    }

    if (url.pathname === "/healthz") return Response.json({ ok: true });
    return new Response("not found", { status: 404 });
  },
});

console.log(`fake github listener on 127.0.0.1:${server.port}`);
