import { harnessPorts } from "./harness-ports";

// Minimal GitHub App API for the architecture-source access check, the
// architecture importer, the delivery reconcile, the issue header's GitHub link, a
// reference card and the results read: the installation lookup, the installation-token mint, the
// repository read that proves the minted token works, the exact branch read a source's save makes,
// the commit/tree/blob reads a sync walks, the commits read whose 422 says a repository
// holds no such commit, empty delivery listings, and a seeded pull request, read as a pull
// request and as the issue GitHub also answers it as, with its head's check runs and workflow
// runs, and its commits. Tests seed per-repository state through /__fixture/repos and read
// /__fixture/requests for check_runs counts by repository and commit and paths counts of
// non-fixture GETs by pathname; the server reaches this via DISPATCH_GITHUB_API_BASE.
//
// Every request outside the fixture routes is also counted by the dependency it reads (its route
// family, its key, its page and its attempt), which /__fixture/requests answers beside those
// counts, with the peak of requests in flight. A fixture can hold each request of a route for a
// delay (/__fixture/delays), answer a key a fault of its choosing a number of times
// (/__fixture/faults), and gate an installation's requests behind the first answer of a route
// (/__fixture/gate). None of them is set until a fixture sets it. A seed (PUT /__fixture/repos)
// and PUT /__fixture/requests clear every count.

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

/** The single-PR and commit-pulls reads return the same complete GitHub object. */
function pullResponse(fullName: string, number: number, pull: FakePull) {
  return {
    base: { ref: pull.base_ref ?? "main", repo: { archived: false } },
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

    if (request.method === "GET" && url.pathname === "/__fixture/requests") {
      return Response.json({
        check_runs: Object.fromEntries(
          [...checkRunReads].map(([repo, commits]) => [repo, Object.fromEntries(commits)])
        ),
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
      return Response.json(pullResponse(`${pull[1]}/${pull[2]}`, Number(pull[3]), seeded));
    }

    const pullCommits = url.pathname.match(/^\/repos\/([^/]+)\/([^/]+)\/pulls\/(\d+)\/commits$/);
    if (request.method === "GET" && pullCommits !== null) {
      const seeded = repos.get(`${pullCommits[1]}/${pullCommits[2]}`)?.pulls?.[
        pullCommits[3] ?? ""
      ];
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
    // with a `pull_request` member that says so: the page asks it for an issues address that
    // names a pull request (`githubReferenceQuery` in `web/src/api/queries.ts`) and reads its
    // title and body. A seeded pull request answers here; any other number falls through to the
    // 404 at the end.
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
          return [pullResponse(`${commitPulls[1]}/${commitPulls[2]}`, number, seeded)];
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
