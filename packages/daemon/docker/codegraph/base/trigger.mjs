// `codegraph-base trigger --once --production-buckets <us-west1>,<us-central1> --engine <hash>=<image@sha256:...>...
// --manager-cluster projects/<p>/locations/<l>/clusters/<c> [--read-profile <repo>=<PROFILE>]...
// [--source-broker <repo>=<URL>]... [--withdraw-image <image@sha256:...>] [--withdrawal <JSON item>]... [--dry-run]`:
// one pass of the scheduler that keeps each listed repository's newest base at its default-branch tip, for each
// engine (INFRA-6812). For each repository it reads the default branch and its tip with one
// `git ls-remote --symref <url> HEAD`; for each engine it reads the newest usable entry (both objects live at the
// generations it names) of index.json in both production buckets. When either bucket lacks the tip there, no bucket
// marks the tip's commit withdrawn and no --withdrawal item names that repository and commit, it creates the builder
// Job of (repository, engine, commit) unless one is active; the next attempt of that commit when none is. Each
// withdrawal item that is not yet done in both buckets gets a Job that runs `codegraph-base withdraw` as the builder
// (R20), by the same rules: an item is done in a bucket when the bucket holds its mark (the generation's withdrawal
// record, or the commit's mark) and its index of (repository, engine), which must exist, holds the item's tombstone
// (the generation in withdrawn, or the commit in withdrawnCommits) and lists no usable entry of the item. Job names
// are a function of what they do and the attempt, and the pass keeps no state, so a restart or a rerun over the same
// state creates nothing (R17). Every engine named keeps its builds: the pass never drops one (R32).
//
// Logs are JSON lines that carry the repository, commit, engine, Job name, bucket, counts, HTTP statuses and exit
// codes alone: no server text, no path and no token.
import { execFile } from "node:child_process";
import crypto from "node:crypto";
import { withDeadline } from "./lib/deadline.mjs";
import { indexName, usableEntries, validGeneration, validRepo } from "./lib/model.mjs";
import { readJson } from "./lib/store.mjs";
import { commitWithdrawn, generationRecorded } from "./lib/withdraw.mjs";

export const BUILDER_LABEL = "builds.theorem.dev/codegraph-base-builder";
export const REPOSITORY_LABEL = "codegraph-bases.theorem.dev/repository-id";
export const COMMIT_LABEL = "codegraph-bases.theorem.dev/commit";
export const ENGINE_LABEL = "codegraph-bases.theorem.dev/engine";
export const ATTEMPT_LABEL = "codegraph-bases.theorem.dev/attempt";
export const ENGINE_ANNOTATION = "codegraph-bases.theorem.dev/engine-hash";
export const WITHDRAWAL_LABEL = "codegraph-bases.theorem.dev/withdrawal";
export const NAMESPACE = "builds";
export const BUILDER_ACCOUNT = "codegraph-base-builder";
// Active builder Jobs of one repository and engine: the tip's and at most one older tip's.
export const MAX_ACTIVE = 2;
export const READ_REASON = "Read the default branch tip for CodeGraph bases";
const CLUSTER_NAME =
  /^projects\/[a-z][a-z0-9-]*\/locations\/[a-z0-9-]+\/clusters\/[a-z][a-z0-9-]*$/;
const IMAGE = /^[a-z0-9][a-z0-9./_-]*(:[0-9]+)?(\/[a-z0-9._-]+)*@sha256:[0-9a-f]{64}$/;
const ENGINE_HASH = /^[0-9a-f]{64}$/;
const PROFILE = /^[A-Z][A-Z0-9_]*$/;
const BUCKET = /^[a-z0-9][a-z0-9._-]*$/;

const QUEUE = "build-on-demand";
const COMPUTE_CLASS = "build-nosandbox";
const DEADLINE = 14400;
const SCRATCH = "/scratch";
const AMOUNTS = { cpu: "4", memory: "16Gi", "ephemeral-storage": "60Gi" };
const WITHDRAW_DEADLINE = 1800;
const WITHDRAW_AMOUNTS = { cpu: "500m", memory: "1Gi", "ephemeral-storage": "1Gi" };
// The keys of a withdrawal item beside its one target, generation or commit.
const WITHDRAWAL_KEYS = ["repositoryId", "engine", "reason", "requestedBy"];
// The most UTF-8 bytes of an item's reason and of its requester.
const WITHDRAWAL_TEXT_BYTES = 1024;
const COMMIT = /^[0-9a-f]{40}$/;
const REPOSITORY_ID = /^[1-9][0-9]*$/;
// A blank reason or requester: only characters that are JavaScript white space (\s, which holds U+FEFF), or U+0085,
// which Go's strings.TrimSpace also removes. The Go reader of the same items refuses the same texts.
const BLANK = /^[\s\u0085\ufeff]*$/;
const BRANCH = /^(?!-)(?!.*\.\.)(?!.*\/\/)(?!.*\.lock$)[A-Za-z0-9._/-]+(?<![./])$/;

class HttpError extends Error {
  constructor(what, status) {
    super(`${what}: HTTP ${status}`);
    this.status = status;
  }
}

class ExitError extends Error {
  constructor(what, exit) {
    super(`${what} exited ${exit}`);
    this.exit = exit;
  }
}

const shortEngine = (hash) => hash.slice(0, 32);
const jobKey = (engine, commit) =>
  crypto.createHash("sha256").update(`${engine}:${commit}`).digest("hex").slice(0, 16);

// An arg that the container receives as written: Kubernetes replaces $(NAME) in an arg with the container's variable
// NAME and $$ with $, so each $ is written twice.
const literalArg = (arg) => arg.replaceAll("$", () => "$$");

// The name's stem, cgb-<repository ID>-<key>-, names (repository, engine, commit); the attempt follows it.
export function jobStem({ repositoryId, engine, commit }) {
  if (!REPOSITORY_ID.test(String(repositoryId)))
    throw new Error("the repository ID is not a positive integer");
  if (!ENGINE_HASH.test(engine)) throw new Error("the engine hash is not 64 lowercase hex digits");
  if (!COMMIT.test(commit)) throw new Error("the commit is not 40 lowercase hex digits");
  return `cgb-${repositoryId}-${jobKey(engine, commit)}-`;
}

export function jobName({ repositoryId, engine, commit, attempt }) {
  if (!Number.isSafeInteger(attempt) || attempt < 1)
    throw new Error("the attempt is not a positive integer");
  const name = `${jobStem({ repositoryId, engine, commit })}${attempt}`;
  if (name.length > 63) throw new Error("the Job name is longer than 63 characters");
  return name;
}

// A Job of the builder's account in the builds namespace: one container, no credential but the pod's Workload
// Identity, failed on its first non-zero exit.
function builderAccountJob({
  name,
  repositoryId,
  engineHash,
  labels: jobLabels,
  attempt,
  deadline,
  container,
  volumes,
}) {
  const labels = { [BUILDER_LABEL]: "true", [REPOSITORY_LABEL]: repositoryId };
  const field = (variable, fieldPath) => ({
    name: variable,
    valueFrom: { fieldRef: { apiVersion: "v1", fieldPath } },
  });
  return {
    apiVersion: "batch/v1",
    kind: "Job",
    metadata: {
      name,
      namespace: NAMESPACE,
      labels: {
        ...labels,
        ...jobLabels,
        [ENGINE_LABEL]: shortEngine(engineHash),
        [ATTEMPT_LABEL]: String(attempt),
        "kueue.x-k8s.io/queue-name": QUEUE,
      },
      annotations: { [ENGINE_ANNOTATION]: engineHash },
    },
    spec: {
      activeDeadlineSeconds: deadline,
      backoffLimit: 1,
      podReplacementPolicy: "Failed",
      ttlSecondsAfterFinished: 86400,
      podFailurePolicy: {
        rules: [
          { action: "Count", onPodConditions: [{ type: "DisruptionTarget", status: "True" }] },
          {
            action: "FailJob",
            onExitCodes: { containerName: container.name, operator: "NotIn", values: [0] },
          },
        ],
      },
      template: {
        metadata: { labels },
        spec: {
          serviceAccountName: BUILDER_ACCOUNT,
          automountServiceAccountToken: false,
          restartPolicy: "Never",
          activeDeadlineSeconds: deadline,
          terminationGracePeriodSeconds: 30,
          nodeSelector: { "cloud.google.com/compute-class": COMPUTE_CLASS },
          securityContext: {
            runAsNonRoot: true,
            runAsUser: 65532,
            runAsGroup: 65532,
            seccompProfile: { type: "RuntimeDefault" },
          },
          ...(volumes ? { volumes } : {}),
          containers: [
            {
              ...container,
              command: ["/opt/codegraph/bin/codegraph-base"],
              args: container.args.map(literalArg),
              env: [
                { name: "HOME", value: "/tmp" },
                field("POD_JOB_NAME", "metadata.labels['batch.kubernetes.io/job-name']"),
                field("POD_UID", "metadata.uid"),
                field("POD_NAMESPACE", "metadata.namespace"),
                field("POD_SERVICE_ACCOUNT", "spec.serviceAccountName"),
              ],
              securityContext: { allowPrivilegeEscalation: false, capabilities: { drop: ["ALL"] } },
            },
          ],
        },
      },
    },
  };
}

export function builderJob({
  source,
  branch,
  commit,
  engine,
  attempt,
  productionBuckets,
  sourceBroker,
}) {
  const id = String(source.repositoryId);
  if (!BRANCH.test(branch)) throw new Error("the default branch is not a branch name");
  return builderAccountJob({
    name: jobName({ repositoryId: id, engine: engine.hash, commit, attempt }),
    repositoryId: id,
    engineHash: engine.hash,
    labels: { [COMMIT_LABEL]: commit },
    attempt,
    deadline: DEADLINE,
    volumes: [{ name: "scratch", emptyDir: {} }],
    container: {
      name: "builder",
      image: engine.image,
      args: [
        "build",
        "--repo",
        source.repo,
        "--repository-id",
        id,
        "--branch",
        branch,
        "--production-buckets",
        `${productionBuckets.west},${productionBuckets.central}`,
        "--workdir",
        SCRATCH,
        ...(sourceBroker ? ["--source-broker", sourceBroker] : []),
      ],
      resources: { requests: { ...AMOUNTS }, limits: { ...AMOUNTS } },
      volumeMounts: [{ name: "scratch", mountPath: SCRATCH }],
    },
  });
}

// What a withdrawal item withdraws: its generation or its commit.
const withdrawalTarget = (item) => item.generation ?? item.commit;

// cgw-<repository ID>-<16 hex of sha256("<engine>:<generation or commit>")>-: names one withdrawal item.
function withdrawalStem(item) {
  return `cgw-${item.repositoryId}-${jobKey(item.engine, withdrawalTarget(item))}-`;
}

export function withdrawalName({ item, attempt }) {
  if (!Number.isSafeInteger(attempt) || attempt < 1)
    throw new Error("the attempt is not a positive integer");
  const name = `${withdrawalStem(item)}${attempt}`;
  if (name.length > 63) throw new Error("the Job name is longer than 63 characters");
  return name;
}

export function withdrawalJob({ source, item, attempt, productionBuckets, image }) {
  return builderAccountJob({
    name: withdrawalName({ item, attempt }),
    repositoryId: item.repositoryId,
    engineHash: item.engine,
    labels: { [WITHDRAWAL_LABEL]: withdrawalTarget(item) },
    attempt,
    deadline: WITHDRAW_DEADLINE,
    container: {
      name: "withdraw",
      image,
      args: [
        "withdraw",
        "--repo",
        source.repo,
        "--repository-id",
        item.repositoryId,
        "--engine",
        item.engine,
        ...(item.generation ? ["--generation", item.generation] : ["--commit", item.commit]),
        "--reason",
        item.reason,
        "--requested-by",
        item.requestedBy,
        "--production-buckets",
        `${productionBuckets.west},${productionBuckets.central}`,
      ],
      resources: { requests: { ...WITHDRAW_AMOUNTS }, limits: { ...WITHDRAW_AMOUNTS } },
    },
  });
}

// One withdrawal item from its JSON: an object of exactly { repositoryId, engine, generation | commit, reason,
// requestedBy }. repositoryId is a JSON number written as a positive safe integer; engine is 64 lowercase hex, generation
// a generation UUID and commit 40 lowercase hex; reason and requestedBy are UTF-8 text of at most
// WITHDRAWAL_TEXT_BYTES bytes, neither blank nor holding NUL.
export function parseWithdrawal(text) {
  const refuse = () => {
    throw new Error(
      "trigger: --withdrawal takes one JSON object {repositoryId, engine, generation or commit, reason, requestedBy}"
    );
  };
  // The source text of each repositoryId, so that a number JSON.parse rounds is refused, not read as another.
  const idText = new WeakMap();
  let value;
  try {
    value = JSON.parse(text, function (key, parsed, context) {
      if (key === "repositoryId") idText.set(this, context?.source);
      return parsed;
    });
  } catch {
    refuse();
  }
  if (!value || typeof value !== "object" || Array.isArray(value)) refuse();
  const target = Object.hasOwn(value, "generation") ? "generation" : "commit";
  const keys = [...WITHDRAWAL_KEYS, target];
  if (Object.keys(value).length !== keys.length || !keys.every((key) => Object.hasOwn(value, key)))
    refuse();
  const readable = (field) =>
    typeof field === "string" &&
    !BLANK.test(field) &&
    !field.includes("\0") &&
    field.isWellFormed() &&
    Buffer.byteLength(field, "utf8") <= WITHDRAWAL_TEXT_BYTES;
  const id = value.repositoryId;
  const targetForm = target === "generation" ? validGeneration : (commit) => COMMIT.test(commit);
  if (
    typeof id !== "number" ||
    !Number.isSafeInteger(id) ||
    id < 1 ||
    !REPOSITORY_ID.test(idText.get(value) ?? "") ||
    typeof value.engine !== "string" ||
    !ENGINE_HASH.test(value.engine) ||
    typeof value[target] !== "string" ||
    !targetForm(value[target]) ||
    !readable(value.reason) ||
    !readable(value.requestedBy)
  )
    refuse();
  return {
    repositoryId: String(id),
    engine: value.engine,
    [target]: value[target],
    reason: value.reason,
    requestedBy: value.requestedBy,
  };
}

const failure = (error) => ({
  ...(Number.isInteger(error?.status) ? { status: error.status } : {}),
  ...(Number.isInteger(error?.exit) ? { exit: error.exit } : {}),
});
const finished = (job) =>
  (job.status?.conditions ?? []).some(
    (c) => c.status === "True" && (c.type === "Complete" || c.type === "Failed")
  );

// The scheduler's own Jobs of (repository, engine) whose names have prefix ("cgb" or "cgw"): its name form, the
// builder's account and the full engine hash.
async function ownJobs(kube, prefix, repositoryId, engineHash) {
  const ours = new RegExp(`^${prefix}-${repositoryId}-[0-9a-f]{16}-[1-9][0-9]*$`);
  return (
    await kube.list({
      [BUILDER_LABEL]: "true",
      [REPOSITORY_LABEL]: repositoryId,
      [ENGINE_LABEL]: shortEngine(engineHash),
    })
  ).filter(
    (held) =>
      ours.test(held.metadata?.name ?? "") &&
      held.metadata?.annotations?.[ENGINE_ANNOTATION] === engineHash &&
      held.spec?.template?.spec?.serviceAccountName === BUILDER_ACCOUNT
  );
}

// The next attempt after the Jobs whose names start with stem.
const nextAttempt = (jobs, stem) =>
  Math.max(0, ...jobs.map((held) => Number(held.metadata.name.slice(stem.length)))) + 1;

// The longest one storage read of the pass may take: a commit mark, a withdrawal record, an index or a newest usable
// entry. A storage read can wait far longer (lib/gcs.mjs), as long as the CronJob's own deadline; a read past this one
// is aborted (withDeadline of lib/deadline.mjs) and counts as a read error.
export const READ_DEADLINE_MS = 60_000;

// One pass over the withdrawal items and the listed repositories and engines. Each item and each (repository,
// engine) stands alone: an unreadable tip, Job list or create counts one error and creates nothing for it; an
// unreadable bucket counts one error and reads as one that lacks the tip, since the builder publishes to each bucket
// on its own. newestUsable(bucket, source, engine, { signal }) reads a bucket's newest usable entry,
// withdrawn.commit(bucket, source, commit, { signal }) whether it holds a commit's mark,
// withdrawn.generation(bucket, source, engine, generation, { signal }) whether it holds a generation's withdrawal
// record, and withdrawn.index(bucket, source, engine, { signal }) its index of (repository, engine), null when it has
// none. Each read has readDeadlineMs; past it, its signal is aborted and it is a read error: an unreadable newest
// entry reads as lacking the tip, an unreadable commit mark creates no builder Job, and an unreadable read of an item
// leaves the item not done there, since withdraw is idempotent.
export function createTrigger({
  sources,
  engines,
  productionBuckets,
  readTip,
  newestUsable,
  withdrawn,
  kube,
  log,
  sourceBrokers = {},
  withdrawals = [],
  withdrawImage,
  readDeadlineMs = READ_DEADLINE_MS,
}) {
  const buckets = [productionBuckets.west, productionBuckets.central];

  // The commit marks of a tip in both buckets: { blocked, errors }. A mark or an unreadable bucket blocks the tip's
  // builds; errors counts the unreadable buckets.
  async function readTipMarks(source, tip) {
    const at = { repo: source.repo, commit: tip.commit };
    const reads = await Promise.all(
      buckets.map((bucket) =>
        withDeadline(
          (signal) => withdrawn.commit(bucket, source, tip.commit, { signal }),
          readDeadlineMs
        ).then(
          (held) => ({ bucket, held }),
          (error) => ({ bucket, error })
        )
      )
    );
    let errors = 0;
    let marked = false;
    for (const { bucket, held, error } of reads) {
      if (error) {
        log({ event: "withdrawn-unreadable", ...at, bucket, ...failure(error) });
        errors++;
      } else if (held) {
        log({ event: "commit-withdrawn", ...at, bucket });
        marked = true;
      }
    }
    return { blocked: marked || errors > 0, errors };
  }

  // The build guard of a tip for every engine of one pass: the first call reads the marks and counts their errors;
  // later calls reuse what it read.
  function tipGuard(source, tip) {
    let read;
    return async () => {
      const first = read === undefined;
      read ??= readTipMarks(source, tip);
      const { blocked, errors } = await read;
      return { blocked, errors: first ? errors : 0 };
    };
  }

  // Whether item is done in bucket: the bucket holds the item's mark (the generation's withdrawal record, or the
  // commit's mark), and its index of the item's repository and engine exists, holds the item's tombstone (the
  // generation in withdrawn, or the commit in withdrawnCommits) and lists no usable entry of the item. The tombstone is
  // what makes a builder's conditional index write fail; a withdraw whose index write failed leaves the mark without
  // it. A read error throws.
  async function doneIn(bucket, source, item) {
    const [index, marked] = await Promise.all([
      withDeadline(
        (signal) => withdrawn.index(bucket, source, item.engine, { signal }),
        readDeadlineMs
      ),
      withDeadline(
        (signal) =>
          item.generation
            ? withdrawn.generation(bucket, source, item.engine, item.generation, { signal })
            : withdrawn.commit(bucket, source, item.commit, { signal }),
        readDeadlineMs
      ),
    ]);
    if (!marked || index === null) return false;
    const tombstoned = item.generation
      ? (index.withdrawn ?? []).includes(item.generation)
      : (index.withdrawnCommits ?? []).includes(item.commit);
    const listed = item.generation
      ? (entry) => entry.generation === item.generation
      : (entry) => entry.commit === item.commit;
    return tombstoned && !usableEntries(index).some(listed);
  }

  async function forWithdrawal(item) {
    const target = item.generation ? { generation: item.generation } : { commit: item.commit };
    const source = sources.find((listed) => String(listed.repositoryId) === item.repositoryId);
    const short = shortEngine(item.engine);
    if (!source) {
      log({ event: "withdrawal-unlisted", engine: short, ...target });
      return { created: 0, errors: 1 };
    }
    const at = { repo: source.repo, engine: short, ...target };
    const reads = await Promise.all(
      buckets.map((bucket) =>
        doneIn(bucket, source, item).then(
          (done) => ({ bucket, done }),
          (error) => ({ bucket, done: false, error })
        )
      )
    );
    let errors = 0;
    for (const { bucket, error } of reads) {
      if (!error) continue;
      log({ event: "withdrawn-unreadable", ...at, bucket, ...failure(error) });
      errors++;
    }
    if (reads.every((read) => read.done)) {
      log({ event: "withdrawn", ...at });
      return { created: 0, errors };
    }
    let jobs;
    try {
      jobs = await ownJobs(kube, "cgw", item.repositoryId, item.engine);
    } catch (error) {
      log({ event: "jobs-unreadable", ...at, ...failure(error) });
      return { created: 0, errors: errors + 1 };
    }
    const stem = withdrawalStem(item);
    const mine = jobs.filter((held) => held.metadata.name.startsWith(stem));
    const running = mine.find((held) => !finished(held));
    if (running) {
      log({ event: "withdrawing", ...at, job: running.metadata.name });
      return { created: 0, errors };
    }
    const attempt = nextAttempt(mine, stem);
    let job;
    let outcome;
    try {
      job = withdrawalJob({ source, item, attempt, productionBuckets, image: withdrawImage });
      outcome = await kube.create(job);
    } catch (error) {
      log({ event: "create-failed", ...at, job: job?.metadata.name, ...failure(error) });
      return { created: 0, errors: errors + 1 };
    }
    log({ event: `withdrawal-${outcome}`, ...at, job: job.metadata.name, attempt });
    return { created: outcome === "created" ? 1 : 0, errors };
  }

  async function forEngine(source, tip, engine, guard) {
    const repo = source.repo;
    const id = String(source.repositoryId);
    const short = shortEngine(engine.hash);
    const at = { repo, commit: tip.commit, engine: short };
    // A configured commit withdrawal of the tip stops its builds in this pass, before withdraw writes any mark.
    if (withdrawals.some((item) => item.repositoryId === id && item.commit === tip.commit)) {
      log({ event: "withdrawal-configured", ...at });
      return { created: 0, errors: 0 };
    }
    let errors = 0;
    let current = true;
    for (const bucket of [productionBuckets.west, productionBuckets.central]) {
      try {
        const newest = await withDeadline(
          (signal) => newestUsable(bucket, source, engine.hash, { signal }),
          readDeadlineMs
        );
        if (newest?.commit !== tip.commit) current = false;
      } catch (error) {
        log({ event: "bucket-unreadable", ...at, bucket, ...failure(error) });
        errors++;
        current = false;
      }
    }
    if (current) {
      log({ event: "published", ...at });
      return { created: 0, errors };
    }
    const marks = await guard();
    if (marks.blocked) return { created: 0, errors: errors + marks.errors };
    const stem = jobStem({ repositoryId: id, engine: engine.hash, commit: tip.commit });
    let jobs;
    try {
      jobs = await ownJobs(kube, "cgb", id, engine.hash);
    } catch (error) {
      log({ event: "jobs-unreadable", ...at, ...failure(error) });
      return { created: 0, errors: errors + 1 };
    }
    const tips = jobs.filter((held) => held.metadata.name.startsWith(stem));
    const running = tips.find((held) => !finished(held));
    if (running) {
      log({ event: "building", ...at, job: running.metadata.name });
      return { created: 0, errors };
    }
    const active = jobs.filter((held) => !finished(held)).length;
    if (active >= MAX_ACTIVE) {
      log({ event: "at-capacity", ...at, active });
      return { created: 0, errors };
    }
    const attempt = nextAttempt(tips, stem);
    let job;
    let outcome;
    try {
      job = builderJob({
        source,
        branch: tip.branch,
        commit: tip.commit,
        engine,
        attempt,
        productionBuckets,
        sourceBroker: sourceBrokers[repo],
      });
      outcome = await kube.create(job);
    } catch (error) {
      log({ event: "create-failed", ...at, job: job?.metadata.name, ...failure(error) });
      return { created: 0, errors: errors + 1 };
    }
    log({ event: outcome, ...at, job: job.metadata.name, attempt });
    return { created: outcome === "created" ? 1 : 0, errors };
  }

  return {
    async tick() {
      const total = { created: 0, errors: 0 };
      for (const item of withdrawals) {
        const { created, errors } = await forWithdrawal(item);
        total.created += created;
        total.errors += errors;
      }
      for (const source of sources) {
        let tip;
        try {
          tip = await readTip(source);
        } catch (error) {
          log({ event: "tip-unreadable", repo: source.repo, ...failure(error) });
          total.errors++;
          continue;
        }
        const guard = tipGuard(source, tip);
        for (const engine of engines) {
          const { created, errors } = await forEngine(source, tip, engine, guard);
          total.created += created;
          total.errors += errors;
        }
      }
      return total;
    },
  };
}

// <key>=<value> of a repeated flag, keyed by what key names.
function pairs(values, flag, checkKey, checkValue, meaning) {
  const map = {};
  for (const value of values) {
    const at = value.indexOf("=");
    const key = value.slice(0, at);
    const item = value.slice(at + 1);
    if (at < 1 || !checkKey(key) || !checkValue(item) || Object.hasOwn(map, key))
      throw new Error(`trigger: ${flag} takes ${meaning}, once per key`);
    map[key] = item;
  }
  return map;
}

export function parseArgs(args) {
  const values = {};
  const repeated = {
    "--engine": [],
    "--read-profile": [],
    "--source-broker": [],
    "--withdrawal": [],
  };
  const flags = new Set();
  // An error names a flag or an argument's position, never an argument's text, which can hold an item's reason.
  for (let i = 0; i < args.length; i++) {
    const [flag, inline] = args[i].split(/=(.*)/s, 2);
    if (flag === "--once" || flag === "--dry-run") {
      if (inline !== undefined) throw new Error(`trigger: ${flag} takes no value`);
      flags.add(flag);
      continue;
    }
    const valued =
      flag === "--production-buckets" ||
      flag === "--manager-cluster" ||
      flag === "--withdraw-image";
    if (!valued && !Object.hasOwn(repeated, flag))
      throw new Error(`trigger: unknown argument at position ${i + 1}`);
    // The value after "=", else the next argument: no value of these flags starts with "--".
    let value = inline;
    if (value === undefined) {
      if (i + 1 >= args.length || args[i + 1].startsWith("--"))
        throw new Error(`trigger: ${flag} needs a value`);
      value = args[++i];
    }
    if (valued) values[flag] = value;
    else repeated[flag].push(value);
  }
  if (!flags.has("--once")) throw new Error("trigger runs one pass and exits: pass --once");
  const pair = (values["--production-buckets"] ?? "").split(",");
  if (pair.length !== 2 || pair.some((name) => !BUCKET.test(name)) || pair[0] === pair[1]) {
    throw new Error(
      "trigger: --production-buckets takes <us-west1 bucket>,<us-central1 bucket>: two buckets"
    );
  }
  const engines = Object.entries(
    pairs(
      repeated["--engine"],
      "--engine",
      (hash) => ENGINE_HASH.test(hash),
      (image) => IMAGE.test(image),
      "<64-hex engine hash>=<image pinned by its sha256 digest>"
    )
  ).map(([hash, image]) => ({ hash, image }));
  if (engines.length === 0) throw new Error("trigger: name at least one --engine");
  const managerCluster = values["--manager-cluster"] ?? "";
  if (!CLUSTER_NAME.test(managerCluster)) {
    throw new Error(
      "trigger: --manager-cluster takes projects/<project>/locations/<location>/clusters/<cluster>"
    );
  }
  const readProfiles = pairs(
    repeated["--read-profile"],
    "--read-profile",
    validRepo,
    (profile) => PROFILE.test(profile),
    "<host/owner/name>=<agent-secrets profile>"
  );
  const sourceBrokers = pairs(
    repeated["--source-broker"],
    "--source-broker",
    validRepo,
    (url) => /^https?:\/\/[A-Za-z0-9.:-]+(\/[A-Za-z0-9._~/-]*)?$/.test(url),
    "<host/owner/name>=<broker URL>"
  );
  const withdrawImage = values["--withdraw-image"] ?? null;
  if (withdrawImage !== null && !IMAGE.test(withdrawImage))
    throw new Error("trigger: --withdraw-image takes an image pinned by its sha256 digest");
  const withdrawals = repeated["--withdrawal"].map(parseWithdrawal);
  if (withdrawals.length && withdrawImage === null)
    throw new Error("trigger: a --withdrawal needs the --withdraw-image its Job runs");
  const targets = new Set(withdrawals.map((item) => withdrawalStem(item)));
  if (targets.size !== withdrawals.length)
    throw new Error("trigger: each --withdrawal names its repository, engine and target once");
  return {
    productionBuckets: { west: pair[0], central: pair[1] },
    engines,
    managerCluster,
    readProfiles,
    sourceBrokers,
    withdrawals,
    withdrawImage,
    dryRun: flags.has("--dry-run"),
  };
}

// The default branch and its tip from `git ls-remote --symref` of HEAD: { branch, commit }.
export function parseHead(stdout) {
  let branch;
  let commit;
  for (const line of stdout.split("\n")) {
    const [value, ref] = line.split("\t");
    if (ref !== "HEAD") continue;
    if (value.startsWith("ref: refs/heads/")) branch = value.slice("ref: refs/heads/".length);
    else if (COMMIT.test(value)) commit = value;
  }
  if (!branch || !BRANCH.test(branch)) throw new Error("git ls-remote named no default branch");
  if (!commit) throw new Error("git ls-remote named no tip");
  return { branch, commit };
}

// One `git ls-remote --symref https://<repo>.git HEAD`. With a profile it runs inside agent-secrets, whose
// credential reaches git through git's environment, scoped to the one repository.
export function readHead({ repo, profile, env = process.env }) {
  const git = ["git", "ls-remote", "--symref", `https://${repo}.git`, "HEAD"];
  const [command, ...args] = profile
    ? [
        "agent-secrets",
        profile,
        "--target",
        repo.split("/").slice(1).join("/"),
        "--reason",
        READ_REASON,
        "--wait",
        "0s",
        "--",
        ...git,
      ]
    : git;
  return new Promise((resolve, reject) => {
    execFile(
      command,
      args,
      {
        env: { ...env, GIT_TERMINAL_PROMPT: "0" },
        timeout: 120_000,
        maxBuffer: 1 << 20,
      },
      (error, stdout) => {
        if (error) {
          reject(new ExitError(command, Number.isInteger(error.code) ? error.code : -1));
          return;
        }
        try {
          resolve(parseHead(stdout));
        } catch (parseError) {
          reject(parseError);
        }
      }
    );
  });
}

// The newest entry of (repository, engine) in bucket whose manifest and database are live at the generations it
// names, or null. A bucket's read error throws; an abort of signal ends each storage read it makes.
export function createIndexReader({ backend, readJson }) {
  return async (bucket, source, engine, { signal } = {}) => {
    const index = await readJson(
      backend,
      bucket,
      indexName(source.repo, source.repositoryId, engine),
      { signal }
    );
    if (!index) return null;
    for (const entry of usableEntries(index.value).reverse()) {
      let live = true;
      for (const object of [entry.manifest, entry.database]) {
        const found = object?.object ? await backend.stat(bucket, object.object, { signal }) : null;
        if (!found || String(found.generation) !== String(object.objectGeneration)) live = false;
      }
      if (live) return entry;
    }
    return null;
  };
}

// Whether a stored index has the shape the trigger reads: an object whose entries are objects that name a generation
// (a generation UUID) and a commit (40 lowercase hex), with a Boolean withdrawn field when they have one, whose
// withdrawn list, when it has one, lists generation UUIDs, and whose withdrawnCommits list, when it has one, lists
// commits (40 lowercase hex).
function isIndex(value) {
  const generation = (field) => typeof field === "string" && validGeneration(field);
  const commit = (field) => typeof field === "string" && COMMIT.test(field);
  return (
    value !== null &&
    typeof value === "object" &&
    !Array.isArray(value) &&
    Array.isArray(value.entries) &&
    value.entries.every(
      (entry) =>
        entry !== null &&
        typeof entry === "object" &&
        generation(entry.generation) &&
        commit(entry.commit) &&
        (entry.withdrawn === undefined || typeof entry.withdrawn === "boolean")
    ) &&
    (value.withdrawn === undefined ||
      (Array.isArray(value.withdrawn) && value.withdrawn.every(generation))) &&
    (value.withdrawnCommits === undefined ||
      (Array.isArray(value.withdrawnCommits) && value.withdrawnCommits.every(commit)))
  );
}

// backend with signal given to each stat and read, so an abort of it ends each storage read a lib function makes.
const signalled = (backend, signal) => ({
  ...backend,
  stat: (bucket, name, options = {}) => backend.stat(bucket, name, { ...options, signal }),
  read: (bucket, name, options = {}) => backend.read(bucket, name, { ...options, signal }),
});

// The withdrawal state of the buckets, as createTrigger reads it: whether a bucket holds a commit's mark or a
// generation's withdrawal record, and a bucket's index of (repository, engine): null without one, and a read error for
// a stored index that is not an index. An abort of a read's signal ends its storage request.
export function createWithdrawnReader({ backend }) {
  return {
    commit: (bucket, source, commit, { signal } = {}) =>
      commitWithdrawn(signalled(backend, signal), bucket, source.repo, source.repositoryId, commit),
    generation: (bucket, source, engine, generation, { signal } = {}) =>
      generationRecorded(
        signalled(backend, signal),
        bucket,
        source.repo,
        source.repositoryId,
        engine,
        generation
      ),
    index: async (bucket, source, engine, { signal } = {}) => {
      const got = await readJson(
        backend,
        bucket,
        indexName(source.repo, source.repositoryId, engine),
        { signal }
      );
      if (!got) return null;
      if (!isIndex(got.value)) throw new Error("the stored index is not an index");
      return got.value;
    },
  };
}

async function fetchJson(fetcher, what, url, init, ok) {
  const response = await fetcher(url, init);
  if (!ok.includes(response.status)) {
    await response.body?.cancel();
    throw new HttpError(what, response.status);
  }
  return { status: response.status, body: await response.json() };
}

const bearer = async (token) => ({ authorization: `Bearer ${await token()}` });

export async function managerEndpoint({
  cluster,
  token,
  api = "https://container.googleapis.com",
  fetch: fetcher = globalThis.fetch,
}) {
  const { body } = await fetchJson(
    fetcher,
    "GKE cluster read",
    `${api}/v1/${cluster}`,
    { headers: await bearer(token) },
    [200]
  );
  const endpoint = body.controlPlaneEndpointsConfig?.dnsEndpointConfig?.endpoint;
  if (typeof endpoint !== "string" || !/^[A-Za-z0-9.-]+$/.test(endpoint))
    throw new Error("the manager has no DNS endpoint");
  return `https://${endpoint}`;
}

// The manager's Jobs API in the builds namespace. create answers "created" (201) or "exists" (409).
export function createKube({
  endpoint,
  token,
  dryRun = false,
  namespace = NAMESPACE,
  fetch: fetcher = globalThis.fetch,
}) {
  const base = `${endpoint}/apis/batch/v1/namespaces/${namespace}/jobs`;
  return {
    async list(labels) {
      const selector = Object.entries(labels)
        .map(([key, value]) => `${key}=${value}`)
        .join(",");
      const items = [];
      let next = "";
      do {
        const query = new URLSearchParams({
          labelSelector: selector,
          limit: "500",
          ...(next ? { continue: next } : {}),
        });
        const { body } = await fetchJson(
          fetcher,
          "Kubernetes Job list",
          `${base}?${query}`,
          { headers: await bearer(token) },
          [200]
        );
        items.push(...(body.items ?? []));
        next = body.metadata?.continue ?? "";
      } while (next);
      return items;
    },
    async create(job) {
      const { status } = await fetchJson(
        fetcher,
        "Kubernetes Job create",
        `${base}${dryRun ? "?dryRun=All" : ""}`,
        {
          method: "POST",
          headers: { ...(await bearer(token)), "content-type": "application/json" },
          body: JSON.stringify(job),
        },
        [201, 409]
      );
      return status === 201 ? "created" : "exists";
    },
  };
}

// One pass with parsed options: { created, errors, repositories }. kube and token replace the manager's client
// and the metadata token (tests).
export async function runPass(options, env, { log, kube, token } = {}) {
  const [
    { loadConfig },
    { openBackend, readJson },
    { defaultTokenSource },
    { readSources },
    { storeRoot },
  ] = await Promise.all([
    import("./lib/config.mjs"),
    import("./lib/store.mjs"),
    import("./lib/gcs.mjs"),
    import("./lib/prepare.mjs"),
    import("./lib/podstore.mjs"),
  ]);
  const backend = openBackend(env.CODEGRAPH_BASES_BACKEND || "gcs", env);
  const { west, central } = options.productionBuckets;
  // The list prepare reads: the newer of the baked copy and the buckets' v1/sources.json.
  const { sources } = await readSources({
    backend,
    order: [{ bucket: west }, { bucket: central }],
    config: loadConfig(env),
    root: storeRoot(env),
  });
  const bearerToken = token ?? defaultTokenSource(env);
  let client = kube;
  if (!client) {
    try {
      const endpoint =
        env.CODEGRAPH_BASES_MANAGER_URL ||
        (await managerEndpoint({
          cluster: options.managerCluster,
          token: bearerToken,
          api: env.CODEGRAPH_BASES_CONTAINER_API,
        }));
      client = createKube({ endpoint, token: bearerToken, dryRun: options.dryRun });
    } catch (error) {
      log({ event: "manager-unreadable", ...failure(error) });
      return { created: 0, errors: 1, repositories: sources.length };
    }
  }
  const trigger = createTrigger({
    sources,
    engines: options.engines,
    productionBuckets: options.productionBuckets,
    readTip: (source) =>
      readHead({ repo: source.repo, profile: options.readProfiles[source.repo], env }),
    newestUsable: createIndexReader({ backend, readJson }),
    withdrawn: createWithdrawnReader({ backend }),
    kube: client,
    log,
    sourceBrokers: options.sourceBrokers,
    withdrawals: options.withdrawals,
    withdrawImage: options.withdrawImage,
  });
  const { created, errors } = await trigger.tick();
  return { created, errors, repositories: sources.length };
}

export async function main(args, env = process.env) {
  let options;
  try {
    options = parseArgs(args);
  } catch (error) {
    process.stderr.write(`${error.message}\n`);
    return 2;
  }
  const log = (record) =>
    process.stdout.write(`${JSON.stringify({ time: new Date().toISOString(), ...record })}\n`);
  const { created, errors, repositories } = await runPass(options, env, { log });
  log({ event: "pass", repositories, created, errors });
  return errors ? 1 : 0;
}
