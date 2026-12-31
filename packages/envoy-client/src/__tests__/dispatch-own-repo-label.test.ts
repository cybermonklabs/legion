import { describe, expect, test } from "bun:test";
import { useIssueUpdateCli } from "./issue-update-cli";

const OWN = "repo:acme-robotics/warehouse-picking-controller-firmware";
const LONGEST_OWN = `repo:${"o".repeat(39)}/${"r".repeat(100)}`;
const others = (count: number): string[] =>
  Array.from({ length: count }, (_, index) => `label-${index + 1}`);

const { run, calls, forget, patchBody } = useIssueUpdateCli("dispatch-own-repo-label", {
  labels: [OWN, LONGEST_OWN],
});

function update(labels: readonly string[], more: readonly string[] = []) {
  const flags = labels.flatMap((label) => ["--label", label]);
  return run(["issue-update", "--issue", "DSP-1", ...flags, ...more]);
}

describe("dispatch issue-update --label with the issue's own repo: label", () => {
  test.each([
    ["alone", [OWN]],
    ["at the longest a GitHub repository gives", [LONGEST_OWN]],
    ["in another case", [OWN.toUpperCase()]],
    ["beside twenty other labels", [OWN, ...others(20)]],
  ])("sends it back unchanged %s", async (_, labels) => {
    const { code, stdout, stderr } = await update(labels);

    expect(stderr).toBe("");
    expect(code, stdout).toBe(0);
    expect(patchBody().labels).toEqual(labels);
    expect(stdout).toContain(`DSP-1: labels ${labels.join(", ")}`);
  });

  test.each([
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
    ["twenty-one other labels", [OWN, ...others(21)], "--label has 21 items; the limit is 20"],
    [
      "twenty-one labels without a repo: label",
      others(21),
      "--label has 21 items; the limit is 20",
    ],
    [
      "a second repo: label over the count",
      [OWN, "repo:acme/other", ...others(20)],
      "--label has 21 items; the limit is 20",
    ],
  ])("refuses %s before any write", async (_, labels, problem) => {
    for (const more of [[], ["--status", "done", "--reason", "Done."]]) {
      const { code, stdout } = await update(labels, more);

      expect(code).toBe(2);
      expect(stdout).toStartWith(`dispatch issue-update was not called: 1 problem\n- ${problem}\n`);
      expect(calls()).toEqual(["GET /api/v1/issues/DSP-1"]);
      forget();
    }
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
