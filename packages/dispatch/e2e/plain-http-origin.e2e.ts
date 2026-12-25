/** @stack real types into the live document over the plain-HTTP origin */
import { createComment, createIssue, createProject, getArtifactText } from "./api";
import { connectedDot, documentEditor, typeAtEnd } from "./editor";
import { recordEntry, threadsPath } from "./issue-page-threads";
import { httpsTarget, plainHttpHost, plainHttpSkipReason } from "./plain-http-origin";
import { expect, type Page, test } from "./test";
import { asPlainHttpUser } from "./users";

const agent = {
  actor: { kind: "session" as const, id: "e2e-plain-http", origin: { tmux: "dispatch:1.9" } },
  as: "agent" as const,
};
const typed = "Typed on a plain-HTTP origin.";

test.skip(httpsTarget, plainHttpSkipReason);

test.use({ signedIn: false });

async function expectPlainHttpOrigin(page: Page): Promise<void> {
  const url = new URL(page.url());
  expect(url.protocol).toBe("http:");
  expect(url.hostname).toBe(plainHttpHost);
  expect(await page.evaluate(() => window.isSecureContext)).toBe(false);
  expect(await page.evaluate(() => typeof crypto.randomUUID)).toBe("undefined");
  expect(await page.evaluate(() => typeof crypto.getRandomValues)).toBe("function");
}

test("a document opens and takes a new paragraph with no page error", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue(
    { project: "CORE", spec: "## Plan\n\nShip it.\n", title: "Plain-HTTP document" },
    agent
  );
  const alice = await asPlainHttpUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const errors: string[] = [];
    page.on("pageerror", (error) => errors.push(`${error.name}: ${error.message}`));
    await page.goto(`/issues/${issue.key}/spec`);
    await expectPlainHttpOrigin(page);
    await expect(documentEditor(page)).toContainText("Ship it.");
    await expect(connectedDot(page)).toHaveText("connected");

    await typeAtEnd(page, typed);
    await expect(documentEditor(page).locator("p", { hasText: typed })).toHaveText(typed);
    await expect
      .poll(async () => (await getArtifactText(issue.primary_artifact_id)).markdown)
      .toContain(typed);
    expect(errors).toEqual([]);
  } finally {
    await alice.close();
  }
});

test("a comment body renders formatted rather than as literal Markdown", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Plain-HTTP comment" });
  const comment = await createComment(issue.key, { body: "A **formatted** comment." }, agent);
  const alice = await asPlainHttpUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(threadsPath(issue.key, comment.id));
    await expectPlainHttpOrigin(page);
    const entry = recordEntry(page, comment.id);
    await expect(entry.locator("strong", { hasText: "formatted" })).toBeVisible();
    await expect(entry.locator("[data-markdown-fallback]")).toHaveCount(0);
  } finally {
    await alice.close();
  }
});
