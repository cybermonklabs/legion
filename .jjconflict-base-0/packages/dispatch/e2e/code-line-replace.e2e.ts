/** @stack real typing in the live document editor */
import { createIssue, createProject, getArtifactText } from "./api";
import { connectedDot, selectEditorText } from "./editor";
import { expect, test } from "./test";
import { asUser } from "./users";

const PROBE = { intervals: [50, 50, 100, 200, 500] };

test("typing over the whole last line of a code block replaces that line @firefox", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "## Database\n\n```ts\nconst x = 1;\nlet y = 2;\n```\n\nEnd of spec.\n",
    title: "Code line",
  });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/spec`);
    await expect(connectedDot(page)).toHaveText("connected");

    await selectEditorText(page, "let y = 2;");
    await page.keyboard.type("hello");
    await expect
      .poll(
        () => getArtifactText(issue.primary_artifact_id).then(({ markdown }) => markdown),
        PROBE
      )
      .toContain("```ts\nconst x = 1;\nhello\n```");
  } finally {
    await alice.close();
  }
});

test("typing over the text after a paragraph's hard break keeps the break @firefox", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "## Notes\n\nfirst line\\\nsecond line\n\nEnd of spec.\n",
    title: "Hard break",
  });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/spec`);
    await expect(connectedDot(page)).toHaveText("connected");

    await selectEditorText(page, "second line");
    await page.keyboard.type("X");
    await expect
      .poll(
        () => getArtifactText(issue.primary_artifact_id).then(({ markdown }) => markdown),
        PROBE
      )
      .toContain("first line\\\nX\n");
  } finally {
    await alice.close();
  }
});
