// Scaffolding for codegraph-query's tests: private temporary directories, upstream repositories served by a fake GitHub
// (git http-backend behind a token check, the way github.com answers git over HTTPS), and a runner for the entry point.
import { execFileSync, spawn } from "node:child_process";
import { createHash, randomUUID } from "node:crypto";
import fs from "node:fs";
import http from "node:http";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";
import zlib from "node:zlib";

export const HERE = path.dirname(fileURLToPath(import.meta.url));
export const QUERY_DIR = path.resolve(HERE, "..");
export const ENTRY = path.join(QUERY_DIR, "src", "main.mjs");
export const NODE = process.execPath;
export const STOCK_ROOT = process.env.CODEGRAPH_QUERY_TEST_ENGINE || "/opt/codegraph";
export const STOCK_CLI = fs.existsSync(path.join(STOCK_ROOT, "libexec", "codegraph"))
  ? path.join(STOCK_ROOT, "libexec", "codegraph")
  : path.join(STOCK_ROOT, "bin", "codegraph");

const made = [];
process.on("exit", () => {
  for (const dir of made) {
    try {
      execFileSync("chmod", ["-R", "u+w", dir], { stdio: "ignore" });
    } catch {}
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

export function tmpdir(prefix = "cgq-test.") {
  const dir = fs.mkdtempSync(path.join(process.env.TMPDIR || os.tmpdir(), prefix));
  made.push(dir);
  return fs.realpathSync(dir);
}

// The acceptance's reference runs (HostedLead's oracle, 2027-01-02): the Legion worker image's environment as CodeGraph
// and git read it, with no system or global git configuration and a new empty HOME per command.
export function oracleEnv(home) {
  return {
    PATH: process.env.PATH,
    HOME: home,
    LANG: "C.UTF-8",
    LC_ALL: "C.UTF-8",
    CODEGRAPH_NO_WAL_DEFER: "1",
    DO_NOT_TRACK: "1",
    GIT_CONFIG_NOSYSTEM: "1",
    GIT_CONFIG_GLOBAL: "/dev/null",
  };
}

export const GIT_ENV = {
  PATH: process.env.PATH,
  HOME: "/nonexistent",
  GIT_CONFIG_NOSYSTEM: "1",
  GIT_CONFIG_GLOBAL: "/dev/null",
  GIT_TERMINAL_PROMPT: "0",
  GIT_AUTHOR_NAME: "t",
  GIT_AUTHOR_EMAIL: "t@example.invalid",
  GIT_COMMITTER_NAME: "t",
  GIT_COMMITTER_EMAIL: "t@example.invalid",
  GIT_AUTHOR_DATE: "2027-01-01T00:00:00Z",
  GIT_COMMITTER_DATE: "2027-01-01T00:00:00Z",
};

export function git(dir, ...args) {
  return execFileSync("git", ["-C", dir, ...args], {
    encoding: "utf8",
    env: GIT_ENV,
    stdio: ["ignore", "pipe", "pipe"],
  }).trim();
}

export function write(dir, files) {
  for (const [name, body] of Object.entries(files)) {
    const file = path.join(dir, name);
    if (body === null) {
      fs.rmSync(file, { force: true });
      continue;
    }
    fs.mkdirSync(path.dirname(file), { recursive: true });
    fs.writeFileSync(file, body);
  }
}

// Small TypeScript sources whose graph changes from commit to commit, so a query answers differently at each.
export const SOURCES = {
  c1: {
    "src/a.ts":
      "export function alpha(x: number) {\n  return beta(x) + 1;\n}\n\nexport function beta(y: number) {\n  return y * 2;\n}\n",
    "src/b.ts":
      'import { alpha } from "./a";\n\nexport class Gamma {\n  run() {\n    return alpha(3);\n  }\n}\n',
  },
  c2: {
    "src/c.ts":
      'import { beta } from "./a";\n\nexport function delta() {\n  return beta(4) + beta(5);\n}\n',
  },
  c3: {
    "src/b.ts":
      'import { alpha, beta } from "./a";\n\nexport class Gamma {\n  run() {\n    return alpha(3) + beta(1);\n  }\n}\n',
  },
  feature: {
    "src/f.ts":
      'import { alpha } from "./a";\n\nexport function epsilon() {\n  return alpha(7);\n}\n',
  },
  pr: {
    "src/p.ts": 'import { beta } from "./a";\n\nexport const zeta = () => beta(9);\n',
  },
};

// An upstream repository <root>/<owner>/<name>.git: main = c1 -> c2 -> c3, branch feature off c2, refs/pull/1/head off
// c1. Returns the commit IDs.
export function upstream(root, { owner = "cybermonklabs", name = "legion" } = {}) {
  const work = tmpdir("cgq-upstream-work.");
  git(work, "init", "--quiet", "--initial-branch=main", "--template=");
  const commit = (files, message) => {
    write(work, files);
    git(work, "add", "-A");
    git(work, "commit", "--quiet", "-m", message);
    return git(work, "rev-parse", "HEAD");
  };
  const c1 = commit(SOURCES.c1, "c1");
  const c2 = commit(SOURCES.c2, "c2");
  git(work, "checkout", "--quiet", "-b", "feature");
  const feature = commit(SOURCES.feature, "feature");
  git(work, "checkout", "--quiet", "--detach", c1);
  const pr = commit(SOURCES.pr, "pr");
  git(work, "checkout", "--quiet", "main");
  const c3 = commit(SOURCES.c3, "c3");
  const bare = path.join(root, owner, `${name}.git`);
  fs.mkdirSync(path.dirname(bare), { recursive: true });
  execFileSync("git", ["clone", "--quiet", "--bare", work, bare], {
    env: GIT_ENV,
    stdio: "ignore",
  });
  git(bare, "update-ref", "refs/pull/1/head", pr);
  git(bare, "config", "uploadpack.allowAnySHA1InWant", "true");
  git(bare, "config", "uploadpack.allowFilter", "true");
  git(bare, "symbolic-ref", "HEAD", "refs/heads/main");
  return { bare, work, commits: { c1, c2, c3, feature, pr } };
}

// Adds a commit on main of an upstream made by upstream(); returns its ID.
export function pushCommit(up, files, message) {
  git(up.work, "checkout", "--quiet", "main");
  write(up.work, files);
  git(up.work, "add", "-A");
  git(up.work, "commit", "--quiet", "-m", message);
  const id = git(up.work, "rev-parse", "HEAD");
  git(up.work, "push", "--quiet", up.bare, "main:main");
  return id;
}

// github.com's answers to git over HTTPS: no or an unknown credential gets 401, a known token without access to the
// repository 404, else git http-backend serves it. tokens: { <token>: ["owner/name", ...] | "*" }.
export async function fakeGitHub(root, tokens) {
  const requests = [];
  const server = http.createServer((req, res) => {
    const url = new URL(req.url, "http://x");
    const match = url.pathname.match(/^\/([^/]+)\/([^/]+?)\.git(\/.*)$/);
    const auth = req.headers.authorization || "";
    let token = null;
    if (auth.startsWith("Basic ")) {
      const [user, pass] = Buffer.from(auth.slice(6), "base64").toString("utf8").split(":");
      if (user === "x-access-token") token = pass;
    }
    const allowed = token !== null ? tokens[token] : undefined;
    // body: the request's bytes as they arrive (a Buffer array), protocol: its Git-Protocol header.
    const entry = {
      method: req.method,
      path: url.pathname,
      token,
      protocol: req.headers["git-protocol"] ?? "",
      body: [],
    };
    requests.push(entry);
    req.on("data", (chunk) => entry.body.push(chunk));
    if (!match || allowed === undefined) {
      res.writeHead(401, { "WWW-Authenticate": 'Basic realm="GitHub"' });
      res.end("Invalid username or token.\n");
      req.resume();
      return;
    }
    if (allowed !== "*" && !allowed.includes(`${match[1]}/${match[2]}`)) {
      res.writeHead(404);
      res.end("Repository not found.\n");
      req.resume();
      return;
    }
    const child = spawn("git", ["http-backend"], {
      env: {
        ...GIT_ENV,
        GIT_PROJECT_ROOT: root,
        GIT_HTTP_EXPORT_ALL: "1",
        PATH_INFO: url.pathname,
        QUERY_STRING: url.search.slice(1),
        REQUEST_METHOD: req.method,
        CONTENT_TYPE: req.headers["content-type"] || "",
        ...(req.headers["content-length"] ? { CONTENT_LENGTH: req.headers["content-length"] } : {}),
        ...(req.headers["content-encoding"]
          ? { HTTP_CONTENT_ENCODING: req.headers["content-encoding"] }
          : {}),
        ...(req.headers["git-protocol"] ? { GIT_PROTOCOL: req.headers["git-protocol"] } : {}),
        REMOTE_ADDR: "127.0.0.1",
      },
      stdio: ["pipe", "pipe", "ignore"],
    });
    req.pipe(child.stdin);
    let head = Buffer.alloc(0);
    let headersDone = false;
    child.stdout.on("data", (chunk) => {
      if (headersDone) return res.write(chunk);
      head = Buffer.concat([head, chunk]);
      const end = head.indexOf("\r\n\r\n");
      if (end < 0) return;
      headersDone = true;
      let status = 200;
      const headers = {};
      for (const line of head.subarray(0, end).toString("latin1").split("\r\n")) {
        const at = line.indexOf(":");
        const key = line.slice(0, at).trim();
        const value = line.slice(at + 1).trim();
        if (key.toLowerCase() === "status") status = Number(value.split(" ")[0]);
        else headers[key] = value;
      }
      res.writeHead(status, headers);
      res.write(head.subarray(end + 4));
    });
    child.stdout.on("end", () => res.end());
    child.on("error", () => res.destroy());
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  return {
    base: `http://127.0.0.1:${server.address().port}`,
    requests,
    close: () => new Promise((resolve) => server.close(resolve)),
  };
}

function readBody(req) {
  return new Promise((resolve) => {
    const chunks = [];
    req.on("data", (c) => chunks.push(c));
    req.on("end", () => resolve(Buffer.concat(chunks)));
  });
}

async function listen(server) {
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  return `http://127.0.0.1:${server.address().port}`;
}

// A proxy in front of target (a fake GitHub's base) that answers as GitHub does when it does not answer a request.
// setFail(fn): fn(path) gives each request's answer: "pass" (the target's own), an HTTP status with no body, "close"
// (the connection closes with no reply) or "hang" (no reply until the proxy closes).
export async function flakyProxy(target) {
  let fail = () => "pass";
  const to = new URL(target);
  const server = http.createServer((req, res) => {
    const how = fail(new URL(req.url, "http://x").pathname);
    if (how === "close") return req.socket.destroy();
    if (how === "hang") return req.resume();
    if (typeof how === "number") {
      req.resume();
      res.writeHead(how);
      return res.end();
    }
    const forward = http.request(
      {
        hostname: to.hostname,
        port: to.port,
        path: req.url,
        method: req.method,
        headers: req.headers,
      },
      (reply) => {
        res.writeHead(reply.statusCode, reply.headers);
        reply.pipe(res);
      }
    );
    forward.on("error", () => res.destroy());
    req.pipe(forward);
  });
  const base = await listen(server);
  return {
    base,
    setFail: (fn) => {
      fail = fn;
    },
    close: () => {
      server.closeAllConnections();
      return new Promise((resolve) => server.close(resolve));
    },
  };
}

// The base URL of a local port that nothing listens on (a connection to it is refused).
export async function closedBase() {
  const server = http.createServer();
  const base = await listen(server);
  await new Promise((resolve) => server.close(resolve));
  return base;
}

// The Kubernetes API's Job, Secret and pod endpoints for one namespace. Only a Bearer token in tokens is accepted (403
// otherwise). Each created Job gets one pod with IP podIP, with the labels and controlling owner reference the Job
// controller sets; like the kubelet, it starts (phase Running) only once every Secret its env names exists, and then
// onCreate(job) runs. podEnv(job or name) resolves to the env of the Job's container as the started pod sees it
// (secretKeyRef values read from the Secret). setPodIP(name, ip) and setPodPhase(name, phase) change that pod, and
// addPod(pod) adds any other pod to the list. setStatus(name, status) changes what GET of the Job returns. Deleting a
// Job deletes its pod and the Secrets it owns. refuseSecrets(status) answers each later Secret create with that HTTP
// status, and refuseCreates(status) each later Job create (0: neither is refused). holdCreates() holds each Job create
// request, before the Job exists, until the function it returns is called.
export async function fakeKube({
  namespace = "engineering",
  tokens = ["kube-token"],
  podIP = "127.0.0.1",
  onCreate = () => {},
} = {}) {
  const jobs = new Map();
  const pods = new Map(); // Job name -> its pod
  const extraPods = [];
  const secrets = new Map();
  const started = new Map(); // Job name -> { promise, resolve } of its pod's container env
  const requests = [];
  const prefix = `/apis/batch/v1/namespaces/${namespace}/jobs`;
  const podPath = `/api/v1/namespaces/${namespace}/pods`;
  const secretPath = `/api/v1/namespaces/${namespace}/secrets`;
  let uid = 0;
  let held = null; // while a test holds creation: the promise each Job create waits for
  const releases = [];
  let secretRefusal = 0; // an HTTP status for each Secret create, or 0
  let createRefusal = 0; // an HTTP status for each Job create, or 0
  const startOf = (name) => {
    if (!started.has(name)) {
      let resolve;
      const promise = new Promise((r) => {
        resolve = r;
      });
      started.set(name, { promise, resolve });
    }
    return started.get(name);
  };
  // The container's env with every secretKeyRef read, or null while a named Secret or key is missing.
  const containerEnv = (job) => {
    const env = {};
    for (const e of job.spec.template.spec.containers[0].env ?? []) {
      const ref = e.valueFrom?.secretKeyRef;
      if (!ref) {
        env[e.name] = e.value;
        continue;
      }
      const data = secrets.get(ref.name)?.data?.[ref.key];
      if (data === undefined) return null;
      env[e.name] = Buffer.from(data, "base64").toString("utf8");
    }
    return env;
  };
  const startPods = () => {
    for (const [name, pod] of pods) {
      if (pod.status.phase !== "Pending") continue;
      const job = jobs.get(name);
      const env = job && containerEnv(job);
      if (!env) continue;
      pod.status.phase = "Running";
      startOf(name).resolve(env);
      onCreate(job);
    }
  };
  const server = http.createServer(async (req, res) => {
    const url = new URL(req.url, "http://x");
    const auth = req.headers.authorization || "";
    const body = await readBody(req);
    requests.push({ method: req.method, path: url.pathname, auth });
    const send = (status, value) => {
      res.writeHead(status, { "Content-Type": "application/json" });
      res.end(JSON.stringify(value));
    };
    if (!tokens.some((t) => auth === `Bearer ${t}`))
      return send(403, { kind: "Status", code: 403, reason: "Forbidden" });
    if (req.method === "POST" && url.pathname === prefix) {
      if (held) await held;
      const job = JSON.parse(body.toString("utf8"));
      if (createRefusal) return send(createRefusal, { kind: "Status", code: createRefusal });
      if (jobs.has(job.metadata.name))
        return send(409, { kind: "Status", code: 409, reason: "AlreadyExists" });
      job.metadata.uid = `uid-${++uid}`;
      job.status = {};
      jobs.set(job.metadata.name, job);
      started.delete(job.metadata.name);
      const labels = {
        "batch.kubernetes.io/job-name": job.metadata.name,
        "job-name": job.metadata.name,
        "batch.kubernetes.io/controller-uid": job.metadata.uid,
      };
      const ownerReferences = [
        {
          apiVersion: "batch/v1",
          kind: "Job",
          name: job.metadata.name,
          uid: job.metadata.uid,
          controller: true,
          blockOwnerDeletion: true,
        },
      ];
      pods.set(job.metadata.name, {
        metadata: { name: `${job.metadata.name}-x${uid}`, labels, ownerReferences },
        status: { phase: "Pending", podIP, podIPs: [{ ip: podIP }] },
      });
      send(201, job);
      startPods();
      return;
    }
    if (req.method === "POST" && url.pathname === secretPath) {
      const secret = JSON.parse(body.toString("utf8"));
      if (secretRefusal) return send(secretRefusal, { kind: "Status", code: secretRefusal });
      if (secrets.has(secret.metadata.name))
        return send(409, { kind: "Status", code: 409, reason: "AlreadyExists" });
      secret.metadata.uid = `uid-${++uid}`;
      secrets.set(secret.metadata.name, secret);
      send(201, secret);
      startPods();
      return;
    }
    const selected = (items) => {
      const selector = (url.searchParams.get("labelSelector") || "")
        .split(",")
        .filter(Boolean)
        .map((s) => s.split("="));
      return items.filter((item) => selector.every(([k, v]) => item.metadata.labels?.[k] === v));
    };
    if (req.method === "GET" && url.pathname === prefix)
      return send(200, { items: selected([...jobs.values()]) });
    if (req.method === "GET" && url.pathname === podPath)
      return send(200, { items: selected([...pods.values(), ...extraPods]) });
    if (url.pathname.startsWith(`${prefix}/`)) {
      const name = url.pathname.slice(prefix.length + 1);
      const job = jobs.get(name);
      if (!job) return send(404, { kind: "Status", code: 404, reason: "NotFound" });
      if (req.method === "GET") return send(200, job);
      if (req.method === "DELETE") {
        jobs.delete(name);
        pods.delete(name);
        for (const [key, secret] of secrets)
          if (secret.metadata.ownerReferences?.some((o) => o.uid === job.metadata.uid))
            secrets.delete(key);
        return send(200, { kind: "Status", status: "Success" });
      }
    }
    send(405, { kind: "Status", code: 405 });
  });
  const base = await listen(server);
  return {
    base,
    jobs,
    pods,
    secrets,
    requests,
    podEnv: (job) => startOf(typeof job === "string" ? job : job.metadata.name).promise,
    addPod: (pod) => extraPods.push(pod),
    refuseSecrets: (status) => {
      secretRefusal = status;
    },
    refuseCreates: (status) => {
      createRefusal = status;
    },
    setStatus: (name, status) => {
      const job = jobs.get(name);
      if (job) job.status = status;
    },
    setPodIP: (name, ip) => {
      const pod = pods.get(name);
      if (pod) Object.assign(pod.status, { podIP: ip, podIPs: [{ ip }] });
    },
    setPodPhase: (name, phase) => {
      const pod = pods.get(name);
      if (pod) pod.status.phase = phase;
    },
    holdCreates: () => {
      let release;
      const hold = new Promise((resolve) => {
        release = resolve;
      });
      held = hold;
      releases.push(release);
      return () => {
        if (held === hold) held = null;
        release();
      };
    },
    close: () => {
      held = null;
      for (const release of releases) release();
      return new Promise((resolve) => server.close(resolve));
    },
  };
}

// The GCE metadata server's token endpoint of the default service account.
export async function fakeMetadata(token = "metadata-token") {
  let calls = 0;
  const server = http.createServer((req, res) => {
    if (
      req.headers["metadata-flavor"] !== "Google" ||
      req.url !== "/computeMetadata/v1/instance/service-accounts/default/token"
    ) {
      res.writeHead(403);
      return res.end();
    }
    calls++;
    res.writeHead(200, { "Content-Type": "application/json" });
    res.end(JSON.stringify({ access_token: token, expires_in: 3599, token_type: "Bearer" }));
  });
  const base = await listen(server);
  return {
    host: base.slice("http://".length),
    calls: () => calls,
    close: () => new Promise((resolve) => server.close(resolve)),
  };
}

// GCS's JSON API for reads: objects by bucket and name with generations; a bucket in denied answers 403. With
// ignoreGeneration the server answers the newest version whatever generation the request names (a lax cache or proxy).
// The returned hold, when a test sets it, is called with each read's bucket and object name; a promise it returns
// delays that answer until it settles.
export async function fakeGcs({ token = "gcs-token", denied = [], ignoreGeneration = false } = {}) {
  const objects = new Map();
  let generation = 100;
  const requests = [];
  const server = http.createServer(async (req, res) => {
    const url = new URL(req.url, "http://x");
    requests.push(url.pathname + url.search);
    const m = url.pathname.match(/^\/(?:download\/)?storage\/v1\/b\/([^/]+)\/o\/(.+)$/);
    if (req.headers.authorization !== `Bearer ${token}`) return res.writeHead(401).end();
    if (!m || url.searchParams.get("alt") !== "media") return res.writeHead(400).end();
    const bucket = decodeURIComponent(m[1]);
    const held = api.hold?.(bucket, decodeURIComponent(m[2]));
    if (held) await held;
    if (denied.includes(bucket)) return res.writeHead(403).end();
    const versions = objects.get(`${bucket}/${decodeURIComponent(m[2])}`) ?? [];
    const want = url.searchParams.get("generation");
    const found =
      want && !ignoreGeneration
        ? versions.find((v) => String(v.generation) === want)
        : versions.at(-1);
    if (!found) return res.writeHead(404).end();
    res.writeHead(200, { "x-goog-generation": String(found.generation) });
    res.end(found.data);
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  const api = {
    endpoint: `http://127.0.0.1:${server.address().port}`,
    requests,
    hold: null,
    put(bucket, name, data) {
      const key = `${bucket}/${name}`;
      const versions = objects.get(key) ?? [];
      versions.push({ data: Buffer.from(data), generation: ++generation });
      objects.set(key, versions);
      return generation;
    },
    close: () => new Promise((resolve) => server.close(resolve)),
  };
  return api;
}

const sha256hex = (b) => createHash("sha256").update(b).digest("hex");

// One f1 base in a fake GCS (f1-design "Object layout"): the manifest and the zstd database under
// v1/<repo>/repositories/<id>/engines/<engine hash>/generations/<generation>/, and its index entry. tree is the tree ID
// both documents name: the commit's own tree (git rev-parse <commit>^{tree}) for a base the service may install, any
// other for one it must refuse. fault makes one field of the entry wrong (database.objectGeneration names a generation
// the object does not have).
export function publishBase(
  gcs,
  engine,
  {
    bucket,
    repo,
    repositoryId,
    commit,
    tree,
    raw,
    fault = null,
    corrupt = null,
    withdrawn = false,
    generation = randomUUID(),
  }
) {
  if (!/^[0-9a-f]{40}$/.test(tree ?? ""))
    throw new Error("publishBase needs the tree ID both documents name");
  const prefix = `v1/${repo}/repositories/${repositoryId}/engines/${engine.hash}/`;
  const manifest = Buffer.from(
    JSON.stringify({
      repo,
      repositoryId,
      generation,
      parent: null,
      commit,
      tree,
      engine: engine.engine,
    })
  );
  const packed = zlib.zstdCompressSync(raw);
  const manifestGen = gcs.put(bucket, `${prefix}generations/${generation}/manifest.json`, manifest);
  const dbGen = gcs.put(
    bucket,
    `${prefix}generations/${generation}/codegraph.db.zst`,
    corrupt === "compressed" ? Buffer.concat([packed, Buffer.from("x")]) : packed
  );
  const entry = {
    repositoryId,
    generation,
    parent: null,
    commit,
    tree,
    created: "2027-01-02T00:00:00Z",
    runSequence: 1,
    kind: "full",
    manifest: {
      object: `${prefix}generations/${generation}/manifest.json`,
      objectGeneration: manifestGen,
      size: manifest.length,
      sha256: sha256hex(manifest),
    },
    database: {
      object: `${prefix}generations/${generation}/codegraph.db.zst`,
      objectGeneration: dbGen,
      size: packed.length,
      sha256: sha256hex(packed),
    },
    raw: { size: raw.length, sha256: corrupt === "raw" ? "0".repeat(64) : sha256hex(raw) },
    withdrawn,
  };
  if (fault === "database.objectGeneration") entry.database.objectGeneration = dbGen + 1000;
  if (fault === "database.size") entry.database.size += 1;
  if (fault === "database.sha256") entry.database.sha256 = sha256hex(Buffer.from("another object"));
  if (fault === "raw.size") entry.raw.size += 1;
  if (fault === "raw.sha256") entry.raw.sha256 = sha256hex(Buffer.from("another database"));
  if (fault === "manifest.sha256")
    entry.manifest.sha256 = sha256hex(Buffer.from("another manifest"));
  return entry;
}

export function writeBaseIndex(gcs, engine, { bucket, repo, repositoryId, entries }) {
  const name = `v1/${repo}/repositories/${repositoryId}/engines/${engine.hash}/index.json`;
  gcs.put(
    bucket,
    name,
    JSON.stringify({
      engine: { hash: engine.hash, release: engine.engine.cli, settings: {} },
      entries,
      withdrawn: [],
      retired: [],
    })
  );
}

// One request on its own connection. A client that reuses an idle keep-alive connection can have it closed under it by
// the server of this same process, whose event loop the synchronous reference builds block (ECONNRESET).
export function call(url, { method = "GET", headers = {}, body } = {}) {
  return new Promise((resolve, reject) => {
    const req = http.request(url, { method, headers, agent: false }, (res) => {
      const chunks = [];
      res.on("data", (c) => chunks.push(c));
      res.on("end", () => resolve({ status: res.statusCode, body: Buffer.concat(chunks) }));
      res.on("error", reject);
    });
    req.on("error", reject);
    req.end(body);
  });
}
