// withdraw: marks a generation, or every generation of a commit, withdrawn in each bucket's index (INFRA-6812 R20).
// It writes as the builder, the only writer of the base buckets: it refuses unless the metadata server names the
// builder's account (production pair) or the builder's test identity (test pair). In production the trigger runs it
// in a Job from a reviewed agent-infra config entry, so that entry is the record of who asked.
//
//   withdraw --repo github.com/<o>/<n> --repository-id <id> --engine <hash> [--engine <hash>...]
//            (--generation <uuid> | --commit <40 hex>) (--production-buckets|--test-buckets) <w>,<c>
//            --reason <text> [--requested-by <who>] [--backend file://<dir>]
//
// --commit also writes v1/<repo>/repositories/<id>/withdrawn-commits/<commit>.json, which makes the trigger and the
// builder skip that commit (a sensitive tree); a generation mark alone lets the trigger build the commit again as a
// new generation (R4). In each bucket the mark the builder reads goes first: the commit's object for --commit, the
// generation's record (engines/<hash>/withdrawals/<generation>.json) for --generation, then the index. The builder
// reads those marks again at each attempt of its index compare-and-swap. The index then gets a tombstone, also where
// no index or no entry of the target exists yet: the generation in `withdrawn`, or the commit in `withdrawnCommits`.
// So the index object changes under a builder whose mark check ran before the mark, its conditional write fails, and
// its retry reads the mark: a builder that was already running publishes nothing over it. A bucket whose index update
// failed keeps its mark: run the command again (it changes nothing that holds). Each bucket stands alone: a failure in
// one never holds the other, and it reports only the operation and a stable code, never storage text. Exit 0 every
// bucket holds the mark, 1 a bucket failed, 3 refused (identity or bucket role), 2 usage error.
import http from "node:http";
import { BUILDER_IDENTITY, TEST_BUILDER_IDENTITY } from "./identity.mjs";
import { indexWithdrawals } from "./marks.mjs";
import { emptyIndex, indexName, ROLE_NAME, validEngineHash, validGeneration } from "./model.mjs";
import { openBackend, PreconditionFailed, readJson, updateJson } from "./store.mjs";

export const BUILDER_ACCOUNT = BUILDER_IDENTITY;
export const TEST_ACCOUNT = TEST_BUILDER_IDENTITY;
const COMMIT = /^[0-9a-f]{40}$/;

class Usage extends Error {}

export function parseWithdrawArgs(args) {
  const opts = { engines: [] };
  for (let i = 0; i < args.length; i++) {
    const flag = args[i];
    const value = () => {
      if (i + 1 >= args.length) throw new Usage(`${flag} needs a value`);
      return args[++i];
    };
    if (flag === "--repo") opts.repo = value();
    else if (flag === "--repository-id") opts.repositoryId = Number(value());
    else if (flag === "--engine") opts.engines.push(value());
    else if (flag === "--generation") opts.generation = value();
    else if (flag === "--commit") opts.commit = value();
    else if (flag === "--reason") opts.reason = value();
    else if (flag === "--requested-by") opts.requestedBy = value();
    else if (flag === "--backend") opts.backend = value();
    else if (flag === "--production-buckets" || flag === "--test-buckets") {
      if (opts.role) throw new Usage("name one bucket pair");
      opts.role = flag === "--production-buckets" ? "production" : "test";
      const pair = value().split(",");
      if (pair.length !== 2 || !pair[0] || !pair[1] || pair[0] === pair[1])
        throw new Usage(`${flag} takes <us-west1 bucket>,<us-central1 bucket>`);
      opts.buckets = pair;
    } else throw new Usage(`unknown argument at position ${i + 1}`);
  }
  if (!opts.role) throw new Usage("name the bucket pair: --production-buckets or --test-buckets");
  if (opts.engines.length === 0 || !opts.engines.every(validEngineHash))
    throw new Usage("--engine takes a 64-hex engine hash");
  if (Boolean(opts.generation) === Boolean(opts.commit))
    throw new Usage("name one of --generation and --commit");
  if (opts.generation && !validGeneration(opts.generation))
    throw new Usage("--generation takes a generation UUID");
  if (opts.commit && !COMMIT.test(opts.commit)) throw new Usage("--commit takes 40 lowercase hex");
  if (!opts.reason?.trim()) throw new Usage("--reason is required: it is the record of why");
  indexName(opts.repo, opts.repositoryId, opts.engines[0]);
  return opts;
}

// The account of the metadata server's default service account, or "". With the file:// backend alone (tests and
// measurement Jobs) CODEGRAPH_BASES_TEST_IDENTITY stands in for it, as it does for build.
export async function writerAccount(env, backendSpec) {
  if (backendSpec?.startsWith("file://") && env.CODEGRAPH_BASES_TEST_IDENTITY)
    return env.CODEGRAPH_BASES_TEST_IDENTITY;
  if (env.CODEGRAPH_BASES_METADATA === "off") return "";
  const host = env.GCE_METADATA_HOST || "metadata.google.internal";
  return new Promise((resolve) => {
    const req = http.get(
      {
        host: host.split(":")[0],
        port: Number(host.split(":")[1] || 80),
        path: "/computeMetadata/v1/instance/service-accounts/default/email",
        headers: { "Metadata-Flavor": "Google" },
        timeout: 1500,
      },
      (res) => {
        let body = "";
        res.on("data", (c) => (body += c));
        res.on("end", () => resolve(res.statusCode === 200 ? body.trim() : ""));
      }
    );
    req.on("timeout", () => req.destroy());
    req.on("error", () => resolve(""));
  });
}

export function allowedAccounts(role) {
  return role === "production" ? [BUILDER_ACCOUNT] : [TEST_ACCOUNT, BUILDER_ACCOUNT];
}

export function withdrawnCommitName(repo, repositoryId, commit) {
  const prefix = indexName(repo, repositoryId, "0".repeat(64)).replace(
    /engines\/0{64}\/index\.json$/,
    ""
  );
  if (!COMMIT.test(commit)) throw new Error("invalid commit");
  return `${prefix}withdrawn-commits/${commit}.json`;
}

function withdrawalRecordName(repo, repositoryId, engineHash, generation) {
  return indexName(repo, repositoryId, engineHash).replace(
    /index\.json$/,
    `withdrawals/${generation}.json`
  );
}

// Whether bucket's index of (repo, repositoryId, engineHash) withdraws generation: the trigger's test that a withdrawal
// it was asked for is done there.
export async function generationWithdrawn(
  backend,
  bucket,
  repo,
  repositoryId,
  engineHash,
  generation
) {
  const got = await readJson(backend, bucket, indexName(repo, repositoryId, engineHash));
  return Boolean(got) && indexWithdrawals(got.value).has(generation);
}

// Whether a commit-level mark exists in bucket: the trigger creates no builder Job for that commit, and the builder
// refuses it.
export async function commitWithdrawn(backend, bucket, repo, repositoryId, commit) {
  return Boolean(await backend.stat(bucket, withdrawnCommitName(repo, repositoryId, commit)));
}

// Whether bucket holds the record of a withdrawal of generation: the builder publishes no entry of it there.
export async function generationRecorded(
  backend,
  bucket,
  repo,
  repositoryId,
  engineHash,
  generation
) {
  return Boolean(
    await backend.stat(bucket, withdrawalRecordName(repo, repositoryId, engineHash, generation))
  );
}

// The stable code of a failed storage operation: the HTTP status, the system error code, or the kind of fault.
function failureCode(error) {
  if (error instanceof PreconditionFailed) return "precondition";
  if (Number.isInteger(error?.status)) return `http-${error.status}`;
  if (error instanceof SyntaxError) return "invalid-json";
  if (typeof error?.code === "string" && /^E[A-Z0-9]+$/.test(error.code)) return error.code;
  return "error";
}

async function createOnce(backend, bucket, name, value) {
  try {
    const put = await backend.upload(
      bucket,
      name,
      { data: Buffer.from(`${JSON.stringify(value)}\n`) },
      { ifGenerationMatch: 0 }
    );
    return put.generation;
  } catch (error) {
    if (error instanceof PreconditionFailed) return null;
    throw error;
  }
}

export async function withdraw(opts, env = process.env) {
  const spec = opts.backend || env.CODEGRAPH_BASES_BACKEND || "gcs";
  const account = await writerAccount(env, spec);
  if (!allowedAccounts(opts.role).includes(account))
    return {
      code: 3,
      result: {
        state: "refused",
        reason: `withdraw writes as the builder: this identity (${account || "none"}) is not ${allowedAccounts(opts.role).join(" or ")}`,
      },
    };
  const backend = openBackend(spec, env);
  const record = {
    reason: opts.reason,
    requestedBy: opts.requestedBy ?? null,
    by: account,
    at: new Date().toISOString(),
  };
  const buckets = [];
  let failed = false;
  let refused = false;
  for (const bucket of opts.buckets) {
    let operation = "role";
    try {
      const role = await readJson(backend, bucket, ROLE_NAME);
      if (role?.value?.role !== opts.role) {
        refused = true;
        const named = role?.value?.role;
        const shown =
          named === undefined ? "none" : ["production", "test"].includes(named) ? named : "other";
        buckets.push({ bucket, state: "refused", reason: `role ${shown}` });
        continue;
      }
      operation = "mark";
      if (opts.commit)
        await createOnce(
          backend,
          bucket,
          withdrawnCommitName(opts.repo, opts.repositoryId, opts.commit),
          {
            commit: opts.commit,
            ...record,
          }
        );
      else
        for (const engineHash of opts.engines)
          await createOnce(
            backend,
            bucket,
            withdrawalRecordName(opts.repo, opts.repositoryId, engineHash, opts.generation),
            { generation: opts.generation, commit: null, ...record }
          );
      for (const engineHash of opts.engines) {
        const name = indexName(opts.repo, opts.repositoryId, engineHash);
        let marked = [];
        operation = "index";
        const put = await updateJson(backend, bucket, name, (current) => {
          const index = current ?? emptyIndex(null);
          const entries = index.entries ?? [];
          const targets = opts.generation
            ? [opts.generation]
            : entries.filter((e) => e.commit === opts.commit).map((e) => e.generation);
          const withdrawn = new Set(index.withdrawn ?? []);
          const commits = new Set(index.withdrawnCommits ?? []);
          const changed =
            !current ||
            targets.some((g) => !withdrawn.has(g)) ||
            entries.some((e) => targets.includes(e.generation) && !e.withdrawn) ||
            (opts.commit && !commits.has(opts.commit));
          marked = targets;
          if (!changed) return undefined;
          for (const g of targets) withdrawn.add(g);
          if (opts.commit) commits.add(opts.commit);
          const next = {
            ...index,
            entries: entries.map((e) =>
              targets.includes(e.generation) ? { ...e, withdrawn: true } : e
            ),
            withdrawn: [...withdrawn],
          };
          if (commits.size) next.withdrawnCommits = [...commits];
          return next;
        });
        operation = "record";
        for (const generation of marked)
          await createOnce(
            backend,
            bucket,
            withdrawalRecordName(opts.repo, opts.repositoryId, engineHash, generation),
            { generation, commit: opts.commit ?? null, ...record }
          );
        buckets.push({
          bucket,
          engineHash,
          state: put.written ? "marked" : "already",
          generations: marked,
          indexGeneration: put.generation,
          markedAt: put.written ? new Date().toISOString() : undefined,
        });
      }
    } catch (error) {
      failed = true;
      buckets.push({ bucket, state: "failed", operation, code: failureCode(error) });
    }
  }
  const code = refused ? 3 : failed ? 1 : 0;
  return { code, result: { state: code === 0 ? "withdrawn" : "incomplete", by: account, buckets } };
}

export async function main(args, env = process.env) {
  let opts;
  try {
    opts = parseWithdrawArgs(args);
  } catch (error) {
    process.stderr.write(`codegraph-base withdraw: ${error.message}\n`);
    return 2;
  }
  const { code, result } = await withdraw(opts, env);
  process.stdout.write(`${JSON.stringify(result)}\n`);
  if (code === 3) process.stderr.write(`codegraph-base withdraw: ${result.reason ?? "refused"}\n`);
  return code;
}
