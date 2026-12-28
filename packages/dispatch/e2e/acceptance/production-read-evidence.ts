import { spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { constants } from "node:fs";
import { lstat, open, writeFile } from "node:fs/promises";
import { isAbsolute, join } from "node:path";
import { PROJECT_KEY_PATTERN } from "@legion/contracts/dispatch-tools-constants";
import { productionReadIssue } from "./production-read-issue";

export const markerNames = ["A", "B", "C", "D", "E"] as const;
export type Marker = (typeof markerNames)[number];
export type Control =
  | "none"
  | "delete_count_fence_off"
  | "capability_check_off"
  | "generation_check_off";
interface SocketEvidence {
  status: number;
  scope?: "read-write" | "readonly";
  sent: boolean;
  code?: string;
  receipt?: number;
  closeCode?: number;
  writeReceipts?: string[];
}
export interface UpdateRange {
  first: string;
  last: string;
}
export interface UpdateBounds {
  first: string | null;
  last: string | null;
  rows: number;
  checkpoint: string | null;
}

export interface ExportFence {
  before: Record<string, UpdateBounds>;
  after: Record<string, UpdateBounds>;
}

export interface ScenarioDocument {
  path: "page" | "cli";
  artifactId: string;
  issueKey: string;
  texts: Record<Marker, string>;
  checks: { name: string; passed: boolean; observed: string }[];
  rawSocket: SocketEvidence;
  bReplay?: SocketEvidence;
  registry?: [RegistryEvidence, RegistryEvidence, RegistryEvidence];
  writeReceipts: string[];
  storage: "PENDING" | "NOT_RUN";
}
export interface Scenario {
  runId: string;
  startedAt: string;
  endedAt: string;
  origin: string;
  project: string;
  mode: "test" | "staging" | "deployment";
  control: Control;
  deployment: Record<string, unknown>;
  documents: [ScenarioDocument, ScenarioDocument];
}

export const lifecycleChecks = [
  "delete surface accepted",
  "deleted text read is 410",
  "restore surface accepted",
  "restored count is 1",
] as const;

const checks = [
  "A stored before delete",
  "B saved offline at count 0",
  "CLI read at count 0",
  ...lifecycleChecks,
  "second page socket closes with 4410",
  "B is kept",
  "raw socket gets 409 EARLIER_PAGE_REFUSED",
  "CLI edit gets 409 DOCUMENT_DELETED_SINCE_READ",
  "settled text has A and C only",
  "newest version has A and C only",
];
const uuid = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/u;
export const issueKey = /^[A-Z][A-Z0-9_]*-[1-9][0-9]*$/u;
const sha = /^[0-9a-f]{64}$/u;
export const maxEvidenceBytes = 16 * 1024 * 1024;
export const schema = 1;

export class UnknownEvidence extends Error {}

export function requireEvidence(value: unknown, reason: string): asserts value {
  if (!value) throw new UnknownEvidence(reason);
}

export function record(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function matches(value: unknown, pattern: RegExp): value is string {
  return typeof value === "string" && pattern.test(value);
}

export function readOrigin(value: unknown, mode: Scenario["mode"]): string {
  const url = typeof value === "string" ? URL.parse(value) : null;
  requireEvidence(
    url &&
      !url.username &&
      !url.password &&
      url.pathname === "/" &&
      !url.hash &&
      !url.search &&
      (mode === "test"
        ? url.protocol === "http:" && url.hostname === "127.0.0.1" && url.port !== ""
        : url.protocol === "https:"),
    "the read origin is not a valid origin for this mode"
  );
  return url.origin;
}

export function enabledDeleteFlag(
  value: unknown,
  project: string,
  mode: Scenario["mode"]
): value is string {
  return value === `project:${project}` || (mode === "staging" && value === "on");
}

function iso(value: unknown): value is string {
  return (
    matches(value, /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z$/u) &&
    Number.isFinite(Date.parse(value)) &&
    new Date(value).toISOString() === value
  );
}

function readDocument(
  value: unknown,
  path: ScenarioDocument["path"],
  storage: ScenarioDocument["storage"]
): ScenarioDocument {
  requireEvidence(
    record(value) &&
      value.path === path &&
      matches(value.artifactId, uuid) &&
      matches(value.issueKey, issueKey) &&
      value.storage === storage &&
      record(value.texts) &&
      Array.isArray(value.checks),
    `the ${path} document record is invalid`
  );
  const markers = value.texts;
  const texts = Object.fromEntries(
    markerNames.map((marker) => {
      const text = markers[marker];
      requireEvidence(
        typeof text === "string" && text.length > 0 && !/[\r\n\0]/u.test(text),
        `the ${path} document has an invalid marker`
      );
      return [marker, text];
    })
  ) as Record<Marker, string>;
  const observations = value.checks.map((check: unknown) => {
    requireEvidence(
      record(check) &&
        typeof check.name === "string" &&
        check.name.length > 0 &&
        typeof check.passed === "boolean" &&
        typeof check.observed === "string" &&
        check.observed.length > 0,
      `the ${path} document has an invalid scenario observation`
    );
    return { name: check.name, passed: check.passed, observed: check.observed };
  });
  const { writeReceipts } = value;
  requireEvidence(
    Array.isArray(writeReceipts) &&
      writeReceipts.length <= 4096 &&
      writeReceipts.every(isUpdateVersion),
    `the ${path} document has invalid write receipts`
  );
  const named = new Set(observations.map(({ name }) => name));
  requireEvidence(
    named.size === observations.length && checks.every((name) => named.has(name)),
    `the ${path} document does not contain each required observation once`
  );
  return {
    path,
    artifactId: value.artifactId,
    issueKey: value.issueKey,
    texts,
    checks: observations,
    rawSocket: readSocket(value.rawSocket, `the ${path} raw socket observation is invalid`),
    ...(value.bReplay === undefined
      ? {}
      : { bReplay: readSocket(value.bReplay, `the ${path} B replay observation is invalid`) }),
    writeReceipts,
    storage,
  };
}

export function isUpdateVersion(value: unknown): value is string {
  return matches(value, /^[1-9][0-9]{0,18}$/u) && BigInt(value) <= 9223372036854775807n;
}

function readUpdateBounds(value: unknown): UpdateBounds | null {
  if (
    !record(value) ||
    typeof value.rows !== "number" ||
    !Number.isSafeInteger(value.rows) ||
    value.rows < 0 ||
    (value.checkpoint !== null && value.checkpoint !== "0" && !isUpdateVersion(value.checkpoint))
  ) {
    return null;
  }
  const { first, last, rows, checkpoint } = value;
  if (rows === 0) return first === null && last === null ? { first, last, rows, checkpoint } : null;
  return isUpdateVersion(first) && isUpdateVersion(last) && BigInt(first) <= BigInt(last)
    ? { first, last, rows, checkpoint }
    : null;
}

export function readExportFence(value: unknown): ExportFence {
  requireEvidence(
    record(value) && record(value.before) && record(value.after),
    "the database receipt has no complete export fence"
  );
  const bounds = (raw: Record<string, unknown>) => {
    const pairs = Object.entries(raw);
    requireEvidence(pairs.length === 2, "the export fence does not name two artifacts");
    return Object.fromEntries(
      pairs.map(([artifactId, observation]) => {
        const range = readUpdateBounds(observation);
        requireEvidence(
          uuid.test(artifactId) && range !== null,
          "the export fence has an invalid artifact, update range, row count or checkpoint ceiling"
        );
        return [artifactId, range];
      })
    );
  };
  return { before: bounds(value.before), after: bounds(value.after) };
}

function readSocket(value: unknown, reason: string): SocketEvidence {
  requireEvidence(record(value), reason);
  const { status, scope, sent, code, receipt, closeCode, writeReceipts } = value;
  requireEvidence(
    typeof status === "number" &&
      Number.isInteger(status) &&
      (status === 0 || (status >= 100 && status <= 599)) &&
      typeof sent === "boolean" &&
      (scope === undefined || scope === "readonly" || scope === "read-write") &&
      (!sent || (status === 101 && scope === "read-write")) &&
      (code === undefined || matches(code, /^[A-Z][A-Z0-9_]*$/u)) &&
      (receipt === undefined || receipt === 0 || receipt === 1) &&
      (writeReceipts === undefined ||
        (Array.isArray(writeReceipts) &&
          writeReceipts.every(isUpdateVersion) &&
          (writeReceipts.length === 0 || sent))) &&
      (closeCode === undefined ||
        (typeof closeCode === "number" &&
          Number.isInteger(closeCode) &&
          closeCode >= 1000 &&
          closeCode <= 4999)),
    reason
  );
  return {
    status,
    sent,
    ...(scope === undefined ? {} : { scope }),
    ...(code === undefined ? {} : { code }),
    ...(receipt === undefined ? {} : { receipt }),
    ...(writeReceipts === undefined ? {} : { writeReceipts }),
    ...(closeCode === undefined ? {} : { closeCode }),
  };
}

export const releaseCommitPattern = /^[0-9a-f]{40}$/u;

export function verifyDeploymentReleaseInputs(
  deployment: Record<string, unknown>,
  env: NodeJS.ProcessEnv,
  checkout: string
): void {
  const { releases } = deployment;
  requireEvidence(
    record(releases) && record(releases.s2) && record(releases.served),
    "the deployment lacks its S2 and served release inputs"
  );
  const lookupEnv = { ...env };
  delete lookupEnv.DISPATCH_CHECK_BEARER;
  const lookup = spawnSync(
    "gh",
    ["pr", "view", "14311", "--repo", "cybermonklabs/legion", "--json", "state,mergeCommit"],
    { cwd: checkout, env: lookupEnv, encoding: "utf8", timeout: 15_000, maxBuffer: 16_384 }
  );
  requireEvidence(lookup.status === 0, "cannot read the S2 pull request merge record");
  let merge: unknown;
  try {
    merge = JSON.parse(lookup.stdout);
  } catch {
    throw new UnknownEvidence("the S2 pull request merge record is invalid");
  }
  requireEvidence(
    record(merge) &&
      merge.state === "MERGED" &&
      record(merge.mergeCommit) &&
      matches(merge.mergeCommit.oid, releaseCommitPattern) &&
      merge.mergeCommit.oid === env.DISPATCH_CHECK_S2_MERGE_COMMIT &&
      merge.mergeCommit.oid === releases.s2.mergeCommit,
    "the recorded S2 merge does not match the merged pull request"
  );
  const s2 = releases.s2;
  requireEvidence(
    record(releases.s1) &&
      releases.s1.tag === env.DISPATCH_CHECK_S1_TAG &&
      releases.s1.digest === env.DISPATCH_CHECK_S1_DIGEST,
    "the recorded S1 release does not match the selected release inputs"
  );
  requireEvidence(
    matches(env.DISPATCH_CHECK_S2_COMMIT, releaseCommitPattern) &&
      env.DISPATCH_CHECK_S2_COMMIT === s2.commit &&
      env.DISPATCH_CHECK_S2_TAG === s2.tag &&
      matches(env.DISPATCH_CHECK_S2_DIGEST, /^sha256:[0-9a-f]{64}$/u) &&
      env.DISPATCH_CHECK_S2_DIGEST === s2.digest,
    "the recorded S2 release does not match the selected release inputs"
  );
  const served = releases.served;
  const selected =
    served.commit === s2.commit
      ? { commit: s2.commit, digest: s2.digest }
      : { commit: env.DISPATCH_CHECK_SERVED_COMMIT, digest: env.DISPATCH_CHECK_SERVED_DIGEST };
  requireEvidence(
    matches(selected.commit, releaseCommitPattern) &&
      matches(selected.digest, /^sha256:[0-9a-f]{64}$/u) &&
      served.commit === selected.commit &&
      served.digest === selected.digest,
    "the recorded served release does not match the selected release inputs"
  );
}

export function deploymentEvidence(
  value: Record<string, unknown>,
  project: string,
  mode: "deployment" | "staging",
  checkout?: string
) {
  const { health, releases, kubernetes } = value;
  function release(entry: unknown): entry is {
    tag: string;
    digest: string;
    commit?: unknown;
    mergeCommit?: unknown;
  } {
    return (
      record(entry) &&
      matches(entry.tag, /^[a-zA-Z0-9][a-zA-Z0-9._-]*$/u) &&
      matches(entry.digest, /^sha256:[0-9a-f]{64}$/u)
    );
  }
  requireEvidence(
    record(health) &&
      record(releases) &&
      release(releases.s1) &&
      release(releases.s2) &&
      record(kubernetes),
    "the deployed scenario lacks release, health or Kubernetes evidence"
  );
  const selected = mode === "deployment" ? releases.served : releases.s2;
  requireEvidence(
    record(selected) && matches(selected.digest, /^sha256:[0-9a-f]{64}$/u),
    "the selected release image digest is missing or invalid"
  );
  const { commit, digest } = selected;
  requireEvidence(
    matches(commit, releaseCommitPattern),
    "the selected release commit is missing or invalid"
  );
  requireEvidence(
    health.commit === commit,
    "the health commit does not match the selected release"
  );
  if (mode === "deployment") {
    const { mergeCommit } = releases.s2;
    requireEvidence(
      matches(mergeCommit, releaseCommitPattern),
      "the S2 merge commit is missing or invalid"
    );
    if (checkout !== undefined) {
      const ancestry = spawnSync(
        "git",
        ["--no-replace-objects", "merge-base", "--is-ancestor", mergeCommit, commit],
        { cwd: checkout, stdio: "ignore", timeout: 15_000 }
      );
      requireEvidence(
        ancestry.status === 0 || ancestry.status === 1,
        "cannot verify S2 merge ancestry in this checkout"
      );
      requireEvidence(ancestry.status === 0, "the selected release does not contain the S2 merge");
    }
  }
  requireEvidence(
    health.fleet_commit === commit,
    "the fleet commit does not match the selected release"
  );
  requireEvidence(
    enabledDeleteFlag(health.document_delete, project, mode),
    "the health delete flag is not valid for the scenario mode and project"
  );
  const fleet = health.fleet_pods;
  const skipped =
    mode === "staging" && kubernetes.context === "none" && kubernetes.skipped === true;
  requireEvidence(
    mode !== "staging" || (skipped && Object.keys(kubernetes).length === 2),
    "staging must record that Kubernetes was skipped"
  );
  requireEvidence(
    Array.isArray(fleet) &&
      fleet.length > 0 &&
      (skipped ||
        (kubernetes.context !== "none" &&
          kubernetes.skipped !== true &&
          typeof kubernetes.replicas === "number" &&
          Number.isSafeInteger(kubernetes.replicas) &&
          fleet.length === kubernetes.replicas &&
          Array.isArray(kubernetes.pods) &&
          kubernetes.pods.length === kubernetes.replicas)),
    "the deployed scenario does not enumerate the healthy replica count"
  );
  const names = new Set<string>();
  for (const entry of fleet) {
    requireEvidence(
      record(entry) && matches(entry.pod, /^[a-z0-9][a-z0-9.-]*$/u) && !names.has(entry.pod),
      "the health pod roster has an invalid or repeated pod name"
    );
    requireEvidence(entry.commit === commit, "a pod commit does not match the selected release");
    requireEvidence(
      entry.document_delete === health.document_delete,
      "a pod's delete flag does not match the project"
    );
    names.add(entry.pod);
  }
  if (skipped) return;
  requireEvidence(
    Array.isArray(kubernetes.pods),
    "the deployed scenario has no Kubernetes pod roster"
  );
  for (const pod of kubernetes.pods) {
    requireEvidence(
      record(pod) &&
        matches(pod.name, /^[a-z0-9][a-z0-9.-]*$/u) &&
        pod.phase === "Running" &&
        pod.ready === true &&
        names.delete(pod.name),
      "the ready Kubernetes pod roster does not match the health roster"
    );
    requireEvidence(
      pod.digest === digest,
      "a ready Kubernetes pod's image digest does not match the selected release"
    );
  }
}

export function readScenario(value: unknown): Scenario {
  requireEvidence(
    record(value) &&
      matches(value.runId, uuid) &&
      iso(value.startedAt) &&
      iso(value.endedAt) &&
      value.startedAt <= value.endedAt &&
      matches(value.project, /^[A-Z][A-Z0-9_]*$/u) &&
      (value.mode === "test" || value.mode === "deployment" || value.mode === "staging") &&
      (value.control === "none" ||
        (value.mode === "test" &&
          (value.control === "delete_count_fence_off" ||
            value.control === "capability_check_off" ||
            value.control === "generation_check_off"))) &&
      record(value.deployment) &&
      Array.isArray(value.documents) &&
      value.documents.length === 2,
    "the scenario record is incomplete or invalid"
  );
  const privateSmoke = value.mode === "staging" && value.deployment.testHarness === true;
  const origin = readOrigin(value.origin, privateSmoke ? "test" : value.mode);
  requireEvidence(origin === value.origin, "the scenario did not record a canonical origin");
  if (value.mode !== "test") deploymentEvidence(value.deployment, value.project, value.mode);
  const storage = value.mode === "staging" ? "NOT_RUN" : "PENDING";
  const source = value.documents;
  const runId = value.runId;
  const issue = value.mode === "deployment" ? productionReadIssue : null;
  const readSurface = (index: number, path: ScenarioDocument["path"]): ScenarioDocument => {
    const document = readDocument(source[index], path, storage);
    const held = source[index];
    requireEvidence(record(held), `the ${path} document record is invalid`);
    const { registry } = held;
    if (issue === null && registry === undefined) return document;
    requireEvidence(
      storage !== "NOT_RUN" && Array.isArray(registry) && registry.length === 3,
      `the ${path} document lacks the three pre-socket registry receipts`
    );
    return {
      ...document,
      registry: [
        checkedRegistryEvidence(
          registry[0],
          registryRequest(runId, origin, issue, `${path}-step-1`),
          document.artifactId
        ),
        checkedRegistryEvidence(
          registry[1],
          registryRequest(runId, origin, issue, `${path}-step-1-second`),
          document.artifactId
        ),
        checkedRegistryEvidence(
          registry[2],
          registryRequest(runId, origin, issue, `${path}-step-3`),
          document.artifactId
        ),
      ],
    };
  };
  const page = readSurface(0, "page");
  const cli = readSurface(1, "cli");
  requireEvidence(
    page.artifactId !== cli.artifactId &&
      [page, cli].every((doc) => doc.issueKey.startsWith(`${value.project}-`)),
    "the scenario documents are not two distinct artifacts of the project"
  );
  const markers = [page, cli].flatMap((doc) => markerNames.map((marker) => doc.texts[marker]));
  requireEvidence(
    markers.every(
      (marker, index) =>
        !markers.some((other, otherIndex) => index !== otherIndex && other.includes(marker))
    ),
    "the scenario markers must be distinct and cannot contain one another"
  );
  return {
    runId: value.runId,
    startedAt: value.startedAt,
    endedAt: value.endedAt,
    origin,
    project: value.project,
    mode: value.mode,
    control: value.control,
    deployment: value.deployment,
    documents: [page, cli],
  };
}

interface SmokeProjectObservation {
  artifactId: string;
  issueKey: string;
  initialMatches: boolean;
  deleteStatus: number;
  deleteCode?: string;
  deleteExit: number;
  deleteRecipientsEnvelope: boolean;
  deleteNamesProjectFlag: boolean;
  readAfterDeleteStatus: number;
  readAfterDeleteCode?: string;
  textUnchangedAfterDeleteRefusal: boolean;
  restoreStatus: number;
  restoreCode?: string;
  restoreExit: number;
  finalReadStatus: number;
  finalTextMatches: boolean;
}

export function stagingSmokeRecord(
  value: unknown,
  smokeProject: SmokeProjectObservation,
  otherProject: string
) {
  const scenario = readScenario(value);
  const { health } = scenario.deployment;
  requireEvidence(scenario.mode === "staging" && record(health), "expected a staging smoke");
  const reasons: string[] = [];
  for (const { path, checks } of scenario.documents) {
    if (!checks.some(({ name }) => name === "restored text exactly matches its pre-delete text")) {
      reasons.push(`${path}: exact restored text was not compared`);
    }
    for (const { name, passed, observed } of checks) {
      if (!passed) reasons.push(`${path}: ${name} (${observed})`);
    }
  }
  requireEvidence(
    matches(otherProject, PROJECT_KEY_PATTERN) &&
      otherProject !== scenario.project &&
      matches(smokeProject.artifactId, uuid) &&
      scenario.documents.every(({ artifactId }) => artifactId !== smokeProject.artifactId) &&
      issueKey.test(smokeProject.issueKey) &&
      smokeProject.issueKey.startsWith(`${otherProject}-`),
    "the additional staging document is not in the configured other project"
  );
  const enabled = health.document_delete === "on";
  if (!smokeProject.initialMatches) {
    reasons.push(`${otherProject}: the first read did not match the expected text and flag`);
  }
  const expectedLifecycle = enabled
    ? smokeProject.deleteExit === 0 &&
      smokeProject.deleteStatus === 200 &&
      smokeProject.deleteRecipientsEnvelope &&
      smokeProject.readAfterDeleteStatus === 410 &&
      smokeProject.readAfterDeleteCode === "ARTIFACT_DELETED" &&
      smokeProject.restoreExit === 0 &&
      smokeProject.restoreStatus === 200
    : smokeProject.deleteExit !== 0 &&
      smokeProject.deleteStatus === 409 &&
      smokeProject.deleteCode === "ARTIFACT_NOT_UNTOUCHED" &&
      smokeProject.deleteNamesProjectFlag &&
      smokeProject.readAfterDeleteStatus === 200 &&
      smokeProject.textUnchangedAfterDeleteRefusal &&
      smokeProject.restoreExit !== 0 &&
      smokeProject.restoreStatus === 409 &&
      smokeProject.restoreCode === "RESTORE_NOT_AVAILABLE";
  if (!expectedLifecycle) {
    reasons.push(`${otherProject}: delete, read and restore did not give the expected answers`);
  }
  if (smokeProject.finalReadStatus !== 200 || !smokeProject.finalTextMatches) {
    reasons.push(`${otherProject}: the final text differs from the original text`);
  }
  return {
    ...scenario,
    otherProject,
    smokeProject,
    verdict: reasons.length === 0 ? "PASS" : "FAIL",
    reasons,
  };
}

function queryArtifacts(scenario: Scenario): [string, string] {
  const [first, second] = scenario.documents.map(({ artifactId }) => artifactId);
  requireEvidence(
    matches(first, uuid) && matches(second, uuid) && first !== second,
    "the query requires two distinct canonical artifact IDs"
  );
  return [first, second];
}

export const fenceColumn = "safe_delete_bounds";

export function boundSelectFor(scenario: Scenario) {
  const [first, second] = queryArtifacts(scenario);
  return `select json_object_agg(requested.id::text, json_build_object(
  'first', bounds.first_version::text, 'last', bounds.last_version::text,
  'rows', bounds.rows, 'checkpoint', checkpoint.ceiling::text
)) as ${fenceColumn}
from (values ('${first}'::uuid), ('${second}'::uuid)) as requested(id)
cross join lateral (
  select min(version) as first_version, max(version) as last_version, count(version) as rows
  from doc_updates where artifact_id = requested.id
) as bounds
left join doc_checkpoints as checkpoint on checkpoint.artifact_id = requested.id;\n`;
}

export function exportSelectFor(scenario: Scenario) {
  const [first, second] = queryArtifacts(scenario);
  const ids = `'${first}'::uuid, '${second}'::uuid`;
  return `select 'checkpoint' as kind, artifact_id, ceiling as version, null::bytea as bytes
from doc_checkpoints where artifact_id in (${ids})
union all
select 'update', artifact_id, version, update from doc_updates where artifact_id in (${ids})
order by artifact_id, kind, version;\n`;
}

export function sqlFor(scenario: Scenario) {
  const bound = boundSelectFor(scenario);
  return bound + exportSelectFor(scenario) + bound;
}

export function digest(content: string | Uint8Array) {
  return createHash("sha256").update(content).digest("hex");
}

export interface Request {
  schema: 1;
  runId: string;
  scenarioSha256: string;
  sqlSha256: string;
  readOrigin: string;
  issue: string | null;
}

export type RegistryPhase = `${"page" | "cli"}-step-${"1" | "1-second" | "3"}`;

export interface RegistryRead {
  phase: RegistryPhase;
  served: { version: number; creatable: number };
  live: {
    instance: string;
    heartbeat_at: string;
    schema_version: number;
    schema_creatable: number;
  }[];
}

export interface RegistryEvidence {
  snapshot: RegistryRead;
  receipt: Receipt;
  stdoutBase64: string;
  artifactSha256: string | null;
  artifactBase64: string | null;
  requestedAt: number;
  capturedAt: number;
  socket?: {
    artifactId: string;
    version: number;
    creatable: number;
    documentSince: number;
    scope: string;
    observedAt: number;
  };
}

const registryLiveSeconds = 15;

export function registryEvidenceFresh(
  { requestedAt, capturedAt }: Pick<RegistryEvidence, "requestedAt" | "capturedAt">,
  observedAt = capturedAt
): boolean {
  return (
    Number.isSafeInteger(requestedAt) &&
    Number.isSafeInteger(capturedAt) &&
    Number.isSafeInteger(observedAt) &&
    requestedAt > 0 &&
    requestedAt <= capturedAt &&
    capturedAt <= observedAt &&
    observedAt - requestedAt < registryLiveSeconds * 1_000
  );
}

export const registrySql =
  "SELECT instance, heartbeat_at, schema_version, schema_creatable FROM public.server_processes " +
  `WHERE heartbeat_at > now() - interval '${registryLiveSeconds} seconds';\n`;

export interface RegistryRequest extends Omit<Request, "scenarioSha256"> {
  phase: RegistryPhase;
}

export function registryRequest(
  runId: string,
  readOrigin: string,
  issue: string | null,
  phase: RegistryPhase
): RegistryRequest {
  return { schema, runId, readOrigin, issue, phase, sqlSha256: digest(registrySql) };
}

export function registryPhase(value: unknown): value is RegistryPhase {
  return matches(value, /^(page|cli)-step-(1|1-second|3)$/u);
}

export function registryRead(
  phase: RegistryPhase,
  served: RegistryRead["served"],
  stdout: Buffer
): RegistryRead {
  requireEvidence(
    Number.isSafeInteger(served.version) &&
      Number.isSafeInteger(served.creatable) &&
      served.creatable >= 1 &&
      served.creatable <= served.version,
    "the served manifest pair is invalid"
  );
  const [header, ...rows] = new TextDecoder("utf-8", { fatal: true }).decode(stdout).split("\n");
  const terminator = rows.pop();
  const footer = rows.pop();
  requireEvidence(
    header === "instance\theartbeat_at\tschema_version\tschema_creatable" &&
      terminator === "" &&
      footer === `(${rows.length} ${rows.length === 1 ? "row" : "rows"})`,
    "the registry reader returned an incomplete or unrecognized result"
  );
  requireEvidence(rows.length > 0, "the registry reader returned no live row");
  const seen = new Set<string>();
  const live = rows.map((row) => {
    const [instance, heartbeat_at, version, creatable, extra] = row.split("\t");
    requireEvidence(
      matches(instance, uuid) &&
        !seen.has(instance) &&
        heartbeat_at !== undefined &&
        Number.isFinite(Date.parse(heartbeat_at)) &&
        extra === undefined &&
        matches(version, /^[1-9][0-9]*$/u) &&
        matches(creatable, /^[1-9][0-9]*$/u),
      "the registry reader returned an invalid live row"
    );
    requireEvidence(
      Number(version) === served.version && Number(creatable) === served.creatable,
      "the live registry pair differs from the served manifest"
    );
    seen.add(instance);
    return {
      instance,
      heartbeat_at,
      schema_version: Number(version),
      schema_creatable: Number(creatable),
    };
  });
  return { phase, served, live };
}

function checkedRegistryEvidence(
  value: unknown,
  request: RegistryRequest,
  artifactId: string
): RegistryEvidence {
  requireEvidence(
    record(value) &&
      record(value.snapshot) &&
      value.snapshot.phase === request.phase &&
      record(value.snapshot.served) &&
      typeof value.snapshot.served.version === "number" &&
      typeof value.snapshot.served.creatable === "number" &&
      typeof value.stdoutBase64 === "string" &&
      typeof value.requestedAt === "number" &&
      typeof value.capturedAt === "number" &&
      (request.issue === null
        ? value.artifactSha256 === null && value.artifactBase64 === null
        : matches(value.artifactSha256, sha) && typeof value.artifactBase64 === "string"),
    `the ${request.phase} registry receipt is missing or invalid`
  );
  const { receipt: savedReceipt, stdoutBase64 } = value;
  const receipt = readReceipt(savedReceipt, request, 1);
  if (typeof value.artifactBase64 === "string") {
    requireEvidence(
      value.artifactBase64.length <= (Math.ceil(maxEvidenceBytes / 3) * 4 + 16_384) * 2,
      `the ${request.phase} controller artifact is too large`
    );
    const body = Buffer.from(value.artifactBase64, "base64");
    requireEvidence(
      body.toString("base64") === value.artifactBase64 && digest(body) === value.artifactSha256,
      `the ${request.phase} controller artifact does not match its saved digest`
    );
    let envelope: unknown;
    try {
      envelope = JSON.parse(
        new TextDecoder("utf-8", { fatal: true, ignoreBOM: true }).decode(body)
      );
    } catch {
      throw new UnknownEvidence(
        `the ${request.phase} controller artifact is not a complete JSON receipt`
      );
    }
    requireEvidence(
      record(envelope) &&
        envelope.stdoutBase64 === stdoutBase64 &&
        JSON.stringify(readReceipt(envelope, request, 1)) === JSON.stringify(receipt),
      `the ${request.phase} controller artifact does not match the saved receipt and stdout`
    );
  }
  requireEvidence(
    stdoutBase64.length === Math.ceil(receipt.stdoutBytes / 3) * 4,
    `the ${request.phase} registry stdout length is invalid`
  );
  const stdout = Buffer.from(stdoutBase64, "base64");
  requireEvidence(
    stdout.toString("base64") === stdoutBase64,
    "the registry stdout is not canonical base64"
  );
  const snapshot = registryRead(
    request.phase,
    { version: value.snapshot.served.version, creatable: value.snapshot.served.creatable },
    checkedOutput(receipt, stdout)
  );
  const { live } = value.snapshot;
  requireEvidence(
    Array.isArray(live) &&
      live.length === snapshot.live.length &&
      snapshot.live.every((row, index) => {
        const held: unknown = live[index];
        return (
          record(held) &&
          held.instance === row.instance &&
          held.heartbeat_at === row.heartbeat_at &&
          held.schema_version === row.schema_version &&
          held.schema_creatable === row.schema_creatable
        );
      }),
    `the ${request.phase} registry rows do not match the receipt`
  );
  const socket = value.socket;
  let observed: RegistryEvidence["socket"];
  const { requestedAt, capturedAt } = value;
  requireEvidence(
    registryEvidenceFresh({ requestedAt, capturedAt }),
    `the ${request.phase} registry evidence is too old or has invalid timing`
  );
  if (request.issue !== null || socket !== undefined) {
    requireEvidence(
      record(socket) &&
        socket.artifactId === artifactId &&
        socket.documentSince === 1 &&
        socket.version === snapshot.served.version &&
        socket.creatable === snapshot.served.creatable &&
        socket.scope === "read-write" &&
        typeof socket.observedAt === "number",
      `the ${request.phase} registry evidence is missing its verified browser socket`
    );
    requireEvidence(
      registryEvidenceFresh({ requestedAt, capturedAt }, socket.observedAt),
      `the ${request.phase} registry evidence is too old or has invalid timing`
    );
    observed = {
      artifactId,
      ...snapshot.served,
      documentSince: 1,
      scope: socket.scope,
      observedAt: socket.observedAt,
    };
  }
  return {
    snapshot,
    receipt,
    stdoutBase64,
    artifactSha256: value.artifactSha256 as string | null,
    artifactBase64: value.artifactBase64 as string | null,
    requestedAt,
    capturedAt,
    ...(observed === undefined ? {} : { socket: observed }),
  };
}

export function requestFor(
  scenario: Scenario,
  scenarioSha256: string,
  issue: string | null
): Request {
  requireEvidence(
    scenario.mode === "test" ? issue === null : matches(issue, issueKey),
    "the deployment read requires a native coordination issue key"
  );
  return {
    schema,
    runId: scenario.runId,
    scenarioSha256,
    sqlSha256: digest(sqlFor(scenario)),
    readOrigin: scenario.origin,
    issue,
  };
}

export async function requestIn(
  directory: string,
  scenario: Scenario,
  scenarioSha256: string,
  slug?: string
) {
  const value: unknown = JSON.parse(
    (await readPrivateFile(join(directory, "read-request.json"))).toString("utf8")
  );
  requireEvidence(
    record(value) && (value.issue === null || typeof value.issue === "string"),
    "the read request has no coordination issue metadata"
  );
  const request = requestFor(scenario, scenarioSha256, value.issue);
  requireEvidence(
    value.schema === request.schema &&
      value.runId === request.runId &&
      value.scenarioSha256 === request.scenarioSha256 &&
      value.sqlSha256 === request.sqlSha256 &&
      value.readOrigin === request.readOrigin,
    "the read request does not match this scenario, query and origin"
  );
  const coordinationOrigin =
    scenario.mode === "deployment" ? readOrigin(value.coordinationOrigin, "deployment") : null;
  requireEvidence(
    value.coordinationOrigin === coordinationOrigin,
    "the coordination origin was not recorded"
  );
  const { outputSlug } = namesFor(request, 1);
  requireEvidence(
    slug === undefined || slug === outputSlug,
    "the output slug does not belong to this scenario"
  );
  const sql = await readPrivateFile(join(directory, "doc-updates-read.sql"));
  requireEvidence(
    sql.equals(Buffer.from(sqlFor(scenario))),
    "the SQL file differs from the approved query"
  );
  return { request, coordinationOrigin, outputSlug, sql };
}

export function namesFor(request: Request | RegistryRequest, attempt: number) {
  const stem = `safe-delete-${request.runId}-${attempt}`;
  const kind = "phase" in request ? `registry-${request.phase}` : "doc-updates";
  const requestName = `${stem}-${kind}-read.sql`;
  const outputName = `${stem}-${kind}-output.json`;
  const requestSlug = requestName.replace(".", "-");
  const outputSlug = outputName.replace(".", "-");
  return {
    requestName,
    outputName,
    requestSlug,
    outputSlug,
    requestRef:
      request.issue === null
        ? requestSlug
        : `dispatch://${request.issue}/artifact/${requestSlug}@v1`,
    outputRef:
      request.issue === null ? outputSlug : `dispatch://${request.issue}/artifact/${outputSlug}@v1`,
  };
}

export interface Receipt {
  schema: 1;
  runId: string;
  readOrigin: string;
  requestRef: string;
  outputRef: string;
  sqlSha256: string;
  psqlStatus: number;
  stdoutBytes: number;
  stdoutSha256: string;
  retry: "connection_limit" | "statement_timeout" | null;
}

export function readReceipt(
  value: unknown,
  request: Request | RegistryRequest,
  attempt: number
): Receipt {
  const names = namesFor(request, attempt);
  requireEvidence(
    record(value) &&
      value.schema === schema &&
      value.runId === request.runId &&
      value.readOrigin === request.readOrigin &&
      value.requestRef === names.requestRef &&
      value.outputRef === names.outputRef &&
      value.sqlSha256 === request.sqlSha256,
    "the output does not refer to the requested query, run and database origin"
  );
  const { psqlStatus, stdoutBytes, stdoutSha256, retry } = value;
  requireEvidence(
    typeof psqlStatus === "number" &&
      Number.isInteger(psqlStatus) &&
      psqlStatus >= 0 &&
      psqlStatus <= 255 &&
      typeof stdoutBytes === "number" &&
      Number.isSafeInteger(stdoutBytes) &&
      stdoutBytes >= 0 &&
      stdoutBytes <= maxEvidenceBytes &&
      matches(stdoutSha256, sha) &&
      (retry === null ||
        (psqlStatus !== 0 && (retry === "connection_limit" || retry === "statement_timeout"))),
    "the database output has invalid status, length or digest metadata"
  );
  return {
    schema,
    runId: request.runId,
    readOrigin: request.readOrigin,
    requestRef: names.requestRef,
    outputRef: names.outputRef,
    sqlSha256: request.sqlSha256,
    psqlStatus,
    stdoutBytes,
    stdoutSha256,
    retry,
  };
}

export function checkedOutput(receipt: Receipt, bytes: Buffer) {
  requireEvidence(
    receipt.stdoutBytes === bytes.length && receipt.stdoutSha256 === digest(bytes),
    "the saved PostgreSQL stdout does not match its length and digest"
  );
  requireEvidence(receipt.psqlStatus === 0, `psql did not succeed (exit ${receipt.psqlStatus})`);
  return bytes;
}

export async function privateDirectory() {
  const path = process.env.DISPATCH_CHECK_DIR ?? "";
  requireEvidence(isAbsolute(path), "DISPATCH_CHECK_DIR must be absolute");
  const dir = await lstat(path);
  requireEvidence(
    dir.isDirectory() && (dir.mode & 0o077) === 0 && dir.uid === process.getuid?.(),
    "DISPATCH_CHECK_DIR must be a private directory owned by this user"
  );
  try {
    await lstat(join(path, "staging-smoke.json"));
    throw new UnknownEvidence("staging smoke records do not have a database read");
  } catch (error) {
    if (!record(error) || error.code !== "ENOENT") throw error;
  }
  return path;
}

export async function readPrivateFile(path: string, max = maxEvidenceBytes) {
  const file = await open(path, constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK);
  try {
    const stat = await file.stat();
    requireEvidence(
      stat.isFile() &&
        (stat.mode & 0o077) === 0 &&
        stat.uid === process.getuid?.() &&
        stat.size <= max,
      "an evidence file is not a private bounded regular file"
    );
    const bytes = await file.readFile();
    requireEvidence(bytes.length === stat.size, "an evidence file changed while it was read");
    return bytes;
  } finally {
    await file.close();
  }
}

export async function scenarioIn(directory: string) {
  const bytes = await readPrivateFile(join(directory, "scenario.json"));
  return {
    scenario: readScenario(JSON.parse(bytes.toString("utf8"))),
    scenarioSha256: digest(bytes),
  };
}

export async function putJson(path: string, value: unknown) {
  await writeFile(path, `${JSON.stringify(value, null, 2)}\n`, { flag: "wx", mode: 0o600 });
}
