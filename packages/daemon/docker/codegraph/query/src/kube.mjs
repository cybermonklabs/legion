// Build Jobs through the Kubernetes API (https://kubernetes.default.svc by default). auth: "metadata" (the default: the
// metadata server's Google access token of engineering-pods@; in theorem-us-central1 only it may create Jobs),
// "serviceaccount" (the pod's token file, read on each call), "auto" (the token file while the API takes it, else the
// metadata token from then on), or "none".
import crypto from "node:crypto";
import fs from "node:fs";
import { json, metadataTokenSource, request } from "./http.mjs";

export const SA_DIR = "/var/run/secrets/kubernetes.io/serviceaccount";

// The instance: the server Job's name (codegraph-query in production), a DNS label that is also a label value.
export const DEFAULT_INSTANCE = "codegraph-query";
export const INSTANCE_NAME = /^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$/;

// cgq-<6 hex of the instance's SHA-256>-<repository ID>-<40-hex commit>: 62 characters for a 10-digit ID. Two instances
// in one namespace (production and a check copy) never share a Job of one commit.
export function jobName(repositoryId, commit, instance = DEFAULT_INSTANCE) {
  if (!Number.isSafeInteger(repositoryId) || repositoryId <= 0 || !/^[0-9a-f]{40}$/.test(commit))
    throw new Error("jobName needs a repository ID and a 40-hex commit");
  if (!INSTANCE_NAME.test(instance))
    throw new Error("jobName needs an instance name that is a DNS label");
  const tag = crypto.createHash("sha256").update(instance).digest("hex").slice(0, 6);
  const name = `cgq-${tag}-${repositoryId}-${commit}`;
  if (name.length > 63) throw new Error("the Job name is longer than 63 characters");
  return name;
}

export const JOB_LABEL = "app.kubernetes.io/name=codegraph-query-build";

// The label selector of one instance's build Jobs.
export function jobSelector(instance = DEFAULT_INSTANCE) {
  return `${JOB_LABEL},codegraph-query/instance=${instance}`;
}

// The build Job's start with the code ConfigMap (the server's own archive, as the deploy's server Job unpacks it): check
// the archive against its SHA-256 and against the server's, unpack it, run the entry's build-job.
const UNPACK = `v="/code-archive/$(readlink /code-archive/..data)"
(cd "$v" && printf '%s  code.tar.gz\\n' "$(cat code.sha256)" | sha256sum -c - >/dev/null)
if [ -n "\${CODEGRAPH_QUERY_CODE_SHA256:-}" ] && [ "$(cat "$v/code.sha256")" != "$CODEGRAPH_QUERY_CODE_SHA256" ]; then
  echo "codegraph-query build-job: the code ConfigMap is not the server's code" >&2
  exit 3
fi
tar -xzf "$v/code.tar.gz" -C /opt/codegraph-query --no-same-owner
exec /opt/codegraph/node "$CODEGRAPH_QUERY_ENTRY" build-job
`;

// The labels of one build's objects (its Job, pod and token Secret).
function buildLabels({ instance, repositoryId, commit }) {
  return {
    "app.kubernetes.io/name": "codegraph-query-build",
    "app.kubernetes.io/managed-by": "codegraph-query",
    "codegraph-query/instance": instance,
    "codegraph-query/repository-id": String(repositoryId),
    "codegraph-query/commit": commit,
  };
}

// The build Job (cluster facts of theorem-us-central1, 2027-01-02): ServiceAccount serviceAccount (default: default)
// with no token mounted, no metadata server (label theorem.dev/metadata: denied), so no credential but the per-build
// token; the workspace is an 80Gi generic ephemeral volume, since a pod may have at most 10Gi of ephemeral-storage.
// With tokenSecret the token is key "token" of that Secret (secretManifest), so the Job and pod specs, which more
// principals may read, do not hold it; the kubelet starts the container only once the Secret exists. Else the Job's
// env holds buildToken itself. Without codeConfigMap the Job runs the image's own codegraph-query build-job; with it,
// it checks and unpacks the server's code from that ConfigMap first.
export function jobManifest({
  name,
  namespace,
  image,
  repositoryId,
  commit,
  buildUrl,
  buildToken,
  tokenSecret,
  codeConfigMap,
  entry = "/opt/codegraph-query/src/main.mjs",
  codeSha256,
  storageClass = "standard-rwo",
  podSpec = {},
  instance = DEFAULT_INSTANCE,
  serviceAccount = "default",
}) {
  const labels = {
    ...buildLabels({ instance, repositoryId, commit }),
    "theorem.dev/metadata": "denied",
  };
  const env = [
    { name: "CODEGRAPH_QUERY_BUILD_URL", value: buildUrl },
    tokenSecret
      ? {
          name: "CODEGRAPH_QUERY_BUILD_TOKEN",
          valueFrom: { secretKeyRef: { name: tokenSecret, key: "token" } },
        }
      : { name: "CODEGRAPH_QUERY_BUILD_TOKEN", value: buildToken },
    { name: "CODEGRAPH_QUERY_WORKDIR", value: "/work" },
    { name: "HOME", value: "/work" },
    { name: "TMPDIR", value: "/work" },
  ];
  const container = {
    name: "build",
    image,
    command: ["/opt/codegraph/bin/codegraph-query", "build-job"],
    env,
    resources: {
      requests: { cpu: "8", memory: "24Gi", "ephemeral-storage": "4Gi" },
      limits: { memory: "24Gi", "ephemeral-storage": "4Gi" },
    },
    securityContext: { allowPrivilegeEscalation: false, capabilities: { drop: ["ALL"] } },
    volumeMounts: [{ name: "work", mountPath: "/work" }],
  };
  const volumes = [
    {
      name: "work",
      ephemeral: {
        volumeClaimTemplate: {
          metadata: { labels: { "app.kubernetes.io/name": "codegraph-query-build" } },
          spec: {
            accessModes: ["ReadWriteOnce"],
            storageClassName: storageClass,
            resources: { requests: { storage: "80Gi" } },
          },
        },
      },
    },
  ];
  if (codeConfigMap) {
    container.command = ["sh", "-ec", UNPACK];
    env.push({ name: "CODEGRAPH_QUERY_ENTRY", value: entry });
    if (codeSha256) env.push({ name: "CODEGRAPH_QUERY_CODE_SHA256", value: codeSha256 });
    container.volumeMounts.push(
      { name: "code", mountPath: "/opt/codegraph-query" },
      { name: "code-archive", mountPath: "/code-archive", readOnly: true }
    );
    volumes.push(
      { name: "code", emptyDir: { sizeLimit: "256Mi" } },
      { name: "code-archive", configMap: { name: codeConfigMap } }
    );
  }
  return {
    apiVersion: "batch/v1",
    kind: "Job",
    metadata: { name, namespace, labels },
    spec: {
      backoffLimit: 1,
      activeDeadlineSeconds: 7200,
      ttlSecondsAfterFinished: 86400,
      template: {
        metadata: { labels },
        spec: {
          serviceAccountName: serviceAccount,
          enableServiceLinks: false,
          restartPolicy: "Never",
          nodeSelector: { "cloud.google.com/compute-class": "general" },
          securityContext: {
            runAsNonRoot: true,
            runAsUser: 1000,
            runAsGroup: 1000,
            fsGroup: 1000,
            fsGroupChangePolicy: "OnRootMismatch",
            seccompProfile: { type: "RuntimeDefault" },
          },
          containers: [container],
          volumes,
          ...podSpec,
          // Whatever CODEGRAPH_QUERY_JOB_POD_SPEC says, the pod gets no Kubernetes token.
          automountServiceAccountToken: false,
        },
      },
    },
  };
}

// The Secret that holds one build's token (key "token"), owned by the build's Job: the garbage collector deletes it
// with the Job. Created after the Job, whose UID it names.
export function secretManifest({
  name,
  namespace,
  job,
  jobUid,
  token,
  repositoryId,
  commit,
  instance = DEFAULT_INSTANCE,
}) {
  return {
    apiVersion: "v1",
    kind: "Secret",
    metadata: {
      name,
      namespace,
      labels: buildLabels({ instance, repositoryId, commit }),
      ownerReferences: [{ apiVersion: "batch/v1", kind: "Job", name: job, uid: jobUid }],
    },
    type: "Opaque",
    data: { token: Buffer.from(token, "utf8").toString("base64") },
  };
}

export function createKube({
  api = "https://kubernetes.default.svc",
  namespace = "engineering",
  auth = "metadata",
  tokenFile = `${SA_DIR}/token`,
  caFile = `${SA_DIR}/ca.crt`,
  metadataHost = "metadata.google.internal",
}) {
  const ca = fs.existsSync(caFile) ? fs.readFileSync(caFile) : undefined;
  const metadata = metadataTokenSource(metadataHost);
  let mode = auth === "auto" ? (fs.existsSync(tokenFile) ? "serviceaccount" : "metadata") : auth;

  async function bearer(which) {
    if (which === "none") return null;
    if (which === "serviceaccount") return fs.readFileSync(tokenFile, "utf8").trim();
    const token = await metadata();
    if (!token) throw new Error("the metadata server gave no access token");
    return token;
  }

  async function call(method, path, body) {
    const send = async (which) => {
      const token = await bearer(which);
      const headers = { Accept: "application/json" };
      if (token) headers.Authorization = `Bearer ${token}`;
      let payload;
      if (body !== undefined) {
        payload = Buffer.from(JSON.stringify(body));
        headers["Content-Type"] = "application/json";
        headers["Content-Length"] = String(payload.length);
      }
      return request(`${api.replace(/\/$/, "")}${path}`, {
        method,
        headers,
        body: payload,
        ca,
        timeoutMs: 30_000,
      });
    };
    let res = await send(mode);
    if (
      auth === "auto" &&
      mode === "serviceaccount" &&
      (res.status === 401 || res.status === 403)
    ) {
      mode = "metadata";
      res = await send(mode);
    }
    return res;
  }

  const jobs = `/apis/batch/v1/namespaces/${namespace}/jobs`;
  // An API reply of another status: the error carries the status (the build's failed row logs it, errorFields).
  const fail = (what, res) =>
    Object.assign(new Error(`Kubernetes ${what}: HTTP ${res.status}`), { status: res.status });

  return {
    // { state: "created", uid } with the new Job's UID, or { state: "exists" } when a Job of that name is there.
    async createJob(manifest) {
      const res = await call("POST", jobs, manifest);
      if (res.status === 409) return { state: "exists" };
      if (res.status !== 201 && res.status !== 200) throw fail("create Job", res);
      const uid = json(res)?.metadata?.uid;
      if (typeof uid !== "string" || !uid)
        throw new Error("Kubernetes create Job: no UID in the reply");
      return { state: "created", uid };
    },
    async createSecret(manifest) {
      const res = await call("POST", `/api/v1/namespaces/${namespace}/secrets`, manifest);
      if (res.status !== 201 && res.status !== 200) throw fail("create Secret", res);
    },
    async getJob(name) {
      const res = await call("GET", `${jobs}/${name}`);
      if (res.status === 404) return null;
      if (res.status !== 200) throw fail("get Job", res);
      return json(res);
    },
    async deleteJob(name) {
      const res = await call("DELETE", `${jobs}/${name}?propagationPolicy=Background`);
      if (res.status !== 200 && res.status !== 202 && res.status !== 404)
        throw fail("delete Job", res);
    },
    async listJobs(selector = JOB_LABEL) {
      const res = await call("GET", `${jobs}?labelSelector=${encodeURIComponent(selector)}`);
      if (res.status !== 200) throw fail("list Jobs", res);
      return json(res)?.items ?? [];
    },
    // The IPs of the Running pods that the Job of this name and UID controls: a pod's metadata.ownerReferences must
    // name that Job as its controller (the Job controller sets it; a label alone, which any pod may carry, is not
    // enough). A build endpoint answers only a request from one of these IPs.
    async jobPodIPs(name, uid) {
      if (typeof uid !== "string" || !uid) return [];
      const selector = encodeURIComponent(`batch.kubernetes.io/job-name=${name}`);
      const res = await call(
        "GET",
        `/api/v1/namespaces/${namespace}/pods?labelSelector=${selector}`
      );
      if (res.status !== 200) throw fail("list pods", res);
      const ips = new Set();
      for (const pod of json(res)?.items ?? []) {
        const owned = (pod?.metadata?.ownerReferences ?? []).some(
          (o) =>
            o?.controller === true &&
            o.apiVersion === "batch/v1" &&
            o.kind === "Job" &&
            o.name === name &&
            o.uid === uid
        );
        if (!owned || pod?.status?.phase !== "Running") continue;
        for (const ip of [pod.status.podIP, ...(pod.status.podIPs ?? []).map((p) => p?.ip)])
          if (typeof ip === "string" && ip) ips.add(ip);
      }
      return [...ips];
    },
    mode: () => mode,
  };
}

// "succeeded", "failed" or "running" from a Job's status.
export function jobState(job) {
  const conditions = job?.status?.conditions ?? [];
  if (conditions.some((c) => c.type === "Complete" && c.status === "True")) return "succeeded";
  if (conditions.some((c) => c.type === "Failed" && c.status === "True")) return "failed";
  return "running";
}
