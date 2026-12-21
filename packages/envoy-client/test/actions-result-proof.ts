import { generateKeyPairSync } from "node:crypto";
import { closeSync, mkdirSync, mkdtempSync, openSync, realpathSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import * as path from "node:path";
import { parseArgs } from "node:util";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { z } from "zod";
import { dispatchCliEnvironment } from "./dispatch-child-environment";
import { type DispatchStack, startDispatchStack, testDatabaseServer } from "./dispatch-stack";
import { type PortChosen, releaseAll, untilStopped } from "./envoy-stack";
import {
  type FakeGitHubActions,
  GITHUB_ACTIONS_ISSUER,
  githubTokenMetadata,
  type MetadataRead,
  readMetadata,
  signJwt,
  startFakeGitHubActions,
} from "./fake-github-actions";

/** These are manual probes, not the scheduled or ordinary-CI refusal suite. */
export const PROBE_OUTCOMES = {
  standalone: { status: 201, code: null },
  nonancestor: { status: 403, code: "COMMIT_NOT_THE_CHECK_RUNS" },
  offdefault: { status: 403, code: "WORKFLOW_NOT_CI" },
  reusable: { status: 403, code: "RUN_EVENT_REFUSED" },
  "other-workflow": { status: 403, code: "RUN_EVENT_REFUSED" },
  "checkrun-mismatch": { status: 403, code: "CHECK_RUN_NOT_THE_RUNS" },
  "forged-token": { status: 401, code: "ACTIONS_TOKEN_INVALID" },
} as const;
export type ProbeContext = keyof typeof PROBE_OUTCOMES;

const DEEP = ".github/workflows/formal-models-deep-jobs.yaml";
const CALLED = ".github/workflows/formal-models-deep-called.yaml";
const OTHER = ".github/workflows/formal-models-other-manual.yaml";
const COMMIT = /^[0-9a-f]{40}$/;
const DECIMAL = /^[1-9][0-9]*$/;
/** A host label as Dispatch's weborigin.Parse takes one: a lowercase DNS label. */
const ORIGIN_LABEL = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/;
const OBSERVED =
  "Intentionally failing result-proof fixture. This is a transport probe, not model proof.";
const PERSON = "probe@example.com";
const PROJECT = "PROBE";
const { PATH: SHELL_PATH = "", HOME: SHELL_HOME = "" } = process.env;
const GIT_ISOLATION = {
  GIT_CONFIG_GLOBAL: "/dev/null",
  GIT_CONFIG_NOSYSTEM: "1",
  GIT_TERMINAL_PROMPT: "0",
};

const ClaimsSchema = z
  .object({
    iss: z.literal(GITHUB_ACTIONS_ISSUER),
    aud: z.string(),
    repository: z.string().min(1),
    workflow_ref: z.string().min(1),
    workflow_sha: z.string().regex(COMMIT),
    job_workflow_ref: z.string().min(1),
    job_workflow_sha: z.string().regex(COMMIT),
    ref: z.string().min(1),
    sha: z.string().regex(COMMIT),
    event_name: z.string().min(1),
    run_id: z.string().regex(DECIMAL),
    run_attempt: z.string().regex(DECIMAL),
    check_run_id: z.string().regex(DECIMAL),
    runner_environment: z.string().min(1),
    exp: z.number(),
  })
  .passthrough();
type RunClaims = z.infer<typeof ClaimsSchema>;

export interface ProofOptions {
  readonly driverCheckout: string;
  readonly driverCommit: string;
  readonly candidateCheckout: string;
  readonly candidateCommit: string;
  readonly repository: string;
  readonly sandboxCommit: string;
  readonly checkedAncestor: string;
  readonly check: string;
  readonly context: ProbeContext;
  readonly receipt: string;
  readonly audience?: string;
  readonly defaultBranch: string;
  readonly negativeRef?: string;
  readonly negativeCommit?: string;
  readonly localForged: boolean;
}

const HELP = `Usage: bun <driver>/packages/envoy-client/test/actions-result-proof.ts [options]

Required:
  --driver-checkout <path>    Clean driver checkout containing this script
  --driver-commit <sha>       Full immutable driver commit
  --candidate-checkout <path> Clean candidate checkout, built here for this run
  --candidate-commit <sha>    Full immutable candidate commit
  --repository <owner/name>  Repository of the genuine reporting job
  --sandbox-commit <sha>     B, the committed manual-workflow surface
  --checked-ancestor <sha>   A, the older committed probe check (nonsecret configuration)
  --check <id>               The probe check at A, naming job reconcile
  --probe-context <context>  ${Object.keys(PROBE_OUTCOMES).join(" | ")}
  --receipt <path>           Credential-free JSON output after checkout/output validation

Other options:
  --default-branch <branch>  Expected real default branch (default: main)
  --negative-ref <ref>       Real refs/heads/... for nonancestor, offdefault and checkrun-mismatch
  --negative-commit <sha>    Pinned head of that real ref, not an invented commit
  --audience <audience>      OIDC audience (default: the candidate's DISPATCH_SERVER_URL);
                             an http(s) origin is also passed as DISPATCH_SERVED_ORIGINS
  --local-forged            Forged-token smoke only, with explicitly marked fixture run claims
  --help                    Print this text without starting processes

Environment:
  DISPATCH_TEST_DATABASE_URL names an existing isolated test PostgreSQL server.
  TMPDIR names scratch outside both checkouts. Go and Bun must be on PATH.
  Genuine jobs need GITHUB_TOKEN, ACTIONS_ID_TOKEN_REQUEST_URL and ACTIONS_ID_TOKEN_REQUEST_TOKEN.
  LEGION_PROOF_DEADLINE_MS, the step's deadline in epoch milliseconds, ends the candidate's start;
  unset, the start has 120 s from the server's spawn, and the driver says so on stderr.

One POST, no outcome retries or skips. The driver stops its candidate and metadata adapter,
drops its fresh database, and removes its scratch on success or failure. It starts no broker.
A failure before both checkouts and the output path are validated writes no receipt.
`;

/** Parses nonsecret configuration. Credentials are environment inputs, never command arguments. */
export function proofOptions(args: string[]): ProofOptions | undefined {
  if (args.length === 1 && args[0] === "--help") return undefined;
  const stringOptions = [
    "driver-checkout",
    "driver-commit",
    "candidate-checkout",
    "candidate-commit",
    "repository",
    "sandbox-commit",
    "checked-ancestor",
    "check",
    "probe-context",
    "receipt",
    "audience",
    "default-branch",
    "negative-ref",
    "negative-commit",
  ];
  let values: Record<string, string | boolean | undefined>;
  try {
    values = parseArgs({
      args,
      options: {
        ...Object.fromEntries(stringOptions.map((name) => [name, { type: "string" as const }])),
        "local-forged": { type: "boolean" },
      },
      strict: true,
      allowPositionals: false,
    }).values;
  } catch {
    throw new Error("invalid proof arguments; use --help");
  }
  const required = (name: string): string => {
    const value = values[name];
    if (typeof value !== "string" || value === "") throw new Error(`--${name} is required`);
    return value;
  };
  const context = required("probe-context");
  if (!Object.hasOwn(PROBE_OUTCOMES, context))
    throw new Error("--probe-context is not one of the seven probes");
  const options: ProofOptions = {
    driverCheckout: path.resolve(required("driver-checkout")),
    driverCommit: required("driver-commit"),
    candidateCheckout: path.resolve(required("candidate-checkout")),
    candidateCommit: required("candidate-commit"),
    repository: required("repository"),
    sandboxCommit: required("sandbox-commit"),
    checkedAncestor: required("checked-ancestor"),
    check: required("check"),
    context: context as ProbeContext,
    receipt: path.resolve(required("receipt")),
    ...(typeof values.audience === "string" ? { audience: values.audience } : {}),
    defaultBranch: typeof values["default-branch"] === "string" ? values["default-branch"] : "main",
    ...(typeof values["negative-ref"] === "string" ? { negativeRef: values["negative-ref"] } : {}),
    ...(typeof values["negative-commit"] === "string"
      ? { negativeCommit: values["negative-commit"] }
      : {}),
    localForged: values["local-forged"] === true,
  };
  for (const commit of [
    options.driverCommit,
    options.candidateCommit,
    options.sandboxCommit,
    options.checkedAncestor,
  ]) {
    if (!COMMIT.test(commit)) throw new Error("each commit must be 40 lowercase hex digits");
  }
  if (!/^[a-zA-Z0-9_.-]+\/[a-zA-Z0-9_.-]+$/.test(options.repository))
    throw new Error("--repository must be owner/name");
  if (options.sandboxCommit === options.checkedAncestor)
    throw new Error("A must be strictly older than B");
  if (options.audience === "") throw new Error("audience must not be empty");
  if (options.defaultBranch === "") throw new Error("default branch must not be empty");
  if (options.localForged && context !== "forged-token")
    throw new Error("--local-forged is only for forged-token");
  if (["nonancestor", "offdefault", "checkrun-mismatch"].includes(context)) {
    if (
      !options.negativeRef?.startsWith("refs/heads/") ||
      options.negativeRef === `refs/heads/${options.defaultBranch}`
    ) {
      throw new Error("this probe needs --negative-ref naming a different real branch");
    }
    if (!COMMIT.test(options.negativeCommit ?? ""))
      throw new Error("this probe needs --negative-commit");
  }
  return options;
}

/**
 * audience as an http(s) origin, one trailing slash trimmed, where Dispatch's weborigin.Parse takes
 * it: no path, user, query or fragment, lowercase DNS labels, and the browser's spelling (a
 * lowercase scheme and host, no default port). Anything else is no origin.
 */
function audienceOrigin(audience: string): string | undefined {
  const origin = audience.endsWith("/") ? audience.slice(0, -1) : audience;
  let parsed: URL;
  try {
    parsed = new URL(origin);
  } catch {
    return undefined;
  }
  if (parsed.protocol !== "http:" && parsed.protocol !== "https:") return undefined;
  if (parsed.origin !== origin || parsed.port === "0") return undefined;
  const labels = parsed.hostname.split(".");
  return labels.every(
    (label) =>
      label.length <= 63 &&
      ORIGIN_LABEL.test(label) &&
      (label.slice(2, 4) !== "--" || label.startsWith("xn--"))
  )
    ? origin
    : undefined;
}

/**
 * The candidate settings an explicit audience adds. A candidate that reads
 * DISPATCH_RESULTS_OIDC_AUDIENCE takes it there. A candidate that takes a token minted for its
 * DISPATCH_SERVER_URL or a served origin takes an http(s) origin through DISPATCH_SERVED_ORIGINS.
 * Without an audience the driver adds neither: the token's audience is DISPATCH_SERVER_URL.
 */
export function audienceEnvironment(audience: string | undefined): Record<string, string> {
  if (audience === undefined) return {};
  const origin = audienceOrigin(audience);
  return origin === undefined
    ? { DISPATCH_RESULTS_OIDC_AUDIENCE: audience }
    : { DISPATCH_RESULTS_OIDC_AUDIENCE: origin, DISPATCH_SERVED_ORIGINS: origin };
}

/**
 * The audience the token carries: an explicit one as audienceEnvironment passes it to the
 * candidate, else serverUrl, the candidate's own DISPATCH_SERVER_URL.
 */
export function proofAudience(audience: string | undefined, serverUrl: string): string {
  return audience === undefined ? serverUrl : (audienceOrigin(audience) ?? audience);
}

/** The candidate's start's bound, from its server's spawn, when the step names no deadline. */
export const CANDIDATE_START_BOUND_MS = 120_000;

/**
 * What the candidate's start needs so that its wait for the server ends at the step's deadline,
 * LEGION_PROOF_DEADLINE_MS in `env`: nothing when it is set. A sandbox workflow that sets none
 * still runs: the start keeps CANDIDATE_START_BOUND_MS from the server's spawn. The stack reads a
 * deadline before it builds the candidate, so this names one in `env` at once, and its
 * `portChosen`, which the stack calls just before the spawn, moves it there and writes one line
 * to `report` that names the bound and the variable.
 */
export function candidateDeadline(
  env: Record<string, string | undefined> = process.env,
  report: (line: string) => void = (line) => process.stderr.write(`${line}\n`)
): { readonly portChosen?: PortChosen } {
  if (env.LEGION_PROOF_DEADLINE_MS) return {};
  const fromNow = (): number => {
    const deadline = Date.now() + CANDIDATE_START_BOUND_MS;
    env.LEGION_PROOF_DEADLINE_MS = String(deadline);
    return deadline;
  };
  fromNow();
  return {
    portChosen: async () => {
      const deadline = fromNow();
      report(
        `actions-result-proof: LEGION_PROOF_DEADLINE_MS is not set, so the candidate's start waits ${CANDIDATE_START_BOUND_MS} ms from its spawn, until ${new Date(deadline).toISOString()}; set it to the step's deadline in epoch milliseconds`
      );
    },
  };
}

/** Only equality/presence booleans leave the token decoder. The candidate still verifies it. */
export function claimChecks(
  options: ProofOptions,
  claims: RunClaims,
  audience: string
): Record<string, boolean> {
  const ref =
    options.context === "offdefault" ? options.negativeRef : `refs/heads/${options.defaultBranch}`;
  const caller = options.context === "other-workflow" ? OTHER : DEEP;
  const job = options.context === "reusable" ? CALLED : caller;
  return {
    issuer_is_github: claims.iss === GITHUB_ACTIONS_ISSUER,
    audience_matches: claims.aud === audience,
    repository_matches: claims.repository === options.repository,
    event_is_manual: claims.event_name === "workflow_dispatch",
    ref_matches_context: claims.ref === ref,
    workflow_matches_context: claims.workflow_ref === `${options.repository}/${caller}@${ref}`,
    job_workflow_matches_context: claims.job_workflow_ref === `${options.repository}/${job}@${ref}`,
    reporting_commit_matches:
      claims.sha ===
      (options.context === "offdefault" ? options.negativeCommit : options.sandboxCommit),
    configured_ancestor_differs_from_reporting: claims.sha !== options.checkedAncestor,
    workflow_commit_present: COMMIT.test(claims.workflow_sha),
    job_workflow_commit_present: COMMIT.test(claims.job_workflow_sha),
    run_id_present: DECIMAL.test(claims.run_id),
    run_attempt_present: DECIMAL.test(claims.run_attempt),
    check_run_id_present: DECIMAL.test(claims.check_run_id),
    runner_environment_present: claims.runner_environment !== "",
    token_is_current: claims.exp > Math.floor(Date.now() / 1000),
  };
}

/** A local signature with genuine-issuer claims. This function never starts an issuer. */
export function forgeActionsToken(claims: RunClaims, kid: string): string {
  const key = generateKeyPairSync("rsa", { modulusLength: 2048 });
  return signJwt(key.privateKey, claims, kid);
}

interface StoredIdentity {
  id: string;
  commit_sha: string;
  repository: string;
  check_id: string;
  verdict: string;
  job: string;
  leg: string;
  run_id: string;
  attempt: number;
  check_run_id: string;
  workflow_ref: string;
}

interface Receipt {
  kind: "actions-result-probe";
  fixture: true;
  model_proof: false;
  context: ProbeContext;
  outcome: "failed" | "passed";
  stage: string;
  commits: {
    driver: string;
    candidate: string;
    sandbox: string;
    configured_ancestor: string;
    checked: string;
    reporting: string | null;
    workflow: string | null;
    job_workflow: string | null;
    negative: string | null;
  };
  run_url: string | null;
  claim_source: "runner" | "local-forged-fixture";
  claims: Record<string, boolean>;
  request: {
    expected: { status: number; code: string | null };
    actual: { status: number; code: string | null } | null;
    before_total_rows: number | null;
    after_total_rows: number | null;
  };
  metadata_reads: MetadataRead[];
  input_reads: MetadataRead[];
  stored: StoredIdentity[];
  client_reads: { checked: number; reporting: number } | null;
  cleanup_complete: boolean;
}

/** Compares the complete database transition, not a result listing at one commit. */
export function requireProbeOutcome(
  context: ProbeContext,
  actual: { status: number; code: string | null },
  before: number,
  after: number
): void {
  const expected = PROBE_OUTCOMES[context];
  if (actual.status !== expected.status || actual.code !== expected.code)
    throw new Error("the probe answered an unexpected status or code");
  if (before !== 0 || after !== (context === "standalone" ? 1 : 0))
    throw new Error("the probe stored an unexpected total row count");
}

/** Checks the statement returned by the existing client, not just the SQL identity columns. */
export function requireStoredProbe(
  options: ProofOptions,
  claims: RunClaims,
  id: string,
  value: unknown
): void {
  const parsed = z
    .object({
      id: z.literal(id),
      attestation: z.object({
        subject: z
          .array(
            z.object({
              digest: z.object({ gitCommit: z.literal(options.checkedAncestor) }),
            })
          )
          .length(1),
        predicate: z.object({
          project: z.literal(PROJECT),
          check: z.literal(options.check),
          verdict: z.literal("fail"),
          observed: z.literal(OBSERVED),
          job: z.literal("reconcile"),
          leg: z.literal(""),
          run: z.object({
            repository: z.literal(claims.repository),
            workflow_ref: z.literal(claims.job_workflow_ref),
            ref: z.literal(claims.ref),
            event_name: z.literal(claims.event_name),
            run_id: z.literal(claims.run_id),
            attempt: z.literal(Number(claims.run_attempt)),
            check_run_id: z.literal(claims.check_run_id),
            runner_environment: z.literal(claims.runner_environment),
          }),
        }),
      }),
    })
    .safeParse(value);
  if (!parsed.success) {
    throw new Error(
      "the stored probe lost its checked commit, verdict or authenticated reporting identity"
    );
  }
}

async function confirmCheckout(
  checkout: string,
  commit: string,
  stopped: AbortSignal
): Promise<void> {
  stopped.throwIfAborted();
  const run = async (args: string[]): Promise<string> => {
    const child = Bun.spawn(["git", ...args], {
      cwd: checkout,
      env: {
        PATH: SHELL_PATH,
        HOME: SHELL_HOME,
        ...GIT_ISOLATION,
        GIT_OPTIONAL_LOCKS: "0",
      },
      signal: stopped,
      stdout: "pipe",
      stderr: "pipe",
    });
    const [output, , code] = await Promise.all([
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
      child.exited,
    ]);
    if (code !== 0) throw new Error("cannot confirm an immutable checkout");
    return output.trim();
  };
  const [head, root, status] = await Promise.all([
    run(["rev-parse", "HEAD"]),
    run(["rev-parse", "--show-toplevel"]),
    run(["status", "--porcelain", "--untracked-files=all"]),
  ]);
  if (head !== commit) throw new Error("checkout HEAD differs from its pinned commit");
  if (realpathSync(root) !== realpathSync(checkout))
    throw new Error("checkout must name the repository root");
  if (status !== "") throw new Error("a pinned checkout contains working-copy changes");
}

async function runnerToken(
  audience: string,
  stopped: AbortSignal
): Promise<{ token: string; claims: RunClaims; kid: string }> {
  const { ACTIONS_ID_TOKEN_REQUEST_URL: endpoint, ACTIONS_ID_TOKEN_REQUEST_TOKEN: credential } =
    process.env;
  if (!endpoint || !credential)
    throw new Error("the genuine probe needs both runner OIDC request variables");
  let response: Response;
  try {
    const url = new URL(endpoint);
    if (url.protocol !== "https:" || url.username !== "" || url.password !== "") throw new Error();
    url.searchParams.set("audience", audience);
    response = await fetch(url, {
      headers: { Authorization: `Bearer ${credential}` },
      redirect: "manual",
      signal: AbortSignal.any([stopped, AbortSignal.timeout(30_000)]),
    });
  } catch {
    throw new Error("the runner OIDC request failed");
  }
  if (response.status !== 200) throw new Error("the runner refused the OIDC request");
  try {
    const answer = z.object({ value: z.string() }).parse(await response.json());
    const parts = answer.value.split(".");
    if (parts.length !== 3) throw new Error();
    const claims = ClaimsSchema.parse(
      JSON.parse(Buffer.from(parts[1] ?? "", "base64url").toString("utf8"))
    );
    const header = z
      .object({ kid: z.string().min(1) })
      .parse(JSON.parse(Buffer.from(parts[0] ?? "", "base64url").toString("utf8")));
    return { token: answer.value, claims, kid: header.kid };
  } catch {
    throw new Error("the runner token lacks required run claims");
  }
}

async function localForgedClaims(
  options: ProofOptions,
  audience: string,
  stopped: AbortSignal
): Promise<{ token: string; claims: RunClaims; kid: string }> {
  // Select a genuine published key id: signature verification, not a missing-key shortcut, must refuse it.
  let kid: string;
  try {
    const discovery = await fetch(`${GITHUB_ACTIONS_ISSUER}/.well-known/openid-configuration`, {
      redirect: "error",
      signal: AbortSignal.any([stopped, AbortSignal.timeout(30_000)]),
    });
    if (!discovery.ok) throw new Error();
    const document = z
      .object({ issuer: z.literal(GITHUB_ACTIONS_ISSUER), jwks_uri: z.string().url() })
      .parse(await discovery.json());
    const keysUrl = new URL(document.jwks_uri);
    if (keysUrl.origin !== GITHUB_ACTIONS_ISSUER) throw new Error();
    const response = await fetch(keysUrl, {
      redirect: "error",
      signal: AbortSignal.any([stopped, AbortSignal.timeout(30_000)]),
    });
    if (!response.ok) throw new Error();
    const keys = z
      .object({
        keys: z.array(z.object({ kid: z.string(), kty: z.string(), alg: z.string().optional() })),
      })
      .parse(await response.json());
    const key = keys.keys.find(
      (value) => value.kty === "RSA" && (value.alg === undefined || value.alg === "RS256")
    );
    if (key === undefined) throw new Error();
    kid = key.kid;
  } catch {
    throw new Error("the forged-token smoke could not read GitHub's genuine signing-key id");
  }
  const now = Math.floor(Date.now() / 1000);
  const ref = `refs/heads/${options.defaultBranch}`;
  const workflow = `${options.repository}/${DEEP}@${ref}`;
  const claims = ClaimsSchema.parse({
    iss: GITHUB_ACTIONS_ISSUER,
    aud: audience,
    sub: `repo:${options.repository}:ref:${ref}`,
    iat: now,
    nbf: now,
    exp: now + 300,
    repository: options.repository,
    workflow_ref: workflow,
    workflow_sha: options.sandboxCommit,
    job_workflow_ref: workflow,
    job_workflow_sha: options.sandboxCommit,
    ref,
    sha: options.sandboxCommit,
    event_name: "workflow_dispatch",
    run_id: "1",
    run_attempt: "1",
    check_run_id: "1",
    runner_environment: "github-hosted",
  });
  return { token: "", claims, kid };
}

async function clientResults(
  stack: DispatchStack,
  work: string,
  commit: string,
  stopped: AbortSignal
): Promise<unknown[]> {
  const child = Bun.spawn(
    [
      process.execPath,
      path.resolve(import.meta.dir, "../bin/dispatch.ts"),
      "results",
      "--project",
      PROJECT,
      "--commit",
      commit,
      "--json",
    ],
    {
      cwd: work,
      env: dispatchCliEnvironment({
        path: SHELL_PATH,
        state: work,
        session: "actions-result-proof",
        url: stack.url,
        token: stack.token,
      }),
      signal: stopped,
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  const [stdout, stderr, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  if (code !== 0 || stderr !== "") throw new Error("the existing results client failed");
  try {
    return z.array(z.unknown()).parse(JSON.parse(stdout));
  } catch {
    throw new Error("the existing results client answered no result array");
  }
}

/** Runs the real candidate. The sole artifact is an allow-listed, credential-free receipt. */
export async function runActionsProof(options: ProofOptions): Promise<Receipt> {
  const receipt: Receipt = {
    kind: "actions-result-probe",
    fixture: true,
    model_proof: false,
    context: options.context,
    outcome: "failed",
    stage: "immutable inputs",
    commits: {
      driver: options.driverCommit,
      candidate: options.candidateCommit,
      sandbox: options.sandboxCommit,
      configured_ancestor: options.checkedAncestor,
      checked:
        options.context === "nonancestor"
          ? (options.negativeCommit ?? "")
          : options.checkedAncestor,
      reporting: null,
      workflow: null,
      job_workflow: null,
      negative: options.negativeCommit ?? null,
    },
    run_url: null,
    claim_source: options.localForged ? "local-forged-fixture" : "runner",
    claims: {},
    request: {
      expected: PROBE_OUTCOMES[options.context],
      actual: null,
      before_total_rows: null,
      after_total_rows: null,
    },
    metadata_reads: [],
    input_reads: [],
    stored: [],
    client_reads: null,
    cleanup_complete: false,
  };
  let work: string | undefined;
  let github: FakeGitHubActions | undefined;
  let stack: DispatchStack | undefined;
  const releases: (() => Promise<void>)[] = [];
  const stopped = new AbortController();
  let receiptFile: number | undefined;
  const onSignal = (): void => {
    stopped.abort();
  };
  process.on("SIGINT", onSignal);
  process.on("SIGTERM", onSignal);
  try {
    if (
      realpathSync(options.driverCheckout) !==
      realpathSync(path.resolve(import.meta.dir, "../../.."))
    )
      throw new Error();
    await Promise.all([
      confirmCheckout(options.driverCheckout, options.driverCommit, stopped.signal),
      confirmCheckout(options.candidateCheckout, options.candidateCommit, stopped.signal),
    ]);
    const {
      GITHUB_TOKEN: githubToken = "",
      ACTIONS_ID_TOKEN_REQUEST_URL: oidcUrl,
      ACTIONS_ID_TOKEN_REQUEST_TOKEN: oidcRequestToken,
      TMPDIR,
    } = process.env;
    if (!TMPDIR || !path.isAbsolute(TMPDIR)) throw new Error();
    const scratch = realpathSync(TMPDIR);
    const resolvedOutput = path.join(
      realpathSync(path.dirname(options.receipt)),
      path.basename(options.receipt)
    );
    const outside = (root: string, target: string): boolean => {
      const relative = path.relative(root, target);
      return relative === ".." || relative.startsWith(`..${path.sep}`) || path.isAbsolute(relative);
    };
    for (const checkout of [options.driverCheckout, options.candidateCheckout]) {
      const root = realpathSync(checkout);
      if (!outside(root, scratch) || !outside(root, resolvedOutput)) throw new Error();
    }
    receiptFile = openSync(options.receipt, "wx", 0o644);
    testDatabaseServer();
    if (!options.localForged && (!githubToken || !oidcUrl || !oidcRequestToken)) throw new Error();
    const source = githubTokenMetadata(githubToken, undefined, stopped.signal);
    receipt.stage = "real negative ref";
    if (options.negativeRef !== undefined) {
      const branch = options.negativeRef
        .slice("refs/heads/".length)
        .split("/")
        .map(encodeURIComponent)
        .join("/");
      const read = await readMetadata(
        source,
        receipt.input_reads,
        `/repos/${options.repository}/git/ref/heads/${branch}`
      );
      const answer = z
        .object({
          object: z.object({ type: z.literal("commit"), sha: z.literal(options.negativeCommit) }),
        })
        .safeParse(read.answer);
      if (
        read.status !== 200 ||
        !answer.success ||
        options.negativeCommit === options.sandboxCommit
      )
        throw new Error();
    }
    receipt.stage = "candidate startup";
    work = mkdtempSync(path.join(tmpdir(), "actions-result-proof-"));
    const proofWork = work;
    releases.push(async () => {
      // Cleanup must finish even when the run's signal has already aborted.
      // The shared removal handles Go's read-only module cache without following links.
      const removal = Bun.spawn(
        [
          process.execPath,
          path.resolve(import.meta.dir, "../../test-fixtures/src/remove-trees.ts"),
          proofWork,
        ],
        {
          cwd: options.driverCheckout,
          env: { ...bunCacheOff, PATH: SHELL_PATH },
          stdout: "ignore",
          stderr: "ignore",
        }
      );
      if ((await removal.exited) !== 0) throw new Error("scratch removal failed");
    });
    const dispatchWork = path.join(work, "dispatch");
    mkdirSync(dispatchWork);
    const appKey = generateKeyPairSync("rsa", { modulusLength: 2048 }).privateKey.export({
      type: "pkcs8",
      format: "pem",
    });
    // The check-run id comes from the genuine token below. The adapter consults this value lazily.
    let checkRunId = "";
    github = startFakeGitHubActions({
      installations: { [options.repository]: 7 },
      metadata: source,
      ...(options.context === "checkrun-mismatch"
        ? {
            checkRunHead: {
              get id() {
                return checkRunId;
              },
              sha: options.negativeCommit ?? "",
            },
          }
        : {}),
    });
    const adapter = github;
    releases.push(() => adapter.stop());
    stack = await startDispatchStack({
      work: dispatchWork,
      ...candidateDeadline(),
      checkout: options.candidateCheckout,
      signal: stopped.signal,
      buildEnv: {
        PATH: SHELL_PATH,
        HOME: work,
        TMPDIR: work,
        GOENV: "off",
        GOTOOLCHAIN: "local",
        ...GIT_ISOLATION,
        GOCACHE: path.join(work, "go-build"),
        GOPATH: path.join(work, "go"),
        GOMODCACHE: path.join(work, "go", "pkg", "mod"),
        GOFLAGS: "-mod=readonly -buildvcs=true",
      },
      env: {
        ...audienceEnvironment(options.audience),
        DISPATCH_GITHUB_API_BASE: github.url,
        DISPATCH_APP_CLIENT_ID: "Iv1.probefixture",
        DISPATCH_APP_PEM_B64: String(appKey),
        TMPDIR: work,
      },
    });
    const candidate = stack;
    releases.push(() => candidate.stop());
    const audience = proofAudience(options.audience, stack.url);
    // The build must not change either source tree. A cached binary from another checkout is never selected.
    await Promise.all([
      confirmCheckout(options.candidateCheckout, options.candidateCommit, stopped.signal),
      confirmCheckout(options.driverCheckout, options.driverCommit, stopped.signal),
    ]);
    const asPerson = async (method: string, route: string, body: unknown): Promise<void> => {
      const response = await fetch(`${stack?.url}${route}`, {
        method,
        headers: { "X-Dispatch-User": PERSON, "Content-Type": "application/json" },
        body: JSON.stringify(body),
        redirect: "manual",
        signal: AbortSignal.any([stopped.signal, AbortSignal.timeout(30_000)]),
      });
      if (!response.ok) throw new Error();
      await response.arrayBuffer();
    };
    receipt.stage = "fixture project seed";
    await asPerson("POST", "/api/v1/projects", { key: PROJECT, name: "Result proof fixture" });
    await asPerson("PUT", `/api/v1/projects/${PROJECT}/default-repository`, {
      repo: options.repository,
    });
    receipt.stage = "job identity";
    const identity = await (options.localForged
      ? localForgedClaims(options, audience, stopped.signal)
      : runnerToken(audience, stopped.signal));
    const { claims } = identity;
    checkRunId = claims.check_run_id;
    receipt.claims = claimChecks(options, claims, audience);
    receipt.commits.reporting = claims.sha;
    receipt.commits.workflow = claims.workflow_sha;
    receipt.commits.job_workflow = claims.job_workflow_sha;
    receipt.run_url = options.localForged
      ? null
      : `https://github.com/${options.repository}/actions/runs/${claims.run_id}/attempts/${claims.run_attempt}`;
    if (!Object.values(receipt.claims).every(Boolean)) throw new Error();
    if (stopped.signal.aborted) throw new Error();
    const token =
      options.context === "forged-token" ? forgeActionsToken(claims, identity.kid) : identity.token;
    const count = async (): Promise<number> => {
      const rows = await untilStopped(stopped.signal, () =>
        candidate.readDatabase<{ total: number }[]>(
          (database) => database`select count(*)::int as total from spec_check_results`
        )
      );
      if (rows?.[0] === undefined) throw new Error();
      return rows[0].total;
    };
    receipt.stage = "single result request";
    receipt.request.before_total_rows = await count();
    if (receipt.request.before_total_rows !== 0) throw new Error();
    try {
      const response = await fetch(`${stack.url}/api/v1/projects/${PROJECT}/results`, {
        method: "POST",
        redirect: "manual",
        signal: AbortSignal.any([stopped.signal, AbortSignal.timeout(60_000)]),
        headers: {
          Authorization: `Bearer ${token}`,
          "Content-Type": "application/json",
          "Idempotency-Key": crypto.randomUUID(),
        },
        body: JSON.stringify({
          commit: receipt.commits.checked,
          check: options.check,
          verdict: "fail",
          observed: OBSERVED,
        }),
      });
      receipt.request.actual = { status: response.status, code: null };
      const body: unknown = await response.json();
      if (response.status !== 201) {
        const code = z.object({ code: z.string().regex(/^[A-Z][A-Z0-9_]*$/) }).safeParse(body);
        if (code.success) receipt.request.actual.code = code.data.code;
      }
    } finally {
      // Count even after a transport failure or malformed answer. Neither can satisfy a refusal.
      receipt.request.after_total_rows = await count();
    }
    if (receipt.request.actual === null) throw new Error();
    requireProbeOutcome(
      options.context,
      receipt.request.actual,
      receipt.request.before_total_rows,
      receipt.request.after_total_rows
    );
    if (options.context === "checkrun-mismatch") {
      const changed = github.reads.filter((read) => read.fixture_override === "check-run-head");
      const served = z
        .object({ head_sha: z.literal(options.negativeCommit) })
        .safeParse(changed[0]?.answer);
      if (changed.length !== 1 || changed[0]?.original_head_sha !== claims.sha || !served.success)
        throw new Error();
    }
    receipt.stage = "stored identity and client reads";
    if (options.context === "standalone") {
      receipt.stored = await untilStopped(stopped.signal, () =>
        candidate.readDatabase<StoredIdentity[]>(
          (database) => database`
          select id::text, commit_sha, repository, check_id, verdict, job, leg,
            run_id::text, attempt, check_run_id::text,
            attestation->'predicate'->'run'->>'workflow_ref' as workflow_ref
          from spec_check_results order by seq`
        )
      );
      const row = receipt.stored[0];
      if (
        receipt.stored.length !== 1 ||
        row === undefined ||
        row.commit_sha !== options.checkedAncestor ||
        row.repository !== claims.repository ||
        row.check_id !== options.check ||
        row.verdict !== "fail" ||
        row.job !== "reconcile" ||
        row.leg !== "" ||
        row.run_id !== claims.run_id ||
        row.attempt !== Number(claims.run_attempt) ||
        row.check_run_id !== claims.check_run_id ||
        row.workflow_ref !== claims.job_workflow_ref
      )
        throw new Error();
      const cliWork = path.join(work, "client");
      mkdirSync(cliWork);
      const checked = await clientResults(stack, cliWork, options.checkedAncestor, stopped.signal);
      const reporting = await clientResults(stack, cliWork, claims.sha, stopped.signal);
      receipt.client_reads = { checked: checked.length, reporting: reporting.length };
      if (checked.length !== 1 || reporting.length !== 0) throw new Error();
      requireStoredProbe(options, claims, row.id, checked[0]);
      const reads = github.reads.filter(
        (read) => read.source === "GITHUB_TOKEN" && read.status === 200
      );
      const compare = reads.find(
        (read) =>
          read.route ===
          `/repos/${options.repository}/compare/${claims.sha}...${options.checkedAncestor}?per_page=1&page=2`
      );
      const comparison = z.object({ status: z.literal("behind") }).safeParse(compare?.answer);
      if (
        !comparison.success ||
        !reads.some((read) => read.route.includes(`/git/trees/${options.checkedAncestor}`)) ||
        !reads.some(
          (read) =>
            read.route.includes(`/contents/${DEEP}`) &&
            read.route.endsWith(`ref=${claims.job_workflow_sha}`)
        )
      )
        throw new Error();
    }
    if (stopped.signal.aborted) throw new Error();
    receipt.outcome = "passed";
    receipt.stage = "complete";
  } catch {
    // Never print unfiltered exceptions, response bodies, child logs or environment values.
    receipt.outcome = "failed";
  } finally {
    receipt.metadata_reads = github?.reads ?? [];
    const cleanupComplete = await releaseAll(releases, "the proof's cleanups").then(
      () => true,
      () => false
    );
    // A rejected start owns its own teardown. With no returned handle, do not certify it here.
    receipt.cleanup_complete = cleanupComplete && (work === undefined || stack !== undefined);
    if (!cleanupComplete) {
      receipt.outcome = "failed";
      receipt.stage = "cleanup";
    }
    if (stopped.signal.aborted) {
      receipt.outcome = "failed";
      if (receipt.stage === "complete") receipt.stage = "cleanup";
    }
    process.off("SIGINT", onSignal);
    process.off("SIGTERM", onSignal);
    if (receiptFile !== undefined) {
      try {
        writeFileSync(receiptFile, `${JSON.stringify(receipt, null, 2)}\n`);
      } finally {
        closeSync(receiptFile);
      }
    }
  }
  return receipt;
}

if (import.meta.main) {
  try {
    const options = proofOptions(process.argv.slice(2));
    if (options === undefined) {
      process.stdout.write(HELP);
    } else {
      const receipt = await runActionsProof(options);
      console.log(
        JSON.stringify({ probe: receipt.context, outcome: receipt.outcome, stage: receipt.stage })
      );
      process.exitCode = receipt.outcome === "passed" ? 0 : 1;
    }
  } catch {
    console.error(
      "actions-result-proof failed before a receipt could be written; check --help and the output directory"
    );
    process.exitCode = 1;
  }
}
