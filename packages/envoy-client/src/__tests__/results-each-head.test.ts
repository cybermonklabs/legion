import { describe, expect, test } from "bun:test";
import type { IssueCheckResults } from "@legion/contracts";
import { formatCheckResults } from "../dispatch-commands/check-results";

function printed(answer: unknown): string[] {
  return formatCheckResults(answer as IssueCheckResults).split("\n");
}

function checkBlock(lines: readonly string[], id: string): string[] {
  const start = lines.findIndex((line) => line.startsWith(`- ${id} (`));
  if (start < 0) throw new Error(`no head line of ${id} in:\n${lines.join("\n")}`);
  const end = lines.findIndex((line, index) => index > start && line === "");
  return lines.slice(start, end < 0 ? undefined : end);
}

function resultIds(lines: readonly string[]): (string | undefined)[] {
  return lines
    .filter((line) => line.startsWith("  - "))
    .map((line) => line.match(/\bResult (\S+)\.$/)?.[1]);
}

function result(
  id: string,
  role: string,
  verdict: "pass" | "fail",
  commit: string,
  commitStands: Record<string, unknown>,
  createdAt: string
): Record<string, unknown> {
  return {
    id,
    issue_key: "ACME-1",
    check_issue_key: "ACME-1",
    check_artifact_id: "artifact-1",
    check_block_id: "k",
    check_version: 4,
    check_sha256: "digest",
    check_words_moved: false,
    role,
    verdict,
    commit_sha: commit,
    commit_stands: commitStands,
    surface: "",
    run: "",
    observed: "ok",
    negative_control: "",
    failed: 0,
    skipped: 0,
    excluded: 0,
    screenshots: [],
    session: `session-${role}`,
    actor: { kind: "session", id: `session-${role}` },
    created_at: createdAt,
  };
}

function check(id: string, when: string, rest: Record<string, unknown>): Record<string, unknown> {
  return {
    block_id: id,
    ref: `dispatch://ACME-1/artifact/verification-md#b-${id}`,
    issue_key: "ACME-1",
    artifact_id: "artifact-1",
    text: `The words of ${id}.`,
    when,
    surface: "",
    run: "",
    negative_control: "A build that does not build.",
    version: 4,
    sha256: "digest",
    results: [],
    compared_with: [],
    ...rest,
  };
}

function answer(...checks: Record<string, unknown>[]): unknown {
  return { issue: "ACME-1", verification_artifact_id: "artifact-1", checks };
}

const openHead = (number: number, commit: string) => ({
  kind: "pull_request",
  pull_request: number,
  commit,
});

const hex = (digit: string) => digit.repeat(40);

describe("dispatch results: the state at each head", () => {
  // If this test fails because it is brittle, delete it.
  test("prints one line for each open head", () => {
    const [h1, h2, h3] = [hex("1"), hex("2"), hex("3")];
    const ids = {
      implementerAtH1: "aaaaaaaa-0000-4000-8000-000000000001",
      testerFailAtH2: "aaaaaaaa-0000-4000-8000-000000000002",
      implementerAtH3: "aaaaaaaa-0000-4000-8000-000000000003",
      testerAtH3: "aaaaaaaa-0000-4000-8000-000000000004",
    };
    const at = (commit: string) => ({ answer: "at_basis", basis: openHead(0, commit) });
    const lines = printed(
      answer(
        check("c-fix-at-cause", "before_merge", {
          compared_with: [openHead(4253, h1), openHead(4260, h2), openHead(4295, h3)],
          results: [
            result(ids.testerAtH3, "tester", "pass", h3, at(h3), "2026-11-17T12:04:00Z"),
            result(ids.implementerAtH3, "implementer", "pass", h3, at(h3), "2026-11-17T12:03:00Z"),
            result(ids.testerFailAtH2, "tester", "fail", h2, at(h2), "2026-11-17T12:02:00Z"),
            result(ids.implementerAtH1, "implementer", "pass", h1, at(h1), "2026-11-17T12:01:00Z"),
          ],
          pass_stands: {
            answer: "no",
            subjects: [
              {
                basis: openHead(4253, h1),
                answer: "yes",
                roles: ["implementer"],
                results: [ids.implementerAtH1],
              },
              {
                basis: openHead(4260, h2),
                answer: "no",
                reason: "fail",
                results: [ids.testerFailAtH2],
              },
              {
                basis: openHead(4295, h3),
                answer: "yes",
                roles: ["tester", "implementer"],
                results: [ids.testerAtH3, ids.implementerAtH3],
              },
            ],
          },
        })
      )
    );
    expect(checkBlock(lines, "c-fix-at-cause").slice(0, 4)).toEqual([
      "- c-fix-at-cause (before_merge). Compared with the heads of 3 open pull requests. A pass stands: no, as 2 of 3 heads read yes.",
      `  - #4253 at ${h1}: yes, from implementer. Pass ${ids.implementerAtH1} decides it.`,
      `  - #4260 at ${h2}: no, as fail ${ids.testerFailAtH2} counts there.`,
      `  - #4295 at ${h3}: yes, from tester, implementer. Passes ${ids.testerAtH3}, ${ids.implementerAtH3} decide it.`,
    ]);
  });

  // If this test fails because it is brittle, delete it.
  test("names the pass, the fail and what ends the state", () => {
    const head = "9b3deb0e2587ccecd06a32858627387a20660e22";
    const pass = "287ea9e8-36a9-4426-bfe2-44d5ddee49e5";
    const fail = "192a6f78-9de0-48e6-a990-4bd78f44059f";
    const at = { answer: "at_basis", basis: openHead(3181, head) };
    const lines = printed(
      answer(
        check("c4", "before_merge", {
          compared_with: [openHead(3181, head)],
          results: [
            result(fail, "tester", "fail", head, at, "2026-11-15T00:12:12.107374Z"),
            result(pass, "tester", "pass", head, at, "2026-11-14T23:43:55.993653Z"),
          ],
          pass_stands: {
            answer: "unknown",
            reason: "pass_and_fail",
            subjects: [
              {
                basis: openHead(3181, head),
                answer: "unknown",
                reason: "pass_and_fail",
                results: [pass, fail],
              },
            ],
          },
        })
      )
    );
    expect(checkBlock(lines, "c4")[1]).toBe(
      "  - #3181 at 9b3deb0e2587ccecd06a32858627387a20660e22: not known, as pass 287ea9e8-36a9-4426-bfe2-44d5ddee49e5 and fail 192a6f78-9de0-48e6-a990-4bd78f44059f count at this commit. A later pass does not end this. A retraction of the wrong one ends it, and so does a change of the check's words. A new head of the pull request gets a state of its own."
    );
  });

  // If this test fails because it is brittle, delete it.
  test("counts the merged pull requests in one line", () => {
    const [h1, h2] = [hex("a"), hex("b")];
    const pass = "bbbbbbbb-0000-4000-8000-000000000001";
    const merged = [11, 12, 13, 14, 15, 16].map((number) => ({
      ...openHead(number, hex(`${number - 10}`)),
      merged: true,
    }));
    const lines = printed(
      answer(
        check("k1", "before_merge", {
          compared_with: [openHead(21, h1), openHead(22, h2), ...merged],
          results: [
            result(
              pass,
              "tester",
              "pass",
              h1,
              { answer: "at_basis", basis: openHead(21, h1) },
              "2026-11-17T12:00:00Z"
            ),
          ],
          pass_stands: {
            answer: "no",
            subjects: [
              { basis: openHead(21, h1), answer: "yes", roles: ["tester"], results: [pass] },
              { basis: openHead(22, h2), answer: "no", reason: "no_result" },
            ],
          },
        })
      )
    );
    const block = checkBlock(lines, "k1");
    expect(block.slice(0, 4)).toEqual([
      "- k1 (before_merge). Compared with the heads of 2 open pull requests. A pass stands: no, as 1 of 2 heads read yes.",
      `  - #21 at ${h1}: yes, from tester. Pass ${pass} decides it.`,
      `  - #22 at ${h2}: no, as it holds no result.`,
      "  The 6 merged pull requests decide nothing while one is open.",
    ]);
    for (const number of [11, 12, 13, 14, 15, 16]) {
      expect(block.filter((line) => line.includes(`#${number}`))).toEqual([]);
    }
  });

  // If this test fails because it is brittle, delete it.
  test("names the newest result of a check compared with a branch", () => {
    const commit = "1d0adea3bdada61b2c393bfd3bff5888093cbe8d";
    const newest = "f1c12f1a-0383-4788-9a5e-5772dc06126d";
    const onMain = { answer: "at_basis", basis: { kind: "branch", branch: "main" } };
    const lines = printed(
      answer(
        check("c9", "after_merge", {
          compared_with: [{ kind: "branch", branch: "main" }],
          results: [
            result(newest, "tester", "fail", commit, onMain, "2026-11-17T16:34:28.365626Z"),
            result(
              "cf3c4306-3776-455e-bc82-c5990dd954bd",
              "tester",
              "fail",
              commit,
              onMain,
              "2026-11-16T22:34:08.441352Z"
            ),
            result(
              "dddddddd-0000-4000-8000-000000000001",
              "tester",
              "pass",
              commit,
              onMain,
              "2026-11-16T20:00:00Z"
            ),
          ],
          pass_stands: {
            answer: "unknown",
            reason: "pass_and_fail",
            results: ["dddddddd-0000-4000-8000-000000000001", newest],
            commit,
          },
        })
      )
    );
    expect(checkBlock(lines, "c9")[0]).toBe(
      "- c9 (after_merge). Compared with branch main. A pass stands: not known, as pass dddddddd-0000-4000-8000-000000000001 and fail f1c12f1a-0383-4788-9a5e-5772dc06126d both count at 1d0adea3bdada61b2c393bfd3bff5888093cbe8d. A retraction of the wrong one ends it."
    );
  });

  // If this test fails because it is brittle, delete it.
  test("says not known for a result that Dispatch could not place", () => {
    const commit = "1d0adea3bdada61b2c393bfd3bff5888093cbe8d";
    const newest = "f1c12f1a-0383-4788-9a5e-5772dc06126d";
    const lines = printed(
      answer(
        check("c9", "after_merge", {
          compared_with: [{ kind: "branch", branch: "main" }],
          results: [
            result(
              newest,
              "tester",
              "fail",
              commit,
              { answer: "unknown", reason: "read_failed" },
              "2026-11-17T16:34:28.365626Z"
            ),
          ],
          pass_stands: { answer: "unknown", results: [newest] },
        })
      )
    );
    expect(checkBlock(lines, "c9")[0]).toBe(
      "- c9 (after_merge). Compared with branch main. A pass stands: not known, as Dispatch could not place fail f1c12f1a-0383-4788-9a5e-5772dc06126d at 1d0adea3bdada61b2c393bfd3bff5888093cbe8d."
    );
  });

  test("names the run Dispatch could not read at a head that reads not known for read_failed", () => {
    const h703 = hex("3");
    const github = {
      run: "docs",
      state: "unread",
      case: "github_unreadable",
      detail: "GitHub could not be read.",
      line: "- Check c1 (before_merge): CI run docs has no result (github_unreadable)",
      commit: h703,
      repo: "example/widgets",
    };
    const lines = printed(
      answer(
        check("c1", "before_merge", {
          ci_check: "docs",
          ci: github,
          compared_with: [openHead(703, h703)],
          pass_stands: {
            answer: "unknown",
            subjects: [
              { basis: openHead(703, h703), answer: "unknown", reason: "read_failed", ci: github },
            ],
          },
        })
      )
    );
    expect(checkBlock(lines, "c1")).toContain(
      `  - #703 at ${h703}: not known, as Dispatch could not read CI run docs there.`
    );
  });

  // If this test fails because it is brittle, delete it.
  test("names when Dispatch learned each head, on that head's line", () => {
    const [h21, h22, h23] = [hex("1"), hex("2"), hex("3")];
    const heads = [
      { ...openHead(21, h21), learned_at: { kind: "read_at", at: "2026-11-30T18:28:45.990859Z" } },
      { ...openHead(22, h22), learned_at: { kind: "updated_at", at: "2026-11-30T18:30:00Z" } },
      openHead(23, h23),
    ];
    const lines = printed(
      answer(
        check("c1", "before_merge", {
          compared_with: heads,
          pass_stands: {
            answer: "no",
            subjects: heads.map((basis) => ({ basis, answer: "no", reason: "no_result" })),
          },
        })
      )
    );
    expect(checkBlock(lines, "c1").slice(1, 4)).toEqual([
      `  - #21 at ${h21} (Dispatch read it 2026-11-30T18:28:45.990859Z): no, as it holds no result.`,
      `  - #22 at ${h22} (GitHub updated it 2026-11-30T18:30:00Z): no, as it holds no result.`,
      `  - #23 at ${h23}: no, as it holds no result.`,
    ]);
  });

  // If this test fails because it is brittle, delete it.
  test("counts the heads for an unknown only where the server names its reason", () => {
    const h31 = hex("1");
    const subjects = [{ basis: openHead(31, h31), answer: "no", reason: "no_result" }];
    const unplaced = result(
      "bbbbbbbb-0000-4000-8000-000000000001",
      "tester",
      "pass",
      hex("9"),
      { answer: "unknown", reason: "read_failed" },
      "2026-11-17T12:00:00Z"
    );
    const read = (pass: Record<string, unknown>) =>
      checkBlock(
        printed(
          answer(
            check("c1", "before_merge", {
              compared_with: [openHead(31, h31)],
              results: [unplaced],
              pass_stands: { ...pass, subjects },
            })
          )
        ),
        "c1"
      )[0];
    expect(read({ answer: "unknown" })).toBe(
      "- c1 (before_merge). Compared with the heads of 1 open pull request. A pass stands: not known."
    );
    expect(read({ answer: "unknown", reason: "pass_and_fail" })).toBe(
      "- c1 (before_merge). Compared with the heads of 1 open pull request. A pass stands: not known, as 0 of 1 heads read yes."
    );
    expect(read({ answer: "unknown", reason: "read_failed" })).toBe(
      "- c1 (before_merge). Compared with the heads of 1 open pull request. A pass stands: not known, as a read Dispatch made did not answer, so a head may be missing; 0 of the 1 heads Dispatch knows read yes."
    );
  });

  // If this test fails because it is brittle, delete it.
  test("prints what the server says settles a not-known answer, under the check's line", () => {
    const explanation =
      "Only a commit message says that pull request acme/widgets#4253 belongs to ACME-1.";
    const stands = {
      answer: "unknown",
      explanation,
      subjects: [{ basis: openHead(4253, hex("1")), answer: "unknown" }],
    };
    const lines = printed(
      answer(
        check("c-session", "before_merge", { pass_stands: stands }),
        check("c-ci", "before_merge", {
          ci: { run: "build", case: "success", detail: "CI passed.", line: "build", state: "pass" },
          pass_stands: stands,
        }),
        check("c-merged", "after_merge", { pass_stands: { answer: "unknown", explanation } })
      )
    );
    const head = `  - #4253 at ${hex("1")}: not known.`;
    expect(checkBlock(lines, "c-session").slice(1, 3)).toEqual([`  ${explanation}`, head]);
    expect(checkBlock(lines, "c-ci").slice(1, 4)).toEqual([
      "  A pass stands: not known.",
      `  ${explanation}`,
      head,
    ]);
    expect(checkBlock(lines, "c-merged").slice(0, 2)).toEqual([
      expect.stringContaining("A pass stands: not known."),
      `  ${explanation}`,
    ]);
  });

  test("names the repository of a pull request in another repository", () => {
    const [h70, h9] = [hex("7"), hex("9")];
    const pass = "eeeeeeee-0000-4000-8000-000000000001";
    const infraHead = { ...openHead(9, h9), repo: "acme/infra" };
    const lines = printed(
      answer(
        check("k1", "before_merge", {
          compared_with: [openHead(70, h70), infraHead],
          results: [
            result(
              pass,
              "tester",
              "pass",
              h9,
              { answer: "at_basis", basis: infraHead },
              "2026-11-18T00:00:00Z"
            ),
          ],
          pass_stands: {
            answer: "no",
            subjects: [
              { basis: openHead(70, h70), answer: "no", reason: "no_result" },
              { basis: infraHead, answer: "yes", roles: ["tester"], results: [pass] },
            ],
          },
        })
      )
    );
    expect(checkBlock(lines, "k1").slice(0, 3)).toEqual([
      "- k1 (before_merge). Compared with the heads of 2 open pull requests. A pass stands: no, as 1 of 2 heads read yes.",
      `  - #70 at ${h70}: no, as it holds no result.`,
      `  - acme/infra#9 at ${h9}: yes, from tester. Pass ${pass} decides it.`,
    ]);
  });
});

describe("dispatch results: how many heads read yes", () => {
  test("counts two pull requests at one commit as one head", () => {
    const [h1, h2] = [hex("1"), hex("2")];
    const pass = "cccccccc-0000-4000-8000-000000000001";
    const lines = printed(
      answer(
        check("k1", "before_merge", {
          compared_with: [openHead(70, h1), openHead(71, h1), openHead(72, h2)],
          results: [
            result(
              pass,
              "tester",
              "pass",
              h1,
              { answer: "at_basis", basis: openHead(70, h1) },
              "2026-11-19T00:00:00Z"
            ),
          ],
          pass_stands: {
            answer: "no",
            subjects: [
              { basis: openHead(70, h1), answer: "yes", roles: ["tester"], results: [pass] },
              { basis: openHead(71, h1), answer: "yes", roles: ["tester"], results: [pass] },
              { basis: openHead(72, h2), answer: "no", reason: "no_result" },
            ],
          },
        })
      )
    );
    expect(checkBlock(lines, "k1").slice(0, 4)).toEqual([
      "- k1 (before_merge). Compared with the heads of 3 open pull requests. A pass stands: no, as 1 of 2 heads read yes.",
      `  - #70 at ${h1}: yes, from tester. Pass ${pass} decides it.`,
      `  - #71 at ${h1}: yes, from tester. Pass ${pass} decides it.`,
      `  - #72 at ${h2}: no, as it holds no result.`,
    ]);
  });

  test("counts one commit in two repositories as two heads", () => {
    const h = hex("4");
    const pass = "cccccccc-0000-4000-8000-000000000002";
    const infraHead = { ...openHead(9, h), repo: "acme/infra" };
    const lines = printed(
      answer(
        check("k1", "before_merge", {
          compared_with: [openHead(70, h), infraHead],
          results: [
            result(
              pass,
              "tester",
              "pass",
              h,
              { answer: "at_basis", basis: infraHead },
              "2026-11-19T00:00:00Z"
            ),
          ],
          pass_stands: {
            answer: "no",
            subjects: [
              { basis: openHead(70, h), answer: "no", reason: "no_result" },
              { basis: infraHead, answer: "yes", roles: ["tester"], results: [pass] },
            ],
          },
        })
      )
    );
    expect(checkBlock(lines, "k1")[0]).toBe(
      "- k1 (before_merge). Compared with the heads of 2 open pull requests. A pass stands: no, as 1 of 2 heads read yes."
    );
  });
});

describe("dispatch results: the result a check CI proves derived from its read", () => {
  // If this test fails because it is brittle, delete it.
  test("names the result of the read the server names, where two heads' lines are equal", () => {
    const h = hex("5");
    const appHead = openHead(70, h);
    const infraHead = { ...openHead(9, h), repo: "acme/infra" };
    const line = `- Check c1 (before_merge): pass at ${h}, from CI run docs. The words of c1.`;
    const read = (repo: string, number: number, id: string) => ({
      run: "docs",
      state: "pass",
      case: "success",
      detail: `CI run docs concluded success at ${h}, the head of ${repo}#${number}.`,
      line,
      commit: h,
      repo,
      result: id,
    });
    const derived = (id: string, repo: string, basis: unknown, at: string) => ({
      ...result(id, "ci", "pass", h, { answer: "at_basis", basis }, at),
      observed: `conclusion: success\nhttps://github.com/${repo}/actions/runs/${id.slice(7)}`,
    });
    const appRead = read("acme/app", 70, "ci-run:701");
    const infraRead = read("acme/infra", 9, "ci-run:902");
    const lines = printed(
      answer(
        check("c1", "before_merge", {
          ci_check: "docs",
          ci: appRead,
          compared_with: [appHead, infraHead],
          results: [
            derived("ci-run:902", "acme/infra", infraHead, "2026-11-19T00:02:00Z"),
            derived("ci-run:701", "acme/app", appHead, "2026-11-19T00:01:00Z"),
          ],
          pass_stands: {
            answer: "yes",
            roles: ["ci"],
            subjects: [
              {
                basis: appHead,
                answer: "yes",
                roles: ["ci"],
                results: ["ci-run:701"],
                ci: appRead,
              },
              {
                basis: infraHead,
                answer: "yes",
                roles: ["ci"],
                results: ["ci-run:902"],
                ci: infraRead,
              },
            ],
          },
        })
      )
    );
    expect(checkBlock(lines, "c1").slice(0, 7)).toEqual([
      `- c1 (before_merge): pass at ${h} by ci (CI run docs, success), that commit is the head of pull request #70. The words of c1.`,
      "  A pass stands: yes, from ci.",
      `  - #70 at ${h}: yes, from ci. Pass ci-run:701 decides it.`,
      `    Pull request line: ${line}`,
      `  - acme/infra#9 at ${h}: yes, from ci. Pass ci-run:902 decides it.`,
      `    Pull request line: ${line}`,
      "  Reading: conclusion: success\\nhttps://github.com/acme/app/actions/runs/701",
    ]);
    expect(checkBlock(lines, "c1")[7]).toStartWith(`  - pass by ci at ${h}.`);
    expect(checkBlock(lines, "c1")[7]).toEndWith("Result ci-run:902.");
  });

  test("takes no verdict from a result the `ci` read did not derive, at a named commit", () => {
    const [h1, h2] = [hex("1"), hex("2")];
    const named = { kind: "named", commit: h1 };
    const lines = printed(
      answer(
        check("c1", "before_merge", {
          ci_check: "docs",
          ci: {
            run: "docs",
            state: "no_result",
            case: "absent",
            detail: `No CI run named docs is on ${h2}, the head of acme/app#71.`,
            line: "- Check c1 (before_merge): CI run docs has no result (absent)",
            commit: h2,
            repo: "acme/app",
          },
          compared_with: [named],
          results: [
            result(
              "ci-run:701",
              "ci",
              "pass",
              h1,
              { answer: "at_basis", basis: named },
              "2026-11-19T00:01:00Z"
            ),
          ],
          pass_stands: { answer: "yes", roles: ["ci"] },
        })
      )
    );
    expect(checkBlock(lines, "c1")[0]).toBe(
      `- c1 (before_merge): no result: No CI run named docs is on ${h2}, the head of acme/app#71. The words of c1.`
    );
  });

  // If this test fails because it is brittle, delete it.
  test("names the read that did not answer, at a named commit of two repositories", () => {
    const h = hex("4");
    const named = { kind: "named", commit: h };
    const detail = `GitHub could not be read for the check runs of acme/infra at ${h}: HTTP 502.`;
    const lines = printed(
      answer(
        check("c1", "before_merge", {
          ci_check: "docs",
          ci: {
            run: "docs",
            state: "unread",
            case: "github_unreadable",
            detail,
            line: "- Check c1 (before_merge): CI run docs has no result (github_unreadable)",
            commit: h,
            repo: "acme/infra",
          },
          compared_with: [named],
          results: [
            result(
              "ci-run:701",
              "ci",
              "pass",
              h,
              { answer: "at_basis", basis: named },
              "2026-11-19T00:01:00Z"
            ),
          ],
          pass_stands: { answer: "unknown", reason: "read_failed" },
        })
      )
    );
    expect(checkBlock(lines, "c1").slice(0, 2)).toEqual([
      `- c1 (before_merge): no result: ${detail} The words of c1.`,
      "  A pass stands: not known, as a read Dispatch made did not answer.",
    ]);
  });
});

describe("dispatch results: an answer that names no state", () => {
  const statesSomething = (line: string) =>
    /pass stands/i.test(line) || /^ {2}- (?:[\w.-]+\/[\w.-]+)?#\d+(?: \(merged\))? at /.test(line);

  test("prints no state line for the check or for a head", () => {
    const [h702, h11] = [hex("6"), hex("b")];
    const [fail, pass] = [
      "dddddddd-0000-4000-8000-000000000001",
      "dddddddd-0000-4000-8000-000000000002",
    ];
    const at702 = { answer: "at_basis", basis: openHead(702, h702) };
    const lines = printed(
      answer(
        check("k1", "before_merge", {
          compared_with: [openHead(702, h702), { ...openHead(11, h11), merged: true }],
          results: [
            result(fail, "tester", "fail", h702, at702, "2026-11-19T00:02:00Z"),
            result(pass, "implementer", "pass", h702, at702, "2026-11-19T00:01:00Z"),
          ],
        })
      )
    );
    const block = checkBlock(lines, "k1");
    expect(block[0]).toContain("heads of 1 open pull request.");
    expect(block.some((line) => line.includes("The words of k1."))).toBe(true);
    expect(resultIds(block)).toEqual([fail, pass]);
    expect(lines.filter(statesSomething)).toEqual([]);
  });

  test("prints a check CI proves with no line of its read", () => {
    const [h702, h703] = [hex("7"), hex("8")];
    const lines = printed(
      answer(
        check("c1", "before_merge", {
          ci_check: "docs",
          compared_with: [openHead(703, h703), openHead(702, h702)],
          results: [
            result(
              "ci-run:9001",
              "ci",
              "pass",
              h702,
              { answer: "at_basis", basis: openHead(702, h702) },
              "2026-11-19T00:00:00Z"
            ),
          ],
        })
      )
    );
    const block = checkBlock(lines, "c1");
    expect(block[0]).toContain("heads of 2 open pull requests.");
    expect(block.some((line) => line.includes("The words of c1."))).toBe(true);
    expect(resultIds(block)).toEqual(["ci-run:9001"]);
    expect(lines.filter(statesSomething)).toEqual([]);
    expect(lines.filter((line) => line.includes("Pull request line"))).toEqual([]);
    expect(lines.filter((line) => line.includes("CI run"))).toEqual([]);
  });
});
