// Build Jobs through the Kubernetes API (https://kubernetes.default.svc by default). auth: "serviceaccount" (the pod's
// token file, read on each call), "metadata" (the metadata server's Google access token; GKE takes it for the
// service account's IAM roles), "auto" (the token file while the API takes it, else the metadata token from then on),
// or "none".
import fs from "node:fs";
import { json, metadataTokenSource, request } from "./http.mjs";

export const SA_DIR = "/var/run/secrets/kubernetes.io/serviceaccount";
export const CODE_DIR = "/opt/codegraph/libexec/codegraph-query";

// cgq-<repository ID>-<40-hex commit>: 55 characters for a 10-digit ID.
export function jobName(repositoryId, commit) {
  if (!Number.isSafeInteger(repositoryId) || repositoryId <= 0 || !/^[0-9a-f]{40}$/.test(commit)) throw new Error("jobName needs a repository ID and a 40-hex commit");
  const name = `cgq-${repositoryId}-${commit}`;
  if (name.length > 63) throw new Error("the Job name is longer than 63 characters");
  return name;
}

export const JOB_LABEL = "app.kubernetes.io/name=codegraph-query-build";

export function jobManifest({ name, namespace, image, repositoryId, commit, buildUrl, buildToken, configMap, podSpec = {} }) {
  const labels = {
    "app.kubernetes.io/name": "codegraph-query-build",
    "app.kubernetes.io/managed-by": "codegraph-query",
    "codegraph-query/repository-id": String(repositoryId),
    "codegraph-query/commit": commit,
  };
  const container = {
    name: "build",
    image,
    command: configMap ? ["/opt/codegraph/node", `${CODE_DIR}/codegraph-query.mjs`, "build-job"] : ["/opt/codegraph/bin/codegraph-query", "build-job"],
    env: [
      { name: "CODEGRAPH_QUERY_BUILD_URL", value: buildUrl },
      { name: "CODEGRAPH_QUERY_BUILD_TOKEN", value: buildToken },
      { name: "CODEGRAPH_QUERY_WORKDIR", value: "/work" },
    ],
    resources: {
      requests: { cpu: "8", memory: "24Gi", "ephemeral-storage": "60Gi" },
      limits: { memory: "24Gi", "ephemeral-storage": "60Gi" },
    },
    volumeMounts: [{ name: "work", mountPath: "/work" }],
  };
  const volumes = [{ name: "work", emptyDir: { sizeLimit: "60Gi" } }];
  if (configMap) {
    container.volumeMounts.push({ name: "code", mountPath: CODE_DIR, readOnly: true });
    volumes.push({ name: "code", configMap: { name: configMap } });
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
          restartPolicy: "Never",
          automountServiceAccountToken: false,
          enableServiceLinks: false,
          containers: [container],
          volumes,
          ...podSpec,
        },
      },
    },
  };
}

export function createKube({
  api = "https://kubernetes.default.svc",
  namespace = "engineering",
  auth = "auto",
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
      return request(`${api.replace(/\/$/, "")}${path}`, { method, headers, body: payload, ca, timeoutMs: 30_000 });
    };
    let res = await send(mode);
    if (auth === "auto" && mode === "serviceaccount" && (res.status === 401 || res.status === 403)) {
      mode = "metadata";
      res = await send(mode);
    }
    return res;
  }

  const jobs = `/apis/batch/v1/namespaces/${namespace}/jobs`;
  const fail = (what, res) => new Error(`Kubernetes ${what}: HTTP ${res.status}`);

  return {
    async createJob(manifest) {
      const res = await call("POST", jobs, manifest);
      if (res.status === 201 || res.status === 200) return "created";
      if (res.status === 409) return "exists";
      throw fail("create Job", res);
    },
    async getJob(name) {
      const res = await call("GET", `${jobs}/${name}`);
      if (res.status === 404) return null;
      if (res.status !== 200) throw fail("get Job", res);
      return json(res);
    },
    async deleteJob(name) {
      const res = await call("DELETE", `${jobs}/${name}?propagationPolicy=Background`);
      if (res.status !== 200 && res.status !== 202 && res.status !== 404) throw fail("delete Job", res);
    },
    async listJobs(selector = JOB_LABEL) {
      const res = await call("GET", `${jobs}?labelSelector=${encodeURIComponent(selector)}`);
      if (res.status !== 200) throw fail("list Jobs", res);
      return json(res)?.items ?? [];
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
