import { expect, test } from "bun:test";
import { spawn } from "node:child_process";
import { once } from "node:events";
import { fileURLToPath } from "node:url";
import { withoutHarnessPort } from "../harness-ports";
import { rowLimit, runBounded } from "./bounded-subprocess";

const fakeModule = fileURLToPath(new URL("../fake-github.ts", import.meta.url));

/** The source one bounded child evaluates: it boots the fake, sets `origin` to the address the
 *  fake reports, and then runs `body`, whose last line exits. */
function againstFake(body: string): string {
  return `import { strict as assert } from "node:assert";
let origin = "";
const log = console.log;
console.log = (line) => {
  const match = /fake github listener on (127\\.0\\.0\\.1:\\d+)/.exec(String(line));
  if (match) origin = "http://" + match[1];
  log(line);
};
// Static import would boot the side-effectful listener before its ready-line capture is installed.
await import(${JSON.stringify(fakeModule)});
assert.ok(origin, "fake GitHub did not report its address");
${body}`;
}

// One bounded child owns the fake and exits with it; no browser or Dispatch stack is started.
test(
  "GitHub attribution reads page commits and return complete consistent pull requests",
  async () => {
    const run = await runBounded({
      argv: [
        process.execPath,
        "--eval",
        againstFake(`const sha = "1".repeat(40);
const date = "2026-01-02T03:04:05Z";
const messages = Array.from({length: 101}, (_, i) => "Commit " + i + "\\n\\nDispatch: PROOF-1");
const seed = {"acme/widgets": {
  installation_id: 1, contents: "read", actions: "read", pull_requests: "read",
  commit_pulls: {[sha]: [7]},
  check_runs: {[sha]: [
    {app_id: null, check_suite_id: 1, conclusion: null, id: 1, name: "no-app", status: "queued"},
    {check_suite_id: 2, conclusion: null, id: 2, name: "actions", status: "queued"}
  ]},
  pulls: {
    7: {head_sha: sha, head_repo: "acme/widgets", head_ref: "work/neutral", base_ref: "main",
      state: "closed", merged: true, title: "A change", body: "Dispatch: PROOF-1",
      author: "octocat", labels: ["non-task"], created_at: date, updated_at: date,
      merged_at: date, merge_commit_sha: sha, messages},
    8: {head_sha: sha, state: "open", title: "No commit messages"}
  }
}};
assert.equal((await fetch(origin + "/__fixture/repos", {
  method: "PUT", headers: {"Content-Type": "application/json"}, body: JSON.stringify(seed)
})).status, 200);
const get = async (path) => {
  const response = await fetch(origin + path);
  assert.equal(response.status, 200, path);
  return response.json();
};
const pull = await get("/repos/acme/widgets/pulls/7");
assert.equal(pull.html_url, "https://github.com/acme/widgets/pull/7");
assert.deepEqual(pull.user, {login: "octocat"});
assert.deepEqual(pull.labels, [{name: "non-task"}]);
assert.equal(pull.body, "Dispatch: PROOF-1");
for (const field of ["created_at", "updated_at", "merged_at"]) assert.equal(pull[field], date);
assert.equal(pull.merge_commit_sha, sha);
assert.deepEqual(await get("/repos/acme/widgets/commits/" + sha + "/pulls"), [pull]);
const first = await get("/repos/acme/widgets/pulls/7/commits?per_page=100&page=1");
const last = await get("/repos/acme/widgets/pulls/7/commits?per_page=100&page=2");
assert.equal(first.length, 100);
assert.equal(last.length, 1);
assert.deepEqual([...first, ...last].map((c) => c.commit.message), messages);
assert.equal(first[0].commit.author.date, date);
assert.match(first[0].sha, /^[a-f0-9]{40}$/);
assert.notEqual(first[0].sha, last[0].sha);
assert.deepEqual(await get("/repos/acme/widgets/pulls/7/commits?per_page=1"), [first[0]]);
assert.deepEqual((await get("/repos/acme/widgets/pulls/8/commits")).map((c) => [c.sha, c.commit.message]),
  [[sha, "Go on with the work"]]);
assert.equal((await fetch(origin + "/repos/acme/widgets/pulls/999/commits")).status, 404);
assert.equal((await fetch(origin + "/repos/acme/widgets/pulls/999")).status, 500);
const counters = await get("/__fixture/requests");
assert.equal(counters.paths["/repos/acme/widgets/pulls/7/commits"], 3);
assert.deepEqual(counters.check_runs, {});
await fetch(origin + "/__fixture/repos", {method: "PUT", body: JSON.stringify(seed)});
assert.deepEqual((await get("/__fixture/requests")).paths, {});
const putFixture = (path, body) => fetch(origin + path, {
  method: "PUT", body: JSON.stringify(body)
});
const failedPath = "/repos/acme/widgets/pulls/7";
await putFixture("/__fixture/faults", [
  {route: "pull", key: "acme/widgets#7", count: 1, status: 503}
]);
assert.equal((await fetch(origin + failedPath)).status, 503);
assert.equal((await get("/__fixture/requests")).paths[failedPath], 1,
  "a faulted request must count by pathname");
await putFixture("/__fixture/requests", {});
await putFixture("/__fixture/gate", {installation: 1, route: "pull_commits", status: 403});
const gated = {headers: {Authorization: "Bearer ghs_fake_1"}};
const firedPath = "/repos/acme/widgets/pulls/7/commits";
assert.equal((await fetch(origin + firedPath, gated)).status, 403);
const heldPath = "/repos/acme/widgets/pulls/8";
const held = fetch(origin + heldPath, gated);
let during;
// Read the fake's own arrival log while the held response cannot finish yet.
do {
  during = await get("/__fixture/requests");
} while (!during.log.some((entry) => entry.gate === "held"));
assert.equal(during.paths[firedPath], 1, "the request firing the gate must count");
assert.equal(during.paths[heldPath], 1, "a held request must count before release");
assert.equal((await fetch(origin + "/__fixture/gate/release", {method: "POST"})).status, 200);
assert.equal((await held).status, 200);
await get("/healthz");
const after = await get("/__fixture/requests");
assert.equal(after.paths[heldPath], 1, "releasing a request must not count it twice");
assert.equal(after.paths["/healthz"], 1);
assert.ok(Object.keys(after.paths).every((path) => !path.startsWith("/__fixture/")));
await putFixture("/__fixture/requests", {});
assert.deepEqual((await get("/__fixture/requests")).paths, {});
// The badge's browser rows take what they cover from these two answers.
const checkRuns = (await get("/repos/acme/widgets/commits/" + sha + "/check-runs")).check_runs;
assert.deepEqual(checkRuns.map((run) => [run.name, run.app]),
  [["no-app", null], ["actions", {id: 15368, slug: "github-actions"}]]);
console.log("PASS complete pull, commit-pulls, paginated messages, first-commit date, a known PR with no messages, unseeded errors and counters, check-run Apps");
process.exit(0);`),
      ],
      bound: "short",
      env: withoutHarnessPort("fakeGithub"),
      from: import.meta.url,
    });
    console.log(run.stdout);
    expect(run.code, run.stderr).toBe(0);
    expect(run.stdout).toContain("PASS complete pull, commit-pulls, paginated messages");
  },
  rowLimit("short")
);

// The rows below each start a fake GitHub of their own, as the harness starts it, and ask it over
// HTTP; no browser or Dispatch stack is started. Each of the fake's opt-in answers is read beside
// a fixture that leaves it off, whose answer must carry none of it.
const fakeGithubModule = fileURLToPath(new URL("../fake-github.ts", import.meta.url));

/** A fake GitHub of the row's own on a port the OS chose, read from the line it prints once it
 *  listens, and the way to stop it. It forwards no snippet read, whatever the shell running the
 *  tests exported. */
async function startFakeGithub(): Promise<{ origin: string; stop: () => Promise<void> }> {
  const env = withoutHarnessPort("fakeGithub");
  delete env.DISPATCH_E2E_GITHUB_READ_THROUGH_URL;
  const fake = spawn(process.execPath, [fakeGithubModule], {
    env,
    stdio: ["ignore", "pipe", "inherit"],
  });
  const exited = once(fake, "exit");
  const stop = async () => {
    fake.kill();
    await exited;
  };
  try {
    const ready = Promise.withResolvers<number>();
    let output = "";
    fake.stdout.setEncoding("utf8");
    fake.stdout.on("data", (chunk: string) => {
      output += chunk;
      const listening = /fake github listener on 127\.0\.0\.1:(\d+)\n/.exec(output);
      if (listening !== null) ready.resolve(Number(listening[1]));
    });
    fake.once("exit", (code) => {
      ready.reject(new Error(`the fake GitHub exited ${code} before it listened: ${output}`));
    });
    fake.once("error", ready.reject);
    return { origin: `http://127.0.0.1:${await ready.promise}`, stop };
  } catch (error) {
    await stop();
    throw error;
  }
}

/** Runs `row` against a fake GitHub of its own (`startFakeGithub`), and stops the fake after. */
async function withFakeGithub(row: (origin: string) => Promise<void>): Promise<void> {
  const { origin, stop } = await startFakeGithub();
  try {
    await row(origin);
  } finally {
    await stop();
  }
}

/** A fixture write to the fake at `origin`. */
function putFixture(origin: string, path: string, body: unknown): Promise<Response> {
  return Bun.fetch(`${origin}${path}`, {
    body: JSON.stringify(body),
    headers: { "Content-Type": "application/json" },
    method: "PUT",
  });
}

/** A GET of the fake at `origin`, made with installation `installation`'s token where one is
 *  named. */
function ask(origin: string, path: string, installation?: number): Promise<Response> {
  const headers: Record<string, string> =
    installation === undefined ? {} : { Authorization: `Bearer ghs_fake_${installation}` };
  return Bun.fetch(`${origin}${path}`, { headers });
}

/** The JSON body of a GET (`ask`) that answers 200. */
async function okJSON<T>(origin: string, path: string, installation?: number): Promise<T> {
  const answer = await ask(origin, path, installation);
  expect(answer.status, `GET ${path}`).toBe(200);
  return (await answer.json()) as T;
}

interface Commit {
  readonly sha: string;
  readonly commit: { readonly message: string };
}

interface Compare {
  readonly status: string;
  readonly total_commits: number;
  readonly commits: readonly Commit[];
  readonly files?: readonly unknown[];
}

interface Pulled {
  readonly number: number;
  readonly body: string;
  readonly commits?: number;
  readonly base: {
    readonly sha?: string;
    readonly ref?: string;
    readonly repo?: { readonly archived: boolean; readonly full_name: string };
  };
}

/** The counts of one key of one route, as GET /__fixture/requests answers them. */
interface KeyPages {
  readonly requests: number;
  readonly pages: Readonly<Record<string, number>>;
}

interface Requests {
  readonly delays_ms: Readonly<Record<string, number>>;
  readonly every_nth: Readonly<Record<string, { readonly nth: number; readonly ms: number }>>;
  readonly log: readonly {
    readonly route: string;
    readonly attempt: number;
    readonly status: number;
    readonly fault: boolean;
    readonly aborted: boolean;
    readonly delay_ms: number;
    readonly t0: number;
    readonly t1: number;
  }[];
  readonly peak_in_flight: Readonly<Record<string, number>>;
  readonly rate_limit: {
    readonly core_reset: number | null;
    readonly core_reset_after_s: number;
    readonly core_used: Readonly<Record<string, number>>;
    readonly first_core_read_ms: number | null;
  } | null;
  readonly routes: Readonly<
    Record<string, Readonly<Record<string, KeyPages | undefined>> | undefined>
  >;
}

const base = "b".repeat(40);
const head = "a".repeat(40);
const plainHead = "e".repeat(40);
const miscountedHead = "f".repeat(40);
const branchEarlier = "c".repeat(40);
const branchHead = "d".repeat(40);
/** 600 commit messages, oldest first: a history past the 250 commits GitHub lists. */
const messages = Array.from(
  { length: 600 },
  (_, index) => `Commit ${index}\n\nDispatch: PROOF-${index}`
);

/** `acme/widgets`, installed as 7: #41 has a history of `messages` from `base` to `head`, whose
 *  compare's page 1 lists three files and whose first two pages are sized; #42 holds the first
 *  300 of the same messages and no history; #43's history names a count of commits and a compare
 *  total and status of its own, as GitHub can miscount one; and `main` holds two commits, which
 *  the branch compares read. */
const seed = {
  "acme/widgets": {
    branch_commits: { main: [branchEarlier, branchHead] },
    contents: "read",
    installation_id: 7,
    pulls: {
      41: {
        head_sha: head,
        history: { base_sha: base, files: 3, page_bytes: [200_000, 150_000] },
        messages,
        state: "open",
        title: "A long history",
      },
      42: { head_sha: plainHead, messages: messages.slice(0, 300), state: "open", title: "Plain" },
      43: {
        head_sha: miscountedHead,
        history: { base_sha: base, commits: 650, status: "behind", total_commits: 0 },
        messages: messages.slice(0, 260),
        state: "closed",
        title: "A miscounted history",
      },
    },
  },
};

test("a pull request with a history lists its newest 250 commits with next links and reads with its count and base, and one without lists every commit, ending at its head, with no next link and reads with no count or base sha", async () => {
  await withFakeGithub(async (origin) => {
    expect((await putFixture(origin, "/__fixture/repos", seed)).status).toBe(200);
    const path = "/repos/acme/widgets/pulls/41/commits?per_page=100";
    const links: (string | null)[] = [];
    const listed: Commit[] = [];
    for (const page of [1, 2, 3, 4]) {
      const answer = await ask(origin, `${path}&page=${page}`);
      links.push(answer.headers.get("Link"));
      listed.push(...((await answer.json()) as Commit[]));
    }
    expect(links).toEqual([
      `<${origin}${path}&page=2>; rel="next"`,
      `<${origin}${path}&page=3>; rel="next"`,
      null,
      null,
    ]);
    expect(listed.map((each) => each.commit.message)).toEqual(messages.slice(-250));
    expect(listed.at(-1)?.sha).toBe(head);
    const wide = "/repos/acme/widgets/pulls/41/commits?per_page=250";
    expect(await okJSON<Commit[]>(origin, wide)).toHaveLength(100);
    const pull = await okJSON<Pulled>(origin, "/repos/acme/widgets/pulls/41");
    expect([pull.commits, pull.base.sha]).toEqual([600, base]);
    expect((await okJSON<Pulled>(origin, "/repos/acme/widgets/pulls/43")).commits).toBe(650);

    const plainPath = "/repos/acme/widgets/pulls/42/commits?per_page=100";
    const plain: Commit[] = [];
    for (const page of [1, 2, 3]) {
      const answer = await ask(origin, `${plainPath}&page=${page}`);
      expect(answer.headers.get("Link")).toBeNull();
      plain.push(...((await answer.json()) as Commit[]));
    }
    expect(plain.map((each) => each.commit.message)).toEqual(messages.slice(0, 300));
    expect(plain.at(-1)?.sha).toBe(plainHead);
    expect(plain.slice(0, -1).some((each) => each.sha === plainHead)).toBe(false);
    const untouched = await okJSON<Pulled>(origin, "/repos/acme/widgets/pulls/42");
    expect(untouched.commits).toBeUndefined();
    expect(untouched.base).toEqual({
      ref: "main",
      repo: { archived: false, full_name: "acme/widgets" },
    });
  });
});

test("the compare of a history's base and head pages it whole at up to 250 a page, sized as the fixture says, and a branch compare answers its status alone", async () => {
  await withFakeGithub(async (origin) => {
    expect((await putFixture(origin, "/__fixture/repos", seed)).status).toBe(200);
    const path = `/repos/acme/widgets/compare/${base}...${head}?per_page=250`;
    const links: (string | null)[] = [];
    const sizes: number[] = [];
    const pages: Compare[] = [];
    for (const page of [1, 2, 3]) {
      const answer = await ask(origin, `${path}&page=${page}`);
      expect(answer.status).toBe(200);
      links.push(answer.headers.get("Link"));
      const body = await answer.arrayBuffer();
      sizes.push(body.byteLength);
      pages.push(JSON.parse(new TextDecoder().decode(body)) as Compare);
    }
    expect(links).toEqual([
      `<${origin}${path}&page=2>; rel="next"`,
      `<${origin}${path}&page=3>; rel="next"`,
      null,
    ]);
    expect(sizes.slice(0, 2)).toEqual([200_000, 150_000]);
    const shown = pages.map((page) => [
      page.status,
      page.total_commits,
      page.commits.length,
      page.files?.length,
    ]);
    expect(shown).toEqual([
      ["ahead", 600, 250, 3],
      ["ahead", 600, 250, undefined],
      ["ahead", 600, 100, undefined],
    ]);
    const compared = pages.flatMap((page) => page.commits);
    expect(compared.map((each) => each.commit.message)).toEqual(messages);
    expect(compared.at(-1)?.sha).toBe(head);
    const held = new Set(compared.map((each) => each.sha));
    const listed = "/repos/acme/widgets/pulls/41/commits?per_page=100&page=3";
    expect((await okJSON<Commit[]>(origin, listed)).every((each) => held.has(each.sha))).toBe(true);
    const wide = `/repos/acme/widgets/compare/${base}...${head}?per_page=1000`;
    expect((await okJSON<Compare>(origin, wide)).commits).toHaveLength(250);
    const miscounted = await okJSON<Compare>(
      origin,
      `/repos/acme/widgets/compare/${base}...${miscountedHead}?per_page=250&page=1`
    );
    expect([miscounted.status, miscounted.total_commits, miscounted.files]).toEqual([
      "behind",
      0,
      [],
    ]);

    const branch = await ask(
      origin,
      `/repos/acme/widgets/compare/main...${branchEarlier}?per_page=1&page=2`
    );
    expect(branch.headers.get("Link")).toBeNull();
    expect(await branch.json()).toEqual({ status: "behind" });
    const elsewhere = `/repos/acme/widgets/compare/${base}...${branchHead}`;
    expect(await okJSON<unknown>(origin, elsewhere)).toEqual({ status: "diverged" });
  });
});

test("a history's compare pages count under compare_history, page by page, and its peak in flight, apart from the branch compares", async () => {
  await withFakeGithub(async (origin) => {
    expect((await putFixture(origin, "/__fixture/repos", seed)).status).toBe(200);
    // Each history page is held long enough that the two asked at once are in flight together.
    const delayed = await putFixture(origin, "/__fixture/delays", { compare_history: 300 });
    expect(delayed.status).toBe(200);
    const path = `/repos/acme/widgets/compare/${base}...${head}?per_page=250`;
    const pages = await Promise.all([ask(origin, `${path}&page=1`), ask(origin, `${path}&page=2`)]);
    expect(pages.map((page) => page.status)).toEqual([200, 200]);
    await Promise.all(pages.map((page) => page.arrayBuffer()));
    const branch = `/repos/acme/widgets/compare/main...${branchEarlier}?per_page=1&page=2`;
    expect(await okJSON<unknown>(origin, branch)).toEqual({ status: "behind" });
    const elsewhere = `/repos/acme/widgets/compare/${base}...${branchHead}`;
    expect(await okJSON<unknown>(origin, elsewhere)).toEqual({ status: "diverged" });

    const requests = await okJSON<Requests>(origin, "/__fixture/requests");
    const history = requests.routes.compare_history ?? {};
    expect(Object.keys(history)).toEqual([`acme/widgets:${base}...${head}`]);
    expect(history[`acme/widgets:${base}...${head}`]?.pages).toEqual({ 1: 1, 2: 1 });
    const compares = requests.routes.compare ?? {};
    expect(Object.keys(compares).sort()).toEqual(
      [`acme/widgets:main...${branchEarlier}`, `acme/widgets:${base}...${branchHead}`].sort()
    );
    expect(compares[`acme/widgets:main...${branchEarlier}`]?.pages).toEqual({ 1: 1 });
    expect([requests.peak_in_flight.compare_history, requests.peak_in_flight.compare]).toEqual([
      2, 1,
    ]);
  });
});

test("a repository that pages its commits' pull requests answers 30 a page with next links and the fixture's bodies, and one that does not answers them all at once", async () => {
  await withFakeGithub(async (origin) => {
    const commit = "9".repeat(40);
    const numbers = Array.from({ length: 31 }, (_, index) => index + 1);
    const repo = (paged: boolean) => ({
      commit_pulls: { [commit]: numbers },
      ...(paged ? { commit_pulls_paged: true } : {}),
      contents: "read",
      installation_id: 7,
      pulls: Object.fromEntries(
        numbers.map((number) => [
          String(number),
          {
            body: `The body of #${number}`,
            head_sha: number.toString(16).padStart(40, "0"),
            state: "open",
            title: `Change ${number}`,
          },
        ])
      ),
    });
    const seeded = await putFixture(origin, "/__fixture/repos", {
      "acme/paged": repo(true),
      "acme/whole": repo(false),
    });
    expect(seeded.status).toBe(200);

    const path = `/repos/acme/paged/commits/${commit}/pulls?per_page=30`;
    const first = await ask(origin, `${path}&page=1`);
    const second = await ask(origin, `${path}&page=2`);
    expect([first.headers.get("Link"), second.headers.get("Link")]).toEqual([
      `<${origin}${path}&page=2>; rel="next"`,
      null,
    ]);
    const paged = [...((await first.json()) as Pulled[]), ...((await second.json()) as Pulled[])];
    expect(paged.map((pull) => pull.number)).toEqual(numbers);
    const bodies = numbers.map((number) => `The body of #${number}`);
    expect(paged.map((pull) => pull.body)).toEqual(bodies);
    const unasked = await ask(origin, `/repos/acme/paged/commits/${commit}/pulls`);
    expect(unasked.headers.get("Link")).toBe(
      `<${origin}/repos/acme/paged/commits/${commit}/pulls?page=2>; rel="next"`
    );
    expect((await unasked.json()) as Pulled[]).toHaveLength(30);

    for (const page of [1, 2]) {
      const answer = await ask(
        origin,
        `/repos/acme/whole/commits/${commit}/pulls?per_page=30&page=${page}`
      );
      expect(answer.headers.get("Link")).toBeNull();
      expect(((await answer.json()) as Pulled[]).map((pull) => pull.number)).toEqual(numbers);
    }
    const { routes } = await okJSON<Requests>(origin, "/__fixture/requests");
    expect(routes.commit_pulls?.[`acme/paged@${commit}`]?.pages).toEqual({ 1: 2, 2: 1 });
    expect(routes.commit_pulls?.[`acme/whole@${commit}`]?.pages).toEqual({ 1: 1, 2: 1 });
  });
});

test("the core counter, once a fixture turns it on, answers GET /rate_limit and core headers to an installation's token, its reset 75 s after the first core call, which PUT /__fixture/requests keeps", async () => {
  await withFakeGithub(async (origin) => {
    expect((await putFixture(origin, "/__fixture/repos", seed)).status).toBe(200);
    const workflows = "/repos/acme/widgets/actions/workflows?per_page=1";
    const rateOf = (answer: Response) =>
      ["Limit", "Remaining", "Reset", "Resource", "Used"].map((name) =>
        answer.headers.get(`X-RateLimit-${name}`)
      );
    const unrated = [null, null, null, null, null];
    const counter = async () => (await okJSON<Requests>(origin, "/__fixture/requests")).rate_limit;

    expect(rateOf(await ask(origin, "/repos/acme/widgets/pulls/41", 7))).toEqual(unrated);
    expect((await ask(origin, "/rate_limit", 7)).status).toBe(404);
    expect((await ask(origin, workflows, 7)).status).toBe(404);
    for (const refused of [
      {},
      { core_reset_after_s: "75" },
      { core_reset_after_s: 0 },
      { core_reset_after_s: 1.5 },
      { core_reset_after_s: 3601 },
    ]) {
      expect((await putFixture(origin, "/__fixture/rate_limit", refused)).status).toBe(400);
    }
    expect(await counter()).toBeNull();

    const on = await putFixture(origin, "/__fixture/rate_limit", { core_reset_after_s: 75 });
    expect(on.status).toBe(200);
    expect((await putFixture(origin, "/__fixture/requests", {})).status).toBe(200);
    const listed = await ask(origin, workflows, 7);
    expect(listed.status).toBe(200);
    expect(await listed.json()).toEqual({ total_count: 0, workflows: [] });
    const { log, rate_limit: first } = await okJSON<Requests>(origin, "/__fixture/requests");
    const firstCall = first?.first_core_read_ms ?? 0;
    expect(firstCall).toBe(log[0]?.t0 ?? -1);
    const reset = Math.floor(firstCall / 1000) + 75;
    expect(rateOf(listed)).toEqual(["5000", "4999", String(reset), "core", "1"]);
    expect(first).toEqual({
      core_reset: reset,
      core_reset_after_s: 75,
      core_used: { 7: 1 },
      first_core_read_ms: firstCall,
    });
    const repositories = await ask(origin, "/installation/repositories?per_page=1", 7);
    expect(rateOf(repositories)).toEqual(["5000", "4998", String(reset), "core", "2"]);
    expect(rateOf(await ask(origin, "/repos/acme/widgets/pulls/41"))).toEqual(unrated);
    const search = await Bun.fetch(`${origin}/graphql`, {
      body: JSON.stringify({ query: "query { search }" }),
      headers: { Authorization: "Bearer ghs_fake_7" },
      method: "POST",
    });
    expect(search.headers.get("X-RateLimit-Resource")).toBeNull();

    expect((await putFixture(origin, "/__fixture/requests", {})).status).toBe(200);
    expect((await counter())?.first_core_read_ms).toBe(firstCall);
    const third = await ask(origin, "/repos/acme/widgets/pulls/41", 7);
    expect(rateOf(third)).toEqual(["5000", "4997", String(reset), "core", "3"]);
    const another = await ask(origin, "/repos/acme/widgets/pulls/41", 8);
    expect(rateOf(another)).toEqual(["5000", "4999", String(reset), "core", "1"]);
    const counters = await okJSON<{
      rate: unknown;
      resources: { core: unknown; graphql: { limit: number; used: number; reset: number } };
    }>(origin, "/rate_limit", 7);
    const core = { limit: 5000, remaining: 4997, reset, used: 3 };
    expect([counters.rate, counters.resources.core]).toEqual([core, core]);
    expect(counters.resources.graphql.limit).toBeGreaterThan(0);
    expect(counters.resources.graphql.used).toBe(0);
    expect(counters.resources.graphql.reset).toBeGreaterThan(Date.now() / 1000);
    expect((await ask(origin, "/rate_limit")).status).toBe(404);

    // A window whose reset has passed begins again at the next core call, an hour long.
    const brief = await putFixture(origin, "/__fixture/rate_limit", { core_reset_after_s: 2 });
    expect(brief.status).toBe(200);
    const opened = await ask(origin, "/repos/acme/widgets/pulls/41", 7);
    const afresh = (await counter())?.first_core_read_ms ?? 0;
    const shortReset = Math.floor(afresh / 1000) + 2;
    expect(rateOf(opened)).toEqual(["5000", "4999", String(shortReset), "core", "1"]);
    // The fake runs on the real clock in a process of its own, which no fake timer reaches, so the
    // row waits for the wall clock to pass the reset second, at most the 2 s it set.
    await Bun.sleep(shortReset * 1000 - Date.now() + 10);
    const reopened = await ask(origin, "/repos/acme/widgets/pulls/41", 7);
    expect(Number(reopened.headers.get("X-RateLimit-Reset"))).toBeGreaterThanOrEqual(
      shortReset + 3600
    );
    expect(reopened.headers.get("X-RateLimit-Used")).toBe("1");
    expect((await counter())?.first_core_read_ms).toBe(afresh);

    expect((await putFixture(origin, "/__fixture/rate_limit", null)).status).toBe(200);
    expect(rateOf(await ask(origin, "/repos/acme/widgets/pulls/41", 7))).toEqual(unrated);
    expect((await ask(origin, "/rate_limit", 7)).status).toBe(404);
    expect((await ask(origin, workflows, 7)).status).toBe(404);
  });
});

test("a history delay holds each history call and no other read, and a route's own longer delay wins", async () => {
  await withFakeGithub(async (origin) => {
    expect((await putFixture(origin, "/__fixture/repos", seed)).status).toBe(200);
    const reads = [
      "/repos/acme/widgets/pulls/42/commits?per_page=100",
      "/repos/acme/widgets/pulls/41",
      `/repos/acme/widgets/compare/${base}...${head}?per_page=250`,
      "/repos/acme/widgets/pulls/42",
      `/repos/acme/widgets/compare/main...${branchEarlier}`,
    ];
    const heldFor = async (delays: Record<string, number>) => {
      expect((await putFixture(origin, "/__fixture/delays", delays)).status).toBe(200);
      expect((await putFixture(origin, "/__fixture/requests", {})).status).toBe(200);
      for (const path of reads) await okJSON<unknown>(origin, path);
      return okJSON<Requests>(origin, "/__fixture/requests");
    };
    expect((await heldFor({})).log.map((entry) => entry.delay_ms)).toEqual([0, 0, 0, 0, 0]);
    const held = await heldFor({ history: 200, pull_commits: 300 });
    expect(held.delays_ms).toEqual({ history: 200, pull_commits: 300 });
    expect(held.log.map((entry) => [entry.route, entry.delay_ms])).toEqual([
      ["pull_commits", 300],
      ["pull", 200],
      ["compare_history", 200],
      ["pull", 0],
      ["compare", 0],
    ]);
  });
});

test("a latency profile holds each route its own time and each tenth commit-pulls answer longer, counted afresh for each read, keeps each route's peak in flight, and refuses a delay it cannot keep", async () => {
  await withFakeGithub(async (origin) => {
    expect((await putFixture(origin, "/__fixture/repos", seed)).status).toBe(200);
    const profile = {
      check_runs: 20,
      commit_pulls: 20,
      compare: 20,
      every_nth: { commit_pulls: { ms: 60, nth: 10 } },
      history: 40,
      pull: 20,
      repository: 20,
    };
    expect((await putFixture(origin, "/__fixture/delays", profile)).status).toBe(200);
    const commitPulls = `/repos/acme/widgets/commits/${"9".repeat(40)}/pulls`;
    // Each answer's status is the fixture's own business; the row reads the delay it was held for.
    for (const path of [
      "/repos/acme/widgets/pulls/42",
      "/repos/acme/widgets/pulls/41",
      `/repos/acme/widgets/compare/main...${branchEarlier}`,
      `/repos/acme/widgets/commits/${branchHead}/check-runs`,
      "/repos/acme/widgets",
      "/repos/acme/widgets/pulls/42/commits",
      ...Array.from({ length: 20 }, () => commitPulls),
    ]) {
      await (await ask(origin, path)).arrayBuffer();
    }
    const profiled = await okJSON<Requests>(origin, "/__fixture/requests");
    expect(profiled.log.map((entry) => [entry.route, entry.delay_ms])).toEqual([
      ["pull", 20],
      ["pull", 40],
      ["compare", 20],
      ["check_runs", 20],
      ["repository", 20],
      ["pull_commits", 40],
      ...Array.from({ length: 20 }, (_, index) => ["commit_pulls", index % 10 === 9 ? 60 : 20]),
    ]);
    for (const entry of profiled.log) {
      expect(entry.t1 - entry.t0).toBeGreaterThanOrEqual(entry.delay_ms - 1);
    }
    const { every_nth: _slower, ...routes } = profile;
    expect([profiled.delays_ms, profiled.every_nth]).toEqual([routes, profile.every_nth]);

    // Ten at once after the counts are emptied: one of them is the tenth, and all ten are in flight
    // together, each held long enough to overlap.
    const wide = { commit_pulls: 200, every_nth: { commit_pulls: { ms: 400, nth: 10 } } };
    expect((await putFixture(origin, "/__fixture/delays", wide)).status).toBe(200);
    expect((await putFixture(origin, "/__fixture/requests", {})).status).toBe(200);
    const answers = await Promise.all(Array.from({ length: 10 }, () => ask(origin, commitPulls)));
    await Promise.all(answers.map((answer) => answer.arrayBuffer()));
    const together = await okJSON<Requests>(origin, "/__fixture/requests");
    const delays = together.log.map((entry) => entry.delay_ms).sort((a, b) => a - b);
    expect(delays).toEqual([...Array.from({ length: 9 }, () => 200), 400]);
    expect(together.peak_in_flight.commit_pulls).toBe(10);

    for (const refused of [
      [],
      { commit_pulls: "750" },
      { commit_pulls: -1 },
      { every_nth: { commit_pulls: { ms: 60, nth: 1 } } },
      { every_nth: { commit_pulls: { nth: 10 } } },
      { every_nth: { commit_pulls: 60 } },
    ]) {
      expect((await putFixture(origin, "/__fixture/delays", refused)).status).toBe(400);
    }
    const kept = await okJSON<Requests>(origin, "/__fixture/requests");
    expect([kept.delays_ms, kept.every_nth]).toEqual([{ commit_pulls: 200 }, wide.every_nth]);
  });
});

test("a fault that never answers holds each request it matches, past the listener's 10 s idle bound, until its caller goes away, counts it unanswered, and counts the caller's next try as its next attempt", async () => {
  await withFakeGithub(async (origin) => {
    expect((await putFixture(origin, "/__fixture/repos", seed)).status).toBe(200);
    const path = "/repos/acme/widgets/pulls/42";
    const never = { count: 2, key: "acme/widgets#42", route: "pull", status: "never" };
    expect((await putFixture(origin, "/__fixture/faults", [never])).status).toBe(200);
    /** The log once the fake has counted every request it holds: it counts one when its caller
     *  has gone, a moment after the caller's abort. */
    const counted = async () => {
      for (;;) {
        const requests = await okJSON<Requests>(origin, "/__fixture/requests");
        if (requests.log.every((entry) => entry.t1 > 0)) return requests;
        await Bun.sleep(20);
      }
    };
    const unanswered = async (holdMs: number) => {
      const caller = new AbortController();
      const asked = Bun.fetch(`${origin}${path}`, { signal: caller.signal }).then(
        () => "answered",
        () => "gone"
      );
      expect(await Promise.race([asked, Bun.sleep(holdMs).then(() => "held")])).toBe("held");
      caller.abort();
      expect(await asked).toBe("gone");
      await counted();
    };
    // The fake is a process of its own whose listener times out an idle request on the real clock
    // some 10 to 12 s after it arrived, so only a real wait past that shows the hold outlasts it.
    await unanswered(15_000);
    await unanswered(200);
    expect((await okJSON<Pulled>(origin, path)).number).toBe(42);
    const requests = await counted();
    expect(
      requests.log.map((entry) => [
        entry.route,
        entry.attempt,
        entry.status,
        entry.fault,
        entry.aborted,
      ])
    ).toEqual([
      ["pull", 1, 0, true, true],
      ["pull", 2, 0, true, true],
      ["pull", 3, 200, false, false],
    ]);
    expect(requests.routes.pull?.["acme/widgets#42"]).toMatchObject({
      fetches: 1,
      most_attempts: 3,
      requests: 3,
      statuses: { "0": 2, "200": 1 },
    });
  });
});

// A fork's commit read names the parent's pull request whose head it is, answered as in the
// parent, and the parent, which the App is not installed on, answers its pull request to the
// fork's installation token while it is public and hides it once it is private. The fork's own
// read names the parent as GitHub's `parent` does, which Dispatch reads before it takes a pull
// request of another repository as the parent's.
test(
  "a fork's commit names its parent's pull request, which another installation's token reads",
  async () => {
    const run = await runBounded({
      argv: [
        process.execPath,
        "--eval",
        againstFake(`const head = "2".repeat(40);
const seed = (visibility) => ({
  "acme/fork": {
    installation_id: 1, contents: "read", pull_requests: "read", visibility: "PUBLIC",
    commit_pulls: {[head]: ["acme-upstream/widgets#7"]}, parent: "acme-upstream/widgets"
  },
  "acme-upstream/widgets": {
    installation_id: 2, contents: "read", pull_requests: "read", installation_missing: true,
    visibility,
    pulls: {7: {head_sha: head, head_repo: "acme/fork", head_ref: "PPR-1-popup", base_ref: "main",
      state: "open", title: "Fix the popup"}}
  }
});
const put = async (body) => assert.equal((await fetch(origin + "/__fixture/repos", {
  method: "PUT", headers: {"Content-Type": "application/json"}, body: JSON.stringify(body)
})).status, 200);
const asFork = {headers: {Authorization: "Bearer ghs_fake_1"}};
await put(seed("PUBLIC"));
const named = await fetch(origin + "/repos/acme/fork/commits/" + head + "/pulls", asFork);
assert.equal(named.status, 200);
const pulls = await named.json();
assert.deepEqual(
  pulls.map((pull) => [pull.number, pull.base.repo.full_name, pull.head.repo.full_name, pull.html_url]),
  [[7, "acme-upstream/widgets", "acme/fork", "https://github.com/acme-upstream/widgets/pull/7"]]
);
assert.equal((await fetch(origin + "/repos/acme/fork/commits/" + head, asFork)).status, 422,
  "a commit only another repository's pull request names is no commit the fork is seeded with");
const read = await fetch(origin + "/repos/acme-upstream/widgets/pulls/7", asFork);
assert.equal(read.status, 200, "the public parent answers the fork's installation token");
assert.deepEqual(await read.json(), pulls[0]);
const fork = await (await fetch(origin + "/repos/acme/fork", asFork)).json();
assert.deepEqual([fork.fork, fork.parent?.full_name], [true, "acme-upstream/widgets"],
  "the fork's read names the repository it is a fork of");
const answered = (await (await fetch(origin + "/__fixture/requests")).json()).log;
assert.deepEqual(
  answered.filter((entry) => entry.route === "pull")
    .map((entry) => [entry.key, entry.installation, entry.status]),
  [["acme-upstream/widgets#7", 1, 200]],
  "the request log names the installation the token names"
);
await put(seed("PRIVATE"));
assert.equal((await fetch(origin + "/repos/acme-upstream/widgets/pulls/7", asFork)).status, 404,
  "a private parent hides its pull request from another installation's token");
assert.equal((await fetch(origin + "/repos/acme-upstream/widgets/pulls/7/commits", asFork)).status,
  404, "and its commits");
console.log("PASS parent pull named by the fork's commit, read with the fork's token while public, hidden once private");
process.exit(0);`),
      ],
      bound: "short",
      env: withoutHarnessPort("fakeGithub"),
      from: import.meta.url,
    });
    console.log(run.stdout);
    expect(run.code, run.stderr).toBe(0);
    expect(run.stdout).toContain("PASS parent pull named by the fork's commit");
  },
  rowLimit("short")
);

// The results read's commit-pulls answer names each pull request's base repository, the repository
// read says whether it is a fork, and a commit GitHub no longer holds answers 422 on both commit
// routes, which still count it.
test(
  "a pull request names its base repository, a fork says so, and a gone commit answers 422",
  async () => {
    const run = await runBounded({
      argv: [
        process.execPath,
        "--eval",
        againstFake(`const sha = "7".repeat(40);
const gone = "9".repeat(40);
// The gone commit is also a bare commit the repository held, so the 422 comes from gone_commits.
const seed = {
  "acme/widgets": {
    installation_id: 1, contents: "read", pull_requests: "read",
    commit_pulls: {[sha]: [5, 6]},
    commits: [gone],
    gone_commits: [gone],
    pulls: {
      5: {head_sha: "5".repeat(40), state: "open", title: "Its own repository's"},
      6: {head_sha: "6".repeat(40), state: "open", title: "Another repository's", base_repo: "upstream/widgets"}
    }
  },
  "acme/forked": {installation_id: 1, contents: "read", pull_requests: "read", fork: true}
};
assert.equal((await fetch(origin + "/__fixture/repos", {
  method: "PUT", headers: {"Content-Type": "application/json"}, body: JSON.stringify(seed)
})).status, 200);
// The repository read answers only a credential, so it is read as the App's installation reads it.
const get = async (path, init) => {
  const response = await fetch(origin + path, init);
  assert.equal(response.status, 200, path);
  return response.json();
};
const installation = {headers: {Authorization: "Bearer ghs_fake_1"}};
const pulls = await get("/repos/acme/widgets/commits/" + sha + "/pulls");
assert.deepEqual(pulls.map((pull) => [pull.number, pull.base.repo.full_name]),
  [[5, "acme/widgets"], [6, "upstream/widgets"]]);
assert.equal((await get("/repos/acme/forked", installation)).fork, true);
assert.equal((await get("/repos/acme/widgets", installation)).fork, false);
for (const path of ["/commits/" + gone + "/pulls", "/commits/" + gone]) {
  const response = await fetch(origin + "/repos/acme/widgets" + path);
  assert.equal(response.status, 422, path);
  assert.deepEqual(await response.json(), {message: "No commit found for SHA: " + gone}, path);
}
const counters = await get("/__fixture/requests");
assert.equal(counters.routes.commit_pulls["acme/widgets@" + gone].requests, 1);
console.log("PASS base repositories, a fork, and a gone commit's 422 on both commit routes, counted");
process.exit(0);`),
      ],
      bound: "short",
      env: withoutHarnessPort("fakeGithub"),
      from: import.meta.url,
    });
    console.log(run.stdout);
    expect(run.code, run.stderr).toBe(0);
    expect(run.stdout).toContain("PASS base repositories, a fork, and a gone commit's 422");
  },
  rowLimit("short")
);

// The CI reconcile's head read lists a commit's check runs and then its check suites: a run
// answers the commit asked and its pull requests as GitHub's minimal pull request, with a base
// repository, and a suite answers its head branch and its pull requests the same way, a parent
// repository's among them, each read counted by commit.
test(
  "the check-suites read answers a seeded suite and counts it by commit",
  async () => {
    const module = fileURLToPath(new URL("../fake-github.ts", import.meta.url));
    const run = await runBounded({
      argv: [
        process.execPath,
        "--eval",
        `import { strict as assert } from "node:assert";
let origin = "";
const log = console.log;
console.log = (line) => {
  const match = /fake github listener on (127\\.0\\.0\\.1:\\d+)/.exec(String(line));
  if (match) origin = "http://" + match[1];
  log(line);
};
// Static import would boot the side-effectful listener before its ready-line capture is installed.
await import(${JSON.stringify(module)});
assert.ok(origin, "fake GitHub did not report its address");
const sha = "5".repeat(40);
const bare = "6".repeat(40);
const seed = {"acme/widgets": {
  installation_id: 1, contents: "read", pull_requests: "read",
  check_runs: {
    [sha]: [{id: 1, name: "ci-ok", status: "completed", conclusion: "success", check_suite_id: 11, pull_requests: [5]}],
    [bare]: [{id: 2, name: "ci-ok", status: "completed", conclusion: "success", check_suite_id: 12}]
  },
  check_suites: {[sha]: [
    {id: 11, status: "completed", conclusion: "success", head_branch: "refs/pull/5/head"},
    {id: 13, status: "completed", conclusion: "success", app_id: 777, pull_requests: [6], pull_requests_base: "upstream/widgets"}
  ]}
}};
assert.equal((await fetch(origin + "/__fixture/repos", {
  method: "PUT", headers: {"Content-Type": "application/json"}, body: JSON.stringify(seed)
})).status, 200);
const get = async (path) => {
  const response = await fetch(origin + path);
  assert.equal(response.status, 200, path);
  return response.json();
};
const runs = await get("/repos/acme/widgets/commits/" + sha + "/check-runs");
assert.equal(runs.check_runs[0].head_sha, sha);
assert.equal(runs.check_runs[0].pull_requests[0].number, 5);
assert.match(runs.check_runs[0].pull_requests[0].base.repo.url, /\\/repos\\/acme\\/widgets$/);
const unlisted = await get("/repos/acme/widgets/commits/" + bare + "/check-runs");
assert.deepEqual(unlisted.check_runs[0].pull_requests, []);
const suites = await get("/repos/acme/widgets/commits/" + sha + "/check-suites");
assert.equal(suites.total_count, 2);
assert.equal(suites.check_suites[0].head_branch, "refs/pull/5/head");
assert.equal(suites.check_suites[0].head_sha, sha);
assert.deepEqual(suites.check_suites[0].pull_requests, []);
assert.equal(suites.check_suites[0].repository.full_name, "acme/widgets");
assert.equal(suites.check_suites[0].app.id, 15368);
assert.equal(suites.check_suites[0].app.slug, "github-actions");
assert.equal(suites.check_suites[1].app.id, 777);
assert.equal(suites.check_suites[1].app.slug, "app-777");
assert.equal(suites.check_suites[1].head_branch, null);
assert.match(suites.check_suites[1].pull_requests[0].base.repo.url, /\\/repos\\/upstream\\/widgets$/);
assert.equal(suites.check_suites[1].pull_requests[0].number, 6);
assert.deepEqual((await get("/repos/acme/widgets/commits/" + bare + "/check-suites")).check_suites, []);
assert.equal((await fetch(origin + "/repos/acme/gadgets/commits/" + sha + "/check-suites")).status, 404);
const counters = await get("/__fixture/requests");
assert.equal(counters.routes.check_suites["acme/widgets@" + sha].requests, 1);
assert.equal(counters.routes.check_suites["acme/widgets@" + bare].requests, 1);
console.log("PASS check-suites read, run commits and listed pull requests, counted by commit");
process.exit(0);`,
      ],
      bound: "short",
      env: withoutHarnessPort("fakeGithub"),
      from: import.meta.url,
    });
    console.log(run.stdout);
    expect(run.code, run.stderr).toBe(0);
    expect(run.stdout).toContain("PASS check-suites read, run commits and listed pull requests");
  },
  rowLimit("short")
);
