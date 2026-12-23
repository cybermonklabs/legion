/** @stack real the result line is read in the document margin's Pinned tab */
import {
  createIssue,
  createIssueArtifact,
  createProject,
  putIssueRoleHolders,
  putProjectDefaultRepository,
  recordCheckResult,
} from "./api";
import { seedFakeGithub } from "./fake-github-helpers";
import { expect, test } from "./test";
import { asUser } from "./users";

const repository = "acme/widgets";
const sharedPrefix = "a1b2c3d4e5f6";
const head = `${sharedPrefix}${"0".repeat(28)}`;
const mistyped = `${sharedPrefix}${"9".repeat(28)}`;

const spec = `:::requirement{#r1}
A recorded result names the commit it ran at, whole.
:::
`;

const tester = { actor: { id: "e2e-tester", kind: "session" as const }, as: "agent" as const };
const implementer = {
  actor: { id: "e2e-implementer", kind: "session" as const },
  as: "agent" as const,
};

// SLOW(>=2s): 3.1 s - a project, its default repository, a pull request in the fake GitHub, an
test("a result's line names the whole commit, so a result at a mistyped commit is told from one at the head", async ({
  browser,
}) => {
  await createProject({ key: "VER", name: "Verification" });
  await putProjectDefaultRepository("VER", repository);
  const issue = await createIssue({ project: "VER", spec, title: "Whole commits in a result" });
  await seedFakeGithub({
    [repository]: {
      commit_pulls: { [head]: [7] },
      commits: [mistyped],
      contents: "read",
      installation_id: 256,
      pull_requests: "read",
      pulls: { "7": { head_sha: head, state: "open", title: `${issue.key} the lines` } },
    },
  });
  await createIssueArtifact(issue.key, {
    content: `How ${issue.key} is proved.

:::check{#c-whole serves="dispatch://${issue.key}/spec#b-r1" surface="browser" run="bun run e2e -- e2e/result-commit.e2e.ts" negative_control="Cut the commit to twelve characters and the row fails."}
A result's line names the whole commit it ran at.
:::
`,
    name: "verification.md",
  });
  await putIssueRoleHolders(issue.key, [
    { role: "implementer", session: implementer.actor.id },
    { role: "tester", session: tester.actor.id },
  ]);
  await recordCheckResult(
    issue.key,
    {
      check: "c-whole",
      commit: mistyped,
      negative_control: "Cut the commit and the row fails.",
      observed: "1 check listed",
      role: "tester",
      run: "bun run e2e -- e2e/result-commit.e2e.ts",
      surface: "browser",
      verdict: "pass",
    },
    tester
  );
  await recordCheckResult(
    issue.key,
    {
      check: "c-whole",
      commit: head,
      negative_control: "Cut the commit and the row fails.",
      observed: "1 check listed",
      role: "implementer",
      run: "bun run e2e -- e2e/result-commit.e2e.ts",
      surface: "browser",
      verdict: "pass",
    },
    implementer
  );

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/activity`);
    const rows = page.getByRole("list", { name: "Issue activity" }).getByRole("listitem");
    const mistypedRow = rows.filter({ hasText: "as tester" });
    const headRow = rows.filter({ hasText: "as implementer" });
    await expect(mistypedRow).toHaveCount(1);
    await expect(headRow).toHaveCount(1);

    await expect(mistypedRow).toContainText(
      `recorded pass for check c-whole at ${mistyped} as tester`
    );
    await expect(mistypedRow).not.toContainText(head);
    await expect(headRow).toContainText(
      `recorded pass for check c-whole at ${head} as implementer`
    );
    await expect(headRow).not.toContainText(mistyped);

    await mistypedRow.getByRole("button", { name: "Pin" }).click();
    await headRow.getByRole("button", { name: "Pin" }).click();

    const margin = page.getByTestId("margin-sheet");
    await margin.getByRole("tab", { name: "Pinned" }).click();
    const cards = margin.getByRole("article");
    const mistypedCard = cards.filter({ hasText: "recorded by tester" });
    const headCard = cards.filter({ hasText: "recorded by implementer" });
    await expect(mistypedCard).toHaveCount(1);
    await expect(headCard).toHaveCount(1);
    await expect(mistypedCard).toContainText(
      `Check c-whole passed at ${mistyped}, recorded by tester`
    );
    await expect(mistypedCard).not.toContainText(head);
    await expect(headCard).toContainText(
      `Check c-whole passed at ${head}, recorded by implementer`
    );
    await expect(headCard).not.toContainText(mistyped);
  } finally {
    await alice.close();
  }
});
