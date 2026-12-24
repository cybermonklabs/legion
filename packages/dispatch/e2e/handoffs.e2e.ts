/** @stack real needs the live frame */
import { createHandoff, createIssue, createProject } from "./api";
import { threadsMain, threadsPath, threadsView } from "./issue-page-threads";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const implementer = {
  id: "e2e-handoff-implementer",
  kind: "session" as const,
  origin: { session_title: "Implementer (e2e)" },
};

async function seedHandoffs(): Promise<string> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Handoffs on the issue" });
  await createHandoff(
    issue.key,
    "implement",
    {
      schemaVersion: 1,
      phase: "implement",
      issue: issue.key,
      verified: true,
      summary: "First pass",
      proof: [
        { claim: "unit tests pass", command: "bun run test" },
        { claim: "types check", command: "bun run typecheck" },
      ],
    },
    implementer
  );
  await createHandoff(
    issue.key,
    "implement",
    {
      schemaVersion: 1,
      phase: "implement",
      issue: issue.key,
      verified: true,
      summary: "Second pass, review addressed",
      files: ["web/src/a.ts", "web/src/b.ts"],
      proof: [
        { claim: "browser suite green", command: "bun run e2e" },
        { claim: "lint clean", command: "bunx biome check" },
      ],
    },
    implementer
  );
  return issue.key;
}

async function handoffLinks(page: Page, key: string) {
  await page.goto(threadsPath(key));
  const view = threadsView(page);
  await view.getByText("Handoffs", { exact: true }).click();
  return view.locator("details").getByRole("link");
}

test("Threads lists each handoff version and opens its fields and proof entries", async ({
  browser,
}, testInfo) => {
  const key = await seedHandoffs();

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const versions = await handoffLinks(page, key);
    await expect(versions).toHaveText([
      "implement handoff, version 2",
      "implement handoff, version 1",
    ]);
    await versions.first().click();
    const opened = threadsMain(page);
    await expect(
      opened.getByRole("heading", { name: "implement handoff, version 2" })
    ).toBeFocused();
    await expect(opened).toContainText("Implementer (e2e)");
    const field = (name: string) => opened.locator(`[data-handoff-field="${name}"]`);
    await expect(field("schemaVersion")).toContainText("1");
    await expect(field("phase")).toContainText("implement");
    await expect(field("issue")).toContainText(key);
    await expect(field("verified")).toContainText("true");
    await expect(field("summary")).toContainText("Second pass, review addressed");
    await expect(field("files").locator("pre")).toContainText('"web/src/a.ts"');
    await expect(field("files").locator("pre")).toContainText('"web/src/b.ts"');
    const proof = field("proof");
    await expect(proof).toHaveCount(2);
    await expect(proof.nth(0)).toContainText("proof 1");
    await expect(proof.nth(0)).toContainText("browser suite green");
    await expect(proof.nth(1)).toContainText("proof 2");
    await expect(proof.nth(1)).toContainText("lint clean");
    await expect(page.getByText("First pass", { exact: true })).toHaveCount(0);

    await page.screenshot({
      fullPage: true,
      path: testInfo.outputPath(`handoff-conversation-${testInfo.project.name}.png`),
    });
  } finally {
    await alice.close();
  }
});

test("a handoff written while the Threads handoff list is open arrives without a reload", async ({
  browser,
}) => {
  const key = await seedHandoffs();

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const versions = await handoffLinks(page, key);
    await expect(versions).toHaveCount(2);
    await page.evaluate(() => document.documentElement.setAttribute("data-loaded-once", "yes"));

    await createHandoff(
      key,
      "implement",
      {
        schemaVersion: 1,
        phase: "implement",
        issue: key,
        verified: true,
        summary: "Third pass, written while the Conversation was open",
        proof: [
          { claim: "browser suite green", command: "bun run e2e" },
          { claim: "lint clean", command: "bunx biome check" },
        ],
      },
      implementer
    );

    await expect(versions).toHaveCount(3);
    await expect(versions.first()).toHaveText("implement handoff, version 3");
    await versions.first().click();
    await expect(threadsMain(page)).toContainText("Implementer (e2e)");
    await expect(page.locator("html")).toHaveAttribute("data-loaded-once", "yes");
  } finally {
    await alice.close();
  }
});

test("the Activity list has one line per recorded handoff version", async ({ browser }) => {
  const key = await seedHandoffs();

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${key}/activity`);
    await expect(page.getByRole("tab", { name: "Activity" })).toHaveAttribute(
      "aria-selected",
      "true"
    );
    const rows = page.getByRole("list", { name: "Issue activity" }).getByRole("listitem");
    await expect(rows.filter({ hasText: "recorded the implement handoff" })).toHaveCount(2);
    for (const version of [1, 2]) {
      const line = `recorded the implement handoff, version ${version}`;
      await expect(rows.filter({ hasText: line })).toHaveCount(1);
    }
  } finally {
    await alice.close();
  }
});
