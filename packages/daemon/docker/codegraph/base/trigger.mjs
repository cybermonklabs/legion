// `codegraph-base trigger --once --production-buckets <us-west1>,<us-central1> --engine <hash>=<image@sha256:...>...
// --manager-cluster projects/<p>/locations/<l>/clusters/<c> [--read-profile <repo>=<PROFILE>]...
// [--source-broker <repo>=<URL>]... [--dry-run]`: one pass of the scheduler that keeps each listed repository's
// newest base at its default-branch tip, for each engine (INFRA-6812). For each repository it reads the default
// branch and its tip with one `git ls-remote --symref <url> HEAD`; for each engine it reads the newest usable entry
// (both objects live at the generations it names) of index.json in both production buckets. When either bucket
// lacks the tip there, it creates the builder Job of (repository, engine, commit) unless one is active; the next
// attempt of that commit when none is. Job names are a function of repository, engine, commit and attempt, and the
// pass keeps no state, so a restart or a rerun over the same state creates nothing (R17).
//
// Logs are JSON lines that carry the repository, commit, engine, Job name, bucket, counts, HTTP statuses and exit
// codes alone: no server text, no path and no token.
import { execFile } from "node:child_process";
import crypto from "node:crypto";
import { withDeadline } from "./lib/deadline.mjs";
import { indexName, usableEntries, validRepo } from "./lib/model.mjs";

export const BUILDER_LABEL = "builds.theorem.dev/codegraph-base-builder";
export const REPOSITORY_LABEL = "codegraph-bases.theorem.dev/repository-id";
export const COMMIT_LABEL = "codegraph-bases.theorem.dev/commit";
export const ENGINE_LABEL = "codegraph-bases.theorem.dev/engine";
export const ATTEMPT_LABEL = "codegraph-bases.theorem.dev/attempt";
export const ENGINE_ANNOTATION = "codegraph-bases.theorem.dev/engine-hash";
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
const COMMIT = /^[0-9a-f]{40}$/;
const REPOSITORY_ID = /^[1-9][0-9]*$/;
const BRANCH = /^(?!-)(?!.*\.\.)(?!.*\/\/)(?!.*\.lock$)[A-Za-z0-9._/-]+(?<![./])$/;
// A flag name: what an unknown-argument refusal echoes of its argument, which can be any text (a path).
const FLAG = /^--[a-z][a-z0-9-]*$/;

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
  const labels = { [BUILDER_LABEL]: "true", [REPOSITORY_LABEL]: id };
  const field = (name, fieldPath) => ({
    name,
    valueFrom: { fieldRef: { apiVersion: "v1", fieldPath } },
  });
  return {
    apiVersion: "batch/v1",
    kind: "Job",
    metadata: {
      name: jobName({ repositoryId: id, engine: engine.hash, commit, attempt }),
      namespace: NAMESPACE,
      labels: {
        ...labels,
        [COMMIT_LABEL]: commit,
        [ENGINE_LABEL]: shortEngine(engine.hash),
        [ATTEMPT_LABEL]: String(attempt),
        "kueue.x-k8s.io/queue-name": QUEUE,
      },
      annotations: { [ENGINE_ANNOTATION]: engine.hash },
    },
    spec: {
      activeDeadlineSeconds: DEADLINE,
      backoffLimit: 1,
      podReplacementPolicy: "Failed",
      ttlSecondsAfterFinished: 86400,
      podFailurePolicy: {
        rules: [
          { action: "Count", onPodConditions: [{ type: "DisruptionTarget", status: "True" }] },
          {
            action: "FailJob",
            onExitCodes: { containerName: "builder", operator: "NotIn", values: [0] },
          },
        ],
      },
      template: {
        metadata: { labels },
        spec: {
          serviceAccountName: BUILDER_ACCOUNT,
          automountServiceAccountToken: false,
          restartPolicy: "Never",
          activeDeadlineSeconds: DEADLINE,
          terminationGracePeriodSeconds: 30,
          nodeSelector: { "cloud.google.com/compute-class": COMPUTE_CLASS },
          securityContext: {
            runAsNonRoot: true,
            runAsUser: 65532,
            runAsGroup: 65532,
            seccompProfile: { type: "RuntimeDefault" },
          },
          volumes: [{ name: "scratch", emptyDir: {} }],
          containers: [
            {
              name: "builder",
              image: engine.image,
              command: ["/opt/codegraph/bin/codegraph-base"],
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
              env: [
                { name: "HOME", value: "/tmp" },
                field("POD_JOB_NAME", "metadata.labels['batch.kubernetes.io/job-name']"),
                field("POD_UID", "metadata.uid"),
                field("POD_NAMESPACE", "metadata.namespace"),
                field("POD_SERVICE_ACCOUNT", "spec.serviceAccountName"),
              ],
              resources: { requests: { ...AMOUNTS }, limits: { ...AMOUNTS } },
              volumeMounts: [{ name: "scratch", mountPath: SCRATCH }],
              securityContext: { allowPrivilegeEscalation: false, capabilities: { drop: ["ALL"] } },
            },
          ],
        },
      },
    },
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

// The longest one index read of the build path may take. A storage read can wait far longer (lib/gcs.mjs), as long as
// the CronJob's own deadline; a read past this one is aborted and counts as a read error.
export const READ_DEADLINE_MS = 60_000;

// One pass over the listed repositories and engines. Each (repository, engine) stands alone: an unreadable tip, Job
// list or create counts one error and creates nothing for it; an unreadable bucket counts one error and reads as one
// that lacks the tip, since the builder publishes to each bucket on its own. newestUsable(bucket, source, engine,
// { signal }) reads a bucket's newest usable entry within readDeadlineMs; past it, the signal is aborted and the
// bucket is unreadable.
export function createTrigger({
  sources,
  engines,
  productionBuckets,
  readTip,
  newestUsable,
  kube,
  log,
  sourceBrokers = {},
  readDeadlineMs = READ_DEADLINE_MS,
}) {
  async function forEngine(source, tip, engine) {
    const repo = source.repo;
    const id = String(source.repositoryId);
    const short = shortEngine(engine.hash);
    const at = { repo, commit: tip.commit, engine: short };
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
    const stem = jobStem({ repositoryId: id, engine: engine.hash, commit: tip.commit });
    const ours = new RegExp(`^cgb-${id}-[0-9a-f]{16}-[1-9][0-9]*$`);
    let jobs;
    try {
      jobs = (
        await kube.list({ [BUILDER_LABEL]: "true", [REPOSITORY_LABEL]: id, [ENGINE_LABEL]: short })
      ).filter(
        (held) =>
          ours.test(held.metadata?.name ?? "") &&
          held.metadata?.annotations?.[ENGINE_ANNOTATION] === engine.hash &&
          held.spec?.template?.spec?.serviceAccountName === BUILDER_ACCOUNT
      );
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
    const attempt =
      Math.max(0, ...tips.map((held) => Number(held.metadata.name.slice(stem.length)))) + 1;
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
      for (const source of sources) {
        let tip;
        try {
          tip = await readTip(source);
        } catch (error) {
          log({ event: "tip-unreadable", repo: source.repo, ...failure(error) });
          total.errors++;
          continue;
        }
        for (const engine of engines) {
          const { created, errors } = await forEngine(source, tip, engine);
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
  const repeated = { "--engine": [], "--read-profile": [], "--source-broker": [] };
  const flags = new Set();
  for (let i = 0; i < args.length; i++) {
    const [flag, inline] = args[i].split(/=(.*)/s, 2);
    if (flag === "--once" || flag === "--dry-run") {
      if (inline !== undefined) throw new Error(`trigger: ${flag} takes no value`);
      flags.add(flag);
    } else if (flag === "--production-buckets" || flag === "--manager-cluster") {
      values[flag] = inline ?? args[++i];
    } else if (Object.hasOwn(repeated, flag)) {
      repeated[flag].push(inline ?? args[++i] ?? "");
    } else {
      throw new Error(`trigger: unknown argument ${FLAG.test(flag) ? flag : "(not a flag name)"}`);
    }
  }
  if (!flags.has("--once")) throw new Error("trigger runs one pass and exits: pass --once");
  const pair = (values["--production-buckets"] ?? "").split(",");
  if (pair.length !== 2 || pair.some((name) => !BUCKET.test(name))) {
    throw new Error("trigger: --production-buckets takes <us-west1 bucket>,<us-central1 bucket>");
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
  return {
    productionBuckets: { west: pair[0], central: pair[1] },
    engines,
    managerCluster,
    readProfiles,
    sourceBrokers,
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
    kube: client,
    log,
    sourceBrokers: options.sourceBrokers,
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
