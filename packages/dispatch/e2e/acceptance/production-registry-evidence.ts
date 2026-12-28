import { spawnSync } from "node:child_process";
import {
  checkedOutput,
  digest,
  matches,
  maxEvidenceBytes,
  type Receipt,
  type Request,
  readReceipt,
  record,
  releaseCommitPattern,
  requireEvidence,
  schema,
  sha,
  UnknownEvidence,
  uuid,
  withoutReadCredentials,
} from "./production-read-receipt";

const s2PullRequest = "14311";

export function verifyServedRelease(
  deployment: Record<string, unknown>,
  env: NodeJS.ProcessEnv,
  checkout: string
): void {
  const { releases } = deployment;
  requireEvidence(
    record(releases) && record(releases.s2) && record(releases.served),
    "the deployment lacks its S2 and served release inputs"
  );
  const { mergeCommit } = releases.s2;
  const { commit } = releases.served;
  requireEvidence(
    matches(mergeCommit, releaseCommitPattern),
    "the S2 merge commit is missing or invalid"
  );
  requireEvidence(
    matches(commit, releaseCommitPattern),
    "the selected release commit is missing or invalid"
  );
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
  const lookup = spawnSync(
    "gh",
    ["pr", "view", s2PullRequest, "--repo", "cybermonklabs/legion", "--json", "state,mergeCommit"],
    {
      cwd: checkout,
      env: withoutReadCredentials(env),
      encoding: "utf8",
      timeout: 15_000,
      maxBuffer: 16_384,
    }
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

export function checkedRegistryEvidence(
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
