// Rows for the builder's source: which repository a build is for (the list entry of its ID, confirmed by GitHub
// before any clone), the broker request for a private repository's credential, and what the builder prints when Git
// fails (review finding H8).
import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import fs from "node:fs";
import http from "node:http";
import path from "node:path";
import { test } from "node:test";
import { createFileBackend } from "../lib/file-backend.mjs";
import { indexName } from "../lib/model.mjs";
import { BUILDER, bucketsOf, HISTORY, ID, REPO } from "./flow-helpers.mjs";
import { git, repo, env as rowEnv, run, TOOL, tmpdir } from "./helpers.mjs";

// A row's environment, run as the builder's account with a file:// backend (c-r10).
function env(extra = {}) {
  return rowEnv({ CODEGRAPH_BASES_TEST_IDENTITY: BUILDER, ...extra });
}

const PRIVATE = { repo: "github.com/theorem-labs/agent-infra", id: 1418087578 };

// The tool run as a child without blocking this process, so a server in this process can answer it.
function runAsync(args, environment) {
  return new Promise((resolve) => {
    const child = spawn(
      process.execPath,
      ["--disable-warning=ExperimentalWarning", TOOL, ...args],
      { env: environment, stdio: ["ignore", "pipe", "pipe"] }
    );
    let stdout = "";
    let stderr = "";
    child.stdout.on("data", (c) => (stdout += c));
    child.stderr.on("data", (c) => (stderr += c));
    child.on("close", (code) => {
      let json = null;
      try {
        json = JSON.parse(stdout.trim().split("\n").at(-1));
      } catch {}
      resolve({ code, stdout, stderr, json });
    });
  });
}

// An HTTP server that records each request and answers with answer(request) -> { status, body }.
async function server(answer) {
  const requests = [];
  const srv = http.createServer((req, res) => {
    requests.push({ method: req.method, path: req.url, authorization: req.headers.authorization });
    const { status, body } = answer(req);
    res
      .writeHead(status, { "content-type": "application/json" })
      .end(typeof body === "string" ? body : JSON.stringify(body ?? {}));
  });
  await new Promise((resolve) => srv.listen(0, "127.0.0.1", resolve));
  return {
    url: `http://127.0.0.1:${srv.address().port}`,
    requests,
    close: () => new Promise((resolve) => srv.close(resolve)),
  };
}

// A fake GitHub API whose /repos/<owner>/<name> answers status with { id }.
function githubApi(status, id) {
  return server(() => ({ status, body: status === 200 ? { id, full_name: "x" } : {} }));
}

function buildArgs(
  e,
  { repoName = REPO, id = ID, source, backend = e.CODEGRAPH_BASES_BACKEND, extra = [] }
) {
  return [
    "build",
    "--repo",
    repoName,
    "--repository-id",
    String(id),
    "--branch",
    "main",
    "--test-buckets",
    "west,central",
    ...(backend ? ["--backend", backend] : []),
    ...(source ? ["--source-url", source] : []),
    "--job",
    "cgb-test",
    ...extra,
  ];
}

function empty(dir) {
  return !fs.existsSync(dir) || fs.readdirSync(dir).length === 0;
}

// A stand-in for the broker's client on PATH: it appends its arguments (one per line, then "--end--") to the log, puts
// a JSON object of installations in GITHUB_CODEGRAPH_BASES_READ as a GitHub profile does, and runs the command.
export function stubBroker() {
  const dir = tmpdir("cgb-broker.");
  const log = path.join(dir, "calls.log");
  fs.writeFileSync(
    path.join(dir, "agent-secrets"),
    `#!/bin/sh
for arg in "$@"; do printf '%s\\n' "$arg" >> '${log}'; done
printf -- '--end--\\n' >> '${log}'
while [ "$#" -gt 0 ] && [ "$1" != "--" ]; do shift; done
shift
GITHUB_CODEGRAPH_BASES_READ='{"installations":{"theorem-labs":{"token":"stub-token"}}}' exec "$@"
`,
    { mode: 0o755 }
  );
  return {
    bin: dir,
    calls: () =>
      fs.existsSync(log)
        ? fs
            .readFileSync(log, "utf8")
            .split("--end--\n")
            .filter(Boolean)
            .map((call) => call.split("\n").filter(Boolean))
        : [],
  };
}

function targetsOf(call) {
  return call.flatMap((arg, i) => (arg === "--target" ? [call[i + 1]] : []));
}

test("the broker request for a private repository's credential targets owner/name, with no host", () => {
  const broker = stubBroker();
  const e = env({ PATH: `${broker.bin}:${process.env.PATH}` });
  const { dir, commits } = repo(HISTORY, { origin: `https://${PRIVATE.repo}.git` });
  git(dir, "update-ref", "refs/heads/main", commits[1]);
  const result = run(
    [
      "build",
      "--repo",
      PRIVATE.repo,
      "--repository-id",
      String(PRIVATE.id),
      "--branch",
      "main",
      "--test-buckets",
      "west,central",
      "--backend",
      e.CODEGRAPH_BASES_BACKEND,
      "--source-url",
      `file://${dir}`,
      "--source-broker",
      "https://broker.invalid",
      "--job",
      "cgb-test",
    ],
    e
  );
  assert.equal(result.code, 0, result.stderr);
  assert.equal(result.json.state, "published");
  const calls = broker.calls();
  assert.ok(calls.length > 0, "CONTROL: the build asked the broker");
  for (const call of calls) {
    assert.equal(call[0], "GITHUB_CODEGRAPH_BASES_READ");
    assert.deepEqual(targetsOf(call), ["theorem-labs/agent-infra"]);
  }
});

test("a --source-url without a file:// backend is refused before any bucket, workdir or clone: repository A cannot be built under B's identity", async () => {
  // The review's reproduction: a synthetic repository A, fetched from its own URL, labelled as cybermonklabs/legion.
  const gcs = await server(() => ({ status: 403 }));
  const stub = tmpdir("cgb-gcloud.");
  fs.writeFileSync(path.join(stub, "gcloud"), "#!/bin/sh\necho stub-token\n", { mode: 0o755 });
  try {
    const e = env({
      PATH: `${stub}:${process.env.PATH}`,
      CODEGRAPH_BASES_GCS_ENDPOINT: gcs.url,
    });
    const { dir, commits } = repo(HISTORY, { origin: "https://github.com/example/a.git" });
    git(dir, "update-ref", "refs/heads/main", commits[1]);
    for (const backend of ["gcs", null]) {
      const work = tmpdir("cgb-work.");
      const result = await runAsync(
        buildArgs(e, { source: `file://${dir}`, backend, extra: ["--workdir", work] }),
        e
      );
      assert.equal(result.code, 2, `backend ${backend}: ${result.stderr}`);
      assert.match(result.stderr, /--source-url is for tests with a file:\/\/ backend/);
      assert.ok(empty(work), "no workdir");
    }
    assert.deepEqual(gcs.requests, [], "no request reached the bucket");
  } finally {
    await gcs.close();
  }
});

test("a GitHub API of a test's own is refused without a file:// backend", async () => {
  const gcs = await server(() => ({ status: 403 }));
  const api = await githubApi(200, ID);
  // The builder's account from a metadata server: the switch is for a file:// backend too.
  const metadata = await server(() => ({ status: 200, body: BUILDER }));
  try {
    const e = env({
      CODEGRAPH_BASES_GCS_ENDPOINT: gcs.url,
      CODEGRAPH_BASES_GITHUB_API: api.url,
      CODEGRAPH_BASES_METADATA: "",
      GCE_METADATA_HOST: metadata.url.slice("http://".length),
    });
    delete e.CODEGRAPH_BASES_TEST_IDENTITY;
    const work = tmpdir("cgb-work.");
    const result = await runAsync(buildArgs(e, { backend: "gcs", extra: ["--workdir", work] }), e);
    assert.equal(result.code, 2, result.stderr);
    assert.match(result.stderr, /CODEGRAPH_BASES_GITHUB_API is for tests with a file:\/\/ backend/);
    assert.deepEqual([...gcs.requests, ...api.requests], []);
    assert.ok(empty(work));
  } finally {
    await gcs.close();
    await api.close();
    await metadata.close();
  }
});

test("GitHub must give the listed repository the build's ID before any clone: a wrong ID, a 404 and a 5xx refuse and write nothing", async () => {
  const { dir, commits } = repo(HISTORY);
  git(dir, "update-ref", "refs/heads/main", commits[1]);
  for (const [status, id, reason] of [
    [200, 999, /GitHub names ID 999 for cybermonklabs\/legion, not --repository-id 1146927990/],
    [404, null, /GitHub gave no ID for cybermonklabs\/legion: HTTP 404/],
    [503, null, /GitHub gave no ID for cybermonklabs\/legion: HTTP 503/],
  ]) {
    const api = await githubApi(status, id);
    try {
      const e = env({ CODEGRAPH_BASES_GITHUB_API: api.url });
      const work = tmpdir("cgb-work.");
      const result = await runAsync(
        buildArgs(e, { source: `file://${dir}`, extra: ["--workdir", work] }),
        e
      );
      assert.equal(result.code, 2, `${status}: ${result.stderr}`);
      assert.match(result.stderr, reason);
      assert.ok(empty(work), "no workdir, so no clone");
      assert.ok(empty(bucketsOf(e)), "no bucket object");
      assert.deepEqual(
        api.requests.map((r) => [r.method, r.path, r.authorization]),
        [["GET", "/repos/cybermonklabs/legion", undefined]],
        "one call, with no credential for a public repository"
      );
    } finally {
      await api.close();
    }
  }
  const api = await githubApi(200, ID);
  try {
    const e = env({ CODEGRAPH_BASES_GITHUB_API: api.url });
    const result = await runAsync(buildArgs(e, { source: `file://${dir}` }), e);
    assert.equal(result.code, 0, result.stderr);
    assert.equal(result.json.state, "published", "CONTROL: GitHub's own ID builds");
    assert.equal(api.requests.length, 1);
  } finally {
    await api.close();
  }
});

test("the list entry of the build's ID must name its repository: another repository's ID, or an ID in no list, is refused", () => {
  const e = env();
  const { dir, commits } = repo(HISTORY);
  git(dir, "update-ref", "refs/heads/main", commits[1]);
  const swapped = run(buildArgs(e, { repoName: PRIVATE.repo, id: ID, source: `file://${dir}` }), e);
  assert.equal(swapped.code, 2, swapped.stderr);
  assert.match(
    swapped.stderr,
    /the list names github.com\/cybermonklabs\/legion for repository ID 1146927990, not --repo github.com\/theorem-labs\/agent-infra/
  );
  const unlisted = run(buildArgs(e, { id: 42, source: `file://${dir}` }), e);
  assert.equal(unlisted.code, 2, unlisted.stderr);
  assert.match(unlisted.stderr, /repository ID 42 is in no list entry/);
  assert.ok(empty(bucketsOf(e)), "no bucket object");
});

test("a private repository's ID call runs under the broker with its token, targeted at owner/name", async () => {
  const broker = stubBroker();
  const api = await githubApi(200, PRIVATE.id);
  try {
    const e = env({
      PATH: `${broker.bin}:${process.env.PATH}`,
      CODEGRAPH_BASES_GITHUB_API: api.url,
    });
    const { dir, commits } = repo(HISTORY, { origin: `https://${PRIVATE.repo}.git` });
    git(dir, "update-ref", "refs/heads/main", commits[1]);
    const result = await runAsync(
      buildArgs(e, {
        repoName: PRIVATE.repo,
        id: PRIVATE.id,
        source: `file://${dir}`,
        extra: ["--source-broker", "https://broker.invalid"],
      }),
      e
    );
    assert.equal(result.code, 0, result.stderr);
    assert.deepEqual(
      api.requests.map((r) => [r.path, r.authorization]),
      [["/repos/theorem-labs/agent-infra", "Bearer stub-token"]]
    );
    const calls = broker.calls();
    assert.deepEqual(
      calls.map((call) => [call[0], targetsOf(call), call[call.indexOf("--") + 1]]),
      [
        ["GITHUB_CODEGRAPH_BASES_READ", ["theorem-labs/agent-infra"], process.execPath],
        ["GITHUB_CODEGRAPH_BASES_READ", ["theorem-labs/agent-infra"], "git"],
      ]
    );
    assert.ok(!result.stdout.includes("stub-token") && !result.stderr.includes("stub-token"));
  } finally {
    await api.close();
  }
});

test("a failed fetch or checkout prints its exit status and line counts, never Git's stderr", () => {
  const marker = "PRIVATE-PATH-MARKER";
  const e = env();
  const missing = run(
    buildArgs(e, { source: `file://${tmpdir()}/${marker}-no-such-repository` }),
    e
  );
  assert.equal(missing.code, 1);
  assert.match(missing.json.reason, /^git fetch exited 128 \(\d+ lines on stderr, not shown\)$/);
  // A tree whose file name is too long to check out: Git names the file on stderr.
  const { dir } = repo(HISTORY);
  const blob = execFileSync("git", ["-C", dir, "hash-object", "-w", "--stdin"], {
    input: "x\n",
    encoding: "utf8",
  }).trim();
  const tree = execFileSync("git", ["-C", dir, "mktree"], {
    input: `100644 blob ${blob}\t${marker}-${"a".repeat(300)}.ts\n`,
    encoding: "utf8",
  }).trim();
  const commit = git(dir, "commit-tree", tree, "-m", "long name");
  git(dir, "update-ref", "refs/heads/main", commit);
  const long = run(buildArgs(e, { source: `file://${dir}` }), e);
  assert.equal(long.code, 1);
  assert.match(long.json.reason, /^git checkout exited \d+ \(\d+ lines on stderr, not shown\)$/);
  // A CodeGraph CLI that fails its full build and names a file on stderr, as a parse error does.
  const cli = path.join(tmpdir("cgb-cli."), "codegraph");
  fs.writeFileSync(cli, `#!/bin/sh\necho "error in ${marker}/a.ts" >&2\nexit 3\n`, { mode: 0o755 });
  const source = repo(HISTORY);
  git(source.dir, "update-ref", "refs/heads/main", source.commits[1]);
  const e2 = env({ CODEGRAPH_BASE_CLI: cli });
  const init = run(buildArgs(e2, { source: `file://${source.dir}` }), e2);
  assert.equal(init.code, 1);
  assert.equal(init.json.reason, "stock codegraph init exited 3 (1 lines on stderr, not shown)");
  for (const result of [missing, long, init]) {
    assert.ok(!result.stdout.includes(marker), "stdout names no path of the repository");
    assert.ok(!result.stderr.includes(marker), "stderr names no path of the repository");
  }
});

test("a CodeGraph CLI that cannot start fails the build with a reason, not a crash", () => {
  const marker = "PRIVATE-PATH-MARKER";
  const source = repo(HISTORY);
  git(source.dir, "update-ref", "refs/heads/main", source.commits[1]);
  const e = env({ CODEGRAPH_BASE_CLI: path.join(tmpdir("cgb-nocli."), marker, "codegraph") });
  const result = run(buildArgs(e, { source: `file://${source.dir}` }), e);
  assert.equal(result.code, 1, `${result.stdout}${result.stderr}`);
  assert.equal(result.json?.state, "failed", result.stdout);
  assert.equal(result.json.reason, "ENOENT", "the spawn error's code");
  assert.ok(!/^\s+at /m.test(result.stderr), `no stack trace: ${result.stderr}`);
  assert.ok(!`${result.stdout}${result.stderr}`.includes(marker), "the output names no path");
});

test("the fetch reads the listed source's URL: Git configuration the caller's environment carries cannot rewrite it (review finding 8)", () => {
  const { dir: source, commits } = repo(HISTORY);
  git(source, "update-ref", "refs/heads/main", commits[1]);
  // A mirror: another repository, whose main names a commit the source does not hold.
  const mirror = repo([{ "m.ts": "mirror\n" }]);
  const listed = `file://${source}`;
  const other = `file://${mirror.dir}`;
  for (const [shape, extra] of [
    [
      "GIT_CONFIG_COUNT",
      {
        GIT_CONFIG_COUNT: "1",
        GIT_CONFIG_KEY_0: `url.${other}.insteadOf`,
        GIT_CONFIG_VALUE_0: listed,
      },
    ],
    ["GIT_CONFIG_PARAMETERS", { GIT_CONFIG_PARAMETERS: `'url.${other}.insteadOf'='${listed}'` }],
  ]) {
    const e = env(extra);
    const url = execFileSync("git", ["ls-remote", "--get-url", listed], {
      cwd: tmpdir(),
      env: e,
      encoding: "utf8",
    }).trim();
    assert.equal(
      url,
      other,
      `CONTROL: ${shape} sends Git itself from the listed source to the mirror`
    );
    const result = run(buildArgs(e, { source: listed }), e);
    assert.equal(result.code, 0, `${shape}: ${result.stderr}`);
    assert.equal(
      result.json.commit,
      commits[1],
      `${shape}: the build fetched the listed source's main, not the mirror's (the mirror's is ${mirror.commits[0]})`
    );
  }
});

test("the base describes the fetched checkout: an inherited GIT_INDEX_FILE or GIT_DIR points neither the full build nor the manifest at another repository", async () => {
  const { dir: source, commits } = repo(HISTORY);
  git(source, "update-ref", "refs/heads/main", commits[1]);
  // The fetched commit's files and blobs, as the fixture's own Git names them.
  const tree = git(source, "ls-tree", "-r", commits[1])
    .split("\n")
    .map((line) => {
      const [meta, name] = line.split("\t");
      return [name, meta.split(" ")[2]];
    });
  // Another repository, whose own exclude file ignores every .ts file.
  const other = repo([{ "m.ts": "m\n" }]);
  fs.mkdirSync(path.join(other.dir, ".git", "info"), { recursive: true });
  fs.writeFileSync(path.join(other.dir, ".git", "info", "exclude"), "*.ts\n");
  for (const [shape, extra] of [
    ["GIT_INDEX_FILE", { GIT_INDEX_FILE: path.join(other.dir, ".git", "index") }],
    ["GIT_DIR", { GIT_DIR: path.join(other.dir, ".git") }],
  ]) {
    const e = env(extra);
    const result = run(buildArgs(e, { source: `file://${source}` }), e);
    assert.equal(result.code, 0, `${shape}: ${result.stderr}`);
    assert.equal(
      result.json.commit,
      commits[1],
      `${shape}: CONTROL: the build fetched the listed commit`
    );
    const backend = createFileBackend(bucketsOf(e));
    const name = indexName(REPO, ID, result.json.engineHash);
    for (const bucket of ["west", "central"]) {
      const entry = JSON.parse((await backend.read(bucket, name)).data).entries.at(-1);
      const manifest = JSON.parse(
        (
          await backend.read(bucket, entry.manifest.object, {
            generation: entry.manifest.objectGeneration,
          })
        ).data
      );
      const files = manifest.files.map((file) => [file.path, file.blob]);
      assert.ok(
        manifest.files.every((file) => /^[0-9a-f]{40}$/.test(file.blob ?? "")),
        `${shape}: every files[].blob in ${bucket}'s manifest is a 40-hex blob: ${JSON.stringify(files)}`
      );
      assert.deepEqual(
        files,
        tree,
        `${shape}: ${bucket}'s manifest names the fetched commit's files with their blobs`
      );
    }
  }
});

test("a build reads the branch again under the broker, targeted at owner/name, from the URL it fetched (review finding 2)", async () => {
  const broker = stubBroker();
  const e = env({ PATH: `${broker.bin}:${process.env.PATH}` });
  const { dir, commits } = repo(HISTORY, { origin: `https://${PRIVATE.repo}.git` });
  const source = `file://${dir}`;
  const args = buildArgs(e, {
    repoName: PRIVATE.repo,
    id: PRIVATE.id,
    source,
    extra: ["--source-broker", "https://broker.invalid"],
  });
  git(dir, "update-ref", "refs/heads/main", commits[2]);
  const first = run(args, e);
  assert.equal(first.code, 0, first.stderr);
  // The listed entry's builder had a clock an hour ahead: by the clocks, the next build's fetch is the older one.
  const backend = createFileBackend(bucketsOf(e));
  const name = indexName(PRIVATE.repo, PRIVATE.id, first.json.engineHash);
  for (const bucket of ["west", "central"]) {
    const got = await backend.read(bucket, name);
    const index = JSON.parse(got.data);
    for (const entry of index.entries) entry.runSequence = Date.now() + 3600_000;
    await backend.upload(
      bucket,
      name,
      { data: Buffer.from(JSON.stringify(index)) },
      { ifGenerationMatch: got.generation }
    );
  }
  git(dir, "update-ref", "refs/heads/main", commits[1]);
  const before = broker.calls().length;
  const result = run(args, e);
  assert.equal(result.code, 0, result.stderr);
  assert.equal(result.json.state, "published", "the branch read again names the build's commit");
  const reads = broker
    .calls()
    .slice(before)
    .filter((call) => call.includes("ls-remote"));
  assert.ok(reads.length > 0, "the build read the branch again under the broker");
  for (const call of reads) {
    assert.equal(call[0], "GITHUB_CODEGRAPH_BASES_READ");
    assert.deepEqual(targetsOf(call), ["theorem-labs/agent-infra"]);
    assert.equal(call[call.indexOf("--") + 1], "git");
    assert.ok(call.includes(source), `it reads the URL it fetched: ${call.join(" ")}`);
  }
});
