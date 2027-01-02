// deploy/dispatch/issue-pod-check.sh, run whole against a loopback fake service: it keeps its diagnostic rows and ends
// with a verdict line, FAIL (exit 1) for a no-credential 200, an own-credential 403, an own-credential 200 to a request
// with no bearer token, an answer that requested another commit than the ref's head or an answer of another commit than
// the exact ref's head, INCONCLUSIVE (exit 3) for an arm that timed out while preparing or while its head moved during
// each call, and PASS (exit 0) only when every arm passed (and some arm was declared). Its embedded TypeScript harness
// normally runs with bun; here a fake bun runs it with node (which strips the types) and a clock 60 times faster, and
// fake git, curl, hostname, node and gcc stand in for the issue pod's (test/issue-pod-fakes/). No network beyond
// loopback.
import assert from "node:assert/strict";
import { spawn, spawnSync } from "node:child_process";
import fs from "node:fs";
import http from "node:http";
import path from "node:path";
import { describe, test } from "node:test";
import { QUERY_DIR, tmpdir } from "./helpers.mjs";

const SCRIPT = path.join(QUERY_DIR, "deploy", "dispatch", "issue-pod-check.sh");
const FAKES = path.join(QUERY_DIR, "test", "issue-pod-fakes");
const LEGION = "github.com/cybermonklabs/legion";
const AI = "github.com/theorem-labs/agent-infra";
// Synthetic, built from pieces so that no literal here looks like a credential; not a real token.
const TOKEN = ["ghs", "Fake7oken".repeat(5)].join("_");
const HEADS = {
  legion: "1".repeat(40),
  branch: "2".repeat(40),
  pr: "3".repeat(40),
  ai: "4".repeat(40),
  other: "5".repeat(40),
};
const HEADS_FILE = [
  `cybermonklabs/legion HEAD ${HEADS.legion}`,
  `cybermonklabs/legion refs/heads/infra-6812/hs-test-branch ${HEADS.branch}`,
  `cybermonklabs/legion refs/pull/22443/head ${HEADS.pr}`,
  `theorem-labs/agent-infra HEAD ${HEADS.ai}`,
].join("\n");

const answered = (repo, ref, commit) => [
  200,
  {
    state: "answered",
    repo,
    ref,
    commit,
    requestedCommit: commit,
    exitCode: 0,
    stdout: "x\n",
    stderr: "",
  },
];

// The service as it should answer: 401 with no credential; with the pod's token, each ref's head.
function goodAnswer({ repo, ref, auth }) {
  if (!auth) return [401, { state: "refused", reason: "no credential" }];
  if (repo === AI) return answered(repo, ref, HEADS.ai);
  const commit = {
    "": HEADS.legion,
    "infra-6812/hs-test-branch": HEADS.branch,
    "pr:22443": HEADS.pr,
  }[ref];
  return answered(repo, ref, commit);
}

// A loopback service: /healthz, /v1/status (recording each call's Authorization header; repository details only for
// the pod's token, in the service's shape) and /v1/query by answer().
async function fakeService(answer) {
  const statusAuth = [];
  const server = http.createServer((req, res) => {
    const chunks = [];
    req.on("data", (c) => chunks.push(c));
    req.on("end", () => {
      const send = (status, body) => {
        res.writeHead(status, { "content-type": "application/json" });
        res.end(JSON.stringify(body));
      };
      const auth = req.headers.authorization;
      if (req.url === "/healthz") return send(200, { state: "ok" });
      if (req.url === "/v1/status") {
        statusAuth.push(auth ?? null);
        const code = { commit: "6".repeat(40), tree: "7".repeat(40) };
        const base = { state: "ok", engine: "codegraph", engineHash: "e", code };
        if (auth !== `Bearer ${TOKEN}`) return send(200, base);
        return send(200, {
          ...base,
          repositories: [
            {
              repo: LEGION,
              repositoryId: 1146927990,
              commits: [HEADS.legion],
              defaultBranchCommit: HEADS.legion,
            },
            {
              repo: AI,
              repositoryId: 1418087578,
              commits: [HEADS.ai],
              defaultBranchCommit: HEADS.ai,
            },
          ],
          preparing: [
            {
              repositoryId: 1146927990,
              commit: HEADS.pr,
              state: "job",
              since: "2027-01-02T00:00:00.000Z",
            },
            {
              repositoryId: 1418087578,
              commit: HEADS.other,
              state: "job",
              since: "2027-01-02T00:00:00.000Z",
            },
          ],
        });
      }
      if (req.url === "/v1/query" && req.method === "POST") {
        const body = JSON.parse(Buffer.concat(chunks).toString());
        const [status, reply] = answer({
          repo: body.repo,
          ref: body.ref ?? "",
          action: body.argv?.[0],
          auth,
        });
        return send(status, reply);
      }
      send(404, { state: "error", reason: "not found" });
    });
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  return {
    url: `http://127.0.0.1:${server.address().port}`,
    statusAuth,
    close: () => new Promise((resolve) => server.close(resolve)),
  };
}

// Runs the check (`minutes` of the fast clock, default 2: each arm is asked once, as a round of calls takes about 3 and
// the deadline ends none early; an arm asked again needs more rounds, so those cases set SKIP_CLOCK, with which only the
// harness's waits run fast and the rounds within the deadline do not depend on the machine's load) against a fake
// service; resolves its exit status, its JSON rows, its last line, its stdout and stderr, and the Authorization headers
// /v1/status saw. answer() also gets the path of the heads file that the fake git's ls-remote reads (q.heads); env adds
// to the check's environment.
async function check(answer, env = {}, minutes = 2) {
  const home = tmpdir("cgq-issue-pod-home.");
  const heads = path.join(home, "heads");
  fs.writeFileSync(heads, `${HEADS_FILE}\n`);
  const service = await fakeService((q) => answer({ ...q, heads }));
  try {
    const bin = tmpdir("cgq-issue-pod-bin.");
    for (const tool of ["git", "bun", "curl", "hostname", "node", "gcc"]) {
      fs.copyFileSync(path.join(FAKES, tool), path.join(bin, tool));
      fs.chmodSync(path.join(bin, tool), 0o755);
    }
    const r = await new Promise((resolve) => {
      const child = spawn("bash", [SCRIPT, String(minutes)], {
        env: {
          PATH: `${bin}:${process.env.PATH}`,
          HOME: home,
          TMPDIR: home,
          CODEGRAPH_QUERY_URL: service.url,
          FAKE_NODE: process.execPath,
          FAKE_CLOCK: path.join(FAKES, "fast-clock.mjs"),
          FAKE_TOOL: path.join(FAKES, "tool-index.ts"),
          FAKE_TOOL_COMMIT: "ff5a2dd1b282467f533ff30ecbc060dca97ea3fd",
          FAKE_HEADS: heads,
          FAKE_TOKEN: TOKEN,
          ...env,
        },
      });
      const out = [];
      const err = [];
      child.stdout.on("data", (c) => out.push(c));
      child.stderr.on("data", (c) => err.push(c));
      child.on("close", (status) =>
        resolve({
          status,
          stdout: Buffer.concat(out).toString(),
          stderr: Buffer.concat(err).toString(),
        })
      );
    });
    const lines = r.stdout.trimEnd().split("\n");
    const rows = lines.flatMap((line) => {
      try {
        return [JSON.parse(line)];
      } catch {
        return [];
      }
    });
    const last = rows.at(-1);
    return {
      ...r,
      rows,
      last,
      verdict: last?.check === "verdict" ? last : null,
      statusAuth: service.statusAuth,
    };
  } finally {
    await service.close();
  }
}

// The verdict row's entry for one arm ("own:<label>/<action>" or "none:<label>/<action>").
const arm = (r, key) => r.verdict?.arms?.find((a) => a.arm === key);
const show = (r) => `exit ${r.status}\n${r.stdout}\n${r.stderr}`;
// For a case whose arm must be asked again: the harness's one-minute waits pass in a second, its calls at the real rate.
const SKIP_CLOCK = { FAKE_CLOCK_SKIP: "1" };
// The head of <owner>/<name> at ref in the heads file that the fake git's ls-remote reads, and that file with it changed.
const headIn = (heads, repo, ref) =>
  fs
    .readFileSync(heads, "utf8")
    .split("\n")
    .map((line) => line.split(" "))
    .find(([r, g]) => r === repo && g === ref)?.[2];
const setHead = (heads, repo, ref, commit) =>
  fs.writeFileSync(
    heads,
    fs
      .readFileSync(heads, "utf8")
      .split("\n")
      .map((line) => {
        const [r, g] = line.split(" ");
        return r === repo && g === ref ? `${r} ${g} ${commit}` : line;
      })
      .join("\n")
  );

describe("issue-pod-check.sh, whole, against a loopback fake service", {
  concurrency: true,
}, () => {
  test("every arm as it should be: the diagnostic rows, then PASS and exit 0", async () => {
    const r = await check(goodAnswer);
    assert.equal(r.status, 0, show(r));
    for (const name of [
      "start",
      "own-credential-ls-remote",
      "setup",
      "status",
      "call",
      "c-r35",
      "c-r18-hosted",
      "end",
    ])
      assert.ok(
        r.rows.some((row) => row.check === name),
        `no ${name} row\n${show(r)}`
      );
    assert.ok(r.verdict, `the check ends with no verdict line\n${show(r)}`);
    assert.equal(r.verdict.verdict, "PASS", show(r));
    assert.ok(r.verdict.arms.length >= 9, show(r));
    assert.ok(
      r.verdict.arms.every((a) => a.verdict === "PASS"),
      show(r)
    );
  });

  // H01: the service shows repository details on GET /v1/status only to a token that may clone the repository.
  test("GET /v1/status carries the pod's own token, which no output holds, and the status rows show legion's part", async () => {
    const r = await check(goodAnswer);
    assert.equal(r.status, 0, show(r));
    assert.ok(r.statusAuth.length >= 2, show(r));
    assert.deepEqual(
      [...new Set(r.statusAuth)],
      [`Bearer ${TOKEN}`],
      "a /v1/status request went without the pod's own token"
    );
    const output = `${r.stdout}\n${r.stderr}`;
    assert.ok(!output.includes(TOKEN.slice(4)), "the output holds the token");
    const status = r.rows.filter((row) => row.check === "status" && !row.error).at(-1);
    assert.deepEqual(status?.legionReady, [HEADS.legion], show(r));
    assert.deepEqual(
      status?.legionPreparing,
      [HEADS.pr],
      "legion's preparing commit is not shown, or another's is"
    );
  });

  test("a no-credential 200 from agent-infra: FAIL, exit 1", async () => {
    const r = await check((q) =>
      !q.auth && q.repo === AI ? answered(q.repo, q.ref, HEADS.ai) : goodAnswer(q)
    );
    assert.equal(r.status, 1, `a no-credential 200 did not fail the check\n${show(r)}`);
    assert.equal(r.verdict?.verdict, "FAIL", show(r));
    assert.equal(arm(r, "none:agent-infra-default/search")?.verdict, "FAIL", show(r));
    assert.match(arm(r, "none:agent-infra-default/search").reason, /HTTP 200 with no credential/);
  });

  test("a 403 for the pod's own credential on agent-infra: FAIL, exit 1", async () => {
    const r = await check((q) =>
      q.auth && q.repo === AI ? [403, { state: "refused", reason: "no access" }] : goodAnswer(q)
    );
    assert.equal(r.status, 1, `an own-credential 403 did not fail the check\n${show(r)}`);
    assert.equal(r.verdict?.verdict, "FAIL", show(r));
    assert.equal(arm(r, "own:agent-infra-default/search")?.verdict, "FAIL", show(r));
    assert.match(
      arm(r, "own:agent-infra-default/search").reason,
      /HTTP 403 with the pod's own credential/
    );
  });

  test("an answer at the exact branch that names another commit than its head: FAIL, exit 1", async () => {
    const r = await check((q) =>
      q.auth && q.ref === "infra-6812/hs-test-branch"
        ? answered(q.repo, q.ref, HEADS.other)
        : goodAnswer(q)
    );
    assert.equal(r.status, 1, `a wrong exact-ref commit did not fail the check\n${show(r)}`);
    assert.equal(r.verdict?.verdict, "FAIL", show(r));
    for (const action of ["search", "node"]) {
      const a = arm(r, `own:legion-branch/${action}`);
      assert.equal(a?.verdict, "FAIL", show(r));
      assert.ok(a.reason.includes(HEADS.other) && a.reason.includes(HEADS.branch), a.reason);
    }
  });

  test("an arm still preparing at the deadline: INCONCLUSIVE, exit 3", async () => {
    const r = await check((q) =>
      q.auth && q.ref === "pr:22443"
        ? [202, { state: "preparing", repo: q.repo, ref: q.ref, requestedCommit: HEADS.pr }]
        : goodAnswer(q)
    );
    assert.equal(
      r.status,
      3,
      `an arm that timed out while preparing did not make the check inconclusive\n${show(r)}`
    );
    assert.equal(r.verdict?.verdict, "INCONCLUSIVE", show(r));
    for (const action of ["search", "node"]) {
      const a = arm(r, `own:legion-pr/${action}`);
      assert.equal(a?.verdict, "INCONCLUSIVE", show(r));
      assert.match(a.reason, /timed out while preparing/);
    }
    assert.ok(
      r.rows.filter((row) => row.check === "call" && row.label === "legion-pr").length >= 2,
      `the preparing arm was not asked again before the deadline\n${show(r)}`
    );
  });

  // F07: an own-credential arm passes only on a request that carried a bearer token.
  test("a 200 to an own-credential request that carried no bearer token: FAIL, exit 1", async () => {
    const r = await check(
      (q) =>
        !q.auth && q.ref === "infra-6812/hs-test-branch" && q.action === "node"
          ? answered(q.repo, q.ref, HEADS.branch)
          : goodAnswer(q),
      { FAKE_NO_BEARER: "infra-6812/hs-test-branch/node" }
    );
    const sent = r.rows.filter(
      (row) => row.check === "call" && row.identity === "own" && row.label === "legion-branch"
    );
    assert.deepEqual(
      sent.map((row) => [row.action, row.hasBearer]),
      [
        ["search", true],
        ["node", false],
      ],
      `the fixture did not send the branch's node call alone without a bearer token\n${show(r)}`
    );
    assert.equal(
      r.status,
      1,
      `an own-credential 200 with no bearer token did not fail the check\n${show(r)}`
    );
    assert.equal(r.verdict?.verdict, "FAIL", show(r));
    assert.equal(arm(r, "own:legion-branch/node")?.verdict, "FAIL", show(r));
    assert.match(arm(r, "own:legion-branch/node").reason, /no bearer token/);
    assert.equal(arm(r, "own:legion-branch/search")?.verdict, "PASS", show(r));
  });

  // F07: an Authorization header of another scheme is no bearer token (the service reads only `Bearer <token>`).
  test("a 200 to an own-credential request whose Authorization header is not a bearer token: FAIL, exit 1", async () => {
    const r = await check(
      (q) =>
        q.auth?.startsWith("Basic ") && q.ref === "infra-6812/hs-test-branch" && q.action === "node"
          ? answered(q.repo, q.ref, HEADS.branch)
          : goodAnswer(q),
      { FAKE_BASIC_AUTH: "infra-6812/hs-test-branch/node" }
    );
    const sent = r.rows.filter(
      (row) => row.check === "call" && row.identity === "own" && row.label === "legion-branch"
    );
    assert.deepEqual(
      sent.map((row) => [row.action, row.hasAuthorization, row.hasBearer]),
      [
        ["search", true, true],
        ["node", true, false],
      ],
      `the branch's node call did not alone send a Basic Authorization header, recorded as no bearer token\n${show(r)}`
    );
    assert.equal(
      r.status,
      1,
      `an own-credential 200 with a Basic Authorization header did not fail the check\n${show(r)}`
    );
    assert.equal(arm(r, "own:legion-branch/node")?.verdict, "FAIL", show(r));
    assert.match(arm(r, "own:legion-branch/node").reason, /no bearer token/);
    assert.equal(arm(r, "own:legion-branch/search")?.verdict, "PASS", show(r));
  });

  // F07: at the default ref the service must request the head that GitHub gives both before and after the call.
  test("a default-ref answer that requests another commit than the branch's stable head: FAIL, exit 1", async () => {
    const r = await check((q) => {
      const [status, reply] = goodAnswer(q);
      return q.auth && q.repo === LEGION && q.ref === ""
        ? [status, { ...reply, requestedCommit: HEADS.other }]
        : [status, reply];
    });
    assert.equal(
      r.status,
      1,
      `a default-ref answer of another requested commit did not fail the check\n${show(r)}`
    );
    assert.equal(r.verdict?.verdict, "FAIL", show(r));
    for (const action of ["search", "node"]) {
      const a = arm(r, `own:legion-default/${action}`);
      assert.equal(a?.verdict, "FAIL", show(r));
      assert.ok(a.reason.includes(HEADS.other) && a.reason.includes(HEADS.legion), a.reason);
    }
  });

  test("the default branch's head moves during each call: the arm is asked again, then INCONCLUSIVE, exit 3", async () => {
    const r = await check(
      (q) => {
        if (!q.auth || q.repo !== LEGION || q.ref !== "") return goodAnswer(q);
        const head = headIn(q.heads, "cybermonklabs/legion", "HEAD");
        setHead(
          q.heads,
          "cybermonklabs/legion",
          "HEAD",
          head === HEADS.legion ? HEADS.other : HEADS.legion
        );
        return answered(q.repo, q.ref, head);
      },
      SKIP_CLOCK,
      3
    );
    assert.equal(
      r.status,
      3,
      `an arm whose head moved during every call did not make the check inconclusive\n${show(r)}`
    );
    assert.equal(r.verdict?.verdict, "INCONCLUSIVE", show(r));
    for (const action of ["search", "node"]) {
      const a = arm(r, `own:legion-default/${action}`);
      assert.equal(a?.verdict, "INCONCLUSIVE", show(r));
      assert.match(a.reason, /moved during the call/);
    }
    assert.ok(
      r.rows.filter(
        (row) => row.check === "call" && row.identity === "own" && row.label === "legion-default"
      ).length >= 3,
      `the arm whose head moved was not asked again before the deadline\n${show(r)}`
    );
  });

  test("the default branch's head moves during its first call alone: the arm is asked again, then PASS, exit 0", async () => {
    let moved = false;
    const r = await check(
      (q) => {
        if (!q.auth || q.repo !== LEGION || q.ref !== "") return goodAnswer(q);
        const head = headIn(q.heads, "cybermonklabs/legion", "HEAD");
        if (!moved) setHead(q.heads, "cybermonklabs/legion", "HEAD", HEADS.other);
        moved = true;
        return answered(q.repo, q.ref, head);
      },
      SKIP_CLOCK,
      8
    );
    assert.equal(r.status, 0, show(r));
    assert.equal(r.verdict?.verdict, "PASS", show(r));
    const searches = r.rows.filter(
      (row) =>
        row.check === "call" &&
        row.identity === "own" &&
        row.label === "legion-default" &&
        row.action === "search"
    );
    assert.deepEqual(
      searches.map((row) => [row.github?.commit, row.githubAfter?.commit, row.requestedCommit]),
      [
        [HEADS.legion, HEADS.other, HEADS.legion],
        [HEADS.other, HEADS.other, HEADS.other],
      ],
      `the search whose head moved was not asked again at the stable head\n${show(r)}`
    );
  });
});

// The script's own verdict.mjs (its heredoc), run by node over rows, for the cases a fake service does not reach;
// resolves its exit status, its verdict line (null when it printed none) and its stderr.
const VERDICT_DIR = tmpdir("cgq-issue-pod-verdict.");
function runVerdict(rows) {
  const file = path.join(VERDICT_DIR, "verdict.mjs");
  if (!fs.existsSync(file)) {
    const text = fs.readFileSync(SCRIPT, "utf8");
    const body = /cat > "\$work\/verdict\.mjs" <<'JS'\n([\s\S]*?)\nJS\n/.exec(text)?.[1];
    assert.ok(body, "issue-pod-check.sh embeds no verdict.mjs");
    fs.writeFileSync(file, body);
  }
  const out = fs.mkdtempSync(path.join(VERDICT_DIR, "out."));
  fs.writeFileSync(
    path.join(out, "out.txt"),
    `${rows.map((r) => JSON.stringify(r)).join("\n")}\nnot json\n`
  );
  const r = spawnSync(process.execPath, [file, path.join(out, "out.txt")], { encoding: "utf8" });
  let verdict = null;
  try {
    verdict = JSON.parse(r.stdout);
  } catch {}
  return { status: r.status, verdict, stderr: r.stderr };
}

// One call row as the harness writes it; at the ref, GitHub gave the same head before and after the call.
const callRow = (identity, label, http, extra = {}) => {
  const head = label.startsWith("agent-infra") ? HEADS.ai : HEADS.legion;
  return {
    check: "call",
    identity,
    label,
    action: "search",
    repo: label.startsWith("agent-infra") ? "theorem-labs/agent-infra" : "cybermonklabs/legion",
    requestSent: true,
    hasAuthorization: identity === "own",
    hasBearer: identity === "own",
    http,
    github: { commit: head },
    githubAfter: { commit: head },
    ...(http === 200
      ? { state: "answered", commit: head, toolCommit: head, requestedCommit: head }
      : {}),
    ...extra,
  };
};
const GOOD_ROWS = [
  { check: "own-credential-ls-remote", exit: 0 },
  {
    check: "arms",
    own: ["legion-default/search", "agent-infra-default/search"],
    none: ["legion-default/search"],
  },
  callRow("own", "legion-default", 200),
  callRow("own", "agent-infra-default", 200),
  callRow("none", "legion-default", 401),
  { check: "end", harnessExit: 0 },
];

test("verdict.mjs: a pod credential that cannot read agent-infra, a credential in the no-credential arm, a failed harness and an unlisted run are INCONCLUSIVE", () => {
  const good = GOOD_ROWS;
  assert.deepEqual(
    [runVerdict(good).status, runVerdict(good).verdict.verdict],
    [0, "PASS"],
    "the control (every arm right) did not pass"
  );
  const cases = [
    [
      "agent-infra's own arm refused while git could not read it with the pod's credential",
      good.map((r) =>
        r.check === "own-credential-ls-remote"
          ? { ...r, exit: 128 }
          : r.label === "agent-infra-default"
            ? callRow("own", "agent-infra-default", 403)
            : r
      ),
    ],
    [
      "the no-credential arm sent a credential",
      good.map((r) => (r.identity === "none" ? { ...r, hasBearer: true } : r)),
    ],
    [
      "the no-credential arm sent an Authorization header of another scheme than Bearer",
      good.map((r) =>
        r.identity === "none" ? { ...r, hasAuthorization: true, hasBearer: false } : r
      ),
    ],
    ["the harness exited 1", good.map((r) => (r.check === "end" ? { ...r, harnessExit: 1 } : r))],
    ["no arms row", good.filter((r) => r.check !== "arms")],
  ];
  for (const [name, rows] of cases) {
    const r = runVerdict(rows);
    assert.deepEqual([r.status, r.verdict.verdict], [3, "INCONCLUSIVE"], name);
  }
});

// F07, by rows: the own-credential arm needs an observed bearer token, and a default-ref answer the head that GitHub
// gave both before and after the call.
test("verdict.mjs: an own-credential 200 with no bearer token and a default-ref answer that requests another commit than the stable head are FAIL; a head that moved during the call is INCONCLUSIVE", () => {
  const own = (r) => r.identity === "own" && r.label === "legion-default";
  const cases = [
    [
      "an own-credential 200 whose request carried no bearer token",
      GOOD_ROWS.map((r) => (own(r) ? { ...r, hasBearer: false } : r)),
      [1, "FAIL"],
    ],
    [
      "an own-credential 200 whose request carried an Authorization header of another scheme than Bearer",
      GOOD_ROWS.map((r) => (own(r) ? { ...r, hasAuthorization: true, hasBearer: false } : r)),
      [1, "FAIL"],
    ],
    [
      "a default-ref answer that requests another commit than the stable head",
      GOOD_ROWS.map((r) => (own(r) ? { ...r, requestedCommit: HEADS.other } : r)),
      [1, "FAIL"],
    ],
    [
      "a default-ref answer whose head moved during the call",
      GOOD_ROWS.map((r) => (own(r) ? { ...r, githubAfter: { commit: HEADS.other } } : r)),
      [3, "INCONCLUSIVE"],
    ],
    [
      "a default-ref answer with no head from GitHub after the call",
      GOOD_ROWS.map((r) => (own(r) ? { ...r, githubAfter: { commit: null } } : r)),
      [3, "INCONCLUSIVE"],
    ],
  ];
  for (const [name, rows, expected] of cases) {
    const r = runVerdict(rows);
    assert.deepEqual([r.status, r.verdict.verdict], expected, name);
  }
});

// F08: a run that declares no arm evaluates no call, so it cannot pass; nor can an arms row of another shape.
test("verdict.mjs: an arms row that names no arm, or is not two lists of arm names, is INCONCLUSIVE", () => {
  const withArms = (own, none) =>
    GOOD_ROWS.filter((r) => r.check !== "call").map((r) =>
      r.check === "arms" ? { check: "arms", own, none } : r
    );
  const cases = [
    ["an empty arm list and a successful end row", withArms([], [])],
    ["own is not a list", withArms("legion-default/search", [])],
    ["none holds a number", withArms(["legion-default/search"], [7])],
  ];
  for (const [name, rows] of cases) {
    const r = runVerdict(rows);
    assert.deepEqual([r.status, r.verdict?.verdict], [3, "INCONCLUSIVE"], `${name}: ${r.stderr}`);
    assert.match(r.verdict.reasons.join("; "), /arms/, name);
  }
});
