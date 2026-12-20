import { setInterests, setLiveSessions } from "./agents";
import { createAsk, createIssue, createProject, patchIssue } from "./api";
import { expect, test } from "./test";
import { asUser } from "./users";

const session = {
  actor: { kind: "session" as const, id: "e2e-session", origin: { session_title: "e2e-session-title", tmux: "dispatch:1.2" } },
  as: "agent" as const,
};

test("measure each header child at 1280", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Header on a phone" });
  await patchIssue(issue.key, {
    external_links: [{ kind: "github_pr", url: "https://github.com/sjawhar/legion/pull/1051" }],
    labels: ["Frontend", "api"], priority: 1,
  });
  await createAsk(issue.key, { question: "Which layout?" }, session);
  await setLiveSessions([{ session_id: "e2e-session", title: "e2e-session-title" }]);
  await setInterests([{ session_id: "e2e-session", topics: [`notifications.dispatch.issue.${issue.key}`, `notifications.dispatch.issue.${issue.key}.>`] }]);
  const context = await asUser(browser, "alice", { hasTouch: true });
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 390, height: 844 });
    await page.goto(`/issues/${issue.key}`);
    await expect(page.getByTestId("issue-whose-turn")).toContainText("Waiting on you");
    await page.getByTestId("issue-header").getByRole("button", { name: "More" }).click();
    await page.locator("[data-issue-more-menu]").getByRole("button", { name: /Agents following/ }).click();
    await expect(page.getByRole("region", { name: "Subscribed agents" })).toBeVisible();
    await page.keyboard.press("Escape");
    await page.setViewportSize({ width: 1280, height: 900 });
    await expect(page.getByRole("navigation", { name: "Navigation" })).toBeVisible();
    await expect(page.getByRole("complementary", { name: "Review margin" })).toBeVisible();
    await page.waitForLoadState("networkidle");
    const rows = await page.getByTestId("issue-header").evaluate((root) => {
      const measure = (el: Element, depth: number): unknown => {
        const box = el.getBoundingClientRect();
        const style = getComputedStyle(el);
        return { tag: el.tagName, testid: el.getAttribute("data-testid"), cls: el.getAttribute("class"), text: (el.textContent ?? "").trim().slice(0, 150), x: box.x, y: box.y, w: box.width, h: box.height, display: style.display, children: depth < 4 ? Array.from(el.children, (child) => measure(child, depth + 1)) : [] };
      };
      return measure(root, 0);
    });
    console.log(`HEADER_MEASURE ${JSON.stringify(rows)}`);
  } finally {
    await context.close();
  }
});
