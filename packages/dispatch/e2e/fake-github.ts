import { createHash } from "node:crypto";

import {
  accessToken,
  addHold,
  authorizeDecision,
  authorizePage,
  changeUser,
  credentialOf,
  expireAccessTokens,
  fixtureResponse,
  installationRateHeaders,
  listHolds,
  type OAuthSeed,
  oauthState,
  providerFixture,
  type RepositoryArrival,
  recordArrival,
  releaseHold,
  revoke,
  seedOAuth,
  setRate,
  spendInstallationGraphql,
  spendUserCore,
  spendUserGraphql,
  userAnswer,
  userMayRead,
  userOfToken,
  userRateHeaders,
  waitForHolds,
} from "./fake-github-oauth";
import { harnessPorts } from "./harness-ports";

// Minimal GitHub App API for the architecture-source access check, the
// architecture importer, the delivery reconcile, the CI reconcile's head reads, the issue header's
// GitHub link, a reference card and the results read: the installation lookup, the
// installation-token mint, the repository read that proves the minted token works, the exact
// branch read a source's save makes, the commit/tree/blob reads a sync walks, the commits read
// whose 422 says a repository holds no such commit, empty delivery listings, and a seeded pull
// request, read as a pull request and as the issue GitHub also answers it as, with its head's check
// runs (each with its commit and the pull requests it lists), check suites and workflow runs, its
// commits, and the GraphQL read of a GitHub snippet. Tests seed per-repository state through
// /__fixture/repos and read /__fixture/requests for the check_runs counts by repository and
// commit, each snippet's file reads, and the paths counts of non-fixture GETs by pathname; a
// commit's check-suites read is counted under the route family `check_suites`, keyed
// `<owner>/<repo>@<sha>`, as every route below is. The server reaches this via
// DISPATCH_GITHUB_API_BASE.
//
// A commit's pull requests can name a pull request of another seeded repository (`commit_pulls`'
// `"owner/repo#n"`), as GitHub lists, for a fork's commit, the pull request of the fork's parent
// whose head that commit is, and a repository's read names the repository it is a fork of
// (`parent`); every pull request answers the repository it is in as
// `base.repo.full_name`. A pull request and its commits of a repository seeded as one the App is
// not installed on (`installation_missing`) answer an installation token 404 unless the repository
// is PUBLIC: GitHub answers a public repository's pull request to any installation's token, and
// hides a private one from the token of another account's installation.
//
// Every request outside the fixture routes is also counted by the dependency it reads (its route
// family, its key, its page and its attempt), which /__fixture/requests answers beside those
// counts, with the peak of requests in flight. A fixture can hold each request of a route for a
// delay (/__fixture/delays), answer a key a fault of its choosing a number of times
// (/__fixture/faults), and gate an installation's requests behind the first answer of a route
// (/__fixture/gate). None of them is set until a fixture sets it. A seed (PUT /__fixture/repos)
// and PUT /__fixture/requests clear every count.
//
// It is also the GitHub a person links an account at (e2e/fake-github-oauth.ts): the web flow
// at /login/oauth/*, which Dispatch reaches through DISPATCH_GITHUB_WEB_ORIGIN, GET /user, token
// revocation, each user's read authority, each repository's visibility, and every preview read's
// count by kind (file, visibility, proof) and by the token that made it, kept apart from the
// OAuth and installation-token bootstrap traffic, which `GET /__fixture/requests` counts on its
// own.
//
// A seeded pull request names its base repository (`FakePull.base_repo`, the pull request's own
// repository when unset), a seeded repository says whether it is a fork (`FakeRepo.fork`), and a
// repository can name commits GitHub no longer holds (`FakeRepo.gone_commits`), which its
// commit-pulls read and its commits read each answer 422, counted as any other answer.

const ARCHITECTURE_DIR = ".dispatch/architecture";

/** GitHub cuts a blob's GraphQL `text` at this many bytes and sets `isTruncated` for any larger
 *  blob (testdata/github-provider/graphql/README.md, "What the captures show"). */
const GRAPHQL_TEXT_LIMIT = 512_000;

/** The shape of a measured snippet answer, for the rate-limit headers every one carries. */
const publicAnswer = providerFixture("graphql/public-text-at-branch.live.json");
/** GitHub's answer to a read of a repository the token cannot see, the same as an absent one. */
const notVisible = providerFixture("graphql/private-not-visible-to-token.live.json");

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
  /** The repository the pull request is opened in, as GitHub's `base.repo.full_name`; the
   *  repository it is seeded under when unset. A parent repository's name here is how a fixture
   *  describes a fork's commit that GitHub names a parent's pull request for. */
  readonly base_repo?: string;
  readonly base_ref?: string;
  readonly updated_at?: string;
  readonly merge_commit_sha?: string;
  readonly merged_at?: string;
  readonly author?: string;
  readonly created_at?: string;
  readonly labels?: readonly string[];
  /** The messages of the pull request's commits, oldest first: what
   *  `GET /repos/{o}/{r}/pulls/{n}/commits` answers, a page of `per_page` at a time (`pageOf`).
   *  Unset, that read answers an empty list. */
  readonly messages?: readonly string[];
}

/** One check run of a commit, in the check suite `check_suite_id` names. GitHub always answers
 *  `completed_at`, `html_url` and `output`, so the fake does too: a run that leaves
 *  `completed_at` unset answers null, as a run not yet completed does, one that leaves
 *  `html_url` unset answers the run's page on github.com, and one that leaves `output` unset
 *  answers a null title and summary, as a GitHub Actions job does. A run that omits `app_id`
 *  names the GitHub Actions App (15368); a null `app_id` gives a null `app`. The fake answers
 *  `head_sha` with the commit requested. Each `pull_requests` number gives a minimal pull
 *  request (`listedPulls`), with base repository `pull_requests_base` or the run's own repository.
 *  An unset `pull_requests` gives an empty list, as for a fork's push. */
interface FakeCheckRun {
  readonly app_id?: number | null;
  readonly check_suite_id: number;
  readonly completed_at?: string | null;
  readonly conclusion: string | null;
  readonly html_url?: string;
  readonly id: number;
  readonly name: string;
  readonly output?: { readonly title: string | null; readonly summary: string | null };
  readonly status: string;
  readonly pull_requests?: readonly number[];
  readonly pull_requests_base?: string;
}

/** One check suite of a commit, as the check-suites read answers it: its App (`app_id`, GitHub
 *  Actions' 15368, slug `github-actions`, when unset; any other App answers the slug
 *  `app-<id>`), its head branch (null when unset), the pull requests it lists as a check run lists
 *  them (`FakeCheckRun`), how many runs it holds and when it last changed. */
interface FakeCheckSuite {
  readonly id: number;
  readonly status: string;
  readonly conclusion: string | null;
  readonly app_id?: number;
  readonly head_branch?: string | null;
  readonly pull_requests?: readonly number[];
  readonly pull_requests_base?: string;
  readonly latest_check_runs_count?: number;
  readonly updated_at?: string;
}

/** GitHub's minimal pull request, as a check run or a check suite of repository `own` lists each
 *  of `numbers`: its id, number and API URL, and its base and head branches with their
 *  repositories' names and API URLs. `base` is the base repository's full name, `own` where
 *  unset; a parent repository's pull request listed on a fork's suite names the parent here. */
function listedPulls(
  own: string,
  numbers: readonly number[] | undefined,
  base: string | undefined
) {
  const baseName = base ?? own;
  return (numbers ?? []).map((number) => ({
    base: {
      ref: "main",
      repo: {
        name: baseName.split("/")[1] ?? baseName,
        url: `https://api.github.com/repos/${baseName}`,
      },
    },
    head: {
      ref: `topic-${number}`,
      repo: { name: own.split("/")[1] ?? own, url: `https://api.github.com/repos/${own}` },
    },
    id: number,
    number,
    url: `https://api.github.com/repos/${baseName}/pulls/${number}`,
  }));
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

/** The single-PR and commit-pulls reads return the same complete GitHub object. The base
 *  repository defaults to `fullName` unless the fixture names another. */
function pullResponse(fullName: string, number: number, pull: FakePull) {
  return {
    base: {
      ref: pull.base_ref ?? "main",
      repo: { archived: false, full_name: pull.base_repo ?? fullName },
    },
    body: pull.body ?? "",
    created_at: pull.created_at ?? "2026-01-01T00:00:00Z",
    head: {
      ref: pull.head_ref ?? `branch-${number}`,
      repo: { full_name: pull.head_repo ?? fullName },
      sha: pull.head_sha,
    },
    html_url: `https://github.com/${fullName}/pull/${number}`,
    labels: (pull.labels ?? []).map((name) => ({ name })),
    merged: pull.merged ?? false,
    merge_commit_sha: pull.merge_commit_sha ?? null,
    merged_at: pull.merged_at ?? null,
    number,
    state: pull.state,
    title: pull.title,
    updated_at: pull.updated_at ?? "2026-01-01T00:00:00Z",
    user: { login: pull.author ?? "octocat" },
  };
}

/** One pull request GitHub names for a commit (`FakeRepo.commit_pulls`): a number of the
 *  repository asked, or `"owner/repo#n"`, pull request n of another seeded repository. */
type CommitPull = number | string;

/** The repository and number a commit-pulls entry names: `fullName`, the repository asked, for a
 *  number, and the named repository for `"owner/repo#n"`; undefined for a string of no such form,
 *  which the read leaves out as it leaves out a number with no seeded pull request. */
function commitPullOf(
  fullName: string,
  entry: CommitPull
): { readonly repo: string; readonly number: number } | undefined {
  if (typeof entry === "number") return { number: entry, repo: fullName };
  const named = /^([^/#]+\/[^/#]+)#(\d+)$/.exec(entry);
  if (named === null) return undefined;
  return { number: Number(named[2]), repo: named[1] ?? "" };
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
  /** Check suites keyed by commit sha, which the check-suites read pages as the check-runs read
   *  pages runs. A commit with none answers an empty list. */
  readonly check_suites?: Record<string, readonly FakeCheckSuite[]>;
  /** What the check-runs read of a commit does instead of answering at once, keyed by commit
   *  sha; a commit not here answers at once. */
  readonly check_run_faults?: Record<string, FakeCheckRunFault>;
  readonly workflows?: readonly string[];
  /** Workflow runs keyed by head sha. */
  readonly workflow_runs?: Record<string, readonly FakeWorkflowRun[]>;
  /** The repository's default branch; "main" when unset. */
  readonly default_branch?: string;
  /** The pull requests GitHub names for a commit, keyed by commit sha: what
   *  `GET /repos/{o}/{r}/commits/{sha}/pulls` answers. A number is a pull request of this
   *  repository, read from `pulls`; `"owner/repo#n"` is pull request n of another seeded
   *  repository, read from that repository's `pulls` and answered as in it, as GitHub names a
   *  fork's parent's pull request whose head is the fork's commit. */
  readonly commit_pulls?: Record<string, readonly CommitPull[]>;
  /** The commits each branch holds, keyed by branch name: what the compare read answers
   *  `behind` (or `identical`, for the last of them) about, and `diverged` about any other. */
  readonly branch_commits?: Record<string, readonly string[]>;
  /** Commits the repository holds with nothing else attached to them: what the commits read
   *  answers 200 for beside the commits the fields above imply. A fixture that wants a commit
   *  refused simply leaves it out of every one of them. */
  readonly commits?: readonly string[];
  /** Commits GitHub no longer holds, whatever field above names them: the commits read and the
   *  commit-pulls read of each answer `422 No commit found for SHA`, as GitHub answers a commit a
   *  force-push left unreachable and its garbage collection removed. */
  readonly gone_commits?: readonly string[];
  /** Whether the repository is a fork, as the repository read's `fork` answers it; false when
   *  unset. */
  readonly fork?: boolean;
  /** A repository Dispatch's App is not installed on: the installation lookup is GitHub's 404, so
   *  the server can reach no installation token for it, and a user's token, which GitHub limits to
   *  the App's installations beside public repositories, reads it only where it is PUBLIC. The
   *  token of another repository's installation reads its pull requests and their commits only
   *  where it is PUBLIC too (`hiddenFromInstallation`). */
  readonly installation_missing?: boolean;
  /** The webhook events the App's installation on the repository subscribes to, as GitHub's
   *  installation object lists them (`events`): `["repository"]` unless a row names another list,
   *  `[]` for a repository whose installation sends Dispatch no repository event. */
  readonly installation_events?: readonly string[];
  /** Files of the repository by path, which a GitHub snippet's GraphQL read
   *  (`query GitHubSnippet`) answers in each commit a ref of it names: a commit the repository
   *  holds, or a branch of `branches`, at the repository's head. Any other ref names nothing, as
   *  on GitHub, so Dispatch can tell a branch whose name holds a `/` from the path after it. */
  readonly source_files?: Record<string, string>;
  /** Paths of `source_files` GitHub reads as binary: `isBinary` true and `text` null, as
   *  graphql/public-binary-blob.live.json. */
  readonly binary_files?: readonly string[];
  /** What a read that selects `visibility` gets: GitHub's own value, or `omit` for an answer that
   *  leaves the field out and `null` for one that answers null, as the two mutated fixtures do
   *  (graphql/repository-visibility-absent.mutated.json, -null.mutated.json). Unset is `omit`: a
   *  row that wants lines names the visibility it means. */
  readonly visibility?: "PUBLIC" | "PRIVATE" | "INTERNAL" | "omit" | "null";
  /** The repository's numeric id (a webhook's `repository.id`, GraphQL `databaseId`) and node id
   *  (`repository.node_id`, GraphQL `id`); each derived from the name when unset. */
  readonly database_id?: number;
  readonly node_id?: string;
  /** The repository this one is a fork of, as GitHub's `parent` of `GET /repos/{o}/{r}` names it;
   *  unset for a repository that is no fork. Dispatch takes a pull request of another repository
   *  that a commit's pull requests name as the fork's parent's only where it is this one. */
  readonly parent?: string;
}

/** The numeric id GitHub gives `fullName`, or the one its fixture names: what a webhook names the
 *  repository by, so an event row names the repository the snippet read. */
function databaseIdOf(fullName: string, repo: FakeRepo): number {
  if (repo.database_id !== undefined) return repo.database_id;
  const digest = createHash("sha256").update(fullName).digest();
  return 100_000_000 + (digest.readUInt32BE(0) % 900_000_000);
}

function nodeIdOf(fullName: string, repo: FakeRepo): string {
  return repo.node_id ?? `R_e2e${createHash("sha256").update(fullName).digest("hex").slice(0, 12)}`;
}

/** Deterministic commit sha for a repository's current files. */
function commitFor(repo: FakeRepo): string {
  const hasher = new Bun.CryptoHasher("sha1");
  hasher.update(JSON.stringify(repo.files ?? {}));
  return hasher.digest("hex");
}

/** Every commit a repository holds, which the commits read answers 200 for: each commit the
 *  fixture attaches something to — an explicit empty commit-pulls list or an entry naming one
 *  of this repository's pulls, a pull request's head, a branch commit, a check run or a workflow
 *  run — plus the commit `files` derives and the bare `commits`, less `gone_commits`. An entry
 *  of another repository (`"owner/repo#n"`) does not by itself make the commit held here. */
function heldCommits(repo: FakeRepo): Set<string> {
  const held = new Set([
    commitFor(repo),
    ...Object.entries(repo.commit_pulls ?? {})
      .filter(([, pulls]) => pulls.length === 0 || pulls.some((pull) => typeof pull === "number"))
      .map(([sha]) => sha),
    ...Object.values(repo.pulls ?? {}).map((pull) => pull.head_sha),
    ...Object.values(repo.branch_commits ?? {}).flat(),
    ...Object.keys(repo.check_runs ?? {}),
    ...Object.keys(repo.check_suites ?? {}),
    ...Object.keys(repo.workflow_runs ?? {}),
    ...(repo.commits ?? []),
  ]);
  for (const gone of repo.gone_commits ?? []) held.delete(gone);
  return held;
}

/** The permissions an installation reports for a repository, in both installation answers. */
function permissionsOf(repo: FakeRepo): Record<string, string | undefined> {
  return { actions: repo.actions, contents: repo.contents, pull_requests: repo.pull_requests };
}

/** The events an installation subscribes to, in both installation answers. */
function eventsOf(repo: FakeRepo): readonly string[] {
  return repo.installation_events ?? ["repository"];
}

/** Whether GitHub hides `repo`'s pull requests from `request`'s credential: an installation token
 *  (`credentialOf`) asking a repository the App is not installed on, which is therefore another
 *  account's installation's token there, gets GitHub's 404 unless the repository is PUBLIC, which
 *  any installation token reads. Every other credential is answered as it was. */
function hiddenFromInstallation(repo: FakeRepo | undefined, request: Request): boolean {
  return (
    repo?.installation_missing === true &&
    repo.visibility !== "PUBLIC" &&
    credentialOf(request.headers.get("Authorization")).token === "installation"
  );
}

// "owner/repo" → its installation; a missing repository answers 404 (App not
// installed).
let repos = new Map<string, FakeRepo>();

// "owner/repo" → commit sha → how many check-runs reads (one a page) the fake has answered for
// that commit since the last seed, faulted ones included. GET /__fixture/requests answers it as
// `check_runs: {"owner/repo": {"<sha>": <count>}}`, beside `paths: {"<pathname>": <count>}`, the
// count of each non-fixture GET by pathname. Every PUT /__fixture/repos and PUT /__fixture/requests
// empties both.
let checkRunReads = new Map<string, Map<string, number>>();
let pathReads: Record<string, number> = {};

function countCheckRunRead(repo: string, sha: string): void {
  const commits = checkRunReads.get(repo) ?? new Map<string, number>();
  commits.set(sha, (commits.get(sha) ?? 0) + 1);
  checkRunReads.set(repo, commits);
}

// "owner/repo" → blob → how many GraphQL reads of a GitHub snippet the fake has answered or
// forwarded for that blob (what a link names after `blob/`, its first candidate's ref and path
// joined) since the last seed. GET /__fixture/requests answers it as `snippets`, and every PUT
// /__fixture/repos and PUT /__fixture/requests empties it.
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

/** Every read of a repository's files or authority, over GraphQL or REST, as it arrived: recorded
 *  before its credential is checked or a bucket charged (`RepositoryArrival`), so an attempt the
 *  fake refused counts as surely as one it answered, and each issued token is named by its numeric
 *  user and sequence, never its value. `GET /__fixture/requests` answers them as `previews`, in
 *  arrival order, and every PUT /__fixture/repos and PUT /__fixture/requests empties them. */
let previewReads: RepositoryArrival[] = [];

/** The installation lookups, the App's installations list and the installation-token mints, kept
 *  apart from the preview reads they enable: none of them is a preview read. */
let bootstrap = { installation_lookup: 0, installations_list: 0, token_mint: 0 };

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

/** The repository fields a read selects beside its aliases: GraphQL answers what a query asks,
 *  so a read that asks for no `visibility` gets none. */
function selectedFields(query: string): { id: boolean; databaseId: boolean; visibility: boolean } {
  const selection = query.slice(query.indexOf("repository("));
  return {
    databaseId: /\bdatabaseId\b/.test(selection),
    id: /[{\s]id[\s}]/.test(selection),
    visibility: /\bvisibility\b/.test(selection),
  };
}

/** GitHub's answer to a read of a repository the token cannot see, or one that does not exist:
 *  the same NOT_FOUND at `["repository"]` (graphql/private-not-visible-to-token.live.json), which
 *  is no evidence of visibility, with the rate headers of the bucket the read was charged to. */
function notVisibleAnswer(fullName: string, rate: Readonly<Record<string, string>>): Response {
  const body = notVisible.body as { errors: { message: string }[] };
  return fixtureResponse(
    notVisible,
    {
      ...body,
      errors: body.errors.map((error) => ({
        ...error,
        message: `Could not resolve to a Repository with the name '${fullName}'.`,
      })),
    },
    rate
  );
}

/** The answer to a repository read (githubapp's FileAtRefs, or a proof read that selects the
 *  repository alone), as GitHub gave it for cybermonklabs/legion: the repository's `id`,
 *  `databaseId` and `visibility` where the query selects them, and each alias c<i> the commit its
 *  ref $e<i> names, null for none, with the file at $p<i> in that commit, a null file with a
 *  NOT_FOUND error for a path it does not hold, a binary blob with null text, and a text over
 *  GitHub's GraphQL limit cut there and marked truncated; with the rate headers of the bucket the
 *  read was charged to (the numeric user's, or the App installation's). */
function repositoryAnswer(
  fullName: string,
  repo: FakeRepo,
  query: string,
  variables: Record<string, string>,
  rate: Readonly<Record<string, string>>
): Response {
  const fields = selectedFields(query);
  const found: Record<string, unknown> = {};
  if (fields.id) found.id = nodeIdOf(fullName, repo);
  if (fields.databaseId) found.databaseId = databaseIdOf(fullName, repo);
  if (fields.visibility && repo.visibility !== undefined && repo.visibility !== "omit") {
    found.visibility = repo.visibility === "null" ? null : repo.visibility;
  }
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
    const byteSize = text === undefined ? 0 : Buffer.byteLength(text);
    const binary = repo.binary_files?.includes(path) ?? false;
    found[alias] = {
      file:
        text === undefined
          ? null
          : {
              object: {
                byteSize,
                isBinary: binary,
                isTruncated: !binary && byteSize > GRAPHQL_TEXT_LIMIT,
                text: binary
                  ? null
                  : Buffer.from(text).subarray(0, GRAPHQL_TEXT_LIMIT).toString("utf8"),
              },
            },
      oid: commit,
    };
  }
  const body =
    errors.length === 0 ? { data: { repository: found } } : { data: { repository: found }, errors };
  return fixtureResponse(publicAnswer, body, rate);
}

/** A GraphQL read of one repository: recorded as it arrives (`RepositoryArrival`), before its
 *  credential or quota is checked; then charged to the bucket of the numeric user whose token made
 *  it (or the App's installation) and answered as that token may read it — a user token reads only
 *  what its user may read or a PUBLIC repository, and a token this fake did not issue, that lapsed
 *  or that was revoked is GitHub's 401 — and, while a row holds reads of the repository
 *  (`repository` holds), answered only once released, with the answer as of its arrival: a read
 *  GitHub answered before a change of visibility still says what GitHub said then. */
async function repositoryRead(
  request: Request,
  query: string,
  variables: Record<string, string>,
  body: string
): Promise<Response> {
  const fullName = `${variables.owner}/${variables.name}`;
  const fileRead = query.includes("object(expression:");
  const authorization = request.headers.get("Authorization");
  const credential = credentialOf(authorization);
  const arrival = recordArrival({
    ...credential,
    blob: fileRead ? `${variables.e0}/${variables.p0}` : undefined,
    kind: fileRead ? "file" : credential.user_id === undefined ? "visibility" : "proof",
    outcome: "answered",
    repo: fullName,
    transport: "graphql",
  });
  previewReads.push(arrival);
  const snippetQuery = query.startsWith("query GitHubSnippet(");
  if (snippetQuery) countSnippetRead(variables);
  if (snippetQuery && readThroughURL !== null)
    return readThrough(readThroughURL, body, request.signal);
  const answer = repositoryAnswerFor(fullName, query, variables, authorization, arrival);
  // Bun.serve closes a connection idle for 10 s; a held read lifts that bound, so Dispatch's own
  // read deadline is what ends the wait.
  server.timeout(request, 0);
  await waitForHolds("repository", { login: credential.login, repo: fullName });
  return answer;
}

/** What GitHub answers a GraphQL repository read made with `authorization`, setting the arrival's
 *  outcome: the refusal of a credential that is no live token, a rate-limit refusal, the
 *  repository where the credential may read it, or GitHub's NOT_FOUND. */
function repositoryAnswerFor(
  fullName: string,
  query: string,
  variables: Record<string, string>,
  authorization: string | null,
  arrival: RepositoryArrival
): Response {
  const user = arrival.token === "installation" ? undefined : userOfToken(authorization);
  if (arrival.token !== "installation" && user === undefined) {
    arrival.outcome = "bad_credentials";
    return Response.json(
      { documentation_url: "https://docs.github.com/graphql", message: "Bad credentials" },
      { status: 401 }
    );
  }
  const repo = repos.get(fullName);
  const limited =
    user !== undefined
      ? spendUserGraphql(user.state)
      : repo === undefined
        ? undefined
        : spendInstallationGraphql(repo.installation_id);
  if (limited !== undefined) {
    arrival.outcome = "rate_limited";
    return limited;
  }
  const rate =
    user !== undefined
      ? userRateHeaders(user.state, "graphql")
      : repo === undefined
        ? {}
        : installationRateHeaders(repo.installation_id);
  // Any user token reads a PUBLIC repository, as on GitHub. The App reads only where it is
  // installed, and so does a user's token of it beyond PUBLIC ones: GitHub limits a GitHub App's
  // user access token to the repositories both its user and the App's installations reach.
  const readable =
    repo !== undefined &&
    (user === undefined
      ? repo.installation_missing !== true
      : repo.visibility === "PUBLIC" ||
        (repo.installation_missing !== true && userMayRead(user.state, fullName)));
  if (!readable) {
    arrival.outcome = "not_visible";
    return notVisibleAnswer(fullName, rate);
  }
  return repositoryAnswer(fullName, repo, query, variables, rate);
}

/** What GitHub answers `GET /repos/{owner}/{repo}` made with `authorization`, setting the
 *  arrival's outcome as `repositoryAnswerFor` sets a GraphQL read's. */
function restRepositoryAnswer(
  fullName: string,
  authorization: string | null,
  arrival: RepositoryArrival
): Response {
  if (arrival.token === "unknown" || arrival.token === "none") {
    arrival.outcome = "requires_authentication";
    return Response.json({ message: "Requires authentication" }, { status: 401 });
  }
  const reader = arrival.token === "installation" ? undefined : userOfToken(authorization);
  if (arrival.token !== "installation" && reader === undefined) {
    arrival.outcome = "bad_credentials";
    return Response.json(
      { documentation_url: "https://docs.github.com/rest", message: "Bad credentials" },
      { status: 401 }
    );
  }
  if (reader !== undefined) {
    const limited = spendUserCore(reader.state);
    if (limited !== undefined) {
      arrival.outcome = "rate_limited";
      return limited;
    }
  }
  const repo = repos.get(fullName);
  const rate = reader === undefined ? {} : userRateHeaders(reader.state, "core");
  const readable =
    repo !== undefined &&
    (repo.visibility === "PUBLIC" ||
      (repo.installation_missing !== true &&
        (reader === undefined || userMayRead(reader.state, fullName))));
  if (!readable) {
    arrival.outcome = "not_visible";
    return Response.json({ message: "Not Found" }, { headers: rate, status: 404 });
  }
  const visible =
    repo.visibility !== undefined && repo.visibility !== "omit" && repo.visibility !== "null";
  return Response.json(
    {
      default_branch: repo.default_branch ?? "main",
      fork: repo.parent !== undefined || repo.fork === true,
      full_name: fullName,
      id: databaseIdOf(fullName, repo),
      node_id: nodeIdOf(fullName, repo),
      ...(reader === undefined ? {} : { permissions: { pull: true } }),
      ...(repo.parent === undefined ? {} : { parent: { full_name: repo.parent } }),
      ...(visible
        ? { private: repo.visibility !== "PUBLIC", visibility: repo.visibility?.toLowerCase() }
        : {}),
    },
    { headers: rate }
  );
}

/** The dependency one request reads, keyed as Dispatch's results read keys it: a repository and a
 *  commit for a commit's pull requests and check runs, a repository and a number for a pull
 *  request and its commits, a repository and the two sides of a comparison, a repository for its
 *  installation and repository reads, and an installation id for the installation's grant and
 *  token. `page` is the page asked for, 1 for a route that has no pages. */
interface RequestKey {
  readonly route: string;
  readonly key: string;
  readonly page: number;
}

/** The route family, key and page of one request, by the first rule below whose pattern matches
 *  the path after the repository. */
function requestKeyOf(method: string, url: URL): RequestKey {
  const path = url.pathname;
  const page = Math.max(1, Number(url.searchParams.get("page") ?? 1) || 1);
  const app = path.match(/^\/app\/installations\/(\d+)(\/access_tokens)?$/);
  if (app !== null) {
    const route = app[2] === undefined ? "installation_grant" : "access_token";
    return { key: app[1] ?? "", page: 1, route };
  }
  if (path === "/app/installations") return { key: "app", page: 1, route: "installations" };
  if (path === "/installation/repositories") {
    return { key: "token", page, route: "installation_repositories" };
  }
  if (method === "POST" && path === "/graphql")
    return { key: "graphql", page: 1, route: "graphql" };
  const repository = path.match(/^\/repos\/([^/]+)\/([^/]+)(\/.*)?$/);
  if (repository === null) return { key: path, page: 1, route: "other" };
  const repo = `${repository[1]}/${repository[2]}`;
  const rest = repository[3] ?? "";
  const rules: readonly [RegExp, string, (match: RegExpMatchArray) => string, boolean][] = [
    [/^\/installation$/, "installation", () => repo, false],
    [/^\/actions\/workflows\/([^/]+)\/runs$/, "workflow_runs", (m) => `${repo}:${m[1]}`, true],
    [
      /^\/actions\/runs$/,
      "commit_workflow_runs",
      () => `${repo}@${url.searchParams.get("head_sha") ?? ""}`,
      true,
    ],
    [/^\/pulls\/(\d+)\/commits$/, "pull_commits", (m) => `${repo}#${m[1]}`, true],
    [/^\/pulls\/(\d+)$/, "pull", (m) => `${repo}#${m[1]}`, false],
    [/^\/issues\/(\d+)$/, "issue", (m) => `${repo}#${m[1]}`, false],
    [/^\/commits\/([^/]+)\/check-runs$/, "check_runs", (m) => `${repo}@${m[1]}`, true],
    [/^\/commits\/([^/]+)\/check-suites$/, "check_suites", (m) => `${repo}@${m[1]}`, true],
    [/^\/commits\/([^/]+)\/pulls$/, "commit_pulls", (m) => `${repo}@${m[1]}`, false],
    [/^\/compare\/(.+)$/, "compare", (m) => `${repo}:${decodeURIComponent(m[1] ?? "")}`, false],
    [
      /^\/git\/ref\/heads\/([^/]+)$/,
      "branch_ref",
      (m) => `${repo}:${decodeURIComponent(m[1] ?? "")}`,
      false,
    ],
    [/^\/commits\/([^/]+)$/, "commit", (m) => `${repo}@${decodeURIComponent(m[1] ?? "")}`, false],
    [/^\/git\/trees\/([^/]+)$/, "tree", (m) => `${repo}:${decodeURIComponent(m[1] ?? "")}`, false],
    [/^\/git\/blobs\/([^/]+)$/, "blob", (m) => `${repo}:${m[1]}`, false],
    [/^$/, "repository", () => repo, false],
  ];
  for (const [pattern, route, keyOf, paged] of rules) {
    const match = rest.match(pattern);
    if (match !== null) return { key: keyOf(match), page: paged ? page : 1, route };
  }
  return { key: `${repo}${rest}`, page: 1, route: "other" };
}

/** Where one request stood against the gate when it reached the fake (`FakeGate`): before the gate
 *  fired, the one request that fired it, held from the firing until the release, or after the
 *  release. */
type GatePhase = "before" | "fired" | "held" | "after_release";

/** One request of GitHub's API the fake answered, every route but `/__fixture/*` and `/healthz`:
 *  its route family and key (`requestKeyOf`), its page, its attempt at that key and page (a
 *  request is the next attempt of the one before it only where that one was answered 502 or 504,
 *  or its caller went away first, the answers Dispatch's GitHub reads retry), the installation
 *  whose token it carried, when it reached the fake and when the fake answered it (milliseconds
 *  since the epoch), the delay it was held for, whether a fault or the gate answered it, its gate
 *  phase, and whether its caller went away before the answer. The token itself is never kept. */
interface AnsweredRequest {
  readonly seq: number;
  readonly method: string;
  readonly route: string;
  readonly key: string;
  readonly page: number;
  readonly attempt: number;
  readonly installation: number | null;
  readonly t0: number;
  readonly delay_ms: number;
  readonly gate: GatePhase | null;
  status: number;
  t1: number;
  fault: boolean;
  aborted: boolean;
}

/** The counts of one key of one route: its requests, its fetches (a first page asked for at a
 *  first attempt, so a key read again later is a second fetch, and a retry or a later page is
 *  part of the fetch before it), its answers by status, its requests by page, and the most
 *  attempts any one page took. */
interface KeyCounts {
  requests: number;
  fetches: number;
  statuses: Record<string, number>;
  pages: Record<string, number>;
  most_attempts: number;
}

/** A fault a fixture sets (`PUT /__fixture/faults`): each request of `route` whose key is `key`,
 *  or any key of the repository `repo` (`owner/repo`), or any key of the route when both are
 *  unset, is answered `status` with `body` (GitHub's error body when unset) and `headers`, the
 *  first `count` times for each key, and as the fixture's repositories say after that. */
interface FakeFault {
  readonly route: string;
  readonly key?: string;
  readonly repo?: string;
  readonly status: number;
  readonly count: number;
  readonly body?: unknown;
  readonly headers?: Record<string, string>;
}

/** A gate a fixture sets (`PUT /__fixture/gate`) on the requests carrying the token of
 *  `installation`: the first of them to `route` is answered `status` with `body` and `headers`,
 *  and every one of them that arrives after that waits until `POST /__fixture/gate/release`, then
 *  is answered as it would have been. A fault (`FakeFault`) that matches a request the gate would
 *  hold answers it at once instead, and it waits for nothing. A request that arrives after the
 *  release is answered at once and counted as such (`after_release`), so a fixture that
 *  releases once its caller has recorded the first answer reads how many requests its caller
 *  sent after it. */
interface FakeGate {
  readonly installation: number;
  readonly route: string;
  readonly status: number;
  readonly body?: unknown;
  readonly headers?: Record<string, string>;
}

// The accounting of every request /__fixture/requests answers beside checkRunReads, emptied with it
// by every PUT /__fixture/repos and by PUT /__fixture/requests. The log keeps the first
// `answeredLogLimit` requests and counts the rest it drops, so a long-lived harness holds a bounded
// list; the counts by key hold one entry per key.
const answeredLogLimit = 50_000;
let answeredLog: AnsweredRequest[] = [];
let answeredDropped = 0;
let answeredSeq = 0;
let keyCounts = new Map<string, Map<string, KeyCounts>>();
let lastAnswers = new Map<string, AnsweredRequest>();
const inFlight = new Map<string, number>();
let peakInFlight = new Map<string, number>();

// What a fixture set: a delay in milliseconds for each route, the faults and what each has spent
// for each key, and the gate. All three are empty until a fixture sets them, and no seed resets
// them.
let delays = new Map<string, number>();
let faults: readonly FakeFault[] = [];
let faultsSpent = new Map<string, number>();
let gate:
  | {
      readonly spec: FakeGate;
      fired: { readonly key: string; readonly at: number } | null;
      released: boolean;
      readonly release: () => void;
      readonly opened: Promise<void>;
    }
  | undefined;

function forgetRequests(): void {
  checkRunReads = new Map();
  snippetReads = new Map();
  previewReads = [];
  bootstrap = { installation_lookup: 0, installations_list: 0, token_mint: 0 };
  pathReads = {};
  answeredLog = [];
  answeredDropped = 0;
  keyCounts = new Map();
  lastAnswers = new Map();
  peakInFlight = new Map(inFlight);
}

function now(): number {
  return performance.timeOrigin + performance.now();
}

/** The fault that answers a request of `at`, spending one of its answers for that key, or
 *  undefined. */
function spendFault(at: RequestKey): FakeFault | undefined {
  for (const [index, fault] of faults.entries()) {
    if (fault.route !== at.route) continue;
    if (fault.key !== undefined && fault.key !== at.key) continue;
    if (
      fault.repo !== undefined &&
      at.key !== fault.repo &&
      !["@", "#", ":"].some((mark) => at.key.startsWith(`${fault.repo}${mark}`))
    ) {
      continue;
    }
    const spent = faultsSpent.get(`${index} ${at.key}`) ?? 0;
    if (spent >= fault.count) continue;
    faultsSpent.set(`${index} ${at.key}`, spent + 1);
    return fault;
  }
  return undefined;
}

function bump(counts: Map<string, number>, name: string, by: number): number {
  const next = (counts.get(name) ?? 0) + by;
  counts.set(name, next);
  return next;
}

/** Answers one request of GitHub's API through `answer`, the fake's own answer, and counts it:
 *  the delay a fixture set for its route first; then the gate's answer for the request that fires
 *  it, or a fault that matches the request; and else, for a request the gate holds, the wait for
 *  the release, then the fake's answer. */
async function answerCounted(
  request: Request,
  server: { timeout(request: Request, seconds: number): void },
  answer: () => Promise<Response>
): Promise<Response> {
  const url = new URL(request.url);
  const at = requestKeyOf(request.method, url);
  // The installation whose token the request carries (`Bearer ghs_fake_<id>`, the token the mint
  // below answers), or null; the token itself is never kept.
  const token = request.headers.get("Authorization")?.match(/^Bearer ghs_fake_(\d+)$/)?.[1];
  const installation = token === undefined ? null : Number(token);
  const last = lastAnswers.get(`${at.route} ${at.key} ${at.page}`);
  const retried =
    last !== undefined &&
    last.t1 > 0 &&
    (last.status === 502 || last.status === 504 || last.aborted);
  const delay = delays.get(at.route) ?? 0;
  let phase: GatePhase | null = null;
  if (gate !== undefined && installation === gate.spec.installation) {
    if (gate.released) phase = "after_release";
    else if (gate.fired !== null) phase = "held";
    else if (at.route === gate.spec.route) phase = "fired";
    else phase = "before";
    if (phase === "fired") gate.fired = { at: now(), key: at.key };
  }
  const record: AnsweredRequest = {
    aborted: false,
    attempt: retried && last !== undefined ? last.attempt + 1 : 1,
    delay_ms: delay,
    fault: false,
    gate: phase,
    installation,
    key: at.key,
    method: request.method,
    page: at.page,
    route: at.route,
    seq: ++answeredSeq,
    status: 0,
    t0: now(),
    t1: 0,
  };
  lastAnswers.set(`${at.route} ${at.key} ${at.page}`, record);
  if (answeredLog.length < answeredLogLimit) answeredLog.push(record);
  else answeredDropped++;
  const routes = keyCounts.get(at.route) ?? new Map<string, KeyCounts>();
  keyCounts.set(at.route, routes);
  const counts = routes.get(at.key) ?? {
    fetches: 0,
    most_attempts: 0,
    pages: {},
    requests: 0,
    statuses: {},
  };
  routes.set(at.key, counts);
  counts.requests++;
  if (at.page === 1 && record.attempt === 1) counts.fetches++;
  counts.pages[String(at.page)] = (counts.pages[String(at.page)] ?? 0) + 1;
  counts.most_attempts = Math.max(counts.most_attempts, record.attempt);
  for (const name of ["*", at.route]) {
    const open = bump(inFlight, name, 1);
    peakInFlight.set(name, Math.max(peakInFlight.get(name) ?? 0, open));
  }
  let response: Response;
  try {
    if (delay > 0 || phase === "held") server.timeout(request, 0);
    if (delay > 0) await Bun.sleep(delay);
    const faulted = phase === "fired" ? gate?.spec : spendFault(at);
    if (faulted !== undefined) {
      record.fault = true;
      response = Response.json(faulted.body ?? { message: "Server Error" }, {
        headers: faulted.headers,
        status: faulted.status,
      });
    } else {
      if (phase === "held" && gate !== undefined) await gate.opened;
      response = await answer();
    }
  } finally {
    for (const name of ["*", at.route]) bump(inFlight, name, -1);
  }
  record.status = response.status;
  record.aborted = request.signal.aborted;
  record.t1 = now();
  counts.statuses[String(response.status)] = (counts.statuses[String(response.status)] ?? 0) + 1;
  return response;
}

/** What GET /__fixture/requests answers beside `check_runs`: the counts of every key of every
 *  route, the totals, the peak of requests in flight at once (`*` for every route together), the
 *  delays, faults and gate the fixture set, and the log of each request. */
function answeredRequests(): Record<string, unknown> {
  const routes: Record<string, Record<string, KeyCounts>> = {};
  const totals: Record<string, { requests: number; fetches: number; keys: number }> = {};
  let requests = 0;
  let fetches = 0;
  for (const [route, keys] of keyCounts) {
    routes[route] = Object.fromEntries(keys);
    const total = { fetches: 0, keys: keys.size, requests: 0 };
    for (const counts of keys.values()) {
      total.requests += counts.requests;
      total.fetches += counts.fetches;
    }
    totals[route] = total;
    requests += total.requests;
    fetches += total.fetches;
  }
  return {
    delays_ms: Object.fromEntries(delays),
    faults,
    gate: gate === undefined ? null : { ...gate.spec, fired: gate.fired, released: gate.released },
    log: answeredLog,
    log_dropped: answeredDropped,
    peak_in_flight: Object.fromEntries(peakInFlight),
    routes,
    totals: { fetches, requests, routes: totals },
  };
}

/** The fake's own answer to one request: its fixture routes, and the routes of GitHub's API, which
 *  the listener below answers through `answerCounted`. `server` is the listener, whose idle bound a
 *  held answer lifts. */
const fake = {
  async answer(
    request: Request,
    server: { timeout(request: Request, seconds: number): void }
  ): Promise<Response> {
    const url = new URL(request.url);
    if (request.method === "PUT" && url.pathname === "/__fixture/repos") {
      const seeded = (await request.json()) as Record<string, FakeRepo>;
      repos = new Map(Object.entries(seeded));
      forgetRequests();
      return Response.json({ ok: true });
    }

    // A change of one seeded repository (its visibility, its files) that keeps every count, as a
    // repository changes on GitHub while Dispatch keeps reading it; and its deletion.
    const changed = url.pathname.match(/^\/__fixture\/repos\/([^/]+)\/([^/]+)$/);
    if ((request.method === "PATCH" || request.method === "DELETE") && changed !== null) {
      const fullName = `${changed[1]}/${changed[2]}`;
      const repo = repos.get(fullName);
      if (repo === undefined) {
        return Response.json({ error: `no seeded repository ${fullName}` }, { status: 404 });
      }
      if (request.method === "DELETE") repos.delete(fullName);
      else repos.set(fullName, { ...repo, ...((await request.json()) as Partial<FakeRepo>) });
      return Response.json({ ok: true });
    }

    // A rename or a transfer: the repository answers under its new full name alone, keeping its
    // numeric and node ids, as GitHub keeps them, and its old name names nothing.
    if (request.method === "POST" && url.pathname === "/__fixture/repos/rename") {
      const { from, to } = (await request.json()) as { from: string; to: string };
      const repo = repos.get(from);
      if (repo === undefined)
        return Response.json({ error: `no seeded repository ${from}` }, { status: 404 });
      repos.delete(from);
      repos.set(to, {
        ...repo,
        database_id: databaseIdOf(from, repo),
        node_id: nodeIdOf(from, repo),
      });
      return Response.json({ ok: true });
    }

    if (request.method === "GET" && url.pathname === "/__fixture/requests") {
      return Response.json({
        bootstrap,
        check_runs: readsOf(checkRunReads),
        previews: previewReads,
        repositories: Object.fromEntries(
          [...repos].map(([fullName, repo]) => [
            fullName,
            { database_id: databaseIdOf(fullName, repo), node_id: nodeIdOf(fullName, repo) },
          ])
        ),
        snippets: readsOf(snippetReads),
        ...answeredRequests(),
        paths: pathReads,
      });
    }

    // Every count above goes, as a seed empties them, and the repositories stay.
    if (request.method === "PUT" && url.pathname === "/__fixture/requests") {
      forgetRequests();
      return Response.json({ ok: true });
    }

    // `{"<route>": <ms>}`: each request of a route waits that long before it is answered.
    if (request.method === "PUT" && url.pathname === "/__fixture/delays") {
      delays = new Map(Object.entries((await request.json()) as Record<string, number>));
      return Response.json({ ok: true });
    }

    // `[FakeFault]`, which replaces the faults set before and what they had spent.
    if (request.method === "PUT" && url.pathname === "/__fixture/faults") {
      faults = (await request.json()) as FakeFault[];
      faultsSpent = new Map();
      return Response.json({ ok: true });
    }

    // `FakeGate`, or null for none; a gate set before is released first, so nothing waits on it.
    if (request.method === "PUT" && url.pathname === "/__fixture/gate") {
      gate?.release();
      const spec = (await request.json()) as FakeGate | null;
      const { promise: opened, resolve: release } = Promise.withResolvers<void>();
      gate = spec === null ? undefined : { fired: null, opened, release, released: false, spec };
      return Response.json({ ok: true });
    }

    if (request.method === "POST" && url.pathname === "/__fixture/gate/release") {
      if (gate === undefined) return Response.json({ message: "no gate is set" }, { status: 409 });
      gate.released = true;
      gate.release();
      return Response.json({ fired: gate.fired, ok: true });
    }

    if (request.method === "POST" && url.pathname === "/__fixture/oauth/expire") {
      const { login } = (await request.json()) as { login: string };
      return Response.json({ expired: expireAccessTokens(login) });
    }

    if (url.pathname === "/__fixture/oauth") {
      if (request.method === "PUT") {
        seedOAuth((await request.json()) as OAuthSeed | undefined);
        return Response.json({ ok: true });
      }
      if (request.method === "GET") return Response.json(oauthState());
    }

    const user = url.pathname.match(/^\/__fixture\/github\/users\/([^/]+)$/);
    if (request.method === "PATCH" && user !== null) {
      const refused = changeUser(decodeURIComponent(user[1] ?? ""), await request.json());
      return refused === undefined
        ? Response.json({ ok: true })
        : Response.json({ error: refused }, { status: 404 });
    }

    if (request.method === "PATCH" && url.pathname === "/__fixture/rate") {
      const refused = setRate(await request.json());
      return refused === undefined
        ? Response.json({ ok: true })
        : Response.json({ error: refused }, { status: 400 });
    }

    if (url.pathname === "/__fixture/holds") {
      if (request.method === "POST") return Response.json({ id: addHold(await request.json()).id });
      if (request.method === "GET") return Response.json(listHolds());
    }
    const released = url.pathname.match(/^\/__fixture\/holds\/([^/]+)\/release$/);
    if (request.method === "POST" && released !== null) {
      return releaseHold(released[1] ?? "")
        ? new Response(null, { status: 204 })
        : Response.json({ error: "no such hold" }, { status: 404 });
    }

    // The web flow, at the deployment-controlled DISPATCH_GITHUB_WEB_ORIGIN this listener serves.
    if (url.pathname === "/login/oauth/authorize") {
      if (request.method === "GET") return authorizePage(url, request);
      if (request.method === "POST") return authorizeDecision(request);
    }
    if (request.method === "POST" && url.pathname === "/login/oauth/access_token") {
      server.timeout(request, 0);
      return accessToken(request);
    }
    if (request.method === "GET" && url.pathname === "/user") return userAnswer(request);
    const revocation = url.pathname.match(/^\/applications\/([^/]+)\/(token|grant)$/);
    if (request.method === "DELETE" && revocation !== null) {
      return revoke(
        request,
        decodeURIComponent(revocation[1] ?? ""),
        revocation[2] as "token" | "grant"
      );
    }

    const installation = url.pathname.match(/^\/repos\/([^/]+)\/([^/]+)\/installation$/);
    if (request.method === "GET" && installation !== null) {
      bootstrap.installation_lookup++;
      const repo = repos.get(`${installation[1]}/${installation[2]}`);
      // A repository nobody seeded, and one seeded as not installed on: both are GitHub's 404,
      // the answer the Go client reads as ErrNoInstallation.
      if (repo === undefined || repo.installation_missing === true) {
        return Response.json({ message: "Not Found" }, { status: 404 });
      }
      return Response.json({
        app_slug: "dispatch-e2e",
        events: eventsOf(repo),
        id: repo.installation_id,
        permissions: permissionsOf(repo),
      });
    }

    if (
      request.method === "POST" &&
      /^\/app\/installations\/\d+\/access_tokens$/.test(url.pathname)
    ) {
      bootstrap.token_mint++;
      return Response.json(
        {
          expires_at: new Date(Date.now() + 60 * 60 * 1000).toISOString(),
          token: `ghs_fake_${url.pathname.split("/")[3]}`,
        },
        { status: 201 }
      );
    }

    if (request.method === "GET" && url.pathname === "/app/installations") {
      bootstrap.installations_list++;
      const installations = new Map<number, FakeRepo>();
      for (const repo of repos.values()) installations.set(repo.installation_id, repo);
      return Response.json(
        [...installations.values()].map((repo) => ({
          account: { login: "acme" },
          app_slug: "dispatch-e2e",
          events: eventsOf(repo),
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
      if (read.query?.includes("repository(") === true) {
        return repositoryRead(request, read.query, read.variables ?? {}, body);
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

    const workflow = url.pathname.match(/^\/repos\/([^/]+)\/([^/]+)\/actions\/workflows\/([^/]+)$/);
    if (request.method === "GET" && workflow !== null) {
      const repo = repos.get(`${workflow[1]}/${workflow[2]}`);
      if (
        repo === undefined ||
        request.headers.get("Authorization") !== `Bearer ghs_fake_${repo.installation_id}`
      ) {
        return Response.json({ message: "Not Found" }, { status: 404 });
      }
      const name = decodeURIComponent(workflow[3] ?? "");
      const path = repo.workflows?.find(
        (path) => path === name || path.slice(path.lastIndexOf("/") + 1) === name
      );
      return path === undefined
        ? Response.json({ message: "Not Found" }, { status: 404 })
        : Response.json({ path });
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
    // would mark it unfetchable and change the delivery data under the test. A repository GitHub
    // hides from the request's installation token (`hiddenFromInstallation`) answers 404 first, as
    // GitHub answers a repository the token cannot see.
    const pull = url.pathname.match(/^\/repos\/([^/]+)\/([^/]+)\/pulls\/(\d+)$/);
    if (request.method === "GET" && pull !== null) {
      const pullRepo = repos.get(`${pull[1]}/${pull[2]}`);
      if (hiddenFromInstallation(pullRepo, request)) {
        return Response.json({ message: "Not Found" }, { status: 404 });
      }
      const seeded = pullRepo?.pulls?.[pull[3] ?? ""];
      if (seeded === undefined) {
        return Response.json({ message: "fixture has no pull request" }, { status: 500 });
      }
      return Response.json(pullResponse(`${pull[1]}/${pull[2]}`, Number(pull[3]), seeded));
    }

    const pullCommits = url.pathname.match(/^\/repos\/([^/]+)\/([^/]+)\/pulls\/(\d+)\/commits$/);
    if (request.method === "GET" && pullCommits !== null) {
      const pullRepo = repos.get(`${pullCommits[1]}/${pullCommits[2]}`);
      const seeded = hiddenFromInstallation(pullRepo, request)
        ? undefined
        : pullRepo?.pulls?.[pullCommits[3] ?? ""];
      if (seeded === undefined) {
        return Response.json({ message: "Not Found" }, { status: 404 });
      }
      return Response.json(
        pageOf(
          (seeded.messages ?? []).map((message, index) => ({
            commit: {
              author: { date: seeded.created_at ?? "2026-01-01T00:00:00Z" },
              message,
            },
            sha: `${Number(pullCommits[3]).toString(16).padStart(32, "0")}${(index + 1).toString(16).padStart(8, "0")}`,
          })),
          url
        )
      );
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
          ({
            app_id,
            check_suite_id,
            completed_at,
            html_url,
            output,
            pull_requests,
            pull_requests_base,
            ...run
          }) => ({
            ...run,
            app: app_id === null ? null : { id: app_id ?? 15368, slug: "github-actions" },
            check_suite: { id: check_suite_id },
            completed_at: completed_at ?? null,
            head_sha: sha,
            html_url: html_url ?? `https://github.com/${fullName}/runs/${run.id}`,
            output: output ?? { summary: null, title: null },
            pull_requests: listedPulls(fullName, pull_requests, pull_requests_base),
          })
        ),
        total_count: runs.length,
      });
    }

    const checkSuites = url.pathname.match(
      /^\/repos\/([^/]+)\/([^/]+)\/commits\/([^/]+)\/check-suites$/
    );
    if (request.method === "GET" && checkSuites !== null) {
      const fullName = `${checkSuites[1]}/${checkSuites[2]}`;
      const sha = checkSuites[3] ?? "";
      const repo = repos.get(fullName);
      if (repo === undefined) {
        return Response.json({ message: "Not Found" }, { status: 404 });
      }
      const suites = repo.check_suites?.[sha] ?? [];
      return Response.json({
        check_suites: pageOf(suites, url).map(
          ({
            app_id,
            head_branch,
            latest_check_runs_count,
            pull_requests,
            pull_requests_base,
            updated_at,
            ...suite
          }) => ({
            ...suite,
            // GitHub Actions' suite is the one Dispatch tells apart by its slug (verify's
            // githubActionsSlug), so another App's suite answers a slug of its own.
            app: {
              id: app_id ?? 15368,
              slug: app_id === undefined || app_id === 15368 ? "github-actions" : `app-${app_id}`,
            },
            head_branch: head_branch ?? null,
            head_sha: sha,
            latest_check_runs_count: latest_check_runs_count ?? 0,
            pull_requests: listedPulls(fullName, pull_requests, pull_requests_base),
            repository: { full_name: fullName },
            updated_at: updated_at ?? "2026-01-01T00:00:00Z",
          })
        ),
        total_count: suites.length,
      });
    }

    // The pull requests GitHub names for a commit, which Dispatch reads through when a result
    // names a commit that is the head of no pull request it has an event for. It answers this
    // repository's pull requests and those named by `"owner/repo#n"`, or GitHub's 422 for a gone
    // commit. It must match before the bare `commits/{ref}` route below.
    const commitPulls = url.pathname.match(/^\/repos\/([^/]+)\/([^/]+)\/commits\/([^/]+)\/pulls$/);
    if (request.method === "GET" && commitPulls !== null) {
      const fullName = `${commitPulls[1]}/${commitPulls[2]}`;
      const repo = repos.get(fullName);
      if (repo === undefined) {
        return Response.json({ message: "Not Found" }, { status: 404 });
      }
      const sha = commitPulls[3] ?? "";
      if (repo.gone_commits?.includes(sha)) {
        return Response.json({ message: `No commit found for SHA: ${sha}` }, { status: 422 });
      }
      const entries = repo.commit_pulls?.[sha] ?? [];
      return Response.json(
        entries.flatMap((entry) => {
          const named = commitPullOf(fullName, entry);
          const seeded =
            named === undefined ? undefined : repos.get(named.repo)?.pulls?.[String(named.number)];
          if (named === undefined || seeded === undefined) return [];
          return [pullResponse(named.repo, named.number, seeded)];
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
    // for a commit the repository does not hold, a gone commit among them — the one answer
    // HasCommit reads as absence.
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

    // The repository read: the minted installation token's proof for an architecture source, and
    // a visibility or reader-proof read when Dispatch makes one over REST. It is recorded as it
    // arrives, before its credential or quota is checked, as every GraphQL repository read is. A
    // user token reads a PUBLIC repository, or one the App is installed on that its user may read,
    // charged to that user's REST bucket; the App reads only where it is installed, or a PUBLIC
    // repository; GitHub answers both an absent repository and one the token cannot see 404. A
    // `repository` hold holds it as it holds the GraphQL read, with its answer as of its arrival.
    const repository = url.pathname.match(/^\/repos\/([^/]+)\/([^/]+)$/);
    if (request.method === "GET" && repository !== null) {
      const fullName = `${repository[1]}/${repository[2]}`;
      const authorization = request.headers.get("Authorization");
      const credential = credentialOf(authorization);
      const arrival = recordArrival({
        ...credential,
        kind: credential.user_id === undefined ? "visibility" : "proof",
        outcome: "answered",
        repo: fullName,
        transport: "rest",
      });
      previewReads.push(arrival);
      const answer = restRepositoryAnswer(fullName, authorization, arrival);
      server.timeout(request, 0);
      await waitForHolds("repository", { login: credential.login, repo: fullName });
      return answer;
    }

    if (url.pathname === "/healthz") return Response.json({ ok: true });
    return new Response("not found", { status: 404 });
  },
};

// FAKE_GITHUB_PORT, or with it unset port 0, so the OS chooses; the line at the end reports the
// port bound, which e2e/harness-start.ts reads.
const server = Bun.serve({
  hostname: "127.0.0.1",
  port: harnessPorts().fakeGithub.port,
  fetch(request, server) {
    const path = new URL(request.url).pathname;
    if (request.method === "GET" && !path.startsWith("/__fixture/")) {
      pathReads[path] = (pathReads[path] ?? 0) + 1;
    }
    if (path.startsWith("/__fixture/") || path === "/healthz") return fake.answer(request, server);
    return answerCounted(request, server, () => fake.answer(request, server));
  },
});

console.log(`fake github listener on 127.0.0.1:${server.port}`);
