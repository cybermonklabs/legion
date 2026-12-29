import {
  checkedOutput,
  digest,
  matches,
  maxEvidenceBytes,
  type Receipt,
  type Request,
  readReceipt,
  record,
  requireEvidence,
  schema,
  sha,
  UnknownEvidence,
  uuid,
} from "./production-read-receipt";

export type RegistryBeforePhase = `${"page" | "cli"}-step-${"1" | "1-second" | "3"}`;
type RegistryAfterPhase = `${RegistryBeforePhase}-after-auth`;
export type RegistryPhase = RegistryBeforePhase | RegistryAfterPhase;

export function registryAfterPhase(phase: RegistryBeforePhase): RegistryAfterPhase {
  return `${phase}-after-auth`;
}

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

export interface RegistrySample {
  snapshot: RegistryRead;
  receipt: Receipt;
  stdoutBase64: string;
  artifactSha256: string | null;
  artifactBase64: string | null;
  requestedAt: number;
  capturedAt: number;
}

export interface RegistryEvidence extends RegistrySample {
  after?: RegistrySample;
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
export const deploymentRegistryReadMs = 2 * 60_000;

export function registryEvidenceOrdered(
  { requestedAt, capturedAt }: Pick<RegistrySample, "requestedAt" | "capturedAt">,
  observedAt = capturedAt
): boolean {
  return (
    Number.isSafeInteger(requestedAt) &&
    Number.isSafeInteger(capturedAt) &&
    Number.isSafeInteger(observedAt) &&
    requestedAt > 0 &&
    requestedAt <= capturedAt &&
    capturedAt <= observedAt
  );
}

export function registryEvidenceFresh(
  sample: Pick<RegistrySample, "requestedAt" | "capturedAt">,
  observedAt = sample.capturedAt
): boolean {
  return (
    registryEvidenceOrdered(sample, observedAt) &&
    observedAt - sample.requestedAt < registryLiveSeconds * 1_000
  );
}

export function registryAfterProblem(
  before: RegistrySample,
  observedAt: number,
  after: RegistrySample
): string | undefined {
  if (
    !registryEvidenceOrdered(before, observedAt) ||
    !registryEvidenceOrdered(after) ||
    observedAt > after.requestedAt
  ) {
    return "the registry reads do not bracket socket authentication";
  }
  const { version, creatable } = before.snapshot.served;
  if (
    after.snapshot.served.version !== version ||
    after.snapshot.served.creatable !== creatable ||
    after.snapshot.live.length === 0 ||
    after.snapshot.live.some(
      (row) => row.schema_version !== version || row.schema_creatable !== creatable
    )
  ) {
    return "the registry pair changed after authentication";
  }
}

export const registrySql =
  "SELECT instance, heartbeat_at, schema_version, schema_creatable FROM public.server_processes " +
  `WHERE heartbeat_at > now() - interval '${registryLiveSeconds} seconds';\n`;

export interface RegistryRequest<Phase extends RegistryPhase = RegistryPhase>
  extends Omit<Request, "scenarioSha256"> {
  phase: Phase;
}

export function registryRequest<Phase extends RegistryPhase>(
  runId: string,
  readOrigin: string,
  issue: string | null,
  phase: Phase
): RegistryRequest<Phase> {
  return { schema, runId, readOrigin, issue, phase, sqlSha256: digest(registrySql) };
}

export function registryPhase(value: unknown): value is RegistryPhase {
  return matches(value, /^(page|cli)-step-(1|1-second|3)(-after-auth)?$/u);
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

function checkedRegistrySample(value: unknown, request: RegistryRequest): RegistrySample {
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
  const timing = request.issue === null ? registryEvidenceFresh : registryEvidenceOrdered;
  const { requestedAt, capturedAt } = value;
  requireEvidence(
    timing({ requestedAt, capturedAt }),
    `the ${request.phase} registry evidence is too old or has invalid timing`
  );
  return {
    snapshot,
    receipt,
    stdoutBase64,
    artifactSha256: value.artifactSha256 as string | null,
    artifactBase64: value.artifactBase64 as string | null,
    requestedAt,
    capturedAt,
  };
}

export function checkedRegistryEvidence(
  value: unknown,
  request: RegistryRequest<RegistryBeforePhase>,
  artifactId: string
): RegistryEvidence {
  requireEvidence(record(value), `the ${request.phase} registry receipt is missing or invalid`);
  const sample = checkedRegistrySample(value, request);
  const { socket } = value;
  if (request.issue === null && socket === undefined) return sample;
  const { served } = sample.snapshot;
  requireEvidence(
    record(socket) &&
      socket.artifactId === artifactId &&
      socket.documentSince === 1 &&
      socket.version === served.version &&
      socket.creatable === served.creatable &&
      socket.scope === "read-write" &&
      typeof socket.observedAt === "number",
    `the ${request.phase} registry evidence is missing its verified browser socket`
  );
  const { observedAt } = socket;
  const timing = request.issue === null ? registryEvidenceFresh : registryEvidenceOrdered;
  requireEvidence(
    timing(sample, observedAt),
    `the ${request.phase} registry evidence is too old or has invalid timing`
  );
  let after: RegistrySample | undefined;
  if (request.issue !== null) {
    const phase = registryAfterPhase(request.phase);
    after = checkedRegistrySample(value.after, { ...request, phase });
    const problem = registryAfterProblem(sample, observedAt, after);
    requireEvidence(problem === undefined, `${phase}: ${problem}`);
  }
  return {
    ...sample,
    socket: { artifactId, ...served, documentSince: 1, scope: socket.scope, observedAt },
    ...(after === undefined ? {} : { after }),
  };
}
