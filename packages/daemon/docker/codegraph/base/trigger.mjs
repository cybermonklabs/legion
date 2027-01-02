// `codegraph-base trigger --once --production-buckets <us-west1>,<us-central1> --image <digest> --manager-cluster
// projects/<p>/locations/<l>/clusters/<c> --app-key-secret projects/<p>/secrets/<s> [--dry-run]`: one pass of the
// scheduler that keeps each listed repository's newest base at its default-branch tip (INFRA-6812). For each
// repository it reads the tip, reads the newest entry of index.json in both production buckets, and when either
// names another commit it creates the builder Job `cgb-<repository ID>-<commit>` on the MultiKueue manager, unless
// that Job exists or 2 builder Jobs of the repository are active. The name is a function of the commit, so a rerun
// over the same state creates nothing (R17). A CronJob runs it with the scheduler's account; that deployment names
// the manager's cluster and the Secret Manager secret of the GitHub App's key.
//
// Logs are JSON lines that carry the repository, commit, Job name, bucket, counts and HTTP statuses alone: no
// server text, no path and no token.
import { execFile } from "node:child_process";
import crypto from "node:crypto";

export const BUILDER_LABEL = "builds.theorem.dev/codegraph-base-builder";
export const REPOSITORY_LABEL = "codegraph-bases.theorem.dev/repository-id";
export const NAMESPACE = "builds";
export const BUILDER_ACCOUNT = "codegraph-base-builder";
export const MAX_ACTIVE = 2;
const CLUSTER_NAME =
  /^projects\/[a-z][a-z0-9-]*\/locations\/[a-z0-9-]+\/clusters\/[a-z][a-z0-9-]*$/;
const SECRET_NAME = /^projects\/[a-z0-9][a-z0-9-]*\/secrets\/[A-Za-z0-9_-]+$/;

const QUEUE = "build-on-demand";
const COMPUTE_CLASS = "build-nosandbox";
const DEADLINE = 14400;
const SCRATCH = "/scratch";
const AMOUNTS = { cpu: "4", memory: "16Gi", "ephemeral-storage": "60Gi" };
const COMMIT = /^[0-9a-f]{40}$/;
const REPOSITORY_ID = /^[1-9][0-9]*$/;

class HttpError extends Error {
  constructor(what, status) {
    super(`${what}: HTTP ${status}`);
    this.status = status;
  }
}

export function jobName(repositoryId, commit) {
  if (!REPOSITORY_ID.test(String(repositoryId)))
    throw new Error("the repository ID is not a positive integer");
  if (!COMMIT.test(commit)) throw new Error("the commit is not 40 lowercase hex digits");
  return `cgb-${repositoryId}-${commit}`;
}

export function builderJob({ source, commit, image, productionBuckets }) {
  const id = String(source.repositoryId);
  const labels = { [BUILDER_LABEL]: "true", [REPOSITORY_LABEL]: id };
  const field = (name, fieldPath) => ({
    name,
    valueFrom: { fieldRef: { apiVersion: "v1", fieldPath } },
  });
  return {
    apiVersion: "batch/v1",
    kind: "Job",
    metadata: {
      name: jobName(id, commit),
      namespace: NAMESPACE,
      labels: { ...labels, "kueue.x-k8s.io/queue-name": QUEUE },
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
              image,
              command: ["/opt/codegraph/bin/codegraph-base"],
              args: [
                "build",
                "--repo",
                source.repo,
                "--repository-id",
                id,
                "--branch",
                source.defaultBranch,
                "--production-buckets",
                `${productionBuckets.west},${productionBuckets.central}`,
                "--workdir",
                SCRATCH,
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

const statusOf = (error) => (Number.isInteger(error?.status) ? { status: error.status } : {});
const finished = (job) =>
  (job.status?.conditions ?? []).some(
    (c) => c.status === "True" && (c.type === "Complete" || c.type === "Failed")
  );

// One pass over the listed repositories. Each repository stands alone: an unreadable tip, bucket, Job list or
// identity creates nothing for that repository and counts one error, and so does a listed ID that GitHub names
// another repository.
export function createTrigger({
  sources,
  image,
  productionBuckets,
  readTip,
  readNewest,
  resolveRepository,
  kube,
  log,
}) {
  async function pass(source) {
    const repo = source.repo;
    let tip;
    try {
      tip = await readTip(source);
    } catch (error) {
      log({ event: "tip-unreadable", repo, ...statusOf(error) });
      return { created: 0, errors: 1 };
    }
    let current = true;
    for (const bucket of [productionBuckets.west, productionBuckets.central]) {
      try {
        if ((await readNewest(bucket, source)) !== tip) current = false;
      } catch (error) {
        log({ event: "bucket-unreadable", repo, bucket, ...statusOf(error) });
        return { created: 0, errors: 1 };
      }
    }
    if (current) {
      log({ event: "published", repo, commit: tip });
      return { created: 0, errors: 0 };
    }
    const job = jobName(source.repositoryId, tip);
    const ours = new RegExp(`^cgb-${source.repositoryId}-[0-9a-f]{40}$`);
    let jobs;
    try {
      jobs = (
        await kube.list({
          [BUILDER_LABEL]: "true",
          [REPOSITORY_LABEL]: String(source.repositoryId),
        })
      ).filter(
        (held) =>
          ours.test(held.metadata?.name ?? "") &&
          held.spec?.template?.spec?.serviceAccountName === BUILDER_ACCOUNT
      );
    } catch (error) {
      log({ event: "jobs-unreadable", repo, ...statusOf(error) });
      return { created: 0, errors: 1 };
    }
    if (jobs.some((held) => held.metadata.name === job)) {
      log({ event: "exists", repo, commit: tip, job });
      return { created: 0, errors: 0 };
    }
    const active = jobs.filter((held) => !finished(held)).length;
    if (active >= MAX_ACTIVE) {
      log({ event: "at-capacity", repo, commit: tip, active });
      return { created: 0, errors: 0 };
    }
    let resolved;
    try {
      resolved = await resolveRepository(source);
    } catch (error) {
      log({
        event: "identity-unreadable",
        repositoryId: source.repositoryId,
        repo,
        ...statusOf(error),
      });
      return { created: 0, errors: 1 };
    }
    if (resolved !== repo) {
      log({ event: "identity-mismatch", repositoryId: source.repositoryId, repo, resolved });
      return { created: 0, errors: 1 };
    }
    let outcome;
    try {
      outcome = await kube.create(
        builderJob({ source: { ...source, repo: resolved }, commit: tip, image, productionBuckets })
      );
    } catch (error) {
      log({ event: "create-failed", repo, commit: tip, job, ...statusOf(error) });
      return { created: 0, errors: 1 };
    }
    log({ event: outcome, repo, commit: tip, job });
    return { created: outcome === "created" ? 1 : 0, errors: 0 };
  }

  return {
    async tick() {
      const total = { created: 0, errors: 0 };
      for (const source of sources) {
        const { created, errors } = await pass(source);
        total.created += created;
        total.errors += errors;
      }
      return total;
    },
  };
}

export function parseArgs(args) {
  const values = {};
  const flags = new Set();
  for (let i = 0; i < args.length; i++) {
    const [flag, inline] = args[i].split(/=(.*)/s, 2);
    if (flag === "--once" || flag === "--dry-run") {
      flags.add(flag);
    } else if (
      flag === "--production-buckets" ||
      flag === "--image" ||
      flag === "--manager-cluster" ||
      flag === "--app-key-secret"
    ) {
      values[flag] = inline ?? args[++i];
    } else {
      throw new Error(`trigger: unknown argument ${flag}`);
    }
  }
  if (!flags.has("--once")) throw new Error("trigger runs one pass and exits: pass --once");
  const pair = (values["--production-buckets"] ?? "").split(",");
  if (pair.length !== 2 || pair.some((name) => !/^[a-z0-9][a-z0-9._-]*$/.test(name))) {
    throw new Error("trigger: --production-buckets takes <us-west1 bucket>,<us-central1 bucket>");
  }
  const image = values["--image"] ?? "";
  if (!/^[a-z0-9][a-z0-9./_-]*(:[0-9]+)?(\/[a-z0-9._-]+)*@sha256:[0-9a-f]{64}$/.test(image)) {
    throw new Error("trigger: --image takes an image pinned by its sha256 digest");
  }
  const managerCluster = values["--manager-cluster"] ?? "";
  if (!CLUSTER_NAME.test(managerCluster)) {
    throw new Error(
      "trigger: --manager-cluster takes projects/<project>/locations/<location>/clusters/<cluster>"
    );
  }
  const appKeySecret = values["--app-key-secret"] ?? "";
  if (!SECRET_NAME.test(appKeySecret)) {
    throw new Error("trigger: --app-key-secret takes projects/<project>/secrets/<secret>");
  }
  return {
    productionBuckets: { west: pair[0], central: pair[1] },
    image,
    managerCluster,
    appKeySecret,
    dryRun: flags.has("--dry-run"),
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

// `git ls-remote <url> <ref>`; a token goes to git through its environment (an extra HTTP header), never argv.
export function lsRemote({ url, ref, token, env = process.env }) {
  const gitEnv = { ...env, GIT_TERMINAL_PROMPT: "0", GIT_ASKPASS: "", SSH_ASKPASS: "" };
  if (token) {
    gitEnv.GIT_CONFIG_COUNT = "1";
    gitEnv.GIT_CONFIG_KEY_0 = "http.https://github.com/.extraheader";
    gitEnv.GIT_CONFIG_VALUE_0 = `Authorization: Basic ${Buffer.from(`x-access-token:${token}`).toString("base64")}`;
  }
  return new Promise((resolve, reject) => {
    execFile(
      "git",
      ["ls-remote", url, ref],
      { env: gitEnv, timeout: 60_000, maxBuffer: 1 << 20 },
      (error, stdout) => {
        if (error) {
          reject(new Error(`git ls-remote exited ${error.code ?? error.signal}`));
          return;
        }
        const line = stdout.split("\n").find((row) => row.split("\t")[1] === ref);
        const commit = line?.split("\t")[0];
        if (!commit || !COMMIT.test(commit)) reject(new Error(`git ls-remote found no ${ref}`));
        else resolve(commit);
      }
    );
  });
}

// Reads a repository's tip anonymously; when that fails, with an installation token of the App.
export function createTipReader({ lsRemote: read = lsRemote, tokens }) {
  return async (source) => {
    const url = `https://${source.repo}.git`;
    const ref = `refs/heads/${source.defaultBranch}`;
    try {
      return await read({ url, ref, token: undefined });
    } catch {
      return await read({ url, ref, token: await tokens.token(source.repo) });
    }
  };
}

export function appJwt({ appId, key, now }) {
  const part = (value) => Buffer.from(JSON.stringify(value)).toString("base64url");
  const unsigned = `${part({ alg: "RS256", typ: "JWT" })}.${part({ iat: now - 60, exp: now + 540, iss: String(appId) })}`;
  return `${unsigned}.${crypto.sign("RSA-SHA256", Buffer.from(unsigned), key).toString("base64url")}`;
}

// Installation tokens of a GitHub App, one per repository, scoped to that repository's contents, read only. A
// token is used until 5 minutes before it expires.
export function createGitHubTokens({
  appId,
  key,
  api = "https://api.github.com",
  fetch: fetcher = globalThis.fetch,
  now = Date.now,
}) {
  const held = new Map();
  return {
    async token(repo) {
      const kept = held.get(repo);
      if (kept && kept.expires - now() > 5 * 60_000) return kept.token;
      if (!appId) throw new Error("no GitHub App ID for an installation token");
      const [, owner, name] = repo.split("/");
      const headers = {
        accept: "application/vnd.github+json",
        authorization: `Bearer ${appJwt({ appId, key: await key(), now: Math.floor(now() / 1000) })}`,
        "user-agent": "codegraph-base-trigger",
        "x-github-api-version": "2022-11-28",
      };
      const installation = await fetchJson(
        fetcher,
        "GitHub installation lookup",
        `${api}/repos/${owner}/${name}/installation`,
        { headers },
        [200]
      );
      const minted = await fetchJson(
        fetcher,
        "GitHub installation token",
        `${api}/app/installations/${installation.body.id}/access_tokens`,
        {
          method: "POST",
          headers: { ...headers, "content-type": "application/json" },
          body: JSON.stringify({ repositories: [name], permissions: { contents: "read" } }),
        },
        [201]
      );
      held.set(repo, { token: minted.body.token, expires: Date.parse(minted.body.expires_at) });
      return minted.body.token;
    },
  };
}

// The repository a listed ID names on GitHub, as github.com/<full name>, read with that repository's installation
// token. The builder fetches by this name, so the trigger creates a Job only when it equals the listed name.
export function createRepositoryResolver({
  tokens,
  api = "https://api.github.com",
  fetch: fetcher = globalThis.fetch,
}) {
  return async (source) => {
    const { body } = await fetchJson(
      fetcher,
      "GitHub repository read",
      `${api}/repositories/${source.repositoryId}`,
      {
        headers: {
          accept: "application/vnd.github+json",
          authorization: `token ${await tokens.token(source.repo)}`,
          "user-agent": "codegraph-base-trigger",
          "x-github-api-version": "2022-11-28",
        },
      },
      [200]
    );
    if (body?.id !== source.repositoryId || typeof body.full_name !== "string")
      throw new Error("GitHub answered for another repository");
    return `github.com/${body.full_name}`;
  };
}

export async function readSecret({
  name,
  token,
  endpoint = "https://secretmanager.googleapis.com",
  fetch: fetcher = globalThis.fetch,
}) {
  const url = `${endpoint}/v1/${name}/versions/latest:access`;
  const { body } = await fetchJson(
    fetcher,
    "Secret Manager read",
    url,
    { headers: await bearer(token) },
    [200]
  );
  return Buffer.from(body.payload.data, "base64").toString("utf8");
}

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
  const [
    { loadConfig },
    { engineRoot, readEngine },
    { openBackend, readJson },
    { indexName, newestEntry },
    { defaultTokenSource },
    { readSources },
    { storeRoot },
  ] = await Promise.all([
    import("./lib/config.mjs"),
    import("./lib/engine.mjs"),
    import("./lib/store.mjs"),
    import("./lib/model.mjs"),
    import("./lib/gcs.mjs"),
    import("./lib/prepare.mjs"),
    import("./lib/podstore.mjs"),
  ]);
  const { hash } = readEngine(engineRoot(env), env);
  const backend = openBackend(env.CODEGRAPH_BASES_BACKEND || "gcs", env);
  const { west, central } = options.productionBuckets;
  // The list prepare reads: the newer of the baked copy and the buckets' v1/sources.json.
  const { sources } = await readSources({
    backend,
    order: [{ bucket: west }, { bucket: central }],
    config: loadConfig(env),
    root: storeRoot(env),
  });
  const token = defaultTokenSource(env);
  const readNewest = async (bucket, source) => {
    const index = await readJson(
      backend,
      bucket,
      indexName(source.repo, source.repositoryId, hash)
    );
    return index ? (newestEntry(index.value)?.commit ?? null) : null;
  };
  let kube;
  try {
    const endpoint =
      env.CODEGRAPH_BASES_MANAGER_URL ||
      (await managerEndpoint({
        cluster: options.managerCluster,
        token,
        api: env.CODEGRAPH_BASES_CONTAINER_API,
      }));
    kube = createKube({ endpoint, token, dryRun: options.dryRun });
  } catch (error) {
    log({ event: "manager-unreadable", ...statusOf(error) });
    return 1;
  }
  const tokens = createGitHubTokens({
    appId: env.CODEGRAPH_BASES_GITHUB_APP_ID,
    key: () =>
      readSecret({
        name: options.appKeySecret,
        token,
        endpoint: env.CODEGRAPH_BASES_SECRET_MANAGER_API,
      }),
    api: env.CODEGRAPH_BASES_GITHUB_API,
  });
  const readTip = createTipReader({ lsRemote: (request) => lsRemote({ ...request, env }), tokens });
  const trigger = createTrigger({
    sources,
    image: options.image,
    productionBuckets: options.productionBuckets,
    readTip,
    readNewest,
    resolveRepository: createRepositoryResolver({ tokens, api: env.CODEGRAPH_BASES_GITHUB_API }),
    kube,
    log,
  });
  const { created, errors } = await trigger.tick();
  log({ event: "pass", repositories: sources.length, created, errors });
  return errors ? 1 : 0;
}
