// The store's records in s2's shapes (cybermonklabs/legion packages/envoy/internal/codegraphbases/model.go): object
// names, index entries, the repository list, and retention. s2's reader refuses any member it does not know, so every
// record here uses only s2's member names.
import crypto from "node:crypto";

export const SOURCES_NAME = "v1/sources.json";
export const ROLE_NAME = "v1/bucket-role.json";

const HASH = /^[a-f0-9]{64}$/;
const GENERATION = /^[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12}$/;
const REPO = /^[a-zA-Z0-9][a-zA-Z0-9.-]*\/[a-zA-Z0-9_.-]+\/[a-zA-Z0-9_.-]+$/;
const JOB = /^[a-z0-9][a-z0-9.-]*$/;

export const validEngineHash = (s) => HASH.test(s);
export const validGeneration = (s) => GENERATION.test(s);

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
    throw new Error(`invalid repository identity ${repo}/${repositoryId}`);
  return `${area}v1/${repo}/repositories/${repositoryId}/`;
}

function enginePrefix(repo, repositoryId, engineHash) {
  const prefix = repositoryPrefix("", repo, repositoryId);
  if (!validEngineHash(engineHash)) throw new Error(`invalid engine hash ${engineHash}`);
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
  if (!validGeneration(generation)) throw new Error(`invalid base generation ${generation}`);
  const dir = `${prefix}generations/${generation}/`;
  return {
    index: `${prefix}index.json`,
    manifest: `${dir}manifest.json`,
    database: `${dir}codegraph.db.zst`,
  };
}

export function runReceiptName(repo, repositoryId, engineHash, job, podUID) {
  const prefix = repositoryPrefix("runs/", repo, repositoryId);
  if (!validEngineHash(engineHash)) throw new Error(`invalid run engine hash ${engineHash}`);
  if (!JOB.test(job)) throw new Error(`invalid Job name ${job}`);
  if (!validGeneration(podUID)) throw new Error(`invalid pod UID ${podUID}`);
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
