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
// GitHub link, a reference card and the results read: the installation lookup, an installation's
// read by its id, the installation-token mint, the repository read that proves the minted token
// works, the exact branch read a source's save makes, the commit/tree/blob reads a sync walks, the
// commits read whose 422 says a repository holds no such commit, empty delivery listings, and a
// seeded pull request, read as a pull request and as the issue GitHub also answers it as, with its
// head's check runs (each with its commit and the pull requests it lists), check suites and
// workflow runs, its commits, and the GraphQL read of a GitHub snippet. Tests seed per-repository
// state through /__fixture/repos and read /__fixture/requests for the check_runs counts by
// repository and commit, each snippet's file reads, and the paths counts of non-fixture GETs by
// pathname; a commit's check-suites read is counted under the route family `check_suites`, keyed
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
// delay (/__fixture/delays), answer a key a fault of its choosing a number of times, or leave it
// unanswered until its caller goes away (/__fixture/faults), and gate an installation's requests
// behind the first answer of a route (/__fixture/gate). None of them is set until a fixture sets
// it. A seed (PUT /__fixture/repos) and PUT /__fixture/requests clear every count.
//
// The check-runs read of a commit answers its runs a page at a time, and names its next page in a
// `Link` header, as GitHub does (`linkedPageOf`). Some of GitHub's answers the fake gives only
// where a fixture asks for them. A pull request with a history (`FakePull.history`) lists its
// newest 250 commits with next links, answers its count of commits and its base commit, and is
// read whole through the compare of its base and head, which the counts key apart as
// `compare_history`. A repository that pages its commits' pull requests
// (`FakeRepo.commit_pulls_paged`) answers them 30 a page with next links. A `history` delay
// (/__fixture/delays) holds every history call (`isHistoryCall`), and an `every_nth` delay each
// n-th request of a route for longer than the rest, as a latency profile's slower tail. The core
// counter (/__fixture/rate_limit) answers GET /rate_limit and puts GitHub's X-RateLimit-* headers
// on each answer of the fake's own to a REST call an installation's token makes (`chargeCore`).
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
   *  `GET /repos/{o}/{r}/pulls/{n}/commits` answers, a page of `per_page` at a time (`pageOf`),
   *  each of them, or the newest 250 of a pull request with a `history`. The last message's commit
   *  is `head_sha`, as GitHub's list ends at the head (`commitsOf`). Unset, that read answers one
   *  commit at `head_sha` whose message names no issue. */
  readonly messages?: readonly string[];
  /** How GitHub answers past the 250 commits it lists. Unset, the list holds every message and
   *  names no next page, the read of the pull request names neither its count of commits nor its
   *  base commit, and no compare reads its history. */
  readonly history?: FakeHistory;
}

/** A pull request's history as GitHub answers it (`FakePull.history`): its list
 *  (`pulls/{n}/commits`) holds the newest 250 of `messages`, 100 a page at most, with a next
 *  link to each later page up to the 250th; its read (`pulls/{n}`) answers `commits` and
 *  `base.sha`; and the compare of `{base_sha}...{head_sha}` holds every message, oldest first
 *  (`historyCompare`). The last message's commit is the pull request's head. */
interface FakeHistory {
  /** The pull request's base commit, `base.sha`: the side the compare starts from. */
  readonly base_sha: string;
  /** What the read of the pull request answers as `commits`; the count of `messages` when
   *  unset. */
  readonly commits?: number;
  /** What each compare page answers as `total_commits`; the count of `messages` when unset. The
   *  pages hold `messages` whatever it says. */
  readonly total_commits?: number;
  /** What each compare page answers as `ahead_by`, the count GitHub keeps past the 10,000 its
   *  `total_commits` and a pull request's `commits` stop at; `total_commits` when unset. */
  readonly ahead_by?: number;
  /** What each compare page answers as `status`; `ahead` when unset. */
  readonly status?: string;
  /** How many files compare page 1 lists; no later page lists any. None when unset. */
  readonly files?: number;
  /** The bytes of each compare page, page 1 first: a page whose JSON is shorter is filled to
   *  that length (`sizedJSON`). A page it names no size for, or one already longer, is as long
   *  as what it holds. */
  readonly page_bytes?: readonly number[];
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

/** The page a list read asks for: page `page` (default 1) of `per_page` items (default 30, at
 *  most `most`, GitHub's 100 for a list). */
function pagingOf(url: URL, most = 100): { readonly page: number; readonly perPage: number } {
  return {
    page: Number(url.searchParams.get("page") ?? 1),
    perPage: Math.min(Number(url.searchParams.get("per_page") ?? 30), most),
  };
}

/** GitHub's page of a list: `per_page` (default 30, at most 100) items from page `page`. */
function pageOf<T>(items: readonly T[], url: URL): T[] {
  const { page, perPage } = pagingOf(url);
  return items.slice((page - 1) * perPage, page * perPage);
}

/** The page of `items` that `url` asks for, at most `most` a page (`pagingOf`), and the headers
 *  GitHub sends with it: a `Link` to the next page while `items` hold more after this one. */
function linkedPageOf<T>(
  items: readonly T[],
  url: URL,
  most = 100
): { readonly page: T[]; readonly headers: Record<string, string> } {
  const { page, perPage } = pagingOf(url, most);
  const headers: Record<string, string> = {};
  if (page * perPage < items.length) {
    const next = new URL(url);
    next.searchParams.set("page", String(page + 1));
    headers.Link = `<${next.href}>; rel="next"`;
  }
  return { headers, page: items.slice((page - 1) * perPage, page * perPage) };
}

/** The single-PR and commit-pulls reads return the same complete GitHub object; the single read
 *  of a pull request with a history adds its count of commits, which GitHub's lists leave out. The
 *  base repository defaults to `fullName` unless the fixture names another. */
function pullResponse(fullName: string, number: number, pull: FakePull) {
  return {
    base: {
      ref: pull.base_ref ?? "main",
      repo: { archived: false, full_name: pull.base_repo ?? fullName },
      ...(pull.history === undefined ? {} : { sha: pull.history.base_sha }),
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

/** GitHub lists the newest 250 commits of a pull request at most, and names no page after them. */
const pullCommitListCap = 250;

/** The most commits the fake serves on a page of a history's compare: GitHub documents 100, but
 *  answers 250 where `per_page` asks for them, which is what Dispatch asks. */
const comparePerPageMost = 250;

/** One commit of a pull request as its list and the compare of its history both answer it. */
interface FakeCommit {
  readonly commit: { readonly author: { readonly date: string }; readonly message: string };
  readonly sha: string;
}

/** The commits of pull request `number`'s `messages`, oldest first, each dated at the pull
 *  request's creation, with a sha its number and place derive, but for the last, which is the pull
 *  request's head, as GitHub's list of a pull request's commits ends at its head. A pull request
 *  with no `messages` has one commit, at its head, whose message names no issue. */
function commitsOf(number: number, pull: FakePull): FakeCommit[] {
  const messages = pull.messages ?? ["Go on with the work"];
  return messages.map((message, index) => ({
    commit: { author: { date: pull.created_at ?? "2026-01-01T00:00:00Z" }, message },
    sha:
      index === messages.length - 1
        ? pull.head_sha
        : `${number.toString(16).padStart(32, "0")}${(index + 1).toString(16).padStart(8, "0")}`,
  }));
}

/** The files a compare's page 1 lists, `count` of them, each with one line changed. */
function filesOf(count: number) {
  return Array.from({ length: count }, (_, index) => {
    const filename = `src/file-${index + 1}.txt`;
    return {
      sha: createHash("sha1").update(filename).digest("hex"),
      filename,
      status: "modified",
      additions: 1,
      deletions: 1,
      changes: 2,
      patch: "@@ -1 +1 @@\n-before\n+after",
    };
  });
}

/** `answer` as JSON, filled to `bytes` where it is shorter: the fill is spread over its
 *  `commits`' signature payloads (`commit.verification.payload`, where a signed commit carries
 *  its raw text), which Dispatch reads past as it reads past GitHub's. An answer with no commit
 *  to carry the fill, or no `bytes`, is as long as it is. */
function sizedJSON(
  answer: Record<string, unknown>,
  commits: readonly FakeCommit[],
  bytes: number | undefined
): string {
  const plain = JSON.stringify(answer);
  if (bytes === undefined || commits.length === 0 || Buffer.byteLength(plain) >= bytes) {
    return plain;
  }
  const signed = (fill: number) =>
    JSON.stringify({
      ...answer,
      commits: commits.map((entry, index) => ({
        ...entry,
        commit: {
          ...entry.commit,
          verification: {
            payload: "x".repeat(
              Math.floor(fill / commits.length) + (index < fill % commits.length ? 1 : 0)
            ),
            reason: "valid",
            signature: null,
            verified: true,
          },
        },
      })),
    });
  return signed(Math.max(bytes - Buffer.byteLength(signed(0)), 0));
}

/** The page `url` asks for of the compare of a pull request's history (`historyOfRange`), as
 *  GitHub pages a compare: `per_page` of its commits, oldest first (at most
 *  `comparePerPageMost`), a next link to each later page, the history's total and status on
 *  every page, its files on page 1 alone, and each page as long as `page_bytes` names. Its keys
 *  stand in the order GitHub sends them. */
function historyCompare(
  fullName: string,
  range: string,
  { history, number, pull }: HistoryOfRange,
  url: URL
): Response {
  const commits = commitsOf(number, pull);
  const total = history.total_commits ?? commits.length;
  const { page: asked } = pagingOf(url, comparePerPageMost);
  const { headers, page } = linkedPageOf(commits, url, comparePerPageMost);
  const answer: Record<string, unknown> = {
    url: `https://api.github.com/repos/${fullName}/compare/${range}`,
    html_url: `https://github.com/${fullName}/compare/${range}`,
    base_commit: { sha: history.base_sha },
    merge_base_commit: { sha: history.base_sha },
    status: history.status ?? "ahead",
    ahead_by: history.ahead_by ?? total,
    behind_by: 0,
    total_commits: total,
    commits: page,
    ...(asked === 1 ? { files: filesOf(history.files ?? 0) } : {}),
  };
  return new Response(sizedJSON(answer, page, history.page_bytes?.[asked - 1]), {
    headers: { ...headers, "Content-Type": "application/json; charset=utf-8" },
  });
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
   *  (`linkedPageOf`), so a commit of 101 runs answers 100 on page 1, with a next link, and one
   *  on page 2. */
  readonly check_runs?: Record<string, readonly FakeCheckRun[]>;
  /** Check suites keyed by commit sha, which the check-suites read pages as the check-runs read
   *  pages runs. A commit with none answers an empty list. */
  readonly check_suites?: Record<string, readonly FakeCheckSuite[]>;
  /** What the check-runs read of a commit does instead of answering at once, keyed by commit
   *  sha; a commit not here answers at once. */
  readonly check_run_faults?: Record<string, FakeCheckRunFault>;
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
  /** Whether the commit-pulls read pages as GitHub does: `per_page` pull requests a page (30
   *  unless asked, at most 100) from page `page`, with a next link to each later page. Unset, it
   *  answers every pull request `commit_pulls` names at once, whatever page it asks for. */
  readonly commit_pulls_paged?: boolean;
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
  /** Seconds from each mint of a token of this repository's installation to the expiry the mint
   *  answers; an hour, GitHub's, when unset. */
  readonly token_lifetime_s?: number;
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

/** A pull request with a history (`FakePull.history`), and its number. */
interface HistoryOfRange {
  readonly number: number;
  readonly pull: FakePull;
  readonly history: FakeHistory;
}

/** The pull request of `fullName` whose history the compare of `range` (`{base}...{head}`)
 *  reads: one with a history whose base commit and head are the two sides. */
function historyOfRange(fullName: string, range: string): HistoryOfRange | undefined {
  const [base, head] = range.split("...", 2);
  for (const [number, pull] of Object.entries(repos.get(fullName)?.pulls ?? {})) {
    const history = pull.history;
    if (history !== undefined && history.base_sha === base && pull.head_sha === head) {
      return { history, number: Number(number), pull };
    }
  }
  return undefined;
}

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
  // A compare of a pull request's history counts apart from the branch and holds compares, page
  // by page, so its route's counts and its peak in flight are history calls alone.
  const compared = rest.match(/^\/compare\/(.+)$/);
  if (compared !== null) {
    const range = decodeURIComponent(compared[1] ?? "");
    const key = `${repo}:${range}`;
    return historyOfRange(repo, range) === undefined
      ? { key, page: 1, route: "compare" }
      : { key, page, route: "compare_history" };
  }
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
    [/^\/commits\/([^/]+)\/pulls$/, "commit_pulls", (m) => `${repo}@${m[1]}`, true],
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

/** Whether a request is one of a history read's calls, which a `history` delay holds: a page of
 *  a pull request's commits, a read of a pull request with a history (`FakePull.history`), or a
 *  page of a history's compare. */
function isHistoryCall(at: RequestKey): boolean {
  if (at.route === "pull_commits" || at.route === "compare_history") return true;
  if (at.route !== "pull") return false;
  const [fullName = "", number = ""] = at.key.split("#");
  return repos.get(fullName)?.pulls?.[number]?.history !== undefined;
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
 *  since the epoch), the delay it was held for, its status (0 for one a `never` fault left
 *  unanswered), whether a fault or the gate answered it, its gate phase, and whether its caller
 *  went away before the answer. The token itself is never kept. */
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
 *  part of the fetch before it), its answers by status (`0` for the requests left unanswered),
 *  its requests by page, and the most attempts any one page took. */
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
 *  first `count` times for each key, and as the fixture's repositories say after that. A status
 *  of `"never"` answers nothing: each such request is held until its caller goes away, as a
 *  GitHub that never answers, however long the caller waits. */
interface FakeFault {
  readonly route: string;
  readonly key?: string;
  readonly repo?: string;
  readonly status: number | "never";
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

// What a fixture set: a delay in milliseconds for each route, under `history` one for every
// history call (`isHistoryCall`), and under `every_nth` a longer one for each n-th request of a
// route; the faults and what each has spent for each key; and the gate. All are empty until a
// fixture sets them, and no seed resets them.
let delays = new Map<string, number>();

/** The slower answers of a route a fixture sets (`every_nth` of PUT /__fixture/delays): each
 *  `nth` request of the route waits `ms`, where that is longer than the route's own delay. */
interface EveryNth {
  readonly nth: number;
  readonly ms: number;
}

let everyNth = new Map<string, EveryNth>();
/** The requests of each route `everyNth` counts: since the delays were set, or since the last
 *  PUT /__fixture/requests, so each read the counts are emptied for meets the same profile. */
let routeOrdinals = new Map<string, number>();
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

/** The core counter a fixture turns on (PUT /__fixture/rate_limit), one window for every
 *  installation: its reset in epoch seconds, which the first core call the fake answers sets
 *  `reset_after_s` seconds after that call reached it (`first_read_ms`), and each installation's
 *  calls in the window, by installation id. A window whose reset has passed begins again at the
 *  next core call, an hour long, as GitHub's does, and the first call's moment stays. Neither a
 *  seed nor PUT /__fixture/requests clears any of it, so a cell reads that moment after any
 *  read it made. */
interface CoreRate {
  readonly reset_after_s: number;
  first_read_ms: number | null;
  reset_s: number;
  used: Map<string, number>;
}

let coreRate: CoreRate | undefined;

/** The core requests GitHub allows an installation an hour, the least it gives one. */
const coreLimit = 5_000;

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
  routeOrdinals = new Map();
}

function now(): number {
  return performance.timeOrigin + performance.now();
}

/** The installation whose token `request` carries (`Bearer ghs_fake_<id>`, the token the mint
 *  below answers), or null; the token itself is never kept. */
function installationOf(request: Request): number | null {
  const token = request.headers.get("Authorization")?.match(/^Bearer ghs_fake_(\d+)$/)?.[1];
  return token === undefined ? null : Number(token);
}

/** Charges one call of `installation`, which reached the fake at `arrived`, to the core counter,
 *  and answers the X-RateLimit-* headers GitHub sends with its answer. */
function chargeCore(rate: CoreRate, installation: number, arrived: number): Record<string, string> {
  if (rate.first_read_ms === null) {
    rate.first_read_ms = arrived;
    rate.reset_s = Math.floor(arrived / 1000) + rate.reset_after_s;
  }
  const second = Math.floor(Date.now() / 1000);
  if (second >= rate.reset_s) {
    rate.reset_s = second + 3600;
    rate.used = new Map();
  }
  const used = bump(rate.used, String(installation), 1);
  return {
    "X-RateLimit-Limit": String(coreLimit),
    "X-RateLimit-Remaining": String(Math.max(coreLimit - used, 0)),
    "X-RateLimit-Reset": String(rate.reset_s),
    "X-RateLimit-Resource": "core",
    "X-RateLimit-Used": String(used),
  };
}

/** `response` with each of `headers` set on it. */
function withHeaders(response: Response, headers: Record<string, string>): Response {
  const merged = new Headers(response.headers);
  for (const [name, value] of Object.entries(headers)) merged.set(name, value);
  return new Response(response.body, {
    headers: merged,
    status: response.status,
    statusText: response.statusText,
  });
}

/** GitHub's answer to GET /rate_limit for an installation's token: its core counter, which the
 *  answer itself is not charged to, and its GraphQL counter, as its GraphQL answers name it
 *  (`installationRateHeaders`). A core window not begun, or past its reset, is a fresh hour. */
function rateLimitAnswer(rate: CoreRate, installation: number): Response {
  const second = Math.floor(Date.now() / 1000);
  const live = rate.first_read_ms !== null && second < rate.reset_s;
  const used = live ? (rate.used.get(String(installation)) ?? 0) : 0;
  const core = {
    limit: coreLimit,
    remaining: Math.max(coreLimit - used, 0),
    reset: live ? rate.reset_s : second + 3600,
    used,
  };
  const graphql = installationRateHeaders(installation);
  return Response.json({
    rate: core,
    resources: {
      core,
      graphql: {
        limit: Number(graphql["X-Ratelimit-Limit"]),
        remaining: Number(graphql["X-Ratelimit-Remaining"]),
        reset: Number(graphql["X-Ratelimit-Reset"]),
        used: Number(graphql["X-Ratelimit-Used"]),
      },
    },
  });
}

/** What GET /__fixture/requests answers of the core counter (`coreRate`): null while it is off;
 *  else the window's reset in epoch seconds (null before the first core call), the setting, each
 *  installation's calls in the window, and the moment the first core call reached the fake. */
function coreRateState(): Record<string, unknown> | null {
  if (coreRate === undefined) return null;
  return {
    core_reset: coreRate.first_read_ms === null ? null : coreRate.reset_s,
    core_reset_after_s: coreRate.reset_after_s,
    core_used: Object.fromEntries(coreRate.used),
    first_core_read_ms: coreRate.first_read_ms,
  };
}

/** The delays a body of PUT /__fixture/delays sets, or why it sets none: each route's, and
 *  `history`'s, a number of milliseconds from 0, and `every_nth` an object of routes, each with a
 *  whole `nth` from 2 and the `ms` its n-th requests wait. */
function delaySettingOf(
  body: unknown
): { readonly delays: Map<string, number>; readonly everyNth: Map<string, EveryNth> } | string {
  const isObject = (value: unknown): value is Record<string, unknown> =>
    typeof value === "object" && value !== null && !Array.isArray(value);
  const isMs = (value: unknown): value is number =>
    typeof value === "number" && Number.isFinite(value) && value >= 0;
  if (!isObject(body)) return "the delays must be an object";
  const set = { delays: new Map<string, number>(), everyNth: new Map<string, EveryNth>() };
  for (const [name, value] of Object.entries(body)) {
    if (name !== "every_nth") {
      if (!isMs(value)) return `the delay of ${name} must be a number of milliseconds from 0`;
      set.delays.set(name, value);
      continue;
    }
    if (!isObject(value)) return "every_nth must be an object of routes";
    for (const [route, slower] of Object.entries(value)) {
      const nth = isObject(slower) ? slower.nth : undefined;
      const ms = isObject(slower) ? slower.ms : undefined;
      if (typeof nth !== "number" || !Number.isInteger(nth) || nth < 2 || !isMs(ms)) {
        return `every_nth.${route} must be {"nth": <a whole number from 2>, "ms": <milliseconds from 0>}`;
      }
      set.everyNth.set(route, { ms, nth });
    }
  }
  return set;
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
 *  the longest delay a fixture set for its route, for a history call or for the route's n-th
 *  request (`everyNth`), first; then the gate's answer for the request that fires it, or a fault
 *  that matches the request, which a `never` fault gives by holding the request unanswered until
 *  its caller goes away (`untilGone`); and else, for a request the gate holds, the wait for the
 *  release, then the fake's answer, with the core counter's headers on a core call while a fixture
 *  keeps it on (`chargeCore`). */
async function answerCounted(
  request: Request,
  server: { timeout(request: Request, seconds: number): void },
  answer: () => Promise<Response>
): Promise<Response> {
  const url = new URL(request.url);
  const at = requestKeyOf(request.method, url);
  const installation = installationOf(request);
  const last = lastAnswers.get(`${at.route} ${at.key} ${at.page}`);
  const retried =
    last !== undefined &&
    last.t1 > 0 &&
    (last.status === 502 || last.status === 504 || last.aborted);
  const historyDelay = delays.get("history") ?? 0;
  const slower = everyNth.get(at.route);
  const ordinal = bump(routeOrdinals, at.route, 1);
  const delay = Math.max(
    delays.get(at.route) ?? 0,
    historyDelay > 0 && isHistoryCall(at) ? historyDelay : 0,
    slower !== undefined && ordinal % slower.nth === 0 ? slower.ms : 0
  );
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
  let response: Response | null;
  try {
    if (delay > 0 || phase === "held") server.timeout(request, 0);
    if (delay > 0) await Bun.sleep(delay);
    const faulted = phase === "fired" ? gate?.spec : spendFault(at);
    if (faulted?.status === "never") {
      record.fault = true;
      response = await untilGone(request, server);
    } else if (faulted !== undefined) {
      record.fault = true;
      response = Response.json(faulted.body ?? { message: "Server Error" }, {
        headers: faulted.headers,
        status: faulted.status,
      });
    } else {
      if (phase === "held" && gate !== undefined) await gate.opened;
      response = await answer();
      // GitHub charges every REST call of an installation's token to its core counter but GET
      // /rate_limit, which costs nothing; a GraphQL read has a counter of its own.
      if (
        coreRate !== undefined &&
        installation !== null &&
        url.pathname !== "/rate_limit" &&
        !(request.method === "POST" && url.pathname === "/graphql")
      ) {
        response = withHeaders(response, chargeCore(coreRate, installation, record.t0));
      }
    }
  } finally {
    for (const name of ["*", at.route]) bump(inFlight, name, -1);
  }
  record.status = response?.status ?? 0;
  record.aborted = request.signal.aborted;
  record.t1 = now();
  counts.statuses[String(record.status)] = (counts.statuses[String(record.status)] ?? 0) + 1;
  // A request left unanswered has no caller to read what the listener sends now.
  return response ?? new Response(null, { status: 499 });
}

/** Holds `request` unanswered until its caller goes away, and answers null: no answer. Bun.serve
 *  closes a connection idle for 10 s, so the hold lifts that bound, and the caller's own deadline
 *  is what ends the wait. */
async function untilGone(
  request: Request,
  server: { timeout(request: Request, seconds: number): void }
): Promise<null> {
  server.timeout(request, 0);
  const { signal } = request;
  if (!signal.aborted) {
    const gone = Promise.withResolvers<void>();
    signal.addEventListener("abort", () => gone.resolve(), { once: true });
    await gone.promise;
  }
  return null;
}

/** What GET /__fixture/requests answers beside `check_runs`: the counts of every key of every
 *  route, the totals, the peak of requests in flight at once (`*` for every route together), the
 *  delays, faults and gate the fixture set, the core counter (`coreRateState`), and the log of
 *  each request. */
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
    every_nth: Object.fromEntries(everyNth),
    faults,
    gate: gate === undefined ? null : { ...gate.spec, fired: gate.fired, released: gate.released },
    log: answeredLog,
    log_dropped: answeredDropped,
    peak_in_flight: Object.fromEntries(peakInFlight),
    rate_limit: coreRateState(),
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

    // `{"<route>": <ms>}`: each request of a route waits that long before it is answered,
    // `{"history": <ms>}` each history call (`isHistoryCall`), and
    // `{"every_nth": {"<route>": {"nth": <n>, "ms": <ms>}}}` each n-th request of a route, counted
    // from this setting and from each PUT /__fixture/requests; a request more than one names waits
    // the longest. A body of any other shape answers 400 and leaves the delays as they were.
    if (request.method === "PUT" && url.pathname === "/__fixture/delays") {
      const setting = delaySettingOf(await request.json());
      if (typeof setting === "string") return Response.json({ error: setting }, { status: 400 });
      ({ delays, everyNth } = setting);
      routeOrdinals = new Map();
      return Response.json({ ok: true });
    }

    // `{"core_reset_after_s": <s>}` turns the core counter on afresh (`coreRate`), its reset that
    // many whole seconds, at most GitHub's hour, after the first core call; null turns it off.
    if (request.method === "PUT" && url.pathname === "/__fixture/rate_limit") {
      const setting = (await request.json()) as { core_reset_after_s?: unknown } | null;
      if (setting === null) {
        coreRate = undefined;
        return Response.json({ ok: true });
      }
      const after = setting.core_reset_after_s;
      if (typeof after !== "number" || !Number.isInteger(after) || after < 1 || after > 3600) {
        return Response.json(
          { error: "core_reset_after_s must be a whole number of seconds from 1 to 3600" },
          { status: 400 }
        );
      }
      coreRate = { first_read_ms: null, reset_after_s: after, reset_s: 0, used: new Map() };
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
      const id = Number(url.pathname.split("/")[3]);
      const lifetime = [...repos.values()].find(
        (repo) => repo.installation_id === id && repo.token_lifetime_s !== undefined
      )?.token_lifetime_s;
      return Response.json(
        {
          expires_at: new Date(Date.now() + (lifetime ?? 60 * 60) * 1000).toISOString(),
          token: `ghs_fake_${id}`,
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

    // The client reads an installation by its id for its grant where no lookup or list left one,
    // as after a mint GitHub refused.
    const byId = url.pathname.match(/^\/app\/installations\/(\d+)$/);
    if (request.method === "GET" && byId !== null) {
      const id = Number(byId[1]);
      const repo = [...repos.values()].find((each) => each.installation_id === id);
      if (repo === undefined) return Response.json({ message: "Not Found" }, { status: 404 });
      return Response.json({
        account: { login: "acme" },
        app_slug: "dispatch-e2e",
        events: eventsOf(repo),
        id,
        permissions: permissionsOf(repo),
      });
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

    // GitHub's counters for an installation's token while a fixture keeps the core counter on,
    // and the empty listing of a repository's workflows, whose headers the rate reading takes the
    // core counter from; with the counter off, both are the 404 at the end.
    if (request.method === "GET" && url.pathname === "/rate_limit" && coreRate !== undefined) {
      const id = installationOf(request);
      if (id !== null) return rateLimitAnswer(coreRate, id);
    }
    const workflows = url.pathname.match(/^\/repos\/([^/]+)\/([^/]+)\/actions\/workflows$/);
    if (
      request.method === "GET" &&
      workflows !== null &&
      coreRate !== undefined &&
      repos.has(`${workflows[1]}/${workflows[2]}`)
    ) {
      return Response.json({ total_count: 0, workflows: [] });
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

    // A seeded pull request answers as GitHub does, one with a history with its count of commits.
    // A stored pull request's attribution read is skipped on a server error, leaving the row as
    // seeded, so an unseeded one answers 500: a 404 would mark it unfetchable and change the
    // delivery data under the test. A repository GitHub hides from the request's installation token
    // (`hiddenFromInstallation`) answers 404 first, as GitHub answers a repository the token cannot
    // see.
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
      const answer = pullResponse(`${pull[1]}/${pull[2]}`, Number(pull[3]), seeded);
      if (seeded.history === undefined) return Response.json(answer);
      return Response.json({
        ...answer,
        commits: seeded.history.commits ?? seeded.messages?.length ?? 0,
      });
    }

    // A pull request's commits, oldest first: every message, or the newest 250 of a pull request
    // with a history, with a next link to each later page, as GitHub cuts its list.
    const pullCommits = url.pathname.match(/^\/repos\/([^/]+)\/([^/]+)\/pulls\/(\d+)\/commits$/);
    if (request.method === "GET" && pullCommits !== null) {
      const pullRepo = repos.get(`${pullCommits[1]}/${pullCommits[2]}`);
      const seeded = hiddenFromInstallation(pullRepo, request)
        ? undefined
        : pullRepo?.pulls?.[pullCommits[3] ?? ""];
      if (seeded === undefined) {
        return Response.json({ message: "Not Found" }, { status: 404 });
      }
      const commits = commitsOf(Number(pullCommits[3]), seeded);
      if (seeded.history === undefined) return Response.json(pageOf(commits, url));
      const listed = linkedPageOf(commits.slice(-pullCommitListCap), url);
      return Response.json(listed.page, { headers: listed.headers });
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
      // Dispatch's read follows the next link GitHub names, not total_count.
      const listed = linkedPageOf(runs, url);
      return Response.json(
        {
          check_runs: listed.page.map(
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
        },
        { headers: listed.headers }
      );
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
    // names a commit that is the head of no pull request it has an event for: this repository's pull
    // requests and those named by `"owner/repo#n"`, all at once, or a page at a time where the
    // repository pages them; or GitHub's 422 for a gone commit. It must match before the bare
    // `commits/{ref}` route below.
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
      const pulls = entries.flatMap((entry) => {
        const named = commitPullOf(fullName, entry);
        const seeded =
          named === undefined ? undefined : repos.get(named.repo)?.pulls?.[String(named.number)];
        if (named === undefined || seeded === undefined) return [];
        return [pullResponse(named.repo, named.number, seeded)];
      });
      if (repo.commit_pulls_paged !== true) return Response.json(pulls);
      const paged = linkedPageOf(pulls, url);
      return Response.json(paged.page, { headers: paged.headers });
    }

    // `compare/{base}...{head}`: a pull request's history where a pull request with a history has
    // those two sides (`historyCompare`); otherwise a compare of which Dispatch decodes only
    // `status`: a branch that holds the commit is `behind` it (`identical` when it is the
    // branch's last commit), and one that does not is `diverged`.
    const compare = url.pathname.match(/^\/repos\/([^/]+)\/([^/]+)\/compare\/(.+)$/);
    if (request.method === "GET" && compare !== null) {
      const fullName = `${compare[1]}/${compare[2]}`;
      const range = decodeURIComponent(compare[3] ?? "");
      const history = historyOfRange(fullName, range);
      if (history !== undefined) return historyCompare(fullName, range, history, url);
      const repo = repos.get(fullName);
      const [base, head] = range.split("...", 2);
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
