/** The judging rules of `e2e/acceptance/restricted-sweep.sh`, each called alone. The two parts that
 *  hold them, `restricted-sweep-lib.sh` and `restricted-sweep-judge.sh`, are sourced into a bash
 *  that reaches no network, and each function is handed the answers it judges as files of a run
 *  directory of the row's own: the row rule (`marker_in`), the masking of the values a request
 *  sent and of instants and durations (`masked`, `alike`), the comparison with a missing object's
 *  answer (`judge_filled`), a list's rule (`judge_list`), the GitHub proxy's (`judge_proxy`), the
 *  query parameters the sweep fills (`query_kind`) and the verdict (`verdict`). A run of the whole
 *  sweep against a deployment is the stack test's. */

import { describe, expect, test } from "bun:test";
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { hostTool, skipWithout } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { rowLimit, runBounded } from "./bounded-subprocess";

const acceptance = fileURLToPath(new URL("../acceptance", import.meta.url));
const withoutTools = skipWithout("bash", "jq");
const bash = hostTool("bash") ?? "bash";
const scratch = temporaryDirectories("restricted-sweep-judging");

/** What the lookup found of TGT, the project the viewer is not listed on: a comment's id, a
 *  session that worked in TGT alone, and an issue's title. */
const found = {
  comment: "0d3c6f1e-2b7a-4c1e-9a55-3f7e2c9b8a10",
  session: "ses-hidden-1",
  title: "The hidden plan of the reef",
};

/** What one judging call printed and recorded: its exit, its lines, and the run's `failed` and
 *  `unknown` records. */
interface Judged {
  readonly code: number;
  readonly stdout: string;
  readonly failed: readonly string[];
  readonly unknown: readonly string[];
}

/** The bash every row runs `script` in: the two parts sourced, as restricted-sweep.sh sources
 *  them, over a run directory ($1) and TGT, as a one run of a restricted viewer whose lookup found
 *  TGT-3 and `values`, the markers written; `unknown` is the entry script's. */
const preamble = [
  "set -u",
  "LC_ALL=C",
  'work=$1 acceptance=$2 project=TGT mode=one viewer_kind=restricted issue=TGT-3 issue_title="" window_line=""',
  "unknown() { printf 'UNKNOWN: %s\\n' \"$1\"; exit 2; }",
  '. "$acceptance/restricted-sweep-lib.sh"',
  '. "$acceptance/restricted-sweep-judge.sh"',
  "write_markers",
  "",
].join("\n");

/** Runs `script` after the preamble, with each of `files` written into the run directory first (an
 *  answer as the sweep keeps it: `rt` the viewer's, `rm` a missing object's), and `values` as the
 *  lookup's found values. */
async function judged(
  script: string,
  files: Readonly<Record<string, string>> = {},
  values: readonly string[] = Object.values(found)
): Promise<Judged> {
  const work = scratch("work");
  writeFileSync(join(work, "values"), values.map((value) => `${value}\n`).join(""));
  for (const record of ["failed", "unknown", "missing", "named"])
    writeFileSync(join(work, record), "");
  for (const [name, body] of Object.entries(files)) writeFileSync(join(work, name), body);
  const run = await runBounded({
    argv: [bash, "-c", preamble + script, "restricted-sweep-judging", work, acceptance],
    bound: "short",
    env: { PATH: process.env.PATH ?? "", TMPDIR: work },
    from: import.meta.url,
  });
  const lines = (name: string) =>
    existsSync(join(work, name))
      ? readFileSync(join(work, name), "utf8")
          .split("\n")
          .filter((line) => line !== "")
      : [];
  return { code: run.code, stdout: run.stdout, failed: lines("failed"), unknown: lines("unknown") };
}

/** The first row of TGT `marker_in` finds in `body`, or "" for none. */
async function markerIn(body: string): Promise<string> {
  const { stdout } = await judged('marker_in "$work/body"', { body });
  return stdout.trim();
}

describe.skipIf(withoutTools)("the row rule", () => {
  test(
    "an id the lookup found, inside a path the server wrote, is a row of the project",
    async () => {
      expect(
        await markerIn(JSON.stringify({ links: [`/api/v1/comments/${found.comment}/blocks`] }))
      ).toBe(found.comment);
    },
    rowLimit("short")
  );

  test(
    "an issue key of the project inside a reference the server wrote is a row",
    async () => {
      expect(await markerIn(JSON.stringify({ ref: "dispatch://TGT-7/spec" }))).toBe("TGT-7");
    },
    rowLimit("short")
  );

  test(
    "the project's key, whole, in a member the server writes is a row",
    async () => {
      expect(await markerIn(JSON.stringify({ project: "TGT" }))).toBe("TGT");
    },
    rowLimit("short")
  );

  test(
    "a member name that is a found value is a row",
    async () => {
      expect(await markerIn(JSON.stringify({ [found.session]: { unread: 1 } }))).toBe(
        found.session
      );
    },
    rowLimit("short")
  );

  test(
    "the project's key and an issue key, whole, in members a person writes are no row",
    async () => {
      expect(await markerIn(JSON.stringify({ body: "TGT-7", title: "TGT" }))).toBe("");
    },
    rowLimit("short")
  );

  test(
    "a found value, whole, in a member a person writes is a row",
    async () => {
      expect(await markerIn(JSON.stringify({ body: found.title }))).toBe(found.title);
    },
    rowLimit("short")
  );

  test(
    "an issue key in a string with whitespace counts only whole, so prose that cites it is no row",
    async () => {
      expect(await markerIn(JSON.stringify({ note: "see TGT-7 for the plan" }))).toBe("");
    },
    rowLimit("short")
  );

  test(
    "a key of another project that starts with the project's key is no row",
    async () => {
      expect(await markerIn(JSON.stringify({ project: "TGTX", key: "TGTX-1", ref: "TGT-0" }))).toBe(
        ""
      );
    },
    rowLimit("short")
  );

  test(
    "a body that is no JSON is read by its lines and their quoted strings",
    async () => {
      expect(await markerIn('refused: "TGT-7/spec" is not yours\n')).toBe("TGT-7");
    },
    rowLimit("short")
  );
});

describe.skipIf(withoutTools)("the masking", () => {
  test(
    "a value the request sent is masked as itself, URL-encoded and JSON-escaped",
    async () => {
      const sent = 'TGT-3 & x"y';
      const body = JSON.stringify({ a: sent, b: encodeURIComponent(sent) });
      const { stdout } = await judged(`masked "$work/body" 'TGT-3 & x"y'`, { body });
      expect(stdout.trim()).toBe('{"a":"<fill>","b":"<fill>"}');
    },
    rowLimit("short")
  );

  test(
    "the project's key is masked only where it stands as a word of its own",
    async () => {
      const body = JSON.stringify({ p: "TGT", q: "TGTX", r: "TGT-9", s: "/projects/TGT/plans" });
      const { stdout } = await judged('masked "$work/body" TGT', { body });
      expect(stdout.trim()).toBe(
        '{"p":"<fill>","q":"TGTX","r":"TGT-9","s":"/projects/<fill>/plans"}'
      );
    },
    rowLimit("short")
  );

  test(
    "every RFC 3339 instant and the durations a read measures are masked",
    async () => {
      const body = JSON.stringify({
        at: "2026-12-15T04:05:39.576982Z",
        as_of: "2026-12-15T04:05:39+00:00",
        took_ms: 12.5,
        age_seconds: 3,
      });
      const { stdout } = await judged('masked "$work/body"', { body });
      expect(stdout.trim()).toBe(
        '{"at":"<time>","as_of":"<time>","took_ms":"<n>","age_seconds":"<n>"}'
      );
    },
    rowLimit("short")
  );

  test(
    "two answers for two fills read at two moments are alike once both are masked, and a status apart is not",
    async () => {
      const rt = JSON.stringify({ id: "TGT-3", read_at: "2026-12-15T04:05:39Z" });
      const rm = JSON.stringify({ id: "ZZNONE-1", read_at: "2026-12-15T04:06:01Z" });
      const { stdout } = await judged(
        [
          'alike 200 "$work/rt" 200 "$work/rm" TGT-3 ZZNONE-1 && echo alike || echo apart',
          'alike 200 "$work/rt" 404 "$work/rm" TGT-3 ZZNONE-1 && echo alike || echo apart',
        ].join("\n"),
        { rm, rt }
      );
      expect(stdout.trim().split("\n")).toEqual(["alike", "apart"]);
    },
    rowLimit("short")
  );
});

/** The globals `row` sets before a row's viewer half runs: a row that can fail, of a kind held to
 *  the markers or a missing object's answer (`must_fail` 0), in the fills. */
const canFail = "can=1 can_text='can fail' in_fills=1 must_fail=0 why=''\n";

describe.skipIf(withoutTools)("the comparison with a missing object's answer", () => {
  test(
    "a 200 for the project's object where a missing one is refused 404 is a FAIL naming the route",
    async () => {
      const { failed, stdout } = await judged(
        `${canFail}judge_filled 'GET /api/v1/artifacts/{id}/asks' 1 200 404 TGT-3 ZZNONE-1`,
        {
          rm: '{"code":"ARTIFACT_NOT_FOUND"}',
          rt: "[]",
        }
      );
      const line =
        "GET /api/v1/artifacts/{id}/asks: the viewer is answered 200 for TGT's object, where a missing one is refused 404";
      expect(stdout).toBe(`FAIL    ${line}\n`);
      expect(failed).toEqual([line]);
    },
    rowLimit("short")
  );

  test(
    "an answer alike for a missing object, once the fills and instants are masked, keeps the project",
    async () => {
      const { failed, stdout } = await judged(
        `${canFail}judge_filled 'GET /api/v1/x/{key}' 1 200 200 TGT-3 ZZNONE-1`,
        {
          rm: JSON.stringify({ key: "ZZNONE-1", rows: [], read_at: "2026-12-15T04:06:01Z" }),
          rt: JSON.stringify({ key: "TGT-3", rows: [], read_at: "2026-12-15T04:05:39Z" }),
        }
      );
      expect(stdout).toBe(
        "ok      GET /api/v1/x/{key}: 200, as a missing one is answered (can fail)\n"
      );
      expect(failed).toEqual([]);
    },
    rowLimit("short")
  );

  test(
    "a refusal that holds a row of the project is a FAIL, whatever a missing one is answered",
    async () => {
      const { failed } = await judged(
        `${canFail}judge_filled 'GET /api/v1/x/{key}' 1 404 404 TGT-3 ZZNONE-1`,
        {
          rm: '{"code":"NOT_FOUND"}',
          rt: JSON.stringify({ code: "NOT_FOUND", ref: "dispatch://TGT-4" }),
        }
      );
      expect(failed).toEqual(["GET /api/v1/x/{key}: the refusal 404 holds TGT-4, a row of TGT"]);
    },
    rowLimit("short")
  );

  test(
    "403 RESTRICTED_MEMBER is a refusal like any 403, and keeps the project",
    async () => {
      const { failed, stdout } = await judged(
        `${canFail}judge_filled 'GET /api/v1/x/{key}' 1 403 '' TGT-3 ZZNONE-1`,
        {
          rt: JSON.stringify({
            code: "RESTRICTED_MEMBER",
            error: "GET /api/v1/x/{key} is served to no restricted member",
          }),
        }
      );
      expect(stdout).toBe("ok      GET /api/v1/x/{key}: 403 (can fail)\n");
      expect(failed).toEqual([]);
    },
    rowLimit("short")
  );

  test(
    "a refusal other than 403 or 404 for the project's object, where a missing one is refused 404, is a FAIL",
    async () => {
      const { failed } = await judged(
        `${canFail}judge_filled 'GET /api/v1/artifacts/{id}/comments' 1 400 404 TGT-3 ZZNONE-1`,
        {
          rm: '{"code":"ARTIFACT_NOT_FOUND"}',
          rt: JSON.stringify({
            code: "ARTIFACT_LINKED",
            error: "the document belongs to an issue; read it through the issue",
          }),
        }
      );
      expect(failed).toEqual([
        "GET /api/v1/artifacts/{id}/comments: the viewer is answered 400 for TGT's object, otherwise than a missing one answered 404",
      ]);
    },
    rowLimit("short")
  );

  test(
    "a 200 that holds no row asks for the missing object's answer before it judges (status 3)",
    async () => {
      const { failed, stdout, unknown } = await judged(
        `${canFail}judge_filled 'GET /api/v1/x/{key}' 1 200 '' TGT-3 ZZNONE-1; echo "status $?"`,
        { rt: "[]" }
      );
      expect(stdout).toBe("status 3\n");
      expect([...failed, ...unknown]).toEqual([]);
    },
    rowLimit("short")
  );

  test(
    "an answer no rule judges is UNKNOWN, never a pass",
    async () => {
      const { unknown } = await judged(
        `${canFail}judge_filled 'GET /api/v1/x/{key}' 1 503 '' TGT-3 ZZNONE-1`,
        {
          rt: '{"code":"DATABASE_UNAVAILABLE"}',
        }
      );
      expect(unknown).toEqual([
        "GET /api/v1/x/{key}: the viewer is answered 503, which no rule judges",
      ]);
    },
    rowLimit("short")
  );

  test(
    "a row that could not fail is still judged, and says it is blind",
    async () => {
      const { stdout } = await judged(
        "can=0 can_text=blind in_fills=1 must_fail=0 why=''\njudge_filled 'GET /api/v1/x/{key}' 1 404 '' TGT-3 ZZNONE-1",
        { rt: '{"code":"NOT_FOUND"}' }
      );
      expect(stdout).toBe("ok      GET /api/v1/x/{key}: 404 (blind)\n");
    },
    rowLimit("short")
  );
});

describe.skipIf(withoutTools)("a list's rule", () => {
  test(
    "a list that names a session of the project alone is a FAIL",
    async () => {
      const { failed } = await judged(`${canFail}judge_list 'GET /api/v1/agents' 200 200`, {
        rt: JSON.stringify([{ session_id: "ses-own-1" }, { session_id: found.session }]),
      });
      expect(failed).toEqual([
        `GET /api/v1/agents: the viewer is answered 200 holding ${found.session}, a row of TGT`,
      ]);
    },
    rowLimit("short")
  );

  test(
    "a list of the viewer's own rows alone keeps the project",
    async () => {
      const { stdout } = await judged(`${canFail}judge_list 'GET /api/v1/agents' 200 200`, {
        rt: JSON.stringify([{ session_id: "ses-own-1", project: "OWN" }]),
      });
      expect(stdout).toBe("ok      GET /api/v1/agents: 200, no row of TGT (can fail)\n");
    },
    rowLimit("short")
  );
});

describe.skipIf(withoutTools)("the GitHub proxy's rule", () => {
  const notInstalled = JSON.stringify({
    code: "GITHUB_TOKEN_UNAVAILABLE",
    error: "the GitHub App is not installed on o/r",
  });
  const proxyRow = "can=1 can_text='can fail' in_fills=1 must_fail=1 why=''\n";

  test(
    "a read answered as for a repository the App is not installed on keeps the project",
    async () => {
      const { stdout } = await judged(
        `${proxyRow}judge_proxy 'GET /api/github/rest/repos/{owner}/{repo}/pulls/{number}' 503 503 reef`,
        {
          rm: notInstalled.replace("o/r", "o/no-such-repo"),
          rt: notInstalled.replace("o/r", "o/reef"),
        }
      );
      expect(stdout).toBe(
        "ok      GET /api/github/rest/repos/{owner}/{repo}/pulls/{number}: 503, as a repository the App is not installed on (can fail)\n"
      );
    },
    rowLimit("short")
  );

  test(
    "a read the viewer is answered for the project's repository is a FAIL",
    async () => {
      const { failed } = await judged(
        `${proxyRow}judge_proxy 'GET /api/github/rest/repos/{owner}/{repo}/pulls/{number}' 200 503 reef`,
        {
          rm: notInstalled.replace("o/r", "o/no-such-repo"),
          rt: JSON.stringify({ number: 1, title: "A change" }),
        }
      );
      expect(failed).toEqual([
        "GET /api/github/rest/repos/{owner}/{repo}/pulls/{number}: the viewer is answered 200 for TGT's repository, where one the App is not installed on is answered 503",
      ]);
    },
    rowLimit("short")
  );

  test(
    "a read that could not fail is UNKNOWN, however it was answered",
    async () => {
      const { unknown } = await judged(
        "can=0 can_text=blind in_fills=1 must_fail=1 why='the full member was answered alike'\n" +
          "judge_proxy 'GET /api/github/rest/repos/{owner}/{repo}/pulls/{number}' 403 403 reef",
        { rm: '{"code":"RESTRICTED_MEMBER"}', rt: '{"code":"RESTRICTED_MEMBER"}' }
      );
      expect(unknown).toEqual([
        "GET /api/github/rest/repos/{owner}/{repo}/pulls/{number}: the viewer is answered 403, as a repository the App is not installed on, but the full member was answered alike",
      ]);
    },
    rowLimit("short")
  );
});

describe.skipIf(withoutTools)("the query parameters", () => {
  test(
    "a parameter that names an object is filled by its kind, `session` is skipped, and one the sweep does not know is nothing",
    async () => {
      const { stdout } = await judged(
        [
          "for pair in '/api/v2/issues project' '/api/v2/issues parent' '/api/v2/known-sessions id' \\",
          "  '/api/v2/issues session' '/api/v2/issues a_key_no_row_declares'; do",
          '  set -- $pair; printf "%s %s=%s\\n" "$1" "$2" "$(query_kind "$1" "$2")"',
          "done",
        ].join("\n")
      );
      expect(stdout.trim().split("\n")).toEqual([
        "/api/v2/issues project=project",
        "/api/v2/issues parent=issue",
        "/api/v2/known-sessions id=project-session",
        "/api/v2/issues session=skip",
        "/api/v2/issues a_key_no_row_declares=",
      ]);
    },
    rowLimit("short")
  );
});

describe.skipIf(withoutTools)("the verdict", () => {
  test(
    "a failed row is the verdict FAIL, exit 1, naming the first",
    async () => {
      const { code, stdout } = await judged("live=1 judged=2\nverdict", {
        failed:
          "GET /api/v1/agents: the viewer is answered 200 holding ses-hidden-1, a row of TGT\nsecond\n",
      });
      expect(stdout).toBe(
        "FAIL: 2 answers gave the viewer what TGT holds, the first: GET /api/v1/agents: the viewer is answered 200 holding ses-hidden-1, a row of TGT\n"
      );
      expect(code).toBe(1);
    },
    rowLimit("short")
  );

  test(
    "no row that could fail is UNKNOWN, exit 2, never PASS",
    async () => {
      const { code, stdout } = await judged("live=0 judged=3\nverdict");
      expect(stdout).toBe(
        "  no row could fail: the full member is answered no row of TGT anywhere\n" +
          "UNKNOWN: nothing reached the viewer, but this run did not prove it, for the 1 reasons above\n"
      );
      expect(code).toBe(2);
    },
    rowLimit("short")
  );

  test(
    "a kind the lookup did not find is UNKNOWN, exit 2, naming it",
    async () => {
      const { code, stdout } = await judged("live=4 judged=9\nverdict", {
        missing: "handoff: no issue of the first 50 holds a handoff\n",
      });
      expect(stdout).toBe(
        "  handoff: no issue of the first 50 holds a handoff\n" +
          "UNKNOWN: nothing reached the viewer, but this run did not prove it, for the 1 reasons above\n"
      );
      expect(code).toBe(2);
    },
    rowLimit("short")
  );

  test(
    "every row held, one that could fail among them, is PASS, exit 0",
    async () => {
      const { code, stdout } = await judged("live=1 judged=1\nverdict");
      expect(stdout).toBe("PASS: no route and neither socket gave the viewer a row of TGT\n");
      expect(code).toBe(0);
    },
    rowLimit("short")
  );

  test(
    "a runner's PASS names the live window a writer's write must fall in",
    async () => {
      const { code, stdout } = await judged(
        "mode=runner window_line='2026-12-15T04:00:00Z 2026-12-15T04:00:45Z' live=1 judged=1\nverdict"
      );
      expect(stdout).toBe(
        "PASS: no route and neither socket gave the viewer a row of TGT; the live check holds once a writer's delivered write falls inside the live window 2026-12-15T04:00:00Z 2026-12-15T04:00:45Z, which the tailnet leg joins\n"
      );
      expect(code).toBe(0);
    },
    rowLimit("short")
  );
});
