import { expect, test } from "bun:test";
import type { CiHeadV2 } from "@legion/contracts/dispatch-api-v2";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { runDispatchCli } from "../dispatch-cli";

const directory = temporaryDirectories("dispatch-ci-head");
const sha = "0123456789abcdef0123456789abcdef01234567";
const route = `/api/v2/ci/heads/acme/widgets/${sha}`;
const madeAt = "2026-12-15T02:10:00Z";
const run = {
  check_suite_id: null,
  workflow_event: null,
  started_at: null,
  unresolved: false,
  revision: 2,
};

/** A held head that is settled and complete, with a run of every part GitHub gave, a queued run of
 *  another App that GitHub gave no slug, conclusion, time or URL, a failed status with its target
 *  URL and creator, and a status GitHub gave neither. */
const held: CiHeadV2 = {
  repo: "acme/widgets",
  sha,
  held: true,
  unread: null,
  revision: 2,
  revision_at: madeAt,
  settled: true,
  complete: true,
  checks: [
    {
      ...run,
      name: "external",
      app_id: 99,
      app_slug: null,
      check_run_id: 8,
      status: "queued",
      conclusion: null,
      completed_at: null,
      url: null,
    },
    {
      ...run,
      name: "go-checks",
      app_id: 15368,
      app_slug: "github-actions",
      check_run_id: 100,
      check_suite_id: 1000,
      workflow_event: "pull_request",
      status: "completed",
      conclusion: "failure",
      started_at: "2026-12-15T01:00:00Z",
      completed_at: "2026-12-15T01:05:00Z",
      url: "https://github.com/acme/widgets/runs/100",
    },
    {
      ...run,
      name: "go-checks",
      app_id: 15368,
      app_slug: "github-actions",
      check_run_id: 101,
      status: "completed",
      conclusion: "success",
      completed_at: "2026-12-15T02:05:00Z",
      url: "https://github.com/acme/widgets/runs/101",
    },
  ],
  statuses: [
    {
      context: "ci/legacy",
      state: "failure",
      target_url: "https://ci.example/legacy/12",
      created_at: "2026-12-15T02:06:00Z",
      creator_login: "ci-bot",
      creator_id: 41,
      revision: 2,
    },
    {
      context: "deploy",
      state: "pending",
      target_url: null,
      created_at: "2026-12-15T02:07:00Z",
      creator_login: null,
      creator_id: null,
      revision: 1,
    },
  ],
};

const heldHeader = [
  `acme/widgets@${sha}: revision 2, which intake made at ${madeAt}.`,
  "Not proven current: it is the newest revision the copy applied, and a later one may not have reached it.",
  "Settled: every check had finished and its settlement was ready at that revision.",
  "Complete: a whole read of GitHub made that revision.",
];

/** A head the copy does not hold, for the reason `unread` names. */
function unread(reason: "absent" | "not_held"): CiHeadV2 {
  return {
    repo: "acme/widgets",
    sha,
    held: false,
    unread: reason,
    revision: null,
    revision_at: null,
    settled: null,
    complete: null,
    checks: null,
    statuses: null,
  };
}

async function cli(argv: readonly string[], answer: () => Response) {
  const root = directory();
  const requests: string[] = [];
  let output = "";
  const code = await runDispatchCli(
    argv,
    {
      HOME: root,
      DISPATCH_STATE_DIR: root,
      DISPATCH_URL: "https://dispatch.example.com",
      DISPATCH_TOKEN: fixtureSecret("dsp"),
      DISPATCH_HOST: "omp",
      DISPATCH_SESSION_ID: "ci-head-cli",
    },
    {
      cwd: root,
      stdout: (text) => {
        output += text;
      },
      stderr: (text) => {
        output += text;
      },
      readText: () => {
        throw new Error("this call reads no file");
      },
      fetchImpl: Object.assign(
        async (input: Parameters<typeof fetch>[0], init?: Parameters<typeof fetch>[1]) => {
          const url = new URL(new Request(input, init).url);
          requests.push(`${url.pathname}${url.search}`);
          if (url.pathname !== route)
            return Response.json({ error: "unexpected route" }, { status: 500 });
          return answer();
        },
        { preconnect: fetch.preconnect }
      ),
    }
  );
  return { code, output, requests };
}

async function lines(answer: unknown) {
  const result = await cli(["ci-head", "--repo", "acme/widgets", "--sha", sha], () =>
    Response.json(answer)
  );
  expect(result.code, result.output).toBe(0);
  expect(result.requests).toEqual([route]);
  return result.output.trimEnd().split("\n");
}

// The command reads the one route and prints the head's revision and intake's time of it apart
// from any claim that it is current, its two flags, each run by name, App and check-run id, both
// attempts of go-checks among them, and each status by context, each part GitHub gave none of
// named as missing. A command that dropped a missing part, kept only the newest attempt or left
// the statuses out fails.
test("dispatch ci-head prints each run and status of a held head with every missing part named", async () => {
  expect(await lines(held)).toEqual([
    ...heldHeader,
    "Check runs: 3",
    "- external: run 8 by no App slug (app 99), queued, no conclusion, no URL",
    "- go-checks: run 100 by github-actions (app 15368), completed, failure, https://github.com/acme/widgets/runs/100, event pull_request",
    "- go-checks: run 101 by github-actions (app 15368), completed, success, https://github.com/acme/widgets/runs/101",
    "Commit statuses: 2",
    "- ci/legacy: failure, https://ci.example/legacy/12, created 2026-12-15T02:06:00Z, creator ci-bot, creator id 41, revision 2",
    "- deploy: pending, no target URL, created 2026-12-15T02:07:00Z, no creator login, no creator id, revision 1",
  ]);

  const json = await cli(["ci-head", "--repo", "acme/widgets", "--sha", sha, "--json"], () =>
    Response.json(held)
  );
  expect(json.code, json.output).toBe(0);
  expect(JSON.parse(json.output)).toEqual(held);
});

// A partial view, one intake had not settled and an unresolved run each say they prove no pass,
// so the successful run beside them never reads as a passing head; the unsettled line names a
// pending settlement as well as an unfinished check, since every check can have finished first.
test("dispatch ci-head never prints a partial, unsettled or unresolved view as a pass", async () => {
  const last = held.checks?.[2];
  if (last === undefined) throw new Error("the held fixture holds no third run");
  const partial: CiHeadV2 = {
    ...held,
    settled: false,
    complete: false,
    checks: [{ ...last, unresolved: true }],
    statuses: [],
  };
  expect(await lines(partial)).toEqual([
    heldHeader[0],
    heldHeader[1],
    "Not settled: at that revision a check had not finished or its settlement was pending, so this view proves no pass.",
    "Not complete: a partial view, which may lack a run or a status GitHub has, so nothing here proves a check passed.",
    "Check runs: 1",
    "- go-checks: run 101 by github-actions (app 15368), completed, success, https://github.com/acme/widgets/runs/101, unresolved: two completed observations differ, so it proves no pass",
    "Commit statuses: none in the copy.",
  ]);
});

// A head holding statuses alone, a head holding neither, and the answer of a Dispatch server
// older than revision_at and statuses each say what the copy holds: no run is no pass, and a
// missing member is unknown, never none.
test("dispatch ci-head names statuses alone, an empty head and an answer without statuses", async () => {
  const statusesAlone = await lines({ ...held, checks: [] });
  expect(statusesAlone.slice(4)).toEqual([
    "Check runs: none in the copy.",
    "Commit statuses: 2",
    "- ci/legacy: failure, https://ci.example/legacy/12, created 2026-12-15T02:06:00Z, creator ci-bot, creator id 41, revision 2",
    "- deploy: pending, no target URL, created 2026-12-15T02:07:00Z, no creator login, no creator id, revision 1",
  ]);
  expect((await lines({ ...held, checks: [], statuses: [] })).slice(4)).toEqual([
    "Check runs: none in the copy.",
    "Commit statuses: none in the copy.",
  ]);
  const older = await lines({
    repo: held.repo,
    sha,
    held: true,
    unread: null,
    revision: 2,
    settled: true,
    complete: true,
    checks: [],
  });
  expect(older[0]).toBe(`acme/widgets@${sha}: revision 2; the answer names no time of it.`);
  expect(older.at(-1)).toBe("Commit statuses: not in this answer, so unknown.");
});

// A head the copy has no record of, and one whose record holds no revision, print unread with
// the reason and no revision, run or status: an empty answer must never read as a head with no
// failure.
test("dispatch ci-head prints a head the copy does not hold as unread", async () => {
  for (const [reason, why] of [
    ["absent", "Dispatch's copy of CI evidence holds no record of this head"],
    ["not_held", "the copy holds this head's record and no revision of it yet"],
  ] as const) {
    expect(await lines(unread(reason))).toEqual([
      `acme/widgets@${sha}: unread (${reason}): ${why}. Nothing here is a pass.`,
    ]);
  }
});

// A credential the route refuses fails the command with Dispatch's code, and prints no head.
test("dispatch ci-head fails with the code of a refused credential", async () => {
  const result = await cli(["ci-head", "--repo", "acme/widgets", "--sha", sha], () =>
    Response.json(
      { code: "RESULTS_ONLY_TOKEN", error: "a results token may not call this route" },
      { status: 403 }
    )
  );
  expect(result.code).not.toBe(0);
  expect(result.output).toContain("RESULTS_ONLY_TOKEN");
  expect(result.output).not.toContain("revision");
});

// A commit that is no whole lowercase SHA, and a repository that is no owner/name, are refused
// before any request: the copy keys a head by its whole SHA, so a prefix would read as absent.
test("dispatch ci-head refuses a short or upper-case commit and a bare repository", async () => {
  for (const argv of [
    ["ci-head", "--repo", "acme/widgets", "--sha", sha.slice(0, 12)],
    ["ci-head", "--repo", "acme/widgets", "--sha", sha.toUpperCase()],
    ["ci-head", "--repo", "acme", "--sha", sha],
  ]) {
    const result = await cli(argv, () => Response.json(held));
    expect(result.code, argv.join(" ")).not.toBe(0);
    expect(result.requests, argv.join(" ")).toEqual([]);
  }
});
