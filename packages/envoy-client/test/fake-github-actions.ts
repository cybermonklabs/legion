import { createHash, generateKeyPairSync, type KeyObject, sign } from "node:crypto";
import { isIP } from "node:net";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { z } from "zod";

export const GITHUB_ACTIONS_ISSUER = "https://token.actions.githubusercontent.com";

const KEY_ID = "actions-local-key";

const TOKEN_SECONDS = 300;

export interface ActionsRun {
  readonly repository: string;
  readonly workflow: string;
  readonly jobWorkflowRef?: string;
  readonly ref: string;
  readonly sha: string;
  readonly runId: number;
  readonly runAttempt: number;
  readonly checkRunId: number;
  readonly checkRunName: string;
  readonly forged?: boolean;
}

export interface ActionsTokenRequest {
  readonly requestUrl: string;
  readonly requestToken: string;
}

export interface FakeGitHubActions {
  readonly url: string;
  addRun(run: ActionsRun): ActionsTokenRequest;
  setFiles(
    repository: string,
    sha: string,
    dir: string,
    files: Readonly<Record<string, string>>
  ): void;
  setFile(repository: string, sha: string, path: string, content: string): void;
  setDefaultBranch(repository: string, branch: string): void;
  setCompare(repository: string, base: string, head: string, status: string): void;
  readonly reads: MetadataRead[];
  stop(): Promise<void>;
}

export interface FakeGitHubActionsOptions {
  readonly issuer?: string;
  readonly installations?: Readonly<Record<string, number>>;
  readonly metadata?: GitHubMetadataSource;
  readonly checkRunHead?: { readonly id: string; readonly sha: string };
}

export interface MetadataAnswer {
  readonly status: number;
  readonly answer: unknown;
  readonly source: "GITHUB_TOKEN" | "fixture";
  readonly original_head_sha?: string;
  readonly fixture_override?: "check-run-head";
}

export type GitHubMetadataSource = (route: string, accept: string) => Promise<MetadataAnswer>;

export interface MetadataRead extends MetadataAnswer {
  readonly method: string;
  readonly route: string;
}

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

function notFound(what: string): Response {
  return Response.json({ message: `Not Found: ${what}` }, { status: 404 });
}

export function startFakeGitHubActions(options: FakeGitHubActionsOptions = {}): FakeGitHubActions {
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
  const trees = new Map<string, Map<string, string>>();
  const blobs = new Map<string, string>();
  const contents = new Map<string, string>();
  const defaultBranches = new Map<string, string>();
  const comparisons = new Map<string, string>();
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
          jti: crypto.randomUUID(),
          repository: run.repository,
          repository_owner: owner,
          workflow_ref: workflowRef,
          job_workflow_ref: run.jobWorkflowRef ?? workflowRef,
          job_workflow_sha: run.sha,
          ref: run.ref,
          ref_type: "branch",
          sha: run.sha,
          event_name: "push",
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

      const repositoryRead = url.pathname.match(/^\/repos\/([^/]+)\/([^/]+)(?:\/(.+))?$/);
      if (request.method === "GET" && repositoryRead !== null) {
        const repository = `${repositoryRead[1]}/${repositoryRead[2]}`;
        const rest = repositoryRead[3] ?? "";
        const id = installations.get(repository);
        if (id === undefined) return notFound(repository);
        if (request.headers.get("Authorization") !== `Bearer ${installationTokens.get(id)}`) {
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

        const checkRun = rest.match(/^check-runs\/(\d+)$/);
        if (checkRun !== null) {
          const run = checkRuns.get(`${repository}#${checkRun[1]}`);
          if (run === undefined) return notFound(`check run ${checkRun[1]}`);
          return Response.json({
            id: run.checkRunId,
            name: run.checkRunName,
            head_sha: run.sha,
            status: "in_progress",
            app: { slug: "github-actions" },
          });
        }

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
    async stop(): Promise<void> {
      await server.stop(true);
    },
  };
}
