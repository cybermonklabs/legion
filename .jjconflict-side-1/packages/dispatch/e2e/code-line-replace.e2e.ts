/** @stack real typing in the live document editor */
import { createIssue, createProject, getArtifactText } from "./api";
import { connectedDot, selectEditorText } from "./editor";
import { expect, test } from "./test";
import { asUser } from "./users";

// Both rows carry `@firefox`, the tag the `firefox` project selects by (`playwright.config.ts`):
// Firefox's own editing mishandles text typed over whatever follows a block's last line break.
// The typed text reaches the server inside the live write, so the markdown below is true within a
// round trip of the keystroke: Playwright's default intervals, `[100, 250, 500, 1000]`, look again
// at 100, 350 and 850 ms and then every second, and this ladder at 50, 100, 200 and 400 ms and
// then every half second.
const PROBE = { intervals: [50, 50, 100, 200, 500] };

// @firefox: native editing over what follows a block's last line break.
// @pr: The code-block editing family's one row on the lane: typing over a block's last line must replace that line and nothing else.
test("typing over the whole last line of a code block replaces that line @firefox @pr", async ({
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

// @firefox: native editing over what follows a block's last line break, here a hard break.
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
