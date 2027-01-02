import { describe, expect, test } from "bun:test";
import { useIssueUpdateCli } from "./issue-update-cli";

const REPO = "acme-robotics/warehouse-picking-controller-firmware";
const OWN = `repo:${REPO}`;
const LONGEST_REPO = `${"o".repeat(39)}/${"r".repeat(100)}`;
const DOTTED_REPO = `\u0130stanbul/${"r".repeat(36)}`;
const UNLINKED = `repo:example/${"u".repeat(60)}`;
const SECOND_REPO = "acme-robotics/conveyor-belt-controller-firmware";
const SECOND = `repo:${SECOND_REPO}`;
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
const twoLinked = useIssueUpdateCli("dispatch-own-repo-label-two-linked", {
  labels: [OWN, SECOND],
  external_links: [...linkTo(SECOND_REPO), ...linkTo(REPO)],
});
const dotted = useIssueUpdateCli("dispatch-own-repo-label-dotted", {
  labels: [`repo:${DOTTED_REPO}`],
  external_links: linkTo(DOTTED_REPO.replace("\u0130", "i")),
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
    expect(patchBody()["labels"]).toEqual(labels);
    expect(stdout).toContain(`DSP-1: labels ${labels.join(", ")}`);
  });

  test("sends the longest that a GitHub repository gives", async () => {
    const { code, stdout } = await longest.run(updateArgv([`repo:${LONGEST_REPO}`]));

    expect(code, stdout).toBe(0);
    expect(longest.patchBody()["labels"]).toEqual([`repo:${LONGEST_REPO}`]);
  });

  test("sends back a label whose capital letter Dispatch lowers to the i of its link", async () => {
    const { code, stdout } = await dotted.run(updateArgv([`repo:${DOTTED_REPO}`]));

    expect(code, stdout).toBe(0);
    expect(dotted.patchBody()["labels"]).toEqual([`repo:${DOTTED_REPO}`]);
  });

  test.each(REFUSED)("refuses %s before any write", async (_, labels, problem) => {
    for (const more of [[], ["--status", "done", "--reason", "Done."]]) {
      const { code, stdout } = await run(updateArgv(labels, more));

      expect(code).toBe(2);
      expect(stdout).toStartWith(`dispatch issue-update was not called: 1 problem\n- ${problem}\n`);
      expect(calls()).toEqual(["GET /api/v2/issues/DSP-1"]);
      forget();
    }
  });

  test("exempts only the first of two repo: labels that its links both name", async () => {
    const first = await twoLinked.run(updateArgv([OWN]));
    expect(first.code, first.stdout).toBe(0);
    twoLinked.forget();

    const both = await twoLinked.run(updateArgv([OWN, SECOND]));
    expect(both.code).toBe(2);
    expect(both.stdout).toStartWith(
      `dispatch issue-update was not called: 1 problem\n- --label[1] is ${SECOND.length - 40} characters over the 40-character limit (${SECOND.length}/40)\n`
    );
    expect(twoLinked.calls()).toEqual(["GET /api/v2/issues/DSP-1"]);
  });

  test("a link to a pull request exempts no label", async () => {
    const { code, stdout } = await pullRequestOnly.run(updateArgv([OWN]));

    expect(code).toBe(2);
    expect(stdout).toContain(`--label[0] is ${OWN.length - 40} characters over`);
    expect(pullRequestOnly.calls()).toEqual(["GET /api/v2/issues/DSP-1"]);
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
    expect(calls()).toEqual(["GET /api/v2/issues/DSP-1"]);
  });

  test("passes the issue's own label after it read the issue", async () => {
    const { code, stdout, stderr } = await run(updateArgv([OWN], ["--dry-run"]));

    expect(stderr).toBe("");
    expect(code, stdout).toBe(0);
    expect(calls()).toEqual(["GET /api/v2/issues/DSP-1"]);
  });

  test("asks nothing for labels within the limits", async () => {
    const { code } = await run(updateArgv(others(20), ["--dry-run"]));

    expect(code).toBe(0);
    expect(calls()).toEqual([]);
  });

  describe("when the issue cannot be read", () => {
    const unread = (labels: readonly string[]) =>
      run(["issue-update", "--issue", "DSP-9", ...labelFlags(labels), "--dry-run"]);
    const COULD_NOT_READ =
      "the dry run could not read DSP-9: HTTP_500: unexpected GET /api/v2/issues/DSP-9.";

    test("warns about a label that can be the issue's own", async () => {
      const { code, stdout, stderr } = await unread([OWN]);

      expect(code, stdout).toBe(0);
      expect(stderr).toBe(
        `dispatch: warning: ${COULD_NOT_READ} The call refuses these labels unless ${OWN} is the issue's own repository label.\n`
      );
    });

    test("refuses only the label that is wrong whatever the issue holds, and says that the read failed", async () => {
      const { code, stdout } = await unread([OWN, "x".repeat(41)]);

      expect(code).toBe(2);
      expect(stdout).toStartWith(
        `dispatch issue-update was not called: 2 problems\n- --label[1] is 1 characters over the 40-character limit (41/40)\n- ${COULD_NOT_READ} It checked no repo:owner/name label, since the issue's own is exempt from the limits.\n`
      );
      expect(stdout).not.toContain("--label[0]");
    });

    test.each([
      ["with no slash", `repo:${"w".repeat(40)}`],
      ["with no name", `repo:${"w".repeat(40)}/`],
      ["with a second slash", `repo:example/${"w".repeat(30)}/issues`],
    ])("refuses a long repo: label %s, which no issue has as its own", async (_, label) => {
      const { code, stdout } = await unread([label]);

      expect(code).toBe(2);
      expect(stdout).toStartWith(
        `dispatch issue-update was not called: 2 problems\n- --label[0] is ${label.length - 40} characters over the 40-character limit (${label.length}/40)\n- ${COULD_NOT_READ} `
      );
    });

    test("refuses two long repo: labels without saying which is wrong", async () => {
      const { code, stdout } = await unread([OWN, UNLINKED]);

      expect(code).toBe(2);
      expect(stdout).toStartWith(
        `dispatch issue-update was not called: 1 problem\n- ${COULD_NOT_READ} The call refuses these labels, since it exempts one repo: label at most.\n`
      );
      expect(stdout).not.toMatch(/--label\[\d\]/);
    });
  });

  test("its help says that the dry run can read the issue", async () => {
    const { code, stdout } = await run(["issue-update", "--help"]);

    expect(code).toBe(0);
    expect(stdout.replaceAll(/\s+/g, " ")).toContain(
      "If --label breaks a label limit, the dry run reads the issue"
    );
    expect(stdout).not.toContain("without sending the request");
  });
});
