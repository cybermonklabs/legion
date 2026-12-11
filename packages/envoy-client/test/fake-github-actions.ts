import { createHash, generateKeyPairSync, type KeyObject, sign } from "node:crypto";
import { isIP } from "node:net";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { z } from "zod";

// The stand-in of GitHub that a CI job's result path meets twice: once as the issuer of the
// job's OIDC token, which the secrets broker verifies (BROKER_EXCHANGE_GITHUB_ISSUER), and once
// as the GitHub API, which Dispatch reads the job's check run and the spec files at the run's
// commit from (DISPATCH_GITHUB_API_BASE). It serves:
//
//   - the OIDC discovery document and the key set of its test issuer;
//   - the Actions token endpoint a runner gives a job granted `id-token: write`
//     (ACTIONS_ID_TOKEN_REQUEST_URL): GET /_actions/token?audience=…, under the bearer
//     ACTIONS_ID_TOKEN_REQUEST_TOKEN names, which mints the claims of the run that bearer was
//     added for, as GitHub mints a run's own;
//   - GET /repos/{owner}/{repo}, the repository's default branch;
//   - GET /repos/{owner}/{repo}/compare/{base}...{head}, with the requested comparison order;
//   - GET /repos/{owner}/{repo}/check-runs/{id}, the one check run Dispatch reads by its id;
//   - GET /repos/{owner}/{repo}/actions/jobs/{id}, the job of a check run Dispatch reads by the
//     check run's id (githubapp.Client.ActionsJobOfCheckRun): the run, attempt, name and commit
//     of the run that check run was added for, and a check_run_url naming that check run, which
//     is GitHub's own answer for every job whose id is its check run's;
//   - GET /repos/{owner}/{repo}/git/trees/{sha}:{dir} and GET .../git/blobs/{sha}, the reads of
//     githubapp.Client.Dir and DirFiles;
//   - GET /repos/{owner}/{repo}/contents/{path}?ref={sha}, the read of githubapp.Client.File, by
//     which Dispatch reads the run's workflow file to know which job makes the run's check run;
//   - the App installation of a repository and the installation token Dispatch mints there.
//
// Fixture mode answers only what this process set, and returns GitHub's 404 for the rest.
// Metadata mode has no issuer and forwards repository GETs to its read-only metadata source;
// App installation and installation-token answers remain fixtures.

/** The `iss` of a token GitHub's own hosts mint for an Actions run. */
export const GITHUB_ACTIONS_ISSUER = "https://token.actions.githubusercontent.com";

/** The key id both of the stand-in's signing keys carry, so a forged token differs from a real
 *  one in its signature alone. */
const KEY_ID = "actions-local-key";

/** How long a run's token lasts, as GitHub's own last a few minutes. */
const TOKEN_SECONDS = 300;

/** One job of one workflow run, as the claims of GitHub's token for it describe it. */
export interface ActionsRun {
  /** `<owner>/<name>`, the repository the run belongs to. */
  readonly repository: string;
  /** The workflow file's path in the repository, as `.github/workflows/<name>.yaml`. */
  readonly workflow: string;
  /** The `job_workflow_ref` of the job, `<owner>/<name>/<path>@<ref>`: the copy of the workflow
   *  file the job is written in. Left out, it is the run's own workflow at its own ref, as for a
   *  job written directly in the workflow the run entered through; a result entry's run names the
   *  entry's workflow at the default branch, which the branch's workflow calls as a reusable
   *  workflow. */
  readonly jobWorkflowRef?: string;
  /** The ref the run was pushed to, as `refs/heads/<branch>`. */
  readonly ref: string;
  /** The commit the run tested, 40 lowercase hex characters. */
  readonly sha: string;
  readonly runId: number;
  readonly runAttempt: number;
  /** The check run of the job, which GitHub names after the job. */
  readonly checkRunId: number;
  /** The check run's name: the job's name, then its matrix values in parentheses. */
  readonly checkRunName: string;
  /** Omitted context members use the push-run defaults. */
  readonly eventName?: string;
  readonly workflowSha?: string;
  readonly jobWorkflowSha?: string;
  readonly headSha?: string;
  readonly baseRef?: string;
  readonly headRef?: string;
  readonly conclusion?: string;
  /** Whether each token of the run is signed by a key the issuer's key set does not hold. */
  readonly forged?: boolean;
}

function checkRunRecord(run: ActionsRun, listed: boolean): Record<string, unknown> {
  const record: Record<string, unknown> = {
    id: run.checkRunId,
    name: run.checkRunName,
    head_sha: run.headSha ?? run.sha,
    status: run.conclusion === undefined ? "in_progress" : "completed",
    app: { slug: "github-actions" },
  };
  if (listed || run.conclusion !== undefined) {
    record.conclusion = run.conclusion ?? null;
    record.html_url = `https://github.com/${run.repository}/actions/runs/${run.runId}/job/${run.checkRunId}`;
  }
  if (listed) {
    record.completed_at = run.conclusion === undefined ? null : "2026-12-01T00:00:00Z";
    record.output = { title: null, summary: null };
  }
  return record;
}

/** The job GitHub answers for run's check run, read by that check run's id. */
function jobRecord(run: ActionsRun, base: string): Record<string, unknown> {
  return {
    id: run.checkRunId,
    run_id: run.runId,
    run_attempt: run.runAttempt,
    name: run.checkRunName,
    head_sha: run.headSha ?? run.sha,
    status: run.conclusion === undefined ? "in_progress" : "completed",
    conclusion: run.conclusion ?? null,
    check_run_url: `${base}/repos/${run.repository}/check-runs/${run.checkRunId}`,
  };
}

/** The two variables a runner sets in a job granted `id-token: write`. */
export interface ActionsTokenRequest {
  /** ACTIONS_ID_TOKEN_REQUEST_URL. It carries a query of its own, as GitHub's does. */
  readonly requestUrl: string;
  /** ACTIONS_ID_TOKEN_REQUEST_TOKEN. */
  readonly requestToken: string;
}

/** The stand-in, once it serves. */
export interface FakeGitHubActions {
  /** Its base URL, which is both the issuer and the API base. */
  readonly url: string;
  /** The run's token endpoint, and the check run Dispatch reads for it. */
  addRun(run: ActionsRun): ActionsTokenRequest;
  /** The files of `dir` at `sha`: the whole directory, by file name. */
  setFiles(
    repository: string,
    sha: string,
    dir: string,
    files: Readonly<Record<string, string>>
  ): void;
  /** The one file at `path` at `sha`, as the contents read answers it. */
  setFile(repository: string, sha: string, path: string, content: string): void;
  /** The default branch answered by the repository read in fixture mode. */
  setDefaultBranch(repository: string, branch: string): void;
  /** GitHub's comparison status, with base and head in the request's order. */
  setCompare(repository: string, base: string, head: string, status: string): void;
  /** The immutable parents of a fixture commit, first parent first. */
  setParents(repository: string, sha: string, parents: readonly string[]): void;
  /** The API answer for one fixture pull request. */
  setPull(repository: string, number: number, pull: Readonly<Record<string, unknown>>): void;
  /** Holds every metadata read answered in API-only mode. Credentials are never recorded. */
  readonly reads: MetadataRead[];
  stop(): Promise<void>;
}

/** What a caller may change about the stand-in. */
export interface FakeGitHubActionsOptions {
  /** The `iss` of each token it mints; its own URL by default. */
  readonly issuer?: string;
  /** The repositories the App is installed on, by `<owner>/<name>`, each with its installation. */
  readonly installations?: Readonly<Record<string, number>>;
  /**
   * API-only mode. Repository GETs come from this source, not the fixture maps.
   * No discovery, key-set or Actions token endpoint exists in this mode.
   */
  readonly metadata?: GitHubMetadataSource;
  /** The only permitted controlled metadata change. All other fields remain genuine. */
  readonly checkRunHead?: { readonly id: string; readonly sha: string };
  /** Fixture-only bearer for the runner's direct check-run read, not metadata-mode reads. */
  readonly runnerApiToken?: string;
  /** Fixture-only: answer a commit's check-run and pull-request listings from added runs. */
  readonly commitListings?: boolean;
}

export interface MetadataAnswer {
  readonly status: number;
  readonly answer: unknown;
  readonly source: "GITHUB_TOKEN" | "fixture";
  /** Present only for the controlled check-run head replacement. */
  readonly original_head_sha?: string;
  readonly fixture_override?: "check-run-head";
}

/** A read-only source receives a repository API path and an Accept media type, never a bearer. */
export type GitHubMetadataSource = (route: string, accept: string) => Promise<MetadataAnswer>;

export interface MetadataRead extends MetadataAnswer {
  readonly method: string;
  readonly route: string;
}

/** Keeps identity and content digests, not arbitrary upstream text, in public receipts. */
function metadataSummary(route: string, status: number, answer: unknown): unknown {
  if (status < 200 || status >= 300) return { answered: false };
  const value = answer as Record<string, unknown>;
  if (typeof value !== "object" || value === null || Array.isArray(value)) {
    return { json_object: false };
  }
  const keep = (fields: readonly string[]): Record<string, unknown> =>
    Object.fromEntries(
      fields.filter((field) => field in value).map((field) => [field, value[field]])
    );
  if (/\/installation$/.test(route)) return keep(["id", "app_slug", "permissions"]);
  if (/\/access_tokens$/.test(route)) return { fixture_token_issued: true };
  if (/\/check-runs\/\d+$/.test(route)) {
    const app = value.app as { slug?: unknown } | undefined;
    return { ...keep(["id", "name", "head_sha", "status", "conclusion"]), app_slug: app?.slug };
  }
  if (/\/compare\//.test(route)) {
    const base = value.base_commit as { sha?: unknown } | undefined;
    const merge = value.merge_base_commit as { sha?: unknown } | undefined;
    return {
      ...keep(["status", "ahead_by", "behind_by", "total_commits"]),
      base_sha: base?.sha,
      merge_base_sha: merge?.sha,
    };
  }
  if (/\/git\/trees\//.test(route)) {
    const entries = Array.isArray(value.tree) ? value.tree : [];
    return {
      ...keep(["sha", "truncated"]),
      tree: entries.map((entry: Record<string, unknown>) => ({
        path: entry.path,
        mode: entry.mode,
        type: entry.type,
        sha: entry.sha,
        size: entry.size,
      })),
    };
  }
  if (/\/(?:git\/blobs|contents)\//.test(route)) {
    const bytes =
      value.encoding === "base64" && typeof value.content === "string"
        ? Buffer.from(value.content, "base64")
        : undefined;
    return {
      ...keep(["sha", "type", "size", "encoding"]),
      ...(bytes === undefined
        ? {}
        : {
            decoded_bytes: bytes.length,
            content_sha256: createHash("sha256").update(bytes).digest("hex"),
          }),
    };
  }
  if (/\/git\/ref\/heads\//.test(route)) {
    const object = value.object as { sha?: unknown; type?: unknown } | undefined;
    return { ref: value.ref, object: { sha: object?.sha, type: object?.type } };
  }
  return keep(["default_branch"]);
}

/**
 * Reads GitHub without writes, redirects, retries or caller credentials.
 * Errors contain neither the request token nor GitHub's response body.
 */
export function githubTokenMetadata(
  token: string,
  api = "https://api.github.com",
  stopped?: AbortSignal
): GitHubMetadataSource {
  let base: URL;
  try {
    base = new URL(api);
  } catch {
    throw new Error("the GitHub API URL is not an absolute URL");
  }
  const hostname = base.hostname.startsWith("[") ? base.hostname.slice(1, -1) : base.hostname;
  const loopback = isIP(hostname) !== 0 && (hostname.startsWith("127.") || hostname === "::1");
  if (
    base.username !== "" ||
    base.password !== "" ||
    base.search !== "" ||
    base.hash !== "" ||
    (base.protocol !== "https:" && !(base.protocol === "http:" && loopback))
  ) {
    throw new Error(
      "the GitHub API URL must be HTTPS, or loopback HTTP, without credentials or query"
    );
  }
  const apiBase = base.href.replace(/\/$/, "");
  return async (route, accept) => {
    if (!route.startsWith("/repos/") || route.includes("#")) {
      throw new Error("the GitHub metadata source accepts repository reads only");
    }
    if (token === "") throw new Error("GitHub metadata needs GITHUB_TOKEN");
    let response: Response;
    try {
      response = await fetch(`${apiBase}${route}`, {
        headers: {
          Authorization: `Bearer ${token}`,
          Accept: accept,
          "X-GitHub-Api-Version": "2022-11-28",
        },
        redirect: "manual",
        signal:
          stopped === undefined
            ? AbortSignal.timeout(30_000)
            : AbortSignal.any([stopped, AbortSignal.timeout(30_000)]),
      });
    } catch {
      throw new Error("the GitHub metadata request failed");
    }
    let answer: unknown;
    try {
      answer = await response.json();
    } catch {
      throw new Error("GitHub metadata answered no JSON");
    }
    return { status: response.status, answer, source: "GITHUB_TOKEN" };
  };
}

/** Records one read after it finishes. Its public answer is an allow-listed summary. */
export async function readMetadata(
  source: GitHubMetadataSource,
  reads: MetadataRead[],
  route: string,
  accept = "application/vnd.github+json",
  override?: (result: MetadataAnswer) => MetadataAnswer
): Promise<MetadataAnswer> {
  try {
    let result = await source(route, accept);
    if (override !== undefined) result = override(result);
    reads.push({
      ...result,
      method: "GET",
      route,
      answer: metadataSummary(route, result.status, result.answer),
    });
    return result;
  } catch {
    reads.push({
      method: "GET",
      route,
      status: 502,
      source: "GITHUB_TOKEN",
      answer: { answered: false },
    });
    throw new Error("the GitHub metadata read failed");
  }
}

/** A JWT signed with RS256 by `key`, whose header names `kid` (KEY_ID by default). */
export function signJwt(
  key: KeyObject,
  claims: Readonly<Record<string, unknown>>,
  kid = KEY_ID
): string {
  const input = [{ alg: "RS256", typ: "JWT", kid }, claims]
    .map((part) => Buffer.from(JSON.stringify(part)).toString("base64url"))
    .join(".");
  return `${input}.${sign("sha256", Buffer.from(input), key).toString("base64url")}`;
}

/** GitHub's answer for a resource it does not have. */
function notFound(what: string): Response {
  return Response.json({ message: `Not Found: ${what}` }, { status: 404 });
}

/** Starts the stand-in on a loopback port the system picks; it serves once this returns. */
export function startFakeGitHubActions(options: FakeGitHubActionsOptions = {}): FakeGitHubActions {
  // The API-only adapter holds no issuer signing key.
  const keys =
    options.metadata === undefined
      ? {
          published: generateKeyPairSync("rsa", { modulusLength: 2048 }),
          forger: generateKeyPairSync("rsa", { modulusLength: 2048 }),
        }
      : undefined;
  const fixtureOnly = (what: string): void => {
    if (keys === undefined) throw new Error(`API-only metadata cannot ${what}`);
  };
  const installations = new Map(Object.entries(options.installations ?? {}));
  const installationTokens = new Map(
    [...installations.values()].map((id) => [id, fixtureSecret("install")])
  );
  const runs = new Map<string, ActionsRun>();
  const checkRuns = new Map<string, ActionsRun>();
  // "<owner>/<name>@<sha>:<dir>" → file name → blob id, and blob id → content.
  const trees = new Map<string, Map<string, string>>();
  const blobs = new Map<string, string>();
  // "<owner>/<name>@<sha>:<path>" → content, for the contents read.
  const contents = new Map<string, string>();
  const defaultBranches = new Map<string, string>();
  const comparisons = new Map<string, string>();
  const parents = new Map<string, readonly string[]>();
  const pulls = new Map<string, Readonly<Record<string, unknown>>>();
  const reads: MetadataRead[] = [];
  const fixtureAnswer = (request: Request, url: URL, answer: unknown, status = 200): Response => {
    if (options.metadata !== undefined) {
      const route = `${url.pathname}${url.search}`;
      reads.push({
        method: request.method,
        route,
        status,
        source: "fixture",
        answer: metadataSummary(route, status, answer),
      });
    }
    return Response.json(answer, { status });
  };

  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request): Promise<Response> {
      const url = new URL(request.url);
      const base = url.origin;
      const issuer = options.issuer ?? base;

      if (
        keys !== undefined &&
        request.method === "GET" &&
        url.pathname === "/.well-known/openid-configuration"
      ) {
        return Response.json({
          issuer,
          jwks_uri: `${base}/keys`,
          response_types_supported: ["id_token"],
          subject_types_supported: ["public"],
          id_token_signing_alg_values_supported: ["RS256"],
        });
      }
      if (keys !== undefined && request.method === "GET" && url.pathname === "/keys") {
        return Response.json({
          keys: [
            {
              ...keys.published.publicKey.export({ format: "jwk" }),
              kid: KEY_ID,
              alg: "RS256",
              use: "sig",
            },
          ],
        });
      }

      if (keys !== undefined && request.method === "GET" && url.pathname === "/_actions/token") {
        const bearer = request.headers.get("Authorization")?.replace(/^Bearer /i, "") ?? "";
        const run = runs.get(bearer);
        if (run === undefined) {
          return Response.json({ message: "Bad credentials" }, { status: 401 });
        }
        const now = Math.floor(Date.now() / 1000);
        const owner = run.repository.split("/")[0] ?? "";
        const workflowRef = `${run.repository}/${run.workflow}@${run.ref}`;
        const claims = {
          iss: issuer,
          aud: url.searchParams.get("audience") ?? `https://github.com/${owner}`,
          sub: `repo:${run.repository}:ref:${run.ref}`,
          iat: now,
          nbf: now,
          exp: now + TOKEN_SECONDS,
          // A fresh one for each request, as GitHub mints one: the broker spends each once.
          jti: crypto.randomUUID(),
          repository: run.repository,
          repository_owner: owner,
          workflow_ref: workflowRef,
          ...(run.workflowSha === undefined ? {} : { workflow_sha: run.workflowSha }),
          // A job written directly in its workflow gets job_workflow_ref equal to workflow_ref
          // (measured on real runs on 2026-11-16); a job of a reusable workflow gets that file at
          // the ref it was called at (run.jobWorkflowRef), as a result entry's run is. The broker
          // refuses a token without it.
          job_workflow_ref: run.jobWorkflowRef ?? workflowRef,
          // The commit of that file the job ran, which the broker requires of a result entry's
          // run: here the run's own commit, the one commit setFile serves the file at.
          job_workflow_sha: run.jobWorkflowSha ?? run.sha,
          ref: run.ref,
          ref_type: "branch",
          sha: run.sha,
          event_name: run.eventName ?? "push",
          ...(run.baseRef === undefined ? {} : { base_ref: run.baseRef }),
          ...(run.headRef === undefined ? {} : { head_ref: run.headRef }),
          run_id: String(run.runId),
          run_attempt: String(run.runAttempt),
          runner_environment: "github-hosted",
          check_run_id: String(run.checkRunId),
        };
        const key = run.forged === true ? keys.forger.privateKey : keys.published.privateKey;
        return Response.json({ count: 1, value: signJwt(key, claims) });
      }

      const installation = url.pathname.match(/^\/repos\/([^/]+)\/([^/]+)\/installation$/);
      if (request.method === "GET" && installation !== null) {
        const repository = `${installation[1]}/${installation[2]}`;
        const id = installations.get(repository);
        if (id === undefined) return notFound(`the App is not installed on ${repository}`);
        return fixtureAnswer(request, url, {
          id,
          app_slug: "dispatch-local",
          account: { login: installation[1] },
          permissions: { checks: "read", contents: "read" },
        });
      }
      const mint = url.pathname.match(/^\/app\/installations\/(\d+)\/access_tokens$/);
      if (request.method === "POST" && mint !== null) {
        return fixtureAnswer(
          request,
          url,
          {
            token: installationTokens.get(Number(mint[1])),
            expires_at: new Date(Date.now() + 60 * 60 * 1000).toISOString(),
          },
          201
        );
      }

      // Every read of a repository's contents and checks takes an installation token.
      const repositoryRead = url.pathname.match(/^\/repos\/([^/]+)\/([^/]+)(?:\/(.+))?$/);
      if (request.method === "GET" && repositoryRead !== null) {
        const repository = `${repositoryRead[1]}/${repositoryRead[2]}`;
        const rest = repositoryRead[3] ?? "";
        const id = installations.get(repository);
        if (id === undefined) return notFound(repository);
        const runnerRead =
          keys !== undefined &&
          options.runnerApiToken !== undefined &&
          request.headers.get("Authorization") === `Bearer ${options.runnerApiToken}` &&
          /^check-runs\/\d+$/.test(rest);
        if (
          !runnerRead &&
          request.headers.get("Authorization") !== `Bearer ${installationTokens.get(id)}`
        ) {
          return Response.json({ message: "Requires authentication" }, { status: 401 });
        }
        if (options.metadata !== undefined) {
          const route = `${url.pathname}${url.search}`;
          if (
            rest !== "" &&
            !/^(?:check-runs\/\d+|compare\/[^/]+|git\/trees\/[^/]+|git\/blobs\/[0-9a-f]{40}|contents\/.+)$/.test(
              rest
            )
          ) {
            return fixtureAnswer(request, url, { message: "Unserved metadata route" }, 404);
          }
          try {
            const result = await readMetadata(
              options.metadata,
              reads,
              route,
              request.headers.get("Accept") ?? "application/vnd.github+json",
              (result) => {
                if (
                  result.status === 200 &&
                  options.checkRunHead !== undefined &&
                  rest === `check-runs/${options.checkRunHead.id}`
                ) {
                  const genuine = z
                    .object({ head_sha: z.string().regex(/^[0-9a-f]{40}$/) })
                    .passthrough()
                    .parse(result.answer);
                  return {
                    ...result,
                    original_head_sha: genuine.head_sha,
                    fixture_override: "check-run-head",
                    answer: { ...genuine, head_sha: options.checkRunHead.sha },
                  };
                }
                return result;
              }
            );
            return Response.json(result.answer, { status: result.status });
          } catch {
            return Response.json({ message: "Metadata source failed" }, { status: 502 });
          }
        }
        if (rest === "") {
          const branch = defaultBranches.get(repository);
          return branch === undefined
            ? notFound(repository)
            : fixtureAnswer(request, url, { default_branch: branch });
        }
        const compare = rest.match(/^compare\/(.+)\.\.\.(.+)$/);
        if (compare !== null) {
          const status = comparisons.get(
            `${repository}@${decodeURIComponent(compare[1] ?? "")}...${decodeURIComponent(compare[2] ?? "")}`
          );
          return status === undefined
            ? notFound("comparison")
            : fixtureAnswer(request, url, { status });
        }
        const commit = rest.match(/^(?:git\/)?commits\/([0-9a-f]{40})$/);
        if (commit !== null) {
          const held = parents.get(`${repository}@${commit[1]}`);
          return held === undefined
            ? notFound("commit parents")
            : Response.json({ sha: commit[1], parents: held.map((sha) => ({ sha })) });
        }
        const pull = rest.match(/^pulls\/(\d+)$/);
        if (pull !== null) {
          const answer = pulls.get(`${repository}#${pull[1]}`);
          return answer === undefined ? notFound("pull request") : Response.json(answer);
        }
        // Listings are opt-in; without them this fake answers GitHub's 404.
        const commitPulls = rest.match(/^commits\/([0-9a-f]{40})\/pulls$/);
        if (options.commitListings === true && commitPulls !== null) return Response.json([]);
        const commitChecks = rest.match(/^commits\/([0-9a-f]{40})\/check-runs$/);
        if (options.commitListings === true && commitChecks !== null) {
          const found = [...checkRuns.values()].filter(
            (run) => run.repository === repository && (run.headSha ?? run.sha) === commitChecks[1]
          );
          return Response.json({
            total_count: found.length,
            check_runs: found.map((run) => checkRunRecord(run, true)),
          });
        }

        const checkRun = rest.match(/^check-runs\/(\d+)$/);
        if (checkRun !== null) {
          const run = checkRuns.get(`${repository}#${checkRun[1]}`);
          if (run === undefined) return notFound(`check run ${checkRun[1]}`);
          return Response.json(checkRunRecord(run, false));
        }

        const job = rest.match(/^actions\/jobs\/(\d+)$/);
        if (job !== null) {
          const run = checkRuns.get(`${repository}#${job[1]}`);
          if (run === undefined) return notFound(`job ${job[1]}`);
          return Response.json(jobRecord(run, base));
        }

        // `git/trees/{sha}:{dir}`, the ":" kept and the "/" of the directory percent-encoded, as
        // the Go client escapes it.
        const tree = rest.match(/^git\/trees\/([^/]+)$/);
        if (tree !== null) {
          const [sha = "", dir = ""] = decodeURIComponent(tree[1] ?? "").split(":", 2);
          const files = trees.get(`${repository}@${sha}:${dir}`);
          if (files === undefined) return notFound(`${dir} at ${sha}`);
          return Response.json({
            sha: createHash("sha1").update(`${repository}@${sha}:${dir}`).digest("hex"),
            truncated: false,
            tree: [...files].map(([name, blob]) => ({
              path: name,
              mode: "100644",
              type: "blob",
              sha: blob,
              size: Buffer.byteLength(blobs.get(blob) ?? ""),
            })),
          });
        }
        const blob = rest.match(/^git\/blobs\/([0-9a-f]{40})$/);
        if (blob !== null) {
          const content = blobs.get(blob[1] ?? "");
          if (content === undefined) return notFound(`blob ${blob[1]}`);
          return Response.json({
            content: Buffer.from(content).toString("base64"),
            encoding: "base64",
          });
        }
        // `contents/{path}?ref={sha}`, each part of the path percent-encoded, as the Go client
        // escapes it; GitHub's 404 both for a path the commit does not hold and for no such ref.
        const file = rest.match(/^contents\/(.+)$/);
        if (file !== null) {
          const path = (file[1] ?? "").split("/").map(decodeURIComponent).join("/");
          const sha = url.searchParams.get("ref") ?? "";
          const content = contents.get(`${repository}@${sha}:${path}`);
          if (content === undefined) return notFound(`${path} at ${sha}`);
          return Response.json({
            type: "file",
            size: Buffer.byteLength(content),
            encoding: "base64",
            content: Buffer.from(content).toString("base64"),
          });
        }
      }

      return notFound(`${request.method} ${url.pathname}`);
    },
  });
  const url = `http://127.0.0.1:${server.port}`;

  return {
    url,
    reads,
    addRun(run: ActionsRun): ActionsTokenRequest {
      fixtureOnly("mint Actions tokens");
      const requestToken = fixtureSecret("actions");
      runs.set(requestToken, run);
      checkRuns.set(`${run.repository}#${run.checkRunId}`, run);
      return { requestUrl: `${url}/_actions/token?api-version=2.0`, requestToken };
    },
    setFiles(repository, sha, dir, files): void {
      fixtureOnly("set fixture files");
      const listing = new Map<string, string>();
      for (const [name, content] of Object.entries(files)) {
        const id = createHash("sha1").update(content).digest("hex");
        blobs.set(id, content);
        listing.set(name, id);
      }
      trees.set(`${repository}@${sha}:${dir}`, listing);
    },
    setFile(repository, sha, path, content): void {
      fixtureOnly("set fixture files");
      contents.set(`${repository}@${sha}:${path}`, content);
    },
    setDefaultBranch(repository, branch): void {
      fixtureOnly("set a fixture branch");
      defaultBranches.set(repository, branch);
    },
    setCompare(repository, base, head, status): void {
      fixtureOnly("set a fixture compare");
      comparisons.set(`${repository}@${base}...${head}`, status);
    },
    setParents(repository, sha, values): void {
      fixtureOnly("set fixture parents");
      parents.set(`${repository}@${sha}`, [...values]);
    },
    setPull(repository, number, pull): void {
      fixtureOnly("set a fixture pull request");
      pulls.set(`${repository}#${number}`, pull);
    },
    async stop(): Promise<void> {
      await server.stop(true);
    },
  };
}
