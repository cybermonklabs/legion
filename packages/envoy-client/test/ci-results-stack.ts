import { createHmac, generateKeyPairSync, randomBytes } from "node:crypto";
import {
  closeSync,
  mkdirSync,
  mkdtempSync,
  openSync,
  readdirSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import * as path from "node:path";
import { goOutput } from "@legion/test-fixtures/go-command";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { testCall } from "@legion/test-fixtures/test-call";
import { timeLeft, until } from "@legion/test-fixtures/wait";
import { SQL, type Subprocess } from "bun";
import { z } from "zod";
import { dispatchJsonLogLine } from "../../../scripts/e2e/lib/dispatch-log-line";
import { type DispatchStack, startDispatchStack, testDatabaseServer } from "./dispatch-stack";
import {
  checkoutBinaries,
  ENVOY_MODULE,
  type EnvoyStack,
  prebuiltStackBin,
  reportStartFailure,
  type StartFailureReporter,
  startEnvoyStack,
  stopProcess,
  untilServing,
} from "./envoy-stack";
import {
  type FakeGitHubActions,
  GITHUB_ACTIONS_ISSUER,
  startFakeGitHubActions,
} from "./fake-github-actions";

const { PATH: SHELL_PATH = "" } = process.env;

const PROJECT = "ACME";
const REPOSITORY = "local-org/local-repo";
export const WORKFLOW = ".github/workflows/ci-results.yaml";
const WORKFLOW_REF = "refs/heads/main";
const WORKFLOW_FILE = `name: ci-results
on: push
jobs:
  go-checks:
    runs-on: ubuntu-latest
    steps:
      - run: go test ./...
  lint:
    runs-on: ubuntu-latest
    steps:
      - run: go vet ./...
`;
const REF_PATTERN = "refs/heads/*/*";
const PERSON = "ada@example.com";
const ACTIONS_AUDIENCE = "dispatch-ci-results-local";
const INSTALLATION = 7;
const SPEC_DIR = ".dispatch/spec";

export const DISPATCH_HOST = "dispatch.ci-results.test";
const DISPATCH_PUBLIC_URL = `https://${DISPATCH_HOST}`;
export const CLUSTER_RANGES = "198.18.0.0/15";
const BROKER_COUNT = 2;

const DISPATCH_ACCOUNT = "system:serviceaccount:example-ns:example-dispatch";
const CLUSTER_AUDIENCE = "example-broker-pod";
const SIGNIN_CLIENT = "ci-results-broker";
const SECRETS_PREFIX = "example/agent-secrets/";

const RESULT_SESSION = `ci-results:${REPOSITORY}/${WORKFLOW}`;
const RESULT_PRINCIPAL = `workflow-results:${REPOSITORY}/${WORKFLOW}`;

export const PROBE_CHECK = "probe-passes";
const OTHER_JOBS_CHECK = "second-probe-passes";

const DPOP_KEY_LINE = "broker: the proxy's DPoP key";
const ACCESS_LINE = "dispatch: request";
const LOG_READ_AGENT = "ci-results-stack-log-read/";

const PROBE_SPEC = `---
type: requirement
id: the-probe-tests-pass
kind: behavior
text:
  - The two probe tests pass at each commit of a branch.
---
type: check
id: ${PROBE_CHECK}
serves: the-probe-tests-pass
subject: code
procedure: program
test:
  runner: go
  selector: example.com/acme/probe TestProbe
  job: go-checks
claim: The probe test passes.
procedure_text:
  - The program runs the probe test one time.
failing_example:
  - A probe test that fails.
---
type: check
id: ${OTHER_JOBS_CHECK}
serves: the-probe-tests-pass
subject: code
procedure: program
test:
  runner: go
  selector: example.com/acme/probe TestSecondProbe
  job: lint
claim: The second probe test passes.
procedure_text:
  - The program runs the second probe test one time.
failing_example:
  - A second probe test that fails.
`;

export function writeProbeSpec(dir: string): void {
  writeFileSync(path.join(dir, "probe.yaml"), PROBE_SPEC);
}

export interface JobRun {
  readonly sha: string;
  readonly ref: string;
  readonly job: string;
  readonly runAttempt: number;
  readonly checkRunId: number;
  readonly forged?: boolean;
}

export interface StoredResult {
  readonly id: string;
  readonly seq: number;
  readonly attestation: {
    readonly subject: readonly { readonly digest: { readonly gitCommit: string } }[];
    readonly predicate: {
      readonly check: string;
      readonly procedure_digest: string;
      readonly verdict: string;
      readonly observed: string;
      readonly job: string;
      readonly leg: string;
      readonly recorded_at: string;
      readonly run: {
        readonly run_id: string;
        readonly attempt: number;
        readonly check_run_id: string;
      };
    };
  };
}

export interface LogMark {
  readonly brokers: readonly number[];
  readonly dispatch: number;
}

export interface LogLines {
  readonly brokers: readonly (readonly Record<string, unknown>[])[];
  readonly access: readonly Record<string, unknown>[];
}

const IntrospectionSchema = z.object({
  active: z.boolean(),
  scope: z.string().optional(),
  jkt: z.string().optional(),
  ci: z.object({ check_run_id: z.string().optional() }).optional(),
});
export type Introspection = z.infer<typeof IntrospectionSchema>;

const StandsReportSchema = z.object({ ca_cert_file: z.string(), ca_key_file: z.string() });
const FrontReportSchema = z.object({ address: z.string().min(1) });

export interface CIResultsStack {
  readonly agentSecrets: string;
  readonly dispatch: DispatchStack;
  readonly brokerUrl: string;
  readonly proxyAddress: string;
  readonly thumbprints: readonly string[];
  readonly github: FakeGitHubActions;
  readonly project: string;
  readonly repository: string;
  readonly person: string;
  readonly resultSession: string;
  readonly resultPrincipal: string;
  jobEnv(run: JobRun): Promise<Record<string, string>>;
  jobCommand(argv: readonly string[]): string[];
  setFiles(sha: string, dir: string): void;
  results(commit: string): Promise<StoredResult[]>;
  accessWritten(): Promise<void>;
  logMark(): Promise<LogMark>;
  linesSince(mark: LogMark): LogLines;
  endResultGrants(checkRunId: number): Promise<number>;
  resultTokenBindings(checkRunId: number): Promise<string[]>;
  introspect(token: string): Promise<Introspection>;
  stop(): Promise<void>;
}

export interface CIResultsStackOptions {
  readonly work: string;
  readonly reportStartFailure?: StartFailureReporter;
}

export function useCIResultsStackDirectory(): string {
  return temporaryDirectory("ci-results-stack");
}

function records(text: string): Record<string, unknown>[] {
  const out: Record<string, unknown>[] = [];
  for (const line of text.split("\n")) {
    try {
      const record: unknown = JSON.parse(line);
      if (typeof record === "object" && record !== null && !Array.isArray(record)) {
        out.push(record as Record<string, unknown>);
      }
    } catch {}
  }
  return out;
}

function loggedLine(
  log: string,
  message: string,
  fields: Readonly<Record<string, unknown>> = {}
): Record<string, unknown> | undefined {
  let text: string;
  try {
    text = readFileSync(log, "utf8");
  } catch {
    return undefined;
  }
  return records(text).find(
    (record) =>
      record["message"] === message &&
      Object.entries(fields).every(([name, value]) => record[name] === value)
  );
}

function spawnLogged(
  command: readonly string[],
  env: Record<string, string>,
  log: string,
  out: string = log
): Subprocess {
  const errors = openSync(log, "a");
  const output = out === log ? errors : openSync(out, "a");
  try {
    return Bun.spawn([...command], { env, stdout: output, stderr: errors });
  } finally {
    closeSync(errors);
    if (output !== errors) closeSync(output);
  }
}

async function buildAgentSecrets(bin: string): Promise<string> {
  const prebuilt = prebuiltStackBin(["agent-secrets"]);
  if (prebuilt !== undefined) return path.join(prebuilt, "agent-secrets");
  const binary = path.join(bin, "agent-secrets");
  await goOutput(["build", "-o", binary, "./cmd/cipher"], { cwd: ENVOY_MODULE });
  return binary;
}

function wholeLinesEnd(file: string): number {
  let text: Buffer;
  try {
    text = readFileSync(file);
  } catch {
    return 0;
  }
  return text.lastIndexOf(0x0a) + 1;
}

function linesAfter(file: string, from: number): string[] {
  let text: Buffer;
  try {
    text = readFileSync(file);
  } catch {
    return [];
  }
  const end = text.lastIndexOf(0x0a) + 1;
  if (end <= from) return [];
  return text.subarray(from, end).toString("utf8").split("\n").slice(0, -1);
}

function accessLinesAfter(file: string, from: number): Record<string, unknown>[] {
  return linesAfter(file, from).flatMap((line) => {
    const read = dispatchJsonLogLine(line);
    return read?.message === ACCESS_LINE
      ? [{ ...read.fields, message: read.message, severity: read.severity }]
      : [];
  });
}

interface Front {
  readonly child: Subprocess;
  readonly address: string;
  readonly backends: string;
  readonly log: string;
}

async function deliverCheckRun(
  listener: EnvoyStack,
  server: DispatchStack,
  secret: string,
  run: JobRun
): Promise<void> {
  const now = new Date().toISOString();
  const body = JSON.stringify({
    action: "created",
    repository: { id: 1, full_name: REPOSITORY, default_branch: "main" },
    sender: { login: "github-actions[bot]", type: "Bot" },
    check_run: {
      id: run.checkRunId,
      head_sha: run.sha,
      name: run.job,
      status: "in_progress",
      started_at: now,
      check_suite: { id: run.checkRunId, created_at: now },
      app: { id: 15368, slug: "github-actions" },
    },
  });
  const response = await fetch(`${listener.envoyUrl}/webhook/github`, {
    method: "POST",
    headers: {
      "Content-Type": "application/json",
      "X-GitHub-Event": "check_run",
      "X-GitHub-Delivery": crypto.randomUUID(),
      "X-Hub-Signature-256": `sha256=${createHmac("sha256", secret).update(body).digest("hex")}`,
    },
    body,
    signal: AbortSignal.timeout(timeLeft()),
  });
  if (!response.ok) {
    throw new Error(`Check run webhook returned ${response.status}: ${await response.text()}`);
  }
  await server.readDatabase((database) =>
    until(`Dispatch to commit check run ${run.checkRunId}`, async () => {
      const [record] = await database<{ repo: string; sha: string; name: string }[]>`
        select repo, head_sha as sha, name from ci_check_runs where check_run_id = ${run.checkRunId}
      `;
      if (record === undefined) return false;
      if (record.repo !== REPOSITORY || record.sha !== run.sha || record.name !== run.job) {
        throw new Error(
          `Check run ${run.checkRunId} already has different evidence: ${JSON.stringify(record)}`
        );
      }
      return true;
    })
  );
}

export async function startCIResultsStack(options: CIResultsStackOptions): Promise<CIResultsStack> {
  const { work } = options;
  const postgres = testDatabaseServer();
  timeLeft();
  const github = startFakeGitHubActions({ installations: { [REPOSITORY]: INSTALLATION } });
  const database = `ci_results_broker_${crypto.randomUUID().replaceAll("-", "")}`;
  const admin = new SQL(postgres);
  const databaseUrl = new URL(postgres);
  databaseUrl.pathname = `/${database}`;
  let brokerDatabase: SQL | undefined;
  let issuer: Subprocess | undefined;
  const fronts: Subprocess[] = [];
  const brokers: Subprocess[] = [];
  let dispatch: DispatchStack | undefined;
  let envoy: EnvoyStack | undefined;
  let created = false;
  const stop = async (): Promise<void> => {
    await dispatch?.stop();
    await envoy?.stop();
    for (const broker of brokers) await stopProcess(broker, "SIGTERM");
    for (const front of fronts) await stopProcess(front, "SIGTERM");
    if (issuer !== undefined) await stopProcess(issuer, "SIGTERM");
    await github.stop();
    await brokerDatabase?.close();
    if (created) await admin.unsafe(`drop database if exists ${database} with (force)`);
    await admin.close();
  };
  try {
    const bin = await checkoutBinaries({
      bin: path.join(work, "bin"),
      packages: ["./cmd/cipherd", "./cmd/dev-oidc-issuer", "./cmd/dev-proxy-stands"],
      stack: "CI results",
      binaries: "./cmd/cipherd, ./cmd/dev-oidc-issuer, ./cmd/dev-proxy-stands and ./cmd/cipher",
    });
    const agentSecrets = await buildAgentSecrets(path.join(work, "bin"));
    const stands = path.join(bin, "dev-proxy-stands");

    const accountToken = path.join(work, "dispatch-account-token");
    const signInSecret = path.join(work, "signin-client-secret");
    writeFileSync(signInSecret, randomBytes(32).toString("hex"), { mode: 0o600 });
    const issuerLog = path.join(work, "issuer.log");
    issuer = spawnLogged(
      [
        path.join(bin, "dev-oidc-issuer"),
        "--token",
        `${CLUSTER_AUDIENCE}=${DISPATCH_ACCOUNT}=${accountToken}`,
        "--code-flow",
        `${SIGNIN_CLIENT}=${signInSecret}=http://127.0.0.1/signin/callback`,
      ],
      { PATH: SHELL_PATH, HOME: work },
      issuerLog
    );
    let issuerUrl = "";
    await untilServing("dev-oidc-issuer", issuer, issuerLog, undefined, async () => {
      issuerUrl = /issuer listening url=(\S+)/.exec(readFileSync(issuerLog, "utf8"))?.[1] ?? "";
      return issuerUrl !== "";
    });

    const standsDir = path.join(work, "stands");
    const standsJson = path.join(work, "stands.json");
    const standsLog = path.join(work, "stands.log");
    const standsChild = spawnLogged(
      [stands, "--dir", standsDir],
      { PATH: SHELL_PATH, HOME: work },
      standsLog,
      standsJson
    );
    try {
      await untilServing("dev-proxy-stands", standsChild, standsLog, undefined, async () =>
        readFileSync(standsLog, "utf8").includes("stands listening records=")
      );
    } finally {
      await stopProcess(standsChild, "SIGTERM");
    }
    const authority = StandsReportSchema.parse(JSON.parse(readFileSync(standsJson, "utf8")));

    const startFront = async (name: string): Promise<Front> => {
      const backends = path.join(work, `${name}-backends`);
      const report = path.join(work, `${name}-front.json`);
      const log = path.join(work, `${name}-front.log`);
      const child = spawnLogged(
        [stands, "front", "--listen", "127.0.0.1:0", "--backends-file", backends],
        { PATH: SHELL_PATH, HOME: work },
        log,
        report
      );
      fronts.push(child);
      await untilServing(`the ${name} front`, child, log, undefined, async () =>
        readFileSync(log, "utf8").includes("front listening addr=")
      );
      const { address } = FrontReportSchema.parse(JSON.parse(readFileSync(report, "utf8")));
      return { child, address, backends, log };
    };
    const apiFront = await startFront("api");
    const proxyFront = await startFront("proxy");
    const brokerUrl = `http://${apiFront.address}`;

    await admin.unsafe(`create database ${database} strategy file_copy`);
    created = true;

    const dispatchWork = path.join(work, "dispatch");
    mkdirSync(dispatchWork);
    const appKey = generateKeyPairSync("rsa", { modulusLength: 2048 }).privateKey.export({
      type: "pkcs8",
      format: "pem",
    });
    const listenerWork = path.join(work, "listener");
    mkdirSync(listenerWork);
    const webhookSecret = randomBytes(32).toString("hex");
    const listener = await startEnvoyStack({
      work: listenerWork,
      listenerEnv: {
        ENVOY_WEBHOOKS: "github",
        ENVOY_GITHUB_WEBHOOK_SECRET: webhookSecret,
        ENVOY_GITHUB_CI_COPIES: "on",
        ENVOY_VERDICT_APP_ID: "1",
      },
    });
    envoy = listener;
    dispatch = await startDispatchStack({
      work: dispatchWork,
      natsUrl: listener.natsUrl,
      env: {
        DISPATCH_SERVER_URL: DISPATCH_PUBLIC_URL,
        DISPATCH_AGENT_SECRETS_URL: brokerUrl,
        DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE: accountToken,
        DISPATCH_GITHUB_API_BASE: github.url,
        DISPATCH_APP_CLIENT_ID: "Iv1.cilocalfake",
        DISPATCH_APP_PEM_B64: String(appKey),
      },
      ...(options.reportStartFailure === undefined
        ? {}
        : { reportStartFailure: options.reportStartFailure }),
    });
    const dispatchLog = path.join(dispatchWork, "dispatch.log");
    const dispatchAddress = new URL(dispatch.url).host;

    const memorySecrets = path.join(work, "memory-secrets.json");
    writeFileSync(memorySecrets, JSON.stringify({ secrets: [] }), { mode: 0o600 });
    const profilesFile = path.join(work, "profiles.json");
    writeFileSync(
      profilesFile,
      JSON.stringify({
        profiles: [
          {
            name: "DISPATCH_RESULTS_TOKEN",
            proxy: {
              kind: "dpop",
              hosts: [DISPATCH_HOST],
              headers: ["Authorization"],
              allow: [
                { method: "POST", pathPrefix: "/api/v2/projects/" },
                { method: "POST", pathPrefix: "/api/v1/issues/" },
              ],
            },
          },
        ],
      })
    );
    const brokerEnv: Record<string, string> = {
      PATH: SHELL_PATH,
      HOME: work,
      BROKER_DATABASE_URL: databaseUrl.toString(),
      BROKER_LISTEN_ADDR: "127.0.0.1:0",
      BROKER_PUBLIC_URL: brokerUrl,
      BROKER_METRICS_LISTEN_ADDR: "127.0.0.1:0",
      BROKER_DRAIN_SECONDS: "0",
      BROKER_SECRETS_PREFIX: SECRETS_PREFIX,
      BROKER_SECRETS_STORE: "memory",
      BROKER_MEMORY_SECRETS_FILE: memorySecrets,
      BROKER_PROFILES_FILE: profilesFile,
      BROKER_AIRLOCK_LISTEN_ADDR: "127.0.0.1:0",
      BROKER_AIRLOCK_PROXY_URL: `http://${proxyFront.address}`,
      BROKER_AIRLOCK_CA_CERT_FILE: authority.ca_cert_file,
      BROKER_AIRLOCK_CA_KEY_FILE: authority.ca_key_file,
      BROKER_PROXY_PRIVATE_UPSTREAM: `${DISPATCH_HOST}=http://${dispatchAddress}`,
      BROKER_AIRLOCK_TEST_DIAL_ALLOW: dispatchAddress,
      BROKER_AIRLOCK_CLUSTER_RANGES: CLUSTER_RANGES,
      BROKER_K8S_OIDC_ISSUER: issuerUrl,
      BROKER_K8S_OIDC_AUDIENCE: CLUSTER_AUDIENCE,
      BROKER_API_ACCOUNTS: `dispatch=${DISPATCH_ACCOUNT}`,
      BROKER_SIGNIN_ISSUER: issuerUrl,
      BROKER_SIGNIN_CLIENT_ID: SIGNIN_CLIENT,
      BROKER_SIGNIN_CLIENT_SECRET_FILE: signInSecret,
      BROKER_SIGNIN_DOMAIN: PERSON.split("@")[1] ?? "",
      BROKER_EXCHANGE_GITHUB_ISSUER: github.url,
      BROKER_EXCHANGE_GITHUB_AUDIENCE: ACTIONS_AUDIENCE,
      BROKER_EXCHANGE_RESULT_WORKFLOWS: `${REPOSITORY}=${WORKFLOW}=${WORKFLOW_REF}=${REF_PATTERN}=${PROJECT}=${PERSON}`,
    };
    const brokerLogs: string[] = [];
    for (let n = 1; n <= BROKER_COUNT; n++) {
      const log = path.join(work, `broker${n}.log`);
      brokerLogs.push(log);
      brokers.push(spawnLogged([path.join(bin, "cipherd")], brokerEnv, log));
    }
    const apiAddresses: string[] = [];
    const proxyAddresses: string[] = [];
    const thumbprints: string[] = [];
    for (const [i, broker] of brokers.entries()) {
      const log = brokerLogs[i] ?? "";
      await untilServing(`secrets broker ${i + 1}`, broker, log, undefined, async (signal) => {
        const api = loggedLine(log, "broker listening");
        const proxy = loggedLine(log, "airlock proxy listening");
        const key = loggedLine(log, DPOP_KEY_LINE);
        if (
          api === undefined ||
          proxy === undefined ||
          key === undefined ||
          loggedLine(log, "token exchange", { state: "on" }) === undefined
        ) {
          return false;
        }
        const healthy = await fetch(`http://${String(api["addr"])}/healthz`, {
          signal: AbortSignal.any([signal, AbortSignal.timeout(2_000)]),
        });
        if (!healthy.ok) return false;
        apiAddresses[i] = String(api["addr"]);
        proxyAddresses[i] = String(proxy["addr"]);
        thumbprints[i] = String(key["thumbprint"]);
        return true;
      });
    }
    writeFileSync(apiFront.backends, `${apiAddresses.join("\n")}\n`);
    writeFileSync(proxyFront.backends, `${proxyAddresses.join("\n")}\n`);
    await untilServing("the API front", apiFront.child, apiFront.log, undefined, async () => {
      const response = await fetch(`${brokerUrl}/healthz`, { signal: AbortSignal.timeout(2_000) });
      return response.ok;
    });
    brokerDatabase = new SQL(databaseUrl.toString());
    const store = brokerDatabase;

    const server = dispatch;
    const asPerson = async (
      method: string,
      route: string,
      body?: unknown,
      headers: Readonly<Record<string, string>> = {}
    ): Promise<unknown> => {
      const response = await fetch(`${server.url}${route}`, {
        method,
        headers: {
          "Content-Type": "application/json",
          "X-Dispatch-User": PERSON,
          ...testCall,
          ...headers,
        },
        ...(body === undefined ? {} : { body: JSON.stringify(body) }),
      });
      const text = await response.text();
      if (!response.ok) throw new Error(`${method} ${route}: ${response.status} ${text}`);
      return JSON.parse(text);
    };
    await asPerson("POST", "/api/v2/projects", { key: PROJECT, name: `${PROJECT} project` });
    await asPerson("PATCH", `/api/v2/projects/${PROJECT}`, { default_repository: REPOSITORY });

    const accessWritten = async (): Promise<void> => {
      const agent = `${LOG_READ_AGENT}${crypto.randomUUID()}`;
      await asPerson(
        "GET",
        `/api/v2/projects/${PROJECT}/spec-check-results?commit=${"0".repeat(40)}`,
        undefined,
        { "User-Agent": agent }
      );
      await until(
        "Dispatch's log to hold the line of the stack's own read, which it writes after each line of a request answered before",
        () => accessLinesAfter(dispatchLog, 0).find((line) => line["user_agent"] === agent)
      );
    };

    const runIds = new Map<string, number>();
    return {
      agentSecrets,
      dispatch,
      brokerUrl,
      proxyAddress: proxyFront.address,
      thumbprints,
      github,
      project: PROJECT,
      repository: REPOSITORY,
      person: PERSON,
      resultSession: RESULT_SESSION,
      resultPrincipal: RESULT_PRINCIPAL,
      async jobEnv(run: JobRun): Promise<Record<string, string>> {
        const push = `${run.ref}@${run.sha}`;
        const runId = runIds.get(push) ?? 1000 + runIds.size;
        runIds.set(push, runId);
        const request = github.addRun({
          repository: REPOSITORY,
          workflow: WORKFLOW,
          jobWorkflowRef: `${REPOSITORY}/${WORKFLOW}@${WORKFLOW_REF}`,
          ref: run.ref,
          sha: run.sha,
          runId,
          runAttempt: run.runAttempt,
          checkRunId: run.checkRunId,
          forged: run.forged === true,
        });
        await deliverCheckRun(listener, server, webhookSecret, run);
        return {
          DISPATCH_URL: DISPATCH_PUBLIC_URL,
          AGENT_SECRETS_URL: brokerUrl,
          AGENT_SECRETS_MACHINE_IDENTITY: "github-actions",
          AGENT_SECRETS_MACHINE_AUDIENCE: ACTIONS_AUDIENCE,
          ACTIONS_ID_TOKEN_REQUEST_URL: request.requestUrl,
          ACTIONS_ID_TOKEN_REQUEST_TOKEN: request.requestToken,
        };
      },
      jobCommand(argv: readonly string[]): string[] {
        return [agentSecrets, "result-grant", "--", ...argv];
      },
      setFiles(sha: string, dir: string): void {
        const files: Record<string, string> = {};
        for (const entry of readdirSync(dir, { withFileTypes: true })) {
          if (entry.isFile() && entry.name.endsWith(".yaml")) {
            files[entry.name] = readFileSync(path.join(dir, entry.name), "utf8");
          }
        }
        github.setFiles(REPOSITORY, sha, SPEC_DIR, files);
        github.setFile(REPOSITORY, sha, WORKFLOW, WORKFLOW_FILE);
      },
      async results(commit: string): Promise<StoredResult[]> {
        const read = (await asPerson(
          "GET",
          `/api/v2/projects/${PROJECT}/spec-check-results?commit=${commit}&limit=200`
        )) as { items: StoredResult[]; total: number };
        if (read.total !== read.items.length) {
          throw new Error(
            `${commit} has ${read.total} results, and one page gave ${read.items.length}`
          );
        }
        return read.items;
      },
      accessWritten,
      async logMark(): Promise<LogMark> {
        await accessWritten();
        return { brokers: brokerLogs.map(wholeLinesEnd), dispatch: wholeLinesEnd(dispatchLog) };
      },
      linesSince(mark: LogMark): LogLines {
        return {
          brokers: brokerLogs.map((log, i) =>
            records(linesAfter(log, mark.brokers[i] ?? 0).join("\n"))
          ),
          access: accessLinesAfter(dispatchLog, mark.dispatch).filter(
            (line) => !String(line["user_agent"]).startsWith(LOG_READ_AGENT)
          ),
        };
      },
      async endResultGrants(checkRunId: number): Promise<number> {
        const ended =
          await store`update result_grants set expires_at = now() - interval '1 second' where extra->'ci'->>'check_run_id' = ${String(checkRunId)}`;
        return ended.count;
      },
      async resultTokenBindings(checkRunId: number): Promise<string[]> {
        const rows: { jkt: string | null }[] =
          await store`select request->'session'->>'jwk_thumbprint' as jkt from oauth_access_tokens where request->'session'->'extra'->'ci'->>'check_run_id' = ${String(checkRunId)}`;
        return rows.map((row) => row.jkt ?? "");
      },
      async introspect(token: string): Promise<Introspection> {
        const response = await fetch(`${brokerUrl}/v1/oauth/introspect`, {
          method: "POST",
          headers: {
            Authorization: `Bearer ${readFileSync(accountToken, "utf8").trim()}`,
            "Content-Type": "application/x-www-form-urlencoded",
          },
          body: new URLSearchParams({ token }).toString(),
        });
        const text = await response.text();
        if (!response.ok) throw new Error(`introspection: ${response.status} ${text}`);
        return IntrospectionSchema.parse(JSON.parse(text));
      },
      stop,
    };
  } catch (error) {
    reportStartFailure("CI results stack", error, options.reportStartFailure);
    await stop();
    throw error;
  }
}

const CLI = `bun ${path.resolve(import.meta.dir, "..", "bin", "dispatch.ts")}`;

function shellWord(value: string): string {
  return `'${value.replaceAll("'", "'\"'\"'")}'`;
}

function untilInterrupted(): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  process.once("SIGINT", () => resolve());
  process.once("SIGTERM", () => resolve());
  return promise;
}

async function forgeOnly(): Promise<void> {
  const github = startFakeGitHubActions({ issuer: GITHUB_ACTIONS_ISSUER });
  const request = github.addRun({
    repository: "cybermonklabs/legion",
    workflow: WORKFLOW,
    jobWorkflowRef: `cybermonklabs/legion/${WORKFLOW}@${WORKFLOW_REF}`,
    ref: "refs/heads/probe/forge",
    sha: "f0".repeat(20),
    runId: 1,
    runAttempt: 1,
    checkRunId: 1,
    forged: true,
  });
  console.log(`export ACTIONS_ID_TOKEN_REQUEST_URL='${request.requestUrl}'`);
  console.log(`export ACTIONS_ID_TOKEN_REQUEST_TOKEN=${shellWord(request.requestToken)}`);
  console.log("export AGENT_SECRETS_MACHINE_IDENTITY=github-actions");
  console.error(
    "ci-results-stack: each token is signed by a key no issuer publishes; set AGENT_SECRETS_URL and AGENT_SECRETS_MACHINE_AUDIENCE to the broker's, then run agent-secrets result-grant -- dispatch result --project. Ctrl-C stops."
  );
  await untilInterrupted();
  await github.stop();
}

async function wholeStack(): Promise<void> {
  const work = mkdtempSync(path.join(tmpdir(), "ci-results-stack-"));
  const spec = path.join(work, "spec");
  mkdirSync(spec);
  writeProbeSpec(spec);
  const stackWork = path.join(work, "stack");
  mkdirSync(stackWork);
  console.error(`ci-results-stack: starting in ${work}`);
  const stack = await startCIResultsStack({ work: stackWork });
  try {
    const tested = "0123456789abcdef0123456789abcdef01234567";
    const other = "89abcdef0123456789abcdef0123456789abcdef";
    stack.setFiles(tested, spec);
    stack.setFiles(other, spec);
    const run = {
      sha: tested,
      ref: "refs/heads/topic/try",
      job: "go-checks",
      runAttempt: 1,
      checkRunId: 1,
    };
    const job = await stack.jobEnv(run);
    const forged = await stack.jobEnv({ ...run, checkRunId: 2, forged: true });
    const result = `${shellWord(stack.agentSecrets)} result-grant -- ${CLI} result --project ${stack.project} --verdict pass`;
    console.log("# One job of a push run of local-org/local-repo at the commit below:");
    for (const [name, value] of Object.entries(job)) console.log(`export ${name}='${value}'`);
    console.log(
      `# Two brokers behind the API front ${stack.brokerUrl} and the proxy front ${stack.proxyAddress}; Dispatch at ${stack.dispatch.url}, reached by the job as ${DISPATCH_PUBLIC_URL} through the proxy alone.`
    );
    console.log("# The try line: one stored result, then a session's read of it:");
    console.log(`${result} --check ${PROBE_CHECK} --commit ${tested}`);
    console.log(
      `env -u AGENT_SECRETS_URL DISPATCH_URL=${stack.dispatch.url} DISPATCH_HOST=omp DISPATCH_SESSION_ID=ci-results-try DISPATCH_TOKEN=${shellWord(stack.dispatch.token)} ${CLI} results --project ${stack.project} --commit ${tested}`
    );
    console.log("# Each control is refused:");
    console.log(`${result} --check ${PROBE_CHECK} --commit ${other}   # another commit`);
    console.log(`${result} --check ${OTHER_JOBS_CHECK} --commit ${tested}   # another job`);
    console.log(
      `${shellWord(stack.agentSecrets)} result-grant -- env NO_PROXY='*' no_proxy='*' ${CLI} result --project ${stack.project} --verdict pass --check ${PROBE_CHECK} --commit ${tested}   # around the proxy`
    );
    console.log(
      `ACTIONS_ID_TOKEN_REQUEST_TOKEN=${shellWord(forged["ACTIONS_ID_TOKEN_REQUEST_TOKEN"] ?? "")} ${result} --check ${PROBE_CHECK} --commit ${tested}   # a forged token`
    );
    console.error("ci-results-stack: ready; Ctrl-C stops the stack.");
    await untilInterrupted();
  } finally {
    await stack.stop();
    rmSync(work, { recursive: true, force: true });
  }
}

if (import.meta.main) {
  await (process.argv.includes("--forge-only") ? forgeOnly() : wholeStack());
}
