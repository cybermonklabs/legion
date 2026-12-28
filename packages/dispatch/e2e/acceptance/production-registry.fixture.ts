import { digest, namesFor, type Receipt } from "./production-read-receipt";
import {
  type RegistryBeforePhase,
  type RegistryEvidence,
  type RegistryPhase,
  type RegistryRead,
  type RegistrySample,
  registryAfterPhase,
  registryRead,
  registryRequest,
} from "./production-registry-evidence";

export function fixtureRegistrySample(
  runId: string,
  origin: string,
  issue: string | null,
  phase: RegistryPhase,
  served: RegistryRead["served"] = { version: 23, creatable: 18 }
): RegistrySample {
  const request = registryRequest(runId, origin, issue, phase);
  const { requestRef, outputRef } = namesFor(request, 1);
  const capturedAt = Date.now();
  const raw = Buffer.from(
    "instance\theartbeat_at\tschema_version\tschema_creatable\n" +
      `41b27261-f369-48f0-82e8-9a652c097c55\t${new Date(capturedAt).toISOString()}\t${served.version}\t${served.creatable}\n(1 row)\n`
  );
  const stdoutBase64 = raw.toString("base64");
  const receipt: Receipt = {
    schema: request.schema,
    runId,
    readOrigin: origin,
    requestRef,
    outputRef,
    sqlSha256: request.sqlSha256,
    stdoutSha256: digest(raw),
    stdoutBytes: raw.length,
    psqlStatus: 0,
    retry: null,
  };
  const artifact =
    issue === null ? null : Buffer.from(JSON.stringify({ ...receipt, stdoutBase64 }));
  return {
    snapshot: registryRead(phase, served, raw),
    receipt,
    artifactSha256: artifact === null ? null : digest(artifact),
    artifactBase64: artifact?.toString("base64") ?? null,
    stdoutBase64,
    requestedAt: capturedAt,
    capturedAt,
  };
}

export function fixtureRegistryEvidence(
  runId: string,
  origin: string,
  issue: string | null,
  phase: RegistryBeforePhase,
  served: RegistryRead["served"] = { version: 23, creatable: 18 },
  artifactId: string
): RegistryEvidence {
  const sample = fixtureRegistrySample(runId, origin, issue, phase, served);
  const after =
    issue === null
      ? undefined
      : fixtureRegistrySample(runId, origin, issue, registryAfterPhase(phase), served);
  return {
    ...sample,
    socket: {
      artifactId,
      ...served,
      documentSince: 1,
      scope: "read-write",
      observedAt: sample.capturedAt,
    },
    ...(after === undefined ? {} : { after }),
  };
}
