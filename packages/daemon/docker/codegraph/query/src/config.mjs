// codegraph-query serve's settings, from the environment. deploy/server-job.yaml sets the first group; the rest have
// defaults for cluster theorem-us-central1.
//   CODEGRAPH_QUERY_LISTEN ("<host>:<port>", 0.0.0.0:8080), CODEGRAPH_QUERY_DATA (/data)
//   CODEGRAPH_QUERY_NAMESPACE (engineering: where build Jobs run), CODEGRAPH_QUERY_POD_NAME (the server's pod)
//   CODEGRAPH_QUERY_INSTANCE (codegraph-query: the server Job's name, in each build Job's name and labels)
//   CODEGRAPH_QUERY_SERVICE_URL (the service's URL for the build Jobs)
//   CODEGRAPH_QUERY_IMAGE (the build Jobs' image: the server's own), CODEGRAPH_QUERY_CODE_CONFIGMAP (the server's code as
//     a ConfigMap, which each build Job checks and unpacks; unset: the Jobs run the image's own codegraph-query, with
//     no code volume), CODEGRAPH_QUERY_ENTRY (/opt/codegraph-query/src/main.mjs),
//     CODEGRAPH_QUERY_CODE_SHA256 and CODEGRAPH_QUERY_CODE_COMMIT (the code the server runs; the Job must run the same)
//   CODEGRAPH_QUERY_BUILD_STORAGE_CLASS (standard-rwo: the class of the build Jobs' workspace volume)
//   CODEGRAPH_QUERY_BUILD_TOKEN_SOURCE (secret: each build's token is in a Secret its Job owns, so the server needs
//     create on Secrets; env: the token is a literal env value of the Job, readable with the Job's spec; unset: the
//     file build.token.source where the code ConfigMap is mounted (CODEGRAPH_QUERY_CODE_ARCHIVE, else /code-archive),
//     which deploy.sh writes as env for its test instance, else secret)
//   CODEGRAPH_QUERY_BUILD_SERVICE_ACCOUNT (default: the build pods' Kubernetes ServiceAccount; no token is mounted)
//   CODEGRAPH_QUERY_KUBE_API (https://kubernetes.default.svc), CODEGRAPH_QUERY_KUBE_CA (the API server's CA file)
//   CODEGRAPH_QUERY_KUBE_AUTH (metadata | serviceaccount | auto | none), CODEGRAPH_QUERY_KUBE_TOKEN_FILE
//   CODEGRAPH_QUERY_REPOS: "<host>/<owner>/<name>=<repository ID>,..." (legion and agent-infra)
//   CODEGRAPH_QUERY_BUCKETS: bucket names in read order ("off" for none; the production pair, us-central1 first)
//   CODEGRAPH_QUERY_GCS_ENDPOINT, CODEGRAPH_QUERY_METADATA_HOST (else GCE_METADATA_HOST, else metadata.google.internal)
//   CODEGRAPH_QUERY_JOB_POD_SPEC (JSON merged into the build Jobs' pod spec)
//   CODEGRAPH_QUERY_MAX_BUILDS (2), CODEGRAPH_QUERY_MAX_QUERIES (8), CODEGRAPH_QUERY_JOB_POLL_MS, CODEGRAPH_QUERY_PREFETCH_MS
//   CODEGRAPH_QUERY_EXPLICIT_ASK_TTL_S (3600; 0: never): a queued pull request, branch or commit build that no request
//     asked for this long leaves the queue (a new ask queues it again)
//   CODEGRAPH_QUERY_DEFAULT_ANSWER_S (5400): the service's promise that a default-ref ask is answered within this time
//     (c-r35 stops a default branch arm after 90 min). An older default build holds back a newer head of its
//     repository for min(B, this time − 2B), B the full build time (none if 2B ≥ this time), so a stalled build
//     leaves the newer head one B for a slot to free and one B for its build within it; past that hold the stalled
//     build's slot counts as lost, and the newer head told preparing takes the next free slot
//   CODEGRAPH_QUERY_GIT_BASE (https://github.com), CODEGRAPH_QUERY_ENGINE_ROOT (/opt/codegraph), CODEGRAPH_QUERY_CLI
//   CODEGRAPH_QUERY_CODE_TREE (the git tree of the code the server runs; /v1/status names it with
//     CODEGRAPH_QUERY_CODE_COMMIT), CODEGRAPH_QUERY_CODE_ARCHIVE (/code-archive: where the code ConfigMap is mounted;
//     its code.commit and code.tree stand in for an unset commit or tree; with neither, status names "")
//   CODEGRAPH_QUERY_INITIAL_BUILD_S (900: the full build time of the default branch's bound before any build is recorded)
//   CODEGRAPH_QUERY_PUBLIC_REPOS: "<host>/<owner>/<name>,..." (github.com/cybermonklabs/legion; "off" for none), the
//     served repositories that anyone may clone, and CODEGRAPH_QUERY_HEAD_POLL_MS (60000; 0 for none): this often the
//     service reads each one's default ref with no credential and records the head it sees, so the default branch's
//     head sightings are exact to that period when no one asks (D7 for public repositories)
import fs from "node:fs";
import path from "node:path";
import { defaultMetadataHost } from "./http.mjs";
import { DEFAULT_INSTANCE, INSTANCE_NAME, SA_DIR } from "./kube.mjs";

export const DEFAULT_REPOS =
  "github.com/cybermonklabs/legion=1146927990,github.com/theorem-labs/agent-infra=1418087578";
export const DEFAULT_BUCKETS = "theorem-codegraph-bases-us-central1,theorem-codegraph-bases";
export const DEFAULT_URL = "http://codegraph-query.engineering.svc.cluster.local:8080";
export const DEFAULT_ENTRY = "/opt/codegraph-query/src/main.mjs";

function instanceName(value) {
  if (!INSTANCE_NAME.test(value))
    throw new Error(`CODEGRAPH_QUERY_INSTANCE ${value}: use a DNS label of at most 63 characters`);
  return value;
}

function tokenSource(value, name = "CODEGRAPH_QUERY_BUILD_TOKEN_SOURCE") {
  if (value !== "secret" && value !== "env") throw new Error(`${name} ${value}: use secret or env`);
  return value;
}

// CODEGRAPH_QUERY_BUILD_TOKEN_SOURCE, else build.token.source of the code ConfigMap's mount when that file is there
// (the test instance's server may not create Secrets, and its server-job.yaml must not change), else "secret".
function buildTokenSource(env) {
  if (env.CODEGRAPH_QUERY_BUILD_TOKEN_SOURCE)
    return tokenSource(env.CODEGRAPH_QUERY_BUILD_TOKEN_SOURCE);
  const file = path.join(env.CODEGRAPH_QUERY_CODE_ARCHIVE || "/code-archive", "build.token.source");
  let text;
  try {
    text = fs.readFileSync(file, "utf8");
  } catch (error) {
    if (error?.code === "ENOENT" || error?.code === "ENOTDIR") return "secret";
    throw error;
  }
  return tokenSource(text.trim(), file);
}

function serviceAccountName(value) {
  if (!/^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$/.test(value))
    throw new Error(`CODEGRAPH_QUERY_BUILD_SERVICE_ACCOUNT ${value}: use a Kubernetes object name`);
  return value;
}

function int(value, fallback) {
  if (value === undefined || value === "") return fallback;
  const n = Number(value);
  if (!Number.isSafeInteger(n) || n < 0) throw new Error(`${value} is not a whole number`);
  return n;
}

// "<host>:<port>" or "[<IPv6>]:<port>".
export function parseListen(text) {
  const m = /^(?:\[([0-9a-fA-F:.]+)\]|([^:\s]+)):([0-9]{1,5})$/.exec(text);
  if (!m || Number(m[3]) > 65535) throw new Error(`CODEGRAPH_QUERY_LISTEN ${text}: use host:port`);
  return { host: m[1] ?? m[2], port: Number(m[3]) };
}

export function parseRepos(text) {
  return text
    .split(",")
    .map((s) => s.trim())
    .filter(Boolean)
    .map((pair) => {
      const [repo, id] = pair.split("=");
      if (
        !/^[a-z0-9.-]+\/[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+$/.test(repo ?? "") ||
        !/^[1-9][0-9]*$/.test(id ?? "")
      )
        throw new Error(`repository ${pair}: use <host>/<owner>/<name>=<repository ID>`);
      return { repo, repositoryId: Number(id), name: repo.split("/")[2] };
    });
}

// CODEGRAPH_QUERY_PUBLIC_REPOS: "<host>/<owner>/<name>,...", lowercase, or "off" for none.
export function parsePublicRepos(text) {
  if (text === "off") return [];
  return text
    .split(",")
    .map((s) => s.trim().toLowerCase())
    .filter(Boolean)
    .map((repo) => {
      if (!/^[a-z0-9.-]+\/[a-z0-9_.-]+\/[a-z0-9_.-]+$/.test(repo))
        throw new Error(`CODEGRAPH_QUERY_PUBLIC_REPOS ${repo}: use <host>/<owner>/<name>`);
      return repo;
    });
}

// CodeGraph's own launcher: libexec/codegraph where the worker image moved it, else bin/codegraph.
export function codegraphCli(engineRoot) {
  const libexec = path.join(engineRoot, "libexec", "codegraph");
  return fs.existsSync(libexec) ? libexec : path.join(engineRoot, "bin", "codegraph");
}

export function loadSettings(env = process.env) {
  const engineRoot = env.CODEGRAPH_QUERY_ENGINE_ROOT || "/opt/codegraph";
  const buckets = env.CODEGRAPH_QUERY_BUCKETS ?? DEFAULT_BUCKETS;
  const { host, port } = parseListen(env.CODEGRAPH_QUERY_LISTEN || "0.0.0.0:8080");
  return {
    host,
    port,
    dataRoot: env.CODEGRAPH_QUERY_DATA || "/data",
    namespace: env.CODEGRAPH_QUERY_NAMESPACE || "engineering",
    podName: env.CODEGRAPH_QUERY_POD_NAME || "",
    instance: instanceName(env.CODEGRAPH_QUERY_INSTANCE || DEFAULT_INSTANCE),
    selfUrl: env.CODEGRAPH_QUERY_SERVICE_URL || DEFAULT_URL,
    jobImage: env.CODEGRAPH_QUERY_IMAGE || "",
    codeConfigMap: env.CODEGRAPH_QUERY_CODE_CONFIGMAP || "",
    entry: env.CODEGRAPH_QUERY_ENTRY || DEFAULT_ENTRY,
    codeSha256: env.CODEGRAPH_QUERY_CODE_SHA256 || "",
    codeCommit: env.CODEGRAPH_QUERY_CODE_COMMIT || "",
    codeTree: env.CODEGRAPH_QUERY_CODE_TREE || "",
    codeArchiveDir: env.CODEGRAPH_QUERY_CODE_ARCHIVE || "/code-archive",
    storageClass: env.CODEGRAPH_QUERY_BUILD_STORAGE_CLASS || "standard-rwo",
    buildTokenSource: buildTokenSource(env),
    buildServiceAccount: serviceAccountName(env.CODEGRAPH_QUERY_BUILD_SERVICE_ACCOUNT || "default"),
    k8sApi: env.CODEGRAPH_QUERY_KUBE_API || "https://kubernetes.default.svc",
    k8sCaFile: env.CODEGRAPH_QUERY_KUBE_CA || `${SA_DIR}/ca.crt`,
    k8sAuth: env.CODEGRAPH_QUERY_KUBE_AUTH || "metadata",
    k8sTokenFile: env.CODEGRAPH_QUERY_KUBE_TOKEN_FILE || `${SA_DIR}/token`,
    repos: parseRepos(env.CODEGRAPH_QUERY_REPOS || DEFAULT_REPOS),
    buckets:
      buckets === "off"
        ? []
        : buckets
            .split(",")
            .map((b) => b.trim())
            .filter(Boolean),
    gcsEndpoint: env.CODEGRAPH_QUERY_GCS_ENDPOINT || "https://storage.googleapis.com",
    metadataHost: defaultMetadataHost(env),
    jobPodSpec: env.CODEGRAPH_QUERY_JOB_POD_SPEC
      ? JSON.parse(env.CODEGRAPH_QUERY_JOB_POD_SPEC)
      : {},
    maxBuilds: int(env.CODEGRAPH_QUERY_MAX_BUILDS, 2),
    maxQueries: int(env.CODEGRAPH_QUERY_MAX_QUERIES, 8),
    explicitAskTtlMs: int(env.CODEGRAPH_QUERY_EXPLICIT_ASK_TTL_S, 3600) * 1000,
    defaultAnswerMs: int(env.CODEGRAPH_QUERY_DEFAULT_ANSWER_S, 5400) * 1000,
    gitBase: env.CODEGRAPH_QUERY_GIT_BASE || "https://github.com",
    engineRoot,
    cli: env.CODEGRAPH_QUERY_CLI || codegraphCli(engineRoot),
    accessTtlMs: 300_000,
    jobPollMs: int(env.CODEGRAPH_QUERY_JOB_POLL_MS, 15_000),
    prefetchMs: int(env.CODEGRAPH_QUERY_PREFETCH_MS, 60_000),
    initialBuildSeconds: int(env.CODEGRAPH_QUERY_INITIAL_BUILD_S, 900),
    publicRepos: parsePublicRepos(
      env.CODEGRAPH_QUERY_PUBLIC_REPOS ?? "github.com/cybermonklabs/legion"
    ),
    headPollMs: int(env.CODEGRAPH_QUERY_HEAD_POLL_MS, 60_000),
    marksMs: 30 * 60_000, // both buckets' withdrawal marks are read this often (c-r20: at least every 30 minutes)
    evictMs: 60_000,
    minFreeRatio: 0.2,
  };
}
