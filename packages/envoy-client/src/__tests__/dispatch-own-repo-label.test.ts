import { describe, expect, test } from "bun:test";
import { useIssueUpdateCli } from "./issue-update-cli";

const REPO = "acme-robotics/warehouse-picking-controller-firmware";
const OWN = `repo:${REPO}`;
const LONGEST_REPO = `${"o".repeat(39)}/${"r".repeat(100)}`;
const UNLINKED = `repo:example/${"u".repeat(60)}`;
const others = (count: number): string[] =>
  Array.from({ length: count }, (_, index) => `label-${index + 1}`);
const linkTo = (repo: string) => [{ url: `https://github.com/${repo}/issues/7`, kind: "issue" }];

const { run, calls, forget, patchBody } = useIssueUpdateCli("dispatch-own-repo-label", {
  labels: [UNLINKED, OWN],
  external_links: linkTo("Acme-Robotics/Warehouse-Picking-Controller-Firmware"),
});
const longest = useIssueUpdateCli("dispatch-own-repo-label-longest", {
  labels: [`repo:${LONGEST_REPO}`],
  external_links: linkTo(LONGEST_REPO),
});
const pullRequestOnly = useIssueUpdateCli("dispatch-own-repo-label-pull-request", {
  labels: [OWN],
  external_links: [{ url: `https://github.com/${REPO}/pull/7`, kind: "pull_request" }],
});

const labelFlags = (labels: readonly string[]) => labels.flatMap((label) => ["--label", label]);
const updateArgv = (labels: readonly string[], more: readonly string[] = []) => [
  "issue-update",
  "--issue",
  "DSP-1",
  ...labelFlags(labels),
  ...more,
];

const REFUSED: readonly [string, readonly string[], string][] = [
  [
    "another label of 41 characters",
    [OWN, "x".repeat(41)],
    "--label[1] is 1 characters over the 40-character limit (41/40)",
  ],
  [
    "a long repo: label that the issue does not have",
    [OWN, `repo:example/${"r".repeat(60)}`],
    "--label[1] is 33 characters over the 40-character limit (73/40)",
  ],
  [
    "a long repo: label that the issue has and no link of it names",
    [OWN, UNLINKED],
    "--label[1] is 33 characters over the 40-character limit (73/40)",
  ],
  ["a blank label", [OWN, " "], "--label[1] must not be blank"],
  ["twenty-one other labels", [OWN, ...others(21)], "--label has 21 items; the limit is 20"],
  ["twenty-one labels without a repo: label", others(21), "--label has 21 items; the limit is 20"],
  [
    "a second repo: label over the count",
    [OWN, "repo:acme/other", ...others(20)],
    "--label has 21 items; the limit is 20",
  ],
];

describe("dispatch issue-update --label with the issue's own repo: label", () => {
  test.each([
    ["alone", [OWN]],
    ["in another case", [OWN.toUpperCase()]],
    ["beside twenty other labels", [OWN, ...others(20)]],
  ])("sends it back unchanged %s", async (_, labels) => {
    const { code, stdout, stderr } = await run(updateArgv(labels));

    expect(stderr).toBe("");
    expect(code, stdout).toBe(0);
    expect(patchBody().labels).toEqual(labels);
    expect(stdout).toContain(`DSP-1: labels ${labels.join(", ")}`);
  });

  test("sends the longest that a GitHub repository gives", async () => {
    const { code, stdout } = await longest.run(updateArgv([`repo:${LONGEST_REPO}`]));

    expect(code, stdout).toBe(0);
    expect(longest.patchBody().labels).toEqual([`repo:${LONGEST_REPO}`]);
  });

  test.each(REFUSED)("refuses %s before any write", async (_, labels, problem) => {
    for (const more of [[], ["--status", "done", "--reason", "Done."]]) {
      const { code, stdout } = await run(updateArgv(labels, more));

      expect(code).toBe(2);
      expect(stdout).toStartWith(`dispatch issue-update was not called: 1 problem\n- ${problem}\n`);
      expect(calls()).toEqual(["GET /api/v1/issues/DSP-1"]);
      forget();
    }
  });

  test("a link to a pull request exempts no label", async () => {
    const { code, stdout } = await pullRequestOnly.run(updateArgv([OWN]));

    expect(code).toBe(2);
    expect(stdout).toContain(`--label[0] is ${OWN.length - 40} characters over`);
    expect(pullRequestOnly.calls()).toEqual(["GET /api/v1/issues/DSP-1"]);
  });

  test.each([
    ["issue-update --labels-add", ["issue-update", "--issue", "DSP-1", "--labels-add", OWN]],
    ["issue --label", ["issue", "--project", "DSP", "--title", "T", "--label", OWN]],
  ])("%s still holds a repo: label to 40 characters", async (_, argv) => {
    const { code, stdout } = await run(argv);

    expect(code).toBe(2);
    expect(stdout).toContain(`is ${OWN.length - 40} characters over the 40-character limit`);
    expect(calls()).toEqual([]);
  });
});

describe("dispatch issue-update --label --dry-run", () => {
  test.each(REFUSED)("refuses %s as the call does", async (_, labels, problem) => {
    const { code, stdout } = await run(updateArgv(labels, ["--dry-run"]));

    expect(code).toBe(2);
    expect(stdout).toStartWith(`dispatch issue-update was not called: 1 problem\n- ${problem}\n`);
    expect(calls()).toEqual(["GET /api/v1/issues/DSP-1"]);
  });

  test("passes the issue's own label after it read the issue", async () => {
    const { code, stdout, stderr } = await run(updateArgv([OWN], ["--dry-run"]));

    expect(stderr).toBe("");
    expect(code, stdout).toBe(0);
    expect(calls()).toEqual(["GET /api/v1/issues/DSP-1"]);
  });

  test("asks nothing for labels within the limits", async () => {
    const { code } = await run(updateArgv(others(20), ["--dry-run"]));

    expect(code).toBe(0);
    expect(calls()).toEqual([]);
  });

  test("without an answer, warns about a label that can be the issue's own and refuses any other", async () => {
    const unread = (labels: readonly string[]) =>
      run(["issue-update", "--issue", "DSP-9", ...labelFlags(labels), "--dry-run"]);

    const own = await unread([OWN]);
    expect(own.code, own.stdout).toBe(0);
    expect(own.stderr).toContain("the dry run could not read DSP-9");
    expect(own.stderr).toContain(`unless ${OWN} is the issue's own repository label`);

    const other = await unread([OWN, "x".repeat(41)]);
    expect(other.code).toBe(2);
    expect(other.stdout).toContain(
      "--label[1] is 1 characters over the 40-character limit (41/40)"
    );
  });
});
