/** @stack real needs the live frame */
import { createComment, createHandoff, createIssue, createProject } from "./api";
import { setDefaultFont } from "./default-font";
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

function handoffCard(page: Page, title: string) {
  return page
    .getByRole("list", { name: "Conversation turns" })
    .locator(":scope > li[data-turn]")
    .filter({ has: page.getByText(title, { exact: true }) });
}

test("the Conversation lists each handoff version, and expanding one shows its fields and every proof entry", async ({
  browser,
}, testInfo) => {
  const key = await seedHandoffs();

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${key}/conversation`);
    await expect(page.getByRole("tab", { name: "Conversation" })).toHaveAttribute(
      "aria-selected",
      "true"
    );

    const cards = page
      .getByRole("list", { name: "Conversation turns" })
      .locator(":scope > li[data-turn]");
    await expect(cards).toHaveCount(2);
    await expect(cards.first()).toContainText("implement handoff, version 2");
    await expect(cards.last()).toContainText("implement handoff, version 1");

    const v1 = handoffCard(page, "implement handoff, version 1");
    const v2 = handoffCard(page, "implement handoff, version 2");
    await expect(v1).toHaveCount(1);
    await expect(v2).toHaveCount(1);
    await expect(v2).toContainText("Implementer (e2e)");
    await expect(v1).toContainText("Implementer (e2e)");

    const toggle = v2.getByRole("button", { name: "Show fields" });
    await expect(toggle).toHaveAttribute("aria-expanded", "false");
    await toggle.click();
    await expect(v2.getByRole("button", { name: "Hide fields" })).toHaveAttribute(
      "aria-expanded",
      "true"
    );

    const field = (name: string) => v2.locator(`[data-handoff-field="${name}"]`);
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
    await expect(v1.locator("[data-handoff-field]")).toHaveCount(0);
    await expect(page.getByText("First pass", { exact: true })).toHaveCount(0);

    await page.screenshot({
      fullPage: true,
      path: testInfo.outputPath(`handoff-conversation-${testInfo.project.name}.png`),
    });
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): Seeds an issue with two handoffs and a comment, and loads its Conversation in a narrow window with a large font
test("Show fields and Expand thread stay inside their turns in a narrow window with a large font", async ({
  browser,
}) => {
  const key = await seedHandoffs();
  await createComment(key, { body: "A note under the handoffs." }, { login: "bob" });

  const alice = await asUser(browser, "alice", { viewport: { height: 900, width: 280 } });
  try {
    const page = await alice.newPage();
    await setDefaultFont(page, 32);
    await page.goto(`/issues/${key}/conversation`);
    const turns = page
      .getByRole("list", { name: "Conversation turns" })
      .locator(":scope > li[data-turn]");
    for (const name of ["Show fields", "Expand thread"]) {
      const button = turns.getByRole("button", { exact: true, name }).first();
      await expect(button).toBeVisible();
      await expect
        .poll(
          () =>
            button.evaluate((drawn) => {
              const turn = drawn.closest("[data-turn]");
              if (turn === null) throw new Error("the button stands in no turn");
              const words = document.createRange();
              words.selectNodeContents(drawn);
              const around = turn.getBoundingClientRect();
              return Math.round(
                Math.max(
                  ...[drawn.getBoundingClientRect(), ...words.getClientRects()].flatMap((own) => [
                    around.left - own.left,
                    own.right - around.right,
                  ])
                )
              );
            }),
          { message: `how far ${name} or its words leave its turn, in px` }
        )
        .toBeLessThanOrEqual(0);
    }
  } finally {
    await alice.close();
  }
});

test("a handoff written while the Conversation is open arrives without a reload", async ({
  browser,
}) => {
  const key = await seedHandoffs();

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${key}/conversation`);
    const cards = page
      .getByRole("list", { name: "Conversation turns" })
      .locator(":scope > li[data-turn]");
    await expect(cards).toHaveCount(2);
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

    await expect(cards).toHaveCount(3);
    await expect(cards.first()).toContainText("implement handoff, version 3");
    await expect(handoffCard(page, "implement handoff, version 3")).toContainText(
      "Implementer (e2e)"
    );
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
