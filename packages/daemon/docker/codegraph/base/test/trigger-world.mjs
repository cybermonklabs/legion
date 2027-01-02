// Shared scaffolding of the trigger's rows: a fake manager (the Kubernetes Jobs API with a fake clock, UIDs, TTL
// expiry and a runner for active Jobs), a fake GitHub (local repositories behind git's insteadOf, with a log of each
// git and agent-secrets call the trigger makes) and a second fake engine.
import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import crypto from "node:crypto";
import fs from "node:fs";
import http from "node:http";
import path from "node:path";
import { readEngine } from "../lib/engine.mjs";
import { createFileBackend } from "../lib/file-backend.mjs";
import { indexName, objectNames } from "../lib/model.mjs";
import { readJson, updateJson } from "../lib/store.mjs";
import { parseWithdrawArgs } from "../lib/withdraw.mjs";
import {
  ATTEMPT_LABEL,
  createIndexReader,
  createKube,
  createTrigger,
  createWithdrawnReader,
  ENGINE_ANNOTATION,
  jobName,
  readHead,
} from "../trigger.mjs";
import { BUILDER } from "./flow-helpers.mjs";
import { FAKE_ENGINE, TOOL, tmpdir, env as toolEnv, writeConfig } from "./helpers.mjs";

export const LEGION = {
  repositoryId: 1146927990,
  repo: "github.com/cybermonklabs/legion",
  defaultBranch: "main",
};
export const INFRA = {
  repositoryId: 1418087578,
  repo: "github.com/theorem-labs/agent-infra",
  defaultBranch: "main",
};
export const BUCKETS = { west: "west", central: "central" };
export const image = (digit) => `ghcr.io/cybermonklabs/legion-worker@sha256:${digit.repeat(64)}`;
export const ENGINE_A = {
  hash: readEngine(FAKE_ENGINE, {}).hash,
  image: image("a"),
  root: FAKE_ENGINE,
};

const GIT_ENV = {
  GIT_CONFIG_NOSYSTEM: "1",
  GIT_CONFIG_GLOBAL: "/dev/null",
  GIT_AUTHOR_NAME: "t",
  GIT_AUTHOR_EMAIL: "t@example.invalid",
  GIT_COMMITTER_NAME: "t",
  GIT_COMMITTER_EMAIL: "t@example.invalid",
};

// A second fake engine: the first with another CLI version, so another engine hash.
export function secondEngine() {
  const root = tmpdir("cgb-engine.");
  fs.cpSync(FAKE_ENGINE, root, { recursive: true });
  const file = path.join(root, "package.json");
  fs.writeFileSync(
    file,
    JSON.stringify({ ...JSON.parse(fs.readFileSync(file)), version: "1.6.5" })
  );
  return { hash: readEngine(root, {}).hash, image: image("b"), root };
}

export function fakeClock(start = Date.parse("2027-01-02T00:00:00Z")) {
  return {
    t: start,
    now() {
      return this.t;
    },
    set(t) {
      this.t = t;
    },
  };
}

const finishedType = (job) =>
  (job.status?.conditions ?? []).find(
    (c) => c.status === "True" && (c.type === "Complete" || c.type === "Failed")
  )?.type;

// The manager's Jobs API in builds: list by label equality in pages of pageSize, create (201, 409 for a held name,
// nothing stored for dryRun=All). created holds every Job made, in order, with its UID and its outcome once run.
export async function fakeManager({ clock, pageSize = 2 }) {
  const jobs = new Map();
  const created = [];
  const server = http.createServer(async (req, res) => {
    let body = "";
    for await (const chunk of req) body += chunk;
    const url = new URL(req.url, "http://manager");
    const reply = (status, json) => {
      res.writeHead(status, { "content-type": "application/json" });
      res.end(JSON.stringify(json));
    };
    if (url.pathname !== "/apis/batch/v1/namespaces/builds/jobs") return reply(404, {});
    if (req.method === "GET") {
      const want = (url.searchParams.get("labelSelector") ?? "")
        .split(",")
        .filter(Boolean)
        .map((term) => term.split("="));
      const all = [...jobs.values()]
        .filter((job) => want.every(([key, value]) => job.metadata.labels?.[key] === value))
        .sort((a, b) => a.metadata.name.localeCompare(b.metadata.name));
      const from = Number(url.searchParams.get("continue") || 0);
      const more = from + pageSize < all.length;
      return reply(200, {
        items: all.slice(from, from + pageSize),
        metadata: more ? { continue: String(from + pageSize) } : {},
      });
    }
    if (req.method === "POST") {
      const job = JSON.parse(body);
      if (url.searchParams.get("dryRun") === "All") return reply(201, job);
      if (jobs.has(job.metadata.name)) return reply(409, { reason: "AlreadyExists" });
      job.metadata.uid = crypto.randomUUID();
      job.metadata.creationTimestamp = new Date(clock.now()).toISOString();
      job.status = {};
      jobs.set(job.metadata.name, job);
      created.push({ name: job.metadata.name, uid: job.metadata.uid, job });
      return reply(201, job);
    }
    return reply(405, {});
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  return {
    url: `http://127.0.0.1:${server.address().port}`,
    jobs,
    created,
    close: () => new Promise((resolve) => server.close(resolve)),
    active: () => [...jobs.values()].filter((job) => !finishedType(job)),
    remove(name) {
      jobs.delete(name);
    },
    // Runs every active Job at once: runner(job) answers "Complete" or "Failed".
    async run(runner) {
      const ran = await Promise.all(
        [...jobs.values()]
          .filter((job) => !finishedType(job))
          .map(async (job) => {
            const type = await runner(job);
            job.status = {
              conditions: [{ type, status: "True" }],
              completionTime: new Date(clock.now()).toISOString(),
            };
            return { name: job.metadata.name, type };
          })
      );
      return ran;
    },
    // Deletes each finished Job whose ttlSecondsAfterFinished has passed, as the TTL controller does.
    expire() {
      for (const [name, job] of jobs) {
        const done = job.status?.completionTime;
        if (done && Date.parse(done) + job.spec.ttlSecondsAfterFinished * 1000 <= clock.now())
          jobs.delete(name);
      }
    },
    outcome: (uid) => {
      const made = created.find((c) => c.uid === uid);
      return made ? (finishedType(made.job) ?? "active") : "unknown";
    },
  };
}

function realGit() {
  for (const dir of (process.env.PATH ?? "").split(":")) {
    const file = path.join(dir, "git");
    if (dir && fs.existsSync(file)) return file;
  }
  throw new Error("no git on PATH");
}

// A fake GitHub: each repository's https URL reads a local repository through git's insteadOf, and a git and an
// agent-secrets on PATH log their arguments (agent-secrets also AGENT_SECRETS_URL) before they run. asks() reads
// and clears the log: one array of arguments per call, agent-secrets' led by "agent-secrets".
export function fakeGitHub(repos) {
  const dir = tmpdir("cgb-github.");
  const bin = path.join(dir, "bin");
  fs.mkdirSync(bin);
  const log = path.join(dir, "asks.log");
  fs.writeFileSync(log, "");
  fs.writeFileSync(
    path.join(bin, "git"),
    `#!/bin/sh\n{ for a in "$@"; do printf '%s\\t' "$a"; done; printf '\\n'; } >> "$FAKE_GITHUB_LOG"\nexec '${realGit()}' "$@"\n`,
    { mode: 0o755 }
  );
  fs.writeFileSync(
    path.join(bin, "agent-secrets"),
    `#!/bin/sh\n{ printf 'agent-secrets\\t%s\\t' "\${AGENT_SECRETS_URL:-}"; for a in "$@"; do printf '%s\\t' "$a"; done; printf '\\n'; } >> "$FAKE_GITHUB_LOG"\n[ -z "\${FAKE_SECRETS_EXIT:-}" ] || exit "$FAKE_SECRETS_EXIT"\nwhile [ "$#" -gt 0 ] && [ "$1" != "--" ]; do shift; done\nshift\nexec "$@"\n`,
    { mode: 0o755 }
  );
  const entries = Object.entries(repos);
  const env = {
    PATH: `${bin}:${process.env.PATH}`,
    FAKE_GITHUB_LOG: log,
    GIT_CONFIG_NOSYSTEM: "1",
    GIT_CONFIG_GLOBAL: "/dev/null",
    GIT_CONFIG_COUNT: String(entries.length),
  };
  for (const [i, [repo, dir]] of entries.entries()) {
    env[`GIT_CONFIG_KEY_${i}`] = `url.file://${dir}.insteadOf`;
    env[`GIT_CONFIG_VALUE_${i}`] = `https://${repo}.git`;
  }
  return {
    env,
    asks() {
      const text = fs.readFileSync(log, "utf8");
      fs.writeFileSync(log, "");
      return text
        .split("\n")
        .filter(Boolean)
        .map((line) => line.split("\t").slice(0, -1));
    },
  };
}

export function gitIn(dir, args, date) {
  return execFileSync("git", ["-C", dir, ...args], {
    encoding: "utf8",
    env: {
      ...process.env,
      ...GIT_ENV,
      ...(date ? { GIT_AUTHOR_DATE: date, GIT_COMMITTER_DATE: date } : {}),
    },
    stdio: ["ignore", "pipe", "pipe"],
  }).trim();
}

// GitHub's side of a repository: one repository whose checked-out branch is its default branch (HEAD).
// commit(files, branch) makes one commit on branch, a minute after the one before; setDefault(branch) checks out
// branch, so HEAD names it.
export function origin() {
  const dir = tmpdir("cgb-origin.");
  gitIn(dir, ["init", "--quiet", "--initial-branch=main", "--template="]);
  let minute = 0;
  let current = "main";
  const checkout = (branch) => {
    if (branch === current) return;
    const exists = gitIn(dir, ["branch", "--list", branch]) !== "";
    gitIn(dir, ["checkout", "--quiet", ...(exists ? [] : ["-b"]), branch]);
    current = branch;
  };
  return {
    dir,
    commit(files, branch = current) {
      const back = current;
      checkout(branch);
      for (const [name, body] of Object.entries(files))
        fs.writeFileSync(path.join(dir, name), body);
      gitIn(dir, ["add", "-A"]);
      gitIn(dir, ["commit", "--quiet", "-m", `c${minute}`], `@${1767225600 + minute++ * 60} +0000`);
      const made = gitIn(dir, ["rev-parse", "HEAD"]);
      checkout(back);
      return made;
    },
    setDefault(branch) {
      checkout(branch);
    },
  };
}

// The trigger as one CronJob run makes it, over the fake manager: each piece may be replaced (a variant).
export function triggerOver({
  sources,
  engines,
  manager,
  backend,
  env,
  log = () => {},
  readTip,
  newestUsable,
  kube,
  withdrawals,
  withdrawImage,
}) {
  return createTrigger({
    sources,
    engines: engines.map(({ hash, image }) => ({ hash, image })),
    productionBuckets: BUCKETS,
    readTip: readTip ?? ((source) => readHead({ repo: source.repo, env })),
    newestUsable: newestUsable ?? createIndexReader({ backend, readJson }),
    withdrawn: createWithdrawnReader({ backend }),
    kube: kube ?? createKube({ endpoint: manager.url, token: async () => "manager-token" }),
    log,
    withdrawals,
    withdrawImage,
  });
}

// Kubernetes' expansion of a container's command and args (k8s.io/kubernetes third_party/forked/golang/expansion,
// documented in "Define a Command and Arguments for a Container"): $(NAME) becomes the value of the container's variable
// NAME when it has one and stays as written when it has none, $$ becomes $, and any other $ stays with the character
// after it.
export function kubeExpand(text, variables) {
  let out = "";
  for (let i = 0; i < text.length; i++) {
    if (text[i] !== "$" || i + 1 >= text.length) {
      out += text[i];
      continue;
    }
    const next = text[i + 1];
    const close = next === "(" ? text.indexOf(")", i + 2) : -1;
    if (close >= 0) {
      const name = text.slice(i + 2, close);
      out += Object.hasOwn(variables, name) ? variables[name] : `$(${name})`;
      i = close;
    } else {
      out += next === "$" ? "$" : `$${next}`;
      i++;
    }
  }
  return out;
}

// The arguments the pod of job's one container receives: each arg as kubeExpand reads it, with the container's
// variables, whose field references read the Job's UID, its name and the builds namespace.
export function argsAsRun(job) {
  const [container] = job.spec.template.spec.containers;
  const fields = {
    "metadata.uid": job.metadata.uid ?? "00000000-0000-4000-8000-000000000000",
    "metadata.namespace": job.metadata.namespace,
    "metadata.labels['batch.kubernetes.io/job-name']": job.metadata.name,
    "spec.serviceAccountName": job.spec.template.spec.serviceAccountName,
  };
  const variables = Object.fromEntries(
    (container.env ?? []).map((variable) => [
      variable.name,
      variable.value ?? fields[variable.valueFrom.fieldRef.fieldPath],
    ])
  );
  return container.args.map((arg) => kubeExpand(arg, variables));
}

// What a withdrawal Job withdraws, as codegraph-base withdraw's own parser (parseWithdrawArgs) reads the arguments its
// pod receives, and its attempt label: { engine, generation or commit, attempt }. A refusal of the parser throws, and
// so does any engine count but one.
export function withdrawalMade(job) {
  const [command, ...args] = argsAsRun(job);
  assert.equal(command, "withdraw");
  const opts = parseWithdrawArgs(args);
  assert.equal(opts.engines.length, 1, "a withdrawal Job names one engine");
  const target =
    opts.generation === undefined ? { commit: opts.commit } : { generation: opts.generation };
  return {
    engine: opts.engines[0],
    ...target,
    attempt: Number(job.metadata.labels[ATTEMPT_LABEL]),
  };
}

// Runs a withdrawal Job as its pod would: codegraph-base withdraw with the arguments the pod receives, as the builder's
// account, over the file:// buckets.
export function withdrawRunner({ buckets, env }) {
  return (job) =>
    new Promise((resolve) => {
      const child = spawn(
        process.execPath,
        [
          "--disable-warning=ExperimentalWarning",
          TOOL,
          ...argsAsRun(job),
          "--backend",
          `file://${buckets}`,
        ],
        { env: { ...env, CODEGRAPH_BASES_TEST_IDENTITY: BUILDER }, stdio: "ignore" }
      );
      child.on("close", (code) => resolve(code === 0 ? "Complete" : "Failed"));
    });
}

// Runs a builder Job as its pod would: codegraph-base build with the arguments the pod receives, as the builder's
// account, with the engine its image names, the file:// buckets and the origin. The Job's --workdir is the pod's; this
// one is a directory here.
export function builderRunner({ engines, buckets, origin: source, env }) {
  const roots = Object.fromEntries(engines.map((engine) => [engine.image, engine.root]));
  return (job) => {
    const [container] = job.spec.template.spec.containers;
    const root = roots[container.image];
    if (!root) throw new Error(`no engine for image ${container.image}`);
    const args = argsAsRun(job);
    args[args.indexOf("--workdir") + 1] = tmpdir("cgb-scratch.");
    args.push(
      "--backend",
      `file://${buckets}`,
      "--source-url",
      `file://${source}`,
      "--job",
      job.metadata.name,
      "--pod-uid",
      job.metadata.uid
    );
    return new Promise((resolve) => {
      const child = spawn(
        process.execPath,
        ["--disable-warning=ExperimentalWarning", TOOL, ...args],
        {
          env: {
            ...env,
            CODEGRAPH_BASES_TEST_IDENTITY: BUILDER,
            CODEGRAPH_BASE_ENGINE_ROOT: root,
            CODEGRAPH_BASE_CLI: path.join(root, "libexec", "codegraph"),
          },
          stdio: "ignore",
        }
      );
      child.on("close", (code) => resolve(code === 0 ? "Complete" : "Failed"));
    });
  };
}

// A stand-in for the builder's publish: both objects and an index entry of commit in bucket, as build writes them, at
// generation (a new one when not given).
export async function publishEntry(
  backend,
  bucket,
  source,
  engine,
  commit,
  runSequence,
  generation = crypto.randomUUID()
) {
  const names = objectNames(source.repo, source.repositoryId, engine, generation);
  const manifest = await backend.upload(
    bucket,
    names.manifest,
    { data: Buffer.from("{}\n") },
    { ifGenerationMatch: 0 }
  );
  const database = await backend.upload(
    bucket,
    names.database,
    { data: Buffer.from("db") },
    { ifGenerationMatch: 0 }
  );
  await updateJson(backend, bucket, names.index, (current) => {
    const index = current ?? { entries: [], withdrawn: [], retired: [] };
    return {
      ...index,
      entries: [
        ...index.entries,
        {
          commit,
          generation,
          runSequence,
          manifest: { object: names.manifest, objectGeneration: manifest.generation },
          database: { object: names.database, objectGeneration: database.generation },
          withdrawn: false,
        },
      ],
    };
  });
  return generation;
}

// The newest index entry of (source, engine) in bucket, usable or not.
export async function newestListed(backend, bucket, source, engine) {
  const index = await readJson(
    backend,
    bucket,
    indexName(source.repo, source.repositoryId, engine)
  );
  return index?.value.entries.at(-1) ?? null;
}

// c-r4-chains: legion with two engines, a fake GitHub, the fake manager running each Job with the real builder, and
// a file:// bucket pair. Each arm throws an AssertionError whose message starts with the arm's label. A variant
// replaces one piece: newestUsable({ backend }), readTip({ env }) or runner({ runner, backend }) (a wrapper of the
// real runner).
export async function chain({ newestUsable, readTip, runner: wrapRunner } = {}) {
  const clock = fakeClock();
  const manager = await fakeManager({ clock });
  try {
    const engines = [ENGINE_A, secondEngine()];
    const legion = origin();
    let tip = legion.commit({ "a.ts": "a1\n", "b.py": "b1\n" });
    const github = fakeGitHub({ [LEGION.repo]: legion.dir });
    const home = tmpdir("cgb-chain.");
    const e = toolEnv({
      CODEGRAPH_BASE_CONFIG: writeConfig(home, { revision: 1, sources: [LEGION] }),
    });
    const buckets = e.CODEGRAPH_BASES_BACKEND.slice("file://".length);
    fs.mkdirSync(buckets, { recursive: true });
    const backend = createFileBackend(buckets);
    const triggerEnv = { HOME: home, ...github.env };
    const real = builderRunner({ engines, buckets, origin: legion.dir, env: e });
    const runner = wrapRunner ? wrapRunner({ runner: real, backend }) : real;
    const usable = createIndexReader({ backend, readJson });
    const url = `https://${LEGION.repo}.git`;
    const arm = async (label, fn) => {
      try {
        await fn();
      } catch (error) {
        error.message = `arm ${label}: ${error.message}`;
        throw error;
      }
    };
    const pass = async () => {
      const before = manager.created.length;
      await triggerOver({
        sources: [LEGION],
        engines,
        manager,
        backend,
        env: triggerEnv,
        readTip: readTip?.({ env: triggerEnv }),
        newestUsable: newestUsable?.({ backend }),
      }).tick();
      assert.deepEqual(
        github.asks(),
        [["ls-remote", "--symref", url, "HEAD"]],
        "each pass asks GitHub only for the default branch tip"
      );
      return manager.created.slice(before).map((made) => made.job);
    };
    const lists = async (commit, regions = ["west", "central"], which = engines) => {
      for (const bucket of regions)
        for (const engine of which)
          assert.equal(
            (await usable(bucket, LEGION, engine.hash))?.commit,
            commit,
            `${bucket} lists a usable base of engine ${engine.hash.slice(0, 8)} at ${commit.slice(0, 8)}`
          );
    };
    const names = (commit, attempt, which = engines) =>
      which.map((engine) =>
        jobName({ repositoryId: LEGION.repositoryId, engine: engine.hash, commit, attempt })
      );
    const central = path.join(buckets, BUCKETS.central);

    await arm("1", async () => {
      const made = await pass();
      assert.deepEqual(
        made.map((job) => job.metadata.name),
        names(tip, 1),
        "a tip ahead of both buckets gets one Job of each engine, named for repository, engine and commit"
      );
      assert.notEqual(made[0].metadata.name, made[1].metadata.name);
    });
    await arm("2", async () => {
      assert.deepEqual(await pass(), [], "a pass while those Jobs exist creates no Job");
      await manager.run(runner);
      await lists(tip);
    });
    await arm("3", async () => {
      fs.renameSync(central, `${central}.held`);
      fs.writeFileSync(central, "every us-central1 write fails");
      tip = legion.commit({ "a.ts": "a2\n" });
      assert.deepEqual(
        (await pass()).map((job) => job.metadata.name),
        names(tip, 1)
      );
      await manager.run(runner);
      await lists(tip, ["west"]);
    });
    await arm("4", async () => {
      fs.rmSync(central);
      fs.renameSync(`${central}.held`, central);
      assert.deepEqual(
        (await pass()).map((job) => job.metadata.name),
        names(tip, 2),
        "after the restore a pass makes the next attempt"
      );
      await manager.run(runner);
      assert.deepEqual(await pass(), [], "the second pass after the restore creates nothing");
      await lists(tip);
    });
    await arm("5a", async () => {
      const [earlier] = names(tip, 2, [ENGINE_A]);
      assert.ok(manager.jobs.has(earlier), "the earlier Job of the tip still exists");
      const entry = await newestListed(backend, "west", LEGION, ENGINE_A.hash);
      assert.equal(entry.commit, tip);
      await backend.remove("west", entry.database.object, {
        generation: entry.database.objectGeneration,
      });
      assert.deepEqual(
        (await pass()).map((job) => job.metadata.name),
        names(tip, 3, [ENGINE_A]),
        "a later pass rebuilds the tip whose newest entry lost an object"
      );
      await manager.run(runner);
    });
    await arm("5b", async () => {
      await lists(tip, ["west", "central"], [ENGINE_A]);
    });
    await arm("6", async () => {
      const next = legion.commit({ "c.go": "c1\n" }, "trunk");
      legion.setDefault("trunk");
      const made = await pass();
      assert.deepEqual(
        made.map((job) => job.metadata.name),
        names(next, 1),
        "the next pass builds the new default branch's tip"
      );
      for (const job of made) {
        const args = job.spec.template.spec.containers[0].args;
        assert.equal(args[args.indexOf("--branch") + 1], "trunk");
      }
      await manager.run(runner);
      await lists(next);
    });
  } finally {
    await manager.close();
  }
}

export { createFileBackend, ENGINE_ANNOTATION };
