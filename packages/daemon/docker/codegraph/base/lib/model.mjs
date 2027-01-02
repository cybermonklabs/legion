// The store's records in s2's shapes (cybermonklabs/legion packages/envoy/internal/codegraphbases/model.go): object
// names, index entries, the repository list, and retention. s2's reader refuses any member it does not know, so every
// record here uses only s2's member names.
import crypto from "node:crypto";

export const SOURCES_NAME = "v1/sources.json";
export const ROLE_NAME = "v1/bucket-role.json";

const HASH = /^[a-f0-9]{64}$/;
// A base's generation, and a pod's UID: a lowercase UUID. Kubernetes UIDs are UUIDs
// (https://kubernetes.io/docs/concepts/overview/working-with-objects/names/#uids), written by k8s.io/apimachinery
// pkg/util/uuid as github.com/google/uuid's String(): lowercase, 8-4-4-4-12.
const GENERATION = /^[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12}$/;
const REPO = /^[a-zA-Z0-9][a-zA-Z0-9.-]*\/[a-zA-Z0-9_.-]+\/[a-zA-Z0-9_.-]+$/;
// A Job's name: a DNS-1123 subdomain (k8s.io/apimachinery pkg/util/validation dns1123SubdomainFmt: labels of
// [a-z0-9]([-a-z0-9]*[a-z0-9])? joined by '.') of at most 63 characters, since "even when the name is a DNS subdomain,
// the name must be no longer than 63 characters" (https://kubernetes.io/docs/concepts/workloads/controllers/job/
// #writing-a-job-spec), the limit of the batch.kubernetes.io/job-name label its pods carry.
const JOB_LABEL = "[a-z0-9]([-a-z0-9]*[a-z0-9])?";
const JOB = new RegExp(`^${JOB_LABEL}(\\.${JOB_LABEL})*$`);
const JOB_MAX_LENGTH = 63;

export const validEngineHash = (s) => HASH.test(s);
export const validGeneration = (s) => GENERATION.test(s);
export const validJobName = (s) =>
  typeof s === "string" && s.length <= JOB_MAX_LENGTH && JOB.test(s);

// A name check's refusal: fixed words and a code, never the value, which a caller gave (a flag, the environment, a
// record) and can be an absolute path. Where the tool prints an error it prints its code (lib/reason.mjs).
function invalid(what, code) {
  return Object.assign(new Error(`invalid ${what}`), { code });
}

export function validRepo(repo) {
  return (
    typeof repo === "string" &&
    REPO.test(repo) &&
    !`${repo}/`.includes("/./") &&
    !`${repo}/`.includes("/../")
  );
}

function repositoryPrefix(area, repo, repositoryId) {
  if (!validRepo(repo) || !Number.isSafeInteger(repositoryId) || repositoryId <= 0)
    throw invalid("repository identity", "invalid-repository");
  return `${area}v1/${repo}/repositories/${repositoryId}/`;
}

function enginePrefix(repo, repositoryId, engineHash) {
  const prefix = repositoryPrefix("", repo, repositoryId);
  if (!validEngineHash(engineHash)) throw invalid("engine hash", "invalid-engine-hash");
  return `${prefix}engines/${engineHash}/`;
}

export function indexName(repo, repositoryId, engineHash) {
  return `${enginePrefix(repo, repositoryId, engineHash)}index.json`;
}

// The prefix of every generation's objects of a chain: generations/<generation>/ follows it.
export function generationsPrefix(repo, repositoryId, engineHash) {
  return `${enginePrefix(repo, repositoryId, engineHash)}generations/`;
}

// The object names of one generation of a chain, and of the chain's index.
export function objectNames(repo, repositoryId, engineHash, generation) {
  const prefix = enginePrefix(repo, repositoryId, engineHash);
  if (!validGeneration(generation)) throw invalid("base generation", "invalid-generation");
  const dir = `${prefix}generations/${generation}/`;
  return {
    index: `${prefix}index.json`,
    manifest: `${dir}manifest.json`,
    database: `${dir}codegraph.db.zst`,
  };
}

export function runReceiptName(repo, repositoryId, engineHash, job, podUID) {
  const prefix = repositoryPrefix("runs/", repo, repositoryId);
  if (!validEngineHash(engineHash)) throw invalid("run engine hash", "invalid-engine-hash");
  if (!validJobName(job)) throw invalid("Job name", "invalid-job-name");
  if (!validGeneration(podUID)) throw invalid("pod UID", "invalid-pod-uid");
  return `${prefix}${engineHash}/${job}/${podUID}.json`;
}

// s2's ManifestEngineHash: SHA-256 of the engine's compact JSON, in the engine's own member order.
export function manifestEngineHash(engineJson) {
  const text =
    typeof engineJson === "string"
      ? JSON.stringify(JSON.parse(engineJson))
      : JSON.stringify(engineJson);
  return crypto.createHash("sha256").update(text).digest("hex");
}

export function entryWithdrawn(index, entry) {
  return Boolean(entry.withdrawn) || (index.withdrawn ?? []).includes(entry.generation);
}

// The entries a pod may use, oldest first: newest is last.
export function usableEntries(index) {
  return (index?.entries ?? []).filter((entry) => !entryWithdrawn(index, entry));
}

export function newestEntry(index) {
  return usableEntries(index).at(-1) ?? null;
}

// An empty index of a chain, as s2 writes it.
export function emptyIndex(engine) {
  return { engine, entries: [], withdrawn: [], retired: [] };
}

// The newer of two repository lists by revision; the baked one when the other is missing.
export function newestSources(baked, other) {
  if (!other || !Number.isSafeInteger(other.revision) || !Array.isArray(other.sources))
    return baked;
  return other.revision > baked.revision ? other : baked;
}

export const KEEP_ENTRIES = 20;
// The objects of an entry that left the index stay this long after it left; an object that no index names stays this
// long after its creation (c-r7-retention).
export const RETIRED_GRACE_MS = 24 * 3600 * 1000;
export const ORPHAN_GRACE_MS = 24 * 3600 * 1000;

// Whether the objects of a retired entry go at now: it left at least RETIRED_GRACE_MS ago.
export function retiredExpired(record, now) {
  return now - Date.parse(record.leftAt) >= RETIRED_GRACE_MS;
}

// Retention: keep the newest KEEP_ENTRIES entries and move the others to retired with the time they left. expired names
// the retirements whose objects go at now (retiredExpired).
export function applyRetention(index, now = Date.now(), keep = KEEP_ENTRIES) {
  const entries = index.entries ?? [];
  const cut = Math.max(0, entries.length - keep);
  const retired = entries.slice(0, cut);
  const leftAt = new Date(now).toISOString();
  const allRetired = [
    ...(index.retired ?? []),
    ...retired.map((entry) => ({
      generation: entry.generation,
      runSequence: entry.runSequence,
      leftAt,
    })),
  ];
  const expired = allRetired.filter((record) => retiredExpired(record, now));
  return {
    index: { ...index, entries: entries.slice(cut), retired: allRetired },
    retired,
    expired,
  };
}
