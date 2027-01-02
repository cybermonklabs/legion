// Rows for `codegraph-base trigger`: the pass that creates a builder Job on the build manager for each listed
// repository whose default-branch tip is not the newest base in both production buckets. Git, the buckets, GitHub,
// Secret Manager and the Kubernetes API are fakes here.
import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import crypto from "node:crypto";
import fs from "node:fs";
import http from "node:http";
import path from "node:path";
import { after, before, describe, test } from "node:test";
import { engineRoot, readEngine } from "../lib/engine.mjs";
import { indexName, SOURCES_NAME } from "../lib/model.mjs";
import { openBackend } from "../lib/store.mjs";
import {
  appJwt,
  BUILDER_LABEL,
  builderJob,
  createGitHubTokens,
  createKube,
  createRepositoryResolver,
  createTipReader,
  createTrigger,
  jobName,
  lsRemote,
  managerEndpoint,
  parseArgs,
  REPOSITORY_LABEL,
  readSecret,
} from "../trigger.mjs";
import { repo, TOOL, tmpdir, env as toolEnv } from "./helpers.mjs";

const LEGION = {
  repositoryId: 1146927990,
  repo: "github.com/cybermonklabs/legion",
  defaultBranch: "main",
};
const INFRA = {
  repositoryId: 1418087578,
  repo: "github.com/theorem-labs/agent-infra",
  defaultBranch: "main",
};
const A = "a".repeat(40);
const B = "b".repeat(40);
const C = "c".repeat(40);
const IMAGE = `ghcr.io/cybermonklabs/legion-worker@sha256:${"1".repeat(64)}`;
const BUCKETS = { west: "theorem-codegraph-bases", central: "theorem-codegraph-bases-us-central1" };

let clock = Date.parse("2027-01-02T00:00:00Z");

// A builder Job as the manager lists it: the trigger's own render, with a UID, a creation time and a status.
function listed(source, commit, { finished = null, at = clock++ } = {}) {
  const job = builderJob({ source, commit, image: IMAGE, productionBuckets: BUCKETS });
  job.metadata.uid = crypto.randomUUID();
  job.metadata.creationTimestamp = new Date(at * 1000).toISOString();
  job.status = finished ? { conditions: [{ type: finished, status: "True" }] } : { active: 1 };
  return job;
}

// A fake of the manager's Jobs: a list that honours the label selector and a create that answers "exists" for a
// name it holds (the API server's 409).
function fakeKube({ jobs = [], conflict = false, listError = null } = {}) {
  const state = { jobs: [...jobs], attempts: [], created: [] };
  return {
    state,
    async list(labels) {
      if (listError) throw listError;
      return structuredClone(
        state.jobs.filter((job) =>
          Object.entries(labels).every(([key, value]) => job.metadata.labels?.[key] === value)
        )
      );
    },
    async create(job) {
      state.attempts.push(job.metadata.name);
      if (conflict || state.jobs.some((held) => held.metadata.name === job.metadata.name))
        return "exists";
      const held = structuredClone(job);
      held.metadata.uid = crypto.randomUUID();
      held.metadata.creationTimestamp = new Date(clock++ * 1000).toISOString();
      held.status = {};
      state.jobs.push(held);
      state.created.push(job);
      return "created";
    },
  };
}

function trigger({
  tips,
  newest = {},
  kube,
  records = [],
  resolve = async (source) => source.repo,
}) {
  return createTrigger({
    sources: [LEGION, INFRA],
    image: IMAGE,
    productionBuckets: BUCKETS,
    readTip: async (source) => {
      const tip = tips[source.repo];
      if (tip instanceof Error) throw tip;
      return tip;
    },
    readNewest: async (bucket, source) => {
      const commit = newest[bucket]?.[source.repo];
      if (commit instanceof Error) throw commit;
      return commit ?? null;
    },
    resolveRepository: resolve,
    kube,
    log: (record) => records.push(record),
  });
}

const published = (legion, infra) => ({
  [BUCKETS.west]: { [LEGION.repo]: legion, [INFRA.repo]: infra },
  [BUCKETS.central]: { [LEGION.repo]: legion, [INFRA.repo]: infra },
});

describe("one pass", () => {
  test("creates nothing when GitHub names the listed ID another repository, and logs the ID and the reason", async () => {
    const kube = fakeKube();
    const records = [];
    const result = await trigger({
      tips: { [LEGION.repo]: A, [INFRA.repo]: B },
      newest: published(null, B),
      kube,
      records,
      resolve: async (source) =>
        source.repositoryId === LEGION.repositoryId ? "github.com/someone/else" : source.repo,
    }).tick();
    assert.deepEqual(kube.state.attempts, []);
    assert.deepEqual(result, { created: 0, errors: 1 });
    assert.ok(
      records.some(
        (r) =>
          r.event === "identity-mismatch" &&
          r.repositoryId === LEGION.repositoryId &&
          r.repo === LEGION.repo
      ),
      JSON.stringify(records)
    );
  });

  test("creates nothing when GitHub cannot resolve the listed ID, and logs the ID and the status", async () => {
    const kube = fakeKube();
    const records = [];
    const result = await trigger({
      tips: { [LEGION.repo]: A, [INFRA.repo]: B },
      newest: published(null, B),
      kube,
      records,
      resolve: async () => {
        throw Object.assign(new Error("GitHub repository read: HTTP 404"), { status: 404 });
      },
    }).tick();
    assert.deepEqual(kube.state.attempts, []);
    assert.deepEqual(result, { created: 0, errors: 1 });
    assert.ok(
      records.some(
        (r) =>
          r.event === "identity-unreadable" &&
          r.repositoryId === LEGION.repositoryId &&
          r.status === 404
      ),
      JSON.stringify(records)
    );
  });

  test("creates the builder Job of a tip that no bucket has yet", async () => {
    const kube = fakeKube();
    const records = [];
    const result = await trigger({
      tips: { [LEGION.repo]: A, [INFRA.repo]: B },
      newest: published(null, B),
      kube,
      records,
    }).tick();
    assert.deepEqual(kube.state.attempts, [`cgb-1146927990-${A}`]);
    assert.deepEqual(
      kube.state.created[0],
      builderJob({ source: LEGION, commit: A, image: IMAGE, productionBuckets: BUCKETS })
    );
    assert.deepEqual(result, { created: 1, errors: 0 });
    assert.ok(
      records.some(
        (r) =>
          r.event === "created" &&
          r.repo === LEGION.repo &&
          r.commit === A &&
          r.job === `cgb-1146927990-${A}`
      )
    );
  });

  test("creates nothing when the tip is the newest entry in both buckets", async () => {
    const kube = fakeKube();
    const result = await trigger({
      tips: { [LEGION.repo]: A, [INFRA.repo]: B },
      newest: published(A, B),
      kube,
    }).tick();
    assert.deepEqual(kube.state.attempts, []);
    assert.deepEqual(result, { created: 0, errors: 0 });
  });

  test("creates the Job when only one bucket's newest entry is the tip", async () => {
    const kube = fakeKube();
    const newest = published(A, B);
    newest[BUCKETS.central][LEGION.repo] = C;
    await trigger({ tips: { [LEGION.repo]: A, [INFRA.repo]: B }, newest, kube }).tick();
    assert.deepEqual(kube.state.attempts, [`cgb-1146927990-${A}`]);
  });

  test("creates nothing when the Job of the commit already exists, active or finished", async () => {
    for (const finished of [null, "Complete", "Failed"]) {
      const kube = fakeKube({ jobs: [listed(LEGION, A, { finished })] });
      await trigger({
        tips: { [LEGION.repo]: A, [INFRA.repo]: B },
        newest: published(null, B),
        kube,
      }).tick();
      assert.deepEqual(kube.state.attempts, [], `a ${finished ?? "active"} Job of the tip`);
    }
  });

  test("takes AlreadyExists (409) as the Job made", async () => {
    const kube = fakeKube({ conflict: true });
    const records = [];
    const result = await trigger({
      tips: { [LEGION.repo]: A, [INFRA.repo]: B },
      newest: published(null, B),
      kube,
      records,
    }).tick();
    assert.deepEqual(kube.state.attempts, [`cgb-1146927990-${A}`]);
    assert.deepEqual(result, { created: 0, errors: 0 });
    assert.ok(records.some((r) => r.event === "exists" && r.job === `cgb-1146927990-${A}`));
  });

  test("keeps at most 2 active builder Jobs of a repository", async () => {
    const records = [];
    const full = fakeKube({ jobs: [listed(LEGION, B), listed(LEGION, C)] });
    await trigger({
      tips: { [LEGION.repo]: A, [INFRA.repo]: B },
      newest: published(null, B),
      kube: full,
      records,
    }).tick();
    assert.deepEqual(full.state.attempts, []);
    assert.ok(
      records.some((r) => r.event === "at-capacity" && r.repo === LEGION.repo && r.active === 2)
    );

    // A finished Job and another repository's active Job take no place.
    const room = fakeKube({
      jobs: [listed(LEGION, B), listed(LEGION, C, { finished: "Complete" }), listed(INFRA, C)],
    });
    await trigger({
      tips: { [LEGION.repo]: A, [INFRA.repo]: B },
      newest: published(null, B),
      kube: room,
    }).tick();
    assert.deepEqual(room.state.attempts, [`cgb-1146927990-${A}`]);
  });

  test("a restart with the same state creates no Job (R17)", async () => {
    const kube = fakeKube();
    const state = { tips: { [LEGION.repo]: A, [INFRA.repo]: C }, newest: published(null, B), kube };
    await trigger(state).tick();
    assert.equal(kube.state.created.length, 2);
    await trigger(state).tick();
    await trigger(state).tick();
    assert.equal(
      kube.state.created.length,
      2,
      "a new trigger over the same tips, buckets and Jobs makes none"
    );
    assert.deepEqual(kube.state.attempts, [`cgb-1146927990-${A}`, `cgb-1418087578-${C}`]);
  });

  test("an unreadable bucket creates nothing for its repository and says so", async () => {
    const kube = fakeKube();
    const records = [];
    const newest = published(null, null);
    newest[BUCKETS.central][LEGION.repo] = new Error(
      "GCS HTTP 403 for v1/github.com/cybermonklabs/legion/..."
    );
    const result = await trigger({
      tips: { [LEGION.repo]: A, [INFRA.repo]: B },
      newest,
      kube,
      records,
    }).tick();
    assert.deepEqual(
      kube.state.attempts,
      [`cgb-1418087578-${B}`],
      "the other repository still gets its Job"
    );
    assert.deepEqual(result, { created: 1, errors: 1 });
    assert.ok(
      records.some(
        (r) =>
          r.event === "bucket-unreadable" && r.repo === LEGION.repo && r.bucket === BUCKETS.central
      )
    );
  });

  test("a GitHub error creates nothing for its repository and says so", async () => {
    const kube = fakeKube();
    const records = [];
    const tips = { [LEGION.repo]: A, [INFRA.repo]: new Error("GitHub HTTP 502") };
    const result = await trigger({ tips, newest: published(null, null), kube, records }).tick();
    assert.deepEqual(kube.state.attempts, [`cgb-1146927990-${A}`]);
    assert.deepEqual(result, { created: 1, errors: 1 });
    assert.ok(records.some((r) => r.event === "tip-unreadable" && r.repo === INFRA.repo));
  });

  test("a Kubernetes list error creates nothing and says so", async () => {
    const kube = fakeKube({ listError: new Error("Kubernetes HTTP 403") });
    const records = [];
    const result = await trigger({
      tips: { [LEGION.repo]: A, [INFRA.repo]: B },
      newest: published(null, null),
      kube,
      records,
    }).tick();
    assert.deepEqual(kube.state.attempts, []);
    assert.deepEqual(result, { created: 0, errors: 2 });
    assert.equal(records.filter((r) => r.event === "jobs-unreadable").length, 2);
  });

  test("counts as active only the scheduler's builder Jobs: its name form and its account", async () => {
    // Jobs that carry the labels but are not the scheduler's builder Jobs: another name, another account.
    const foreignName = listed(LEGION, B);
    foreignName.metadata.name = "codegraph-base-acceptance-x";
    const foreignAccount = listed(LEGION, C);
    foreignAccount.spec.template.spec.serviceAccountName = "codegraph-bases-acceptance";
    const kube = fakeKube({ jobs: [listed(LEGION, "d".repeat(40)), foreignName, foreignAccount] });
    await trigger({
      tips: { [LEGION.repo]: A, [INFRA.repo]: B },
      newest: published(null, B),
      kube,
    }).tick();
    assert.deepEqual(kube.state.attempts, [`cgb-1146927990-${A}`]);
  });

  test("logs name only the repository, commit, Job, bucket and counts", async () => {
    const records = [];
    const newest = published(null, null);
    newest[BUCKETS.west][LEGION.repo] = new Error("PRIVATE-PATH internal/secret.go");
    const kube = fakeKube({ jobs: [listed(INFRA, C), listed(INFRA, A)] });
    await trigger({
      tips: { [LEGION.repo]: A, [INFRA.repo]: new Error("PRIVATE-PATH token ghs_x") },
      newest,
      kube,
      records,
    }).tick();
    await trigger({
      tips: { [LEGION.repo]: A, [INFRA.repo]: B },
      newest: published(null, null),
      kube,
      records,
    }).tick();
    const allowed = new Set([
      "event",
      "repo",
      "commit",
      "job",
      "bucket",
      "active",
      "created",
      "errors",
      "status",
    ]);
    assert.ok(records.length >= 4);
    for (const record of records) {
      for (const key of Object.keys(record)) assert.ok(allowed.has(key), `log field ${key}`);
      assert.doesNotMatch(JSON.stringify(record), /PRIVATE-PATH|ghs_/);
    }
  });
});

describe("the builder Job", () => {
  const job = builderJob({ source: LEGION, commit: A, image: IMAGE, productionBuckets: BUCKETS });
  const pod = job.spec.template.spec;
  const [container] = pod.containers;

  test("is named for the repository and the commit, in builds, with the builder and repository labels", () => {
    assert.equal(jobName(LEGION.repositoryId, A), `cgb-1146927990-${A}`);
    assert.ok(jobName(LEGION.repositoryId, A).length <= 63);
    assert.equal(job.metadata.name, `cgb-1146927990-${A}`);
    assert.equal(job.metadata.generateName, undefined);
    assert.equal(job.metadata.namespace, "builds");
    assert.deepEqual(job.metadata.labels, {
      [BUILDER_LABEL]: "true",
      [REPOSITORY_LABEL]: "1146927990",
      "kueue.x-k8s.io/queue-name": "build-on-demand",
    });
    assert.deepEqual(job.spec.template.metadata.labels, {
      [BUILDER_LABEL]: "true",
      [REPOSITORY_LABEL]: "1146927990",
    });
    assert.throws(() => jobName(LEGION.repositoryId, "abc"), /commit/);
    assert.throws(() => jobName(0, A), /repository/);
  });

  test("runs one builder pod as codegraph-base-builder on demand, with the limits and the policy of s4's render", () => {
    assert.equal(job.spec.activeDeadlineSeconds, 14400);
    assert.equal(pod.activeDeadlineSeconds, 14400);
    assert.equal(job.spec.backoffLimit, 1);
    assert.equal(job.spec.ttlSecondsAfterFinished, 86400);
    assert.equal(job.spec.podReplacementPolicy, "Failed");
    assert.deepEqual(job.spec.podFailurePolicy, {
      rules: [
        { action: "Count", onPodConditions: [{ type: "DisruptionTarget", status: "True" }] },
        {
          action: "FailJob",
          onExitCodes: { containerName: "builder", operator: "NotIn", values: [0] },
        },
      ],
    });
    assert.equal(pod.serviceAccountName, "codegraph-base-builder");
    assert.equal(pod.automountServiceAccountToken, false);
    assert.equal(pod.restartPolicy, "Never");
    assert.equal(pod.nodeSelector["cloud.google.com/compute-class"], "build-nosandbox");
    assert.equal(pod.runtimeClassName, undefined);
    assert.equal(container.name, "builder");
    assert.equal(container.image, IMAGE);
    const amounts = { cpu: "4", memory: "16Gi", "ephemeral-storage": "60Gi" };
    assert.deepEqual(container.resources, { requests: amounts, limits: amounts });
    assert.equal(pod.securityContext.runAsNonRoot, true);
    assert.equal(pod.securityContext.runAsUser, 65532);
    assert.deepEqual(pod.securityContext.seccompProfile, { type: "RuntimeDefault" });
    assert.equal(container.securityContext.allowPrivilegeEscalation, false);
    assert.deepEqual(container.securityContext.capabilities, { drop: ["ALL"] });
  });

  test("builds the repository's default branch into the production pair, in the scratch volume", () => {
    assert.deepEqual(container.command, ["/opt/codegraph/bin/codegraph-base"]);
    assert.deepEqual(container.args, [
      "build",
      "--repo",
      LEGION.repo,
      "--repository-id",
      "1146927990",
      "--branch",
      "main",
      "--production-buckets",
      `${BUCKETS.west},${BUCKETS.central}`,
      "--workdir",
      "/scratch",
    ]);
    assert.deepEqual(pod.volumes, [{ name: "scratch", emptyDir: {} }]);
    assert.deepEqual(container.volumeMounts, [{ name: "scratch", mountPath: "/scratch" }]);
  });

  test("tells the builder its Job, pod, namespace and account for the run receipt", () => {
    const field = (name) =>
      container.env.find((variable) => variable.name === name)?.valueFrom?.fieldRef?.fieldPath;
    assert.equal(field("POD_JOB_NAME"), "metadata.labels['batch.kubernetes.io/job-name']");
    assert.equal(field("POD_UID"), "metadata.uid");
    assert.equal(field("POD_NAMESPACE"), "metadata.namespace");
    assert.equal(field("POD_SERVICE_ACCOUNT"), "spec.serviceAccountName");
    assert.equal(container.env.find((variable) => variable.name === "HOME")?.value, "/tmp");
  });

  test("mounts no credential: no Kubernetes token, no Secret, no projected volume, no host path", () => {
    assert.equal(pod.automountServiceAccountToken, false);
    assert.doesNotMatch(
      JSON.stringify(job),
      /"(secret|secretKeyRef|secretRef|projected|serviceAccountToken|hostPath|csi)"/
    );
    for (const volume of pod.volumes)
      assert.deepEqual(Object.keys(volume).sort(), ["emptyDir", "name"]);
    assert.equal(container.envFrom, undefined);
  });
});

describe("arguments", () => {
  // The deployment names its own cluster and secret: this public code holds no project of ours.
  const CLUSTER = "projects/p/locations/l/clusters/manager";
  const SECRET = "projects/p/secrets/app-key";
  const rest = ["--manager-cluster", CLUSTER, "--app-key-secret", SECRET];

  test("takes the production pair, the image digest, the manager, the App key, one pass and the dry-run switch", () => {
    assert.deepEqual(
      parseArgs(["--once", "--production-buckets", "w,c", "--image", IMAGE, ...rest]),
      {
        productionBuckets: { west: "w", central: "c" },
        image: IMAGE,
        managerCluster: CLUSTER,
        appKeySecret: SECRET,
        dryRun: false,
      }
    );
    assert.equal(
      parseArgs([
        "--production-buckets=w,c",
        `--image=${IMAGE}`,
        `--manager-cluster=${CLUSTER}`,
        `--app-key-secret=${SECRET}`,
        "--once",
        "--dry-run",
      ]).dryRun,
      true
    );
  });

  test("refuses a missing or single bucket, an image without a digest, a bad manager or key name, a loop and an unknown flag", () => {
    assert.throws(() => parseArgs(["--once", "--image", IMAGE, ...rest]), /production-buckets/);
    assert.throws(
      () => parseArgs(["--once", "--production-buckets", "w", "--image", IMAGE, ...rest]),
      /production-buckets/
    );
    assert.throws(
      () =>
        parseArgs([
          "--once",
          "--production-buckets",
          "w,c",
          "--image",
          "ghcr.io/cybermonklabs/legion-worker:latest",
          ...rest,
        ]),
      /digest/
    );
    const base = ["--once", "--production-buckets", "w,c", "--image", IMAGE];
    assert.throws(() => parseArgs([...base, "--app-key-secret", SECRET]), /--manager-cluster/);
    assert.throws(
      () => parseArgs([...base, "--manager-cluster", "manager", "--app-key-secret", SECRET]),
      /--manager-cluster/
    );
    assert.throws(() => parseArgs([...base, "--manager-cluster", CLUSTER]), /--app-key-secret/);
    assert.throws(
      () =>
        parseArgs([
          ...base,
          "--manager-cluster",
          CLUSTER,
          "--app-key-secret",
          "projects/p/secrets/s/versions/1",
        ]),
      /--app-key-secret/
    );
    assert.throws(
      () => parseArgs(["--production-buckets", "w,c", "--image", IMAGE, ...rest]),
      /--once/
    );
    assert.throws(() => parseArgs([...base, ...rest, "--force"]), /--force/);
  });
});

// One HTTP server per row: handler(req, body) -> [status, json]; requests land in seen.
async function fakeServer(handler) {
  const seen = [];
  const server = http.createServer(async (req, res) => {
    let body = "";
    for await (const chunk of req) body += chunk;
    seen.push({ method: req.method, url: req.url, headers: req.headers, body });
    const [status, answer] = await handler(req, body);
    res.writeHead(status, { "content-type": "application/json" }).end(JSON.stringify(answer));
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  return {
    url: `http://127.0.0.1:${server.address().port}`,
    seen,
    close: () => new Promise((resolve) => server.close(resolve)),
  };
}

describe("GitHub App tokens", () => {
  const { privateKey, publicKey } = crypto.generateKeyPairSync("rsa", { modulusLength: 2048 });
  const pem = privateKey.export({ type: "pkcs8", format: "pem" });

  test("signs an RS256 JWT the App's public key verifies, issued by the App for at most 10 minutes", () => {
    const now = 1767312000;
    const token = appJwt({ appId: "5341305", key: pem, now });
    const [head, body, signature] = token.split(".");
    assert.deepEqual(JSON.parse(Buffer.from(head, "base64url")), { alg: "RS256", typ: "JWT" });
    const claims = JSON.parse(Buffer.from(body, "base64url"));
    assert.equal(claims.iss, "5341305");
    assert.ok(claims.iat <= now && claims.exp > now && claims.exp - claims.iat <= 600);
    assert.ok(
      crypto.verify(
        "RSA-SHA256",
        Buffer.from(`${head}.${body}`),
        publicKey,
        Buffer.from(signature, "base64url")
      )
    );
  });

  test("looks up the repository's installation and mints a contents:read token for that repository alone, once", async () => {
    let expires = new Date(Date.now() + 3600_000).toISOString();
    const github = await fakeServer(async (req) => {
      if (req.method === "GET" && req.url === "/repos/theorem-labs/agent-infra/installation")
        return [200, { id: 77 }];
      if (req.method === "POST" && req.url === "/app/installations/77/access_tokens")
        return [201, { token: "ghs_fixture", expires_at: expires }];
      return [404, {}];
    });
    try {
      const tokens = createGitHubTokens({
        appId: "5341305",
        key: async () => pem,
        api: github.url,
      });
      assert.equal(await tokens.token("github.com/theorem-labs/agent-infra"), "ghs_fixture");
      assert.equal(await tokens.token("github.com/theorem-labs/agent-infra"), "ghs_fixture");
      assert.equal(github.seen.length, 2, "the second read uses the held token");
      const [lookup, mint] = github.seen;
      const jwt = lookup.headers.authorization.replace(/^Bearer /, "");
      assert.equal(JSON.parse(Buffer.from(jwt.split(".")[1], "base64url")).iss, "5341305");
      assert.deepEqual(JSON.parse(mint.body), {
        repositories: ["agent-infra"],
        permissions: { contents: "read" },
      });
      // A token within 5 minutes of its expiry is minted again.
      expires = new Date(Date.now() + 60_000).toISOString();
      const fresh = createGitHubTokens({ appId: "5341305", key: async () => pem, api: github.url });
      await fresh.token("github.com/theorem-labs/agent-infra");
      await fresh.token("github.com/theorem-labs/agent-infra");
      assert.equal(github.seen.length, 6);
    } finally {
      await github.close();
    }
  });

  test("a refused installation lookup is an error that names the status, not the answer", async () => {
    const github = await fakeServer(async () => [404, { message: "PRIVATE detail" }]);
    try {
      const tokens = createGitHubTokens({
        appId: "5341305",
        key: async () => pem,
        api: github.url,
      });
      await assert.rejects(tokens.token("github.com/theorem-labs/agent-infra"), (error) => {
        assert.equal(error.status, 404);
        assert.doesNotMatch(error.message, /PRIVATE/);
        return true;
      });
    } finally {
      await github.close();
    }
  });

  test("reads the App's key from Secret Manager's latest version with the metadata token", async () => {
    const secrets = await fakeServer(async (req) =>
      req.url === "/v1/projects/p/secrets/app-key/versions/latest:access"
        ? [200, { payload: { data: Buffer.from(pem).toString("base64") } }]
        : [404, {}]
    );
    try {
      const got = await readSecret({
        name: "projects/p/secrets/app-key",
        token: async () => "meta-token",
        endpoint: secrets.url,
      });
      assert.equal(got, pem);
      assert.equal(secrets.seen[0].headers.authorization, "Bearer meta-token");
    } finally {
      await secrets.close();
    }
  });
});

describe("repository identity", () => {
  const tokens = { token: async (repo) => (repo === LEGION.repo ? "ghs_fixture" : "ghs_other") };

  test("resolves the listed ID to its full name with the repository's installation token", async () => {
    const github = await fakeServer(async (req) =>
      req.url === "/repositories/1146927990" && req.headers.authorization === "token ghs_fixture"
        ? [200, { id: 1146927990, full_name: "cybermonklabs/legion" }]
        : [404, {}]
    );
    try {
      const resolve = createRepositoryResolver({ tokens, api: github.url });
      assert.equal(await resolve(LEGION), "github.com/cybermonklabs/legion");
      assert.deepEqual(
        github.seen.map((r) => [r.method, r.url, r.headers.authorization]),
        [["GET", "/repositories/1146927990", "token ghs_fixture"]]
      );
    } finally {
      await github.close();
    }
  });

  test("refuses an answer for another ID and a refused read, with the status and not the answer's text", async () => {
    const github = await fakeServer(async (req) =>
      req.url === "/repositories/1146927990"
        ? [200, { id: 42, full_name: "cybermonklabs/legion" }]
        : [403, { message: "PRIVATE text" }]
    );
    try {
      const resolve = createRepositoryResolver({ tokens, api: github.url });
      await assert.rejects(resolve(LEGION), /another repository/);
      await assert.rejects(
        resolve(INFRA),
        (error) => error.status === 403 && !/PRIVATE/.test(error.message)
      );
    } finally {
      await github.close();
    }
  });
});

describe("tips", () => {
  test("reads a public repository anonymously and a private one with the App's token", async () => {
    const reads = [];
    const minted = [];
    const readTip = createTipReader({
      lsRemote: async ({ url, ref, token }) => {
        reads.push({ url, ref, token });
        if (url.includes("agent-infra") && !token) throw new Error("git ls-remote exited 128");
        return url.includes("legion") ? A : B;
      },
      tokens: {
        token: async (repo) => {
          minted.push(repo);
          return "ghs_fixture";
        },
      },
    });
    assert.equal(await readTip(LEGION), A);
    assert.equal(await readTip(INFRA), B);
    assert.deepEqual(minted, [INFRA.repo]);
    assert.deepEqual(reads, [
      {
        url: "https://github.com/cybermonklabs/legion.git",
        ref: "refs/heads/main",
        token: undefined,
      },
      {
        url: "https://github.com/theorem-labs/agent-infra.git",
        ref: "refs/heads/main",
        token: undefined,
      },
      {
        url: "https://github.com/theorem-labs/agent-infra.git",
        ref: "refs/heads/main",
        token: "ghs_fixture",
      },
    ]);
  });

  test("ls-remote reads the branch tip of a real repository", async () => {
    const dir = tmpdir();
    const env = {
      GIT_CONFIG_NOSYSTEM: "1",
      GIT_CONFIG_GLOBAL: "/dev/null",
      GIT_AUTHOR_NAME: "t",
      GIT_AUTHOR_EMAIL: "t@e.invalid",
      GIT_COMMITTER_NAME: "t",
      GIT_COMMITTER_EMAIL: "t@e.invalid",
    };
    execFileSync("git", ["-C", dir, "init", "--quiet", "--initial-branch=main"], {
      env: { ...process.env, ...env },
    });
    execFileSync("git", ["-C", dir, "commit", "--quiet", "--allow-empty", "-m", "c"], {
      env: { ...process.env, ...env },
    });
    const head = execFileSync("git", ["-C", dir, "rev-parse", "HEAD"], { encoding: "utf8" }).trim();
    assert.equal(await lsRemote({ url: dir, ref: "refs/heads/main" }), head);
    await assert.rejects(lsRemote({ url: dir, ref: "refs/heads/none" }), /no refs\/heads\/none/);
  });

  test("ls-remote passes the token in git's environment, never in its arguments", async () => {
    const bin = tmpdir();
    const out = path.join(bin, "seen.json");
    fs.writeFileSync(
      path.join(bin, "git"),
      `#!/bin/sh\nprintf '{"argv":"%s","count":"%s","key":"%s","value":"%s"}' "$*" "$GIT_CONFIG_COUNT" "$GIT_CONFIG_KEY_0" "$GIT_CONFIG_VALUE_0" > ${out}\necho "${A}\trefs/heads/main"\n`,
      { mode: 0o755 }
    );
    const got = await lsRemote({
      url: "https://github.com/theorem-labs/agent-infra.git",
      ref: "refs/heads/main",
      token: "ghs_secret",
      env: { PATH: `${bin}:${process.env.PATH}` },
    });
    assert.equal(got, A);
    const seen = JSON.parse(fs.readFileSync(out, "utf8"));
    assert.doesNotMatch(seen.argv, /ghs_secret/);
    assert.equal(seen.count, "1");
    assert.equal(seen.key, "http.https://github.com/.extraheader");
    assert.equal(
      seen.value,
      `Authorization: Basic ${Buffer.from("x-access-token:ghs_secret").toString("base64")}`
    );
  });
});

describe("the manager's API", () => {
  let api;
  const jobs = new Map();
  before(async () => {
    api = await fakeServer(async (req, body) => {
      const url = new URL(req.url, "http://x");
      if (req.headers.authorization !== "Bearer meta-token") return [401, {}];
      if (url.pathname === "/apis/batch/v1/namespaces/builds/jobs" && req.method === "GET")
        return [200, { items: [...jobs.values()] }];
      if (url.pathname === "/apis/batch/v1/namespaces/builds/jobs" && req.method === "POST") {
        const job = JSON.parse(body);
        if (job.metadata.name === "forbidden") return [403, { message: "PRIVATE policy text" }];
        if (jobs.has(job.metadata.name)) return [409, { reason: "AlreadyExists" }];
        if (url.searchParams.get("dryRun") !== "All") jobs.set(job.metadata.name, job);
        return [201, job];
      }
      if (url.pathname === "/v1/projects/p/locations/l/clusters/manager")
        return [
          200,
          {
            controlPlaneEndpointsConfig: {
              dnsEndpointConfig: { endpoint: "gke-0123.us-central1.gke.goog" },
            },
          },
        ];
      return [404, {}];
    });
  });
  after(() => api.close());

  test("lists builder Jobs by label, creates one and answers exists for a second", async () => {
    const kube = createKube({ endpoint: api.url, token: async () => "meta-token" });
    const job = builderJob({ source: LEGION, commit: A, image: IMAGE, productionBuckets: BUCKETS });
    assert.equal(await kube.create(job), "created");
    assert.equal(await kube.create(job), "exists");
    const listedJobs = await kube.list({
      [BUILDER_LABEL]: "true",
      [REPOSITORY_LABEL]: "1146927990",
    });
    assert.equal(listedJobs.length, 1);
    const listCall = api.seen.find((r) => r.method === "GET");
    assert.equal(
      new URL(listCall.url, "http://x").searchParams.get("labelSelector"),
      `${BUILDER_LABEL}=true,${REPOSITORY_LABEL}=1146927990`
    );
    assert.equal(
      JSON.parse(api.seen.find((r) => r.method === "POST").body).metadata.name,
      job.metadata.name
    );
  });

  test("a dry run asks the server to admit and stores nothing", async () => {
    const kube = createKube({ endpoint: api.url, token: async () => "meta-token", dryRun: true });
    assert.equal(
      await kube.create(
        builderJob({ source: LEGION, commit: B, image: IMAGE, productionBuckets: BUCKETS })
      ),
      "created"
    );
    assert.equal(new URL(api.seen.at(-1).url, "http://x").searchParams.get("dryRun"), "All");
    assert.ok(!jobs.has(`cgb-1146927990-${B}`));
  });

  test("a refused create is an error with the status and without the server's text", async () => {
    const kube = createKube({ endpoint: api.url, token: async () => "meta-token" });
    const job = builderJob({ source: LEGION, commit: C, image: IMAGE, productionBuckets: BUCKETS });
    job.metadata.name = "forbidden";
    await assert.rejects(
      kube.create(job),
      (error) => error.status === 403 && !/PRIVATE/.test(error.message)
    );
  });

  test("finds the manager's DNS endpoint from the cluster's record", async () => {
    const endpoint = await managerEndpoint({
      cluster: "projects/p/locations/l/clusters/manager",
      token: async () => "meta-token",
      api: api.url,
    });
    assert.equal(endpoint, "https://gke-0123.us-central1.gke.goog");
  });
});

// The command as the CronJob runs it: codegraph-base's entry point, BaseTool's buckets (a file:// backend), the fake
// engine, and a local repository in place of GitHub's git; one HTTP server fakes the metadata server, Secret Manager,
// GitHub's API and the manager.
describe("codegraph-base trigger", () => {
  const jobs = new Map();
  const pem = crypto
    .generateKeyPairSync("rsa", { modulusLength: 2048 })
    .privateKey.export({ type: "pkcs8", format: "pem" });
  let api;
  before(async () => {
    api = await fakeServer(async (req, body) => {
      const url = new URL(req.url, "http://x");
      if (url.pathname === "/computeMetadata/v1/instance/service-accounts/default/token")
        return [200, { access_token: "meta-token", expires_in: 3600 }];
      if (url.pathname === "/repos/cybermonklabs/legion/installation") return [200, { id: 7 }];
      if (url.pathname === "/app/installations/7/access_tokens")
        return [
          201,
          { token: "ghs_e2e", expires_at: new Date(Date.now() + 3600_000).toISOString() },
        ];
      if (url.pathname === "/repositories/1146927990")
        return req.headers.authorization === "token ghs_e2e"
          ? [200, { id: 1146927990, full_name: "cybermonklabs/legion" }]
          : [401, {}];
      if (req.headers.authorization !== "Bearer meta-token") return [401, {}];
      if (url.pathname === "/v1/projects/p/secrets/app-key/versions/latest:access")
        return [200, { payload: { data: Buffer.from(pem).toString("base64") } }];
      if (url.pathname !== "/apis/batch/v1/namespaces/builds/jobs") return [404, {}];
      if (req.method === "GET") return [200, { items: [...jobs.values()] }];
      const job = JSON.parse(body);
      if (jobs.has(job.metadata.name)) return [409, {}];
      if (url.searchParams.get("dryRun") !== "All") jobs.set(job.metadata.name, job);
      return [201, job];
    });
  });
  after(() => api.close());

  function runTool(args, environment) {
    return new Promise((resolve) => {
      const child = spawn(process.execPath, [TOOL, "trigger", ...args], { env: environment });
      let stdout = "";
      child.stdout.on("data", (chunk) => {
        stdout += chunk;
      });
      child.on("close", (code) => {
        const lines = stdout
          .trim()
          .split("\n")
          .filter(Boolean)
          .map((line) => JSON.parse(line));
        resolve({ code, lines });
      });
    });
  }

  const ARGS = [
    "--once",
    "--production-buckets",
    "west,central",
    "--image",
    IMAGE,
    "--manager-cluster",
    "projects/p/locations/l/clusters/manager",
    "--app-key-secret",
    "projects/p/secrets/app-key",
  ];

  // Legion at two commits, whose older one is the newest base in both buckets; the buckets' list is newer than the
  // baked one and lists legion alone, so no row reads the real GitHub.
  async function world(extra) {
    const legion = repo([{ a: "1" }, { a: "2" }]);
    const e = toolEnv({
      CODEGRAPH_BASES_MANAGER_URL: api.url,
      CODEGRAPH_BASES_GITHUB_API: api.url,
      CODEGRAPH_BASES_GITHUB_APP_ID: "5341305",
      CODEGRAPH_BASES_SECRET_MANAGER_API: api.url,
      GIT_CONFIG_COUNT: "1",
      GIT_CONFIG_KEY_0: `url.file://${legion.dir}.insteadOf`,
      GIT_CONFIG_VALUE_0: "https://github.com/cybermonklabs/legion.git",
      ...extra,
    });
    const backend = openBackend(e.CODEGRAPH_BASES_BACKEND, e);
    const put = (bucket, name, value) =>
      backend.upload(
        bucket,
        name,
        { data: Buffer.from(JSON.stringify(value)) },
        { ifGenerationMatch: 0 }
      );
    await put("west", SOURCES_NAME, { revision: 2, sources: [LEGION] });
    const { hash } = readEngine(engineRoot(e), e);
    const index = { entries: [{ commit: legion.commits[0] }], withdrawn: [], retired: [] };
    await put("west", indexName(LEGION.repo, LEGION.repositoryId, hash), index);
    await put("central", indexName(LEGION.repo, LEGION.repositoryId, hash), index);
    return { e, tip: legion.commits[1] };
  }

  test("reads the buckets' newer list, the tip and both indexes, creates the tip's Job, and creates nothing on a rerun", async () => {
    const { e, tip } = await world({
      CODEGRAPH_BASES_METADATA: "",
      CODEGRAPH_BASES_METADATA_HOSTS: api.url.replace("http://", ""),
    });
    const first = await runTool(ARGS, e);
    assert.equal(first.code, 0, JSON.stringify(first.lines));
    const name = `cgb-${LEGION.repositoryId}-${tip}`;
    const fields = ["event", "repo", "job", "repositories", "created", "errors"];
    assert.deepEqual(
      first.lines.map((line) =>
        Object.fromEntries(fields.filter((f) => f in line).map((f) => [f, line[f]]))
      ),
      [
        { event: "created", repo: LEGION.repo, job: name },
        { event: "pass", repositories: 1, created: 1, errors: 0 },
      ]
    );
    const built = jobs.get(name).spec.template.spec.containers[0].args;
    assert.deepEqual(built.slice(0, 7), [
      "build",
      "--repo",
      LEGION.repo,
      "--repository-id",
      "1146927990",
      "--branch",
      "main",
    ]);
    assert.equal(built[built.indexOf("--production-buckets") + 1], "west,central");

    const second = await runTool(ARGS, e);
    assert.equal(second.code, 0);
    assert.deepEqual(
      second.lines.map((line) => line.event),
      ["exists", "pass"]
    );
    assert.equal(jobs.size, 1);
    assert.ok(
      api.seen.some((r) => r.url === "/repositories/1146927990"),
      "the pass resolved the listed ID on GitHub before it created the Job"
    );
  });

  test("with no token for the manager it creates nothing, logs the Job list unreadable and exits 1", async () => {
    // git alone on PATH: no gcloud to fall back on.
    const gitDir = execFileSync("git", ["--exec-path"], { encoding: "utf8" }).trim();
    const { e } = await world({ CODEGRAPH_BASES_METADATA: "off", PATH: gitDir });
    const held = jobs.size;
    const { code, lines } = await runTool(ARGS, e);
    assert.equal(code, 1);
    assert.deepEqual(
      lines.map((line) => line.event),
      ["jobs-unreadable", "pass"]
    );
    assert.equal(jobs.size, held);
  });
});
