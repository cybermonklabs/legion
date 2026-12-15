import { expect, test } from "bun:test";
import type { CiHeadV2 } from "@legion/contracts/dispatch-api-v2";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { runDispatchCli } from "../dispatch-cli";

const directory = temporaryDirectories("dispatch-ci-head");
const sha = "0123456789abcdef0123456789abcdef01234567";
const route = `/api/v2/ci/heads/acme/widgets/${sha}`;
const run = {
  check_suite_id: null,
  workflow_event: null,
  started_at: null,
  unresolved: false,
  revision: 2,
};

/** A held head that is settled and complete, with a run of every part GitHub gave and a queued
 *  run of another App that GitHub gave no slug, conclusion, time or URL. */
const held: CiHeadV2 = {
  repo: "acme/widgets",
  sha,
  held: true,
  unread: null,
  revision: 2,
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
};

/** A head the copy does not hold, for the reason `unread` names. */
function unread(reason: "absent" | "not_held"): CiHeadV2 {
  return {
    repo: "acme/widgets",
    sha,
    held: false,
    unread: reason,
    revision: null,
    settled: null,
    complete: null,
    checks: null,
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

// The command reads the one route and prints the head's revision, its two flags and each run by
// name, App and check-run id, both attempts of go-checks among them, each part GitHub gave none of
// named as missing. A command that dropped a missing part, or kept only the newest attempt, fails.
test("dispatch ci-head prints each run of a held head with every missing part named", async () => {
  const result = await cli(["ci-head", "--repo", "acme/widgets", "--sha", sha], () =>
    Response.json(held)
  );
  expect(result.code, result.output).toBe(0);
  expect(result.requests).toEqual([route]);
  expect(result.output.trimEnd().split("\n")).toEqual([
    `acme/widgets@${sha}: revision 2.`,
    "Settled: every check had finished at that revision.",
    "Complete: a whole read of GitHub made that revision.",
    "- external: run 8 by no App slug (app 99), queued, no conclusion, no URL",
    "- go-checks: run 100 by github-actions (app 15368), completed, failure, https://github.com/acme/widgets/runs/100, event pull_request",
    "- go-checks: run 101 by github-actions (app 15368), completed, success, https://github.com/acme/widgets/runs/101",
  ]);

  const json = await cli(["ci-head", "--repo", "acme/widgets", "--sha", sha, "--json"], () =>
    Response.json(held)
  );
  expect(json.code, json.output).toBe(0);
  expect(JSON.parse(json.output)).toEqual(held);
});

// A partial view, one not settled and an unresolved run each say they prove no pass, so the
// successful run beside them never reads as a passing head; a command that printed the flags as
// bare words would not.
test("dispatch ci-head never prints a partial, unsettled or unresolved view as a pass", async () => {
  const last = held.checks?.[2];
  if (last === undefined) throw new Error("the held fixture holds no third run");
  const partial: CiHeadV2 = {
    ...held,
    settled: false,
    complete: false,
    checks: [{ ...last, unresolved: true }],
  };
  const result = await cli(["ci-head", "--repo", "acme/widgets", "--sha", sha], () =>
    Response.json(partial)
  );
  expect(result.code, result.output).toBe(0);
  expect(result.output.trimEnd().split("\n")).toEqual([
    `acme/widgets@${sha}: revision 2.`,
    "Not settled: a check had not finished at that revision, so this view proves no pass.",
    "Not complete: a partial view, which may lack a run GitHub has, so no run here proves a check passed.",
    "- go-checks: run 101 by github-actions (app 15368), completed, success, https://github.com/acme/widgets/runs/101, unresolved: two completed observations differ, so it proves no pass",
  ]);
});

// A head the copy has no record of, and one whose record holds no revision, print unread with
// the reason and no revision or run: an empty answer must never read as a head with no failure.
test("dispatch ci-head prints a head the copy does not hold as unread", async () => {
  for (const [reason, why] of [
    ["absent", "Dispatch's copy of CI evidence holds no record of this head"],
    ["not_held", "the copy holds this head's record and no revision of it yet"],
  ] as const) {
    const result = await cli(["ci-head", "--repo", "acme/widgets", "--sha", sha], () =>
      Response.json(unread(reason))
    );
    expect(result.code, result.output).toBe(0);
    expect(result.output.trimEnd()).toBe(
      `acme/widgets@${sha}: unread (${reason}): ${why}. Nothing here is a pass.`
    );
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
