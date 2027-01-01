/** @stack real the conversation rule, as production meets it: the reader stores no choice. An
 *  issue with no parent that is not done draws the tree and its Threads tab; a child issue or a
 *  done issue whose tree holds no requirement or check keeps today's page; `?conversation=today`
 *  keeps today's page and no Threads tab anywhere; `?conversation=tree` draws a child's tree once
 *  it holds nodes, and a child's Spec tab draws its own requirements and none of its parent's.
 *  With the tree turned off, which the row answers in whoami through the page's route since the
 *  harness's one server takes no setting of its own, an issue with no parent keeps today's page
 *  unless the address asks for the tree.
 *  No tab and no panel changes after the page's first paint. */

import { baseUrl, createIssue, createProject, e2eAgentToken, patchIssue, userHeaders } from "./api";
import { openView, viewPanel } from "./issue-views";
import { sessionIds } from "./session-ids";
import { expect, type Page, test } from "./test";
import { expectQueriesSettled, watchApiRequests } from "./traffic";

const PROJECT = "RULE";

const SESSION = { id: sessionIds.planner, kind: "session" as const };

const TODAYS_TABS = [
  "Dashboard",
  "Conversation",
  "Spec",
  "Verification",
  "Decisions",
  "Plan",
  "Artifacts",
  "Children",
  "Activity",
  "Collaborators",
];

const TREE_TABS = [...TODAYS_TABS.slice(0, 6), "Threads", ...TODAYS_TABS.slice(6)];

test.use({ conversation: "rule" });

test.beforeEach(async () => {
  await createProject({ key: PROJECT, name: "The conversation rule" });
});

async function newIssue(title: string, parent?: string): Promise<string> {
  return (await createIssue({ project: PROJECT, title, ...(parent ? { parent } : {}) })).key;
}

async function post(key: string, body: string): Promise<string> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/comments`, baseUrl), {
    body: JSON.stringify({ body, under: `dispatch://${key}` }),
    headers: { ...(await userHeaders("alice")), "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.ok, `a post in ${key}'s tree: ${await response.clone().text()}`).toBe(true);
  return ((await response.json()) as { readonly id: string }).id;
}

async function propose(key: string, under: string, text: string): Promise<string> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/node-operations`, baseUrl), {
    body: JSON.stringify({
      actor: SESSION,
      ops: [{ kind: "requirement", op: "create", text, under }],
    }),
    headers: { Authorization: `Bearer ${e2eAgentToken}`, "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.status, `the session's requirement: ${await response.clone().text()}`).toBe(200);
  const answer: { readonly nodes: readonly { readonly address: string }[] } = await response.json();
  const [written] = answer.nodes;
  if (written === undefined) throw new Error("the operation wrote no node");
  return written.address.replace(/^dispatch:\/\//, "");
}

interface Frame {
  readonly panel: string;
  readonly tabs: string;
}

async function recordFrames(page: Page, panelId: string): Promise<void> {
  await page.addInitScript((id) => {
    const frames: Frame[] = [];
    Object.assign(window, { conversationFrames: frames });
    const panelOf = (panel: Element | null): string => {
      if (panel === null) return "none";
      if (panel.querySelector("[data-conversation-tree], [data-tree-view]") !== null) return "tree";
      return (panel.textContent ?? "").trim() === "" ? "none" : "today";
    };
    const look = () => {
      const tabs = [
        ...document.querySelectorAll('[role="tablist"][aria-label="Issue detail"] [role="tab"]'),
      ]
        .map((tab) => (tab.textContent ?? "").trim().replace(/\s*\d+$/, ""))
        .join(" | ");
      if (tabs === "") return;
      const frame = { panel: panelOf(document.getElementById(id)), tabs };
      const last = frames.at(-1);
      if (last?.panel !== frame.panel || last.tabs !== frame.tabs) frames.push(frame);
    };
    new MutationObserver(look).observe(document, {
      attributes: true,
      characterData: true,
      childList: true,
      subtree: true,
    });
  }, panelId);
}

async function framesOf(page: Page): Promise<readonly Frame[]> {
  return page.evaluate(
    () => (window as unknown as { conversationFrames: readonly Frame[] }).conversationFrames
  );
}

async function expectNothingSwapped(
  page: Page,
  address: string,
  panelId: string,
  expected: { readonly panel: "today" | "tree"; readonly tabs: readonly string[] },
  drawn: () => Promise<void>
): Promise<void> {
  await recordFrames(page, panelId);
  const traffic = watchApiRequests(page);
  await page.goto(address);
  await expectQueriesSettled(page, traffic, drawn);
  expect(
    await page.evaluate(() =>
      Object.keys(window.localStorage).filter((key) => key.startsWith("dispatch.conversation."))
    ),
    "the reader stores no choice of the Conversation page, as in production"
  ).toEqual([]);
  const frames = await framesOf(page);
  const drawnFrames = frames.filter((frame) => frame.panel !== "none");
  expect(
    {
      firstPanel: drawnFrames.at(0)?.panel,
      lastPanel: frames.at(-1)?.panel,
      panels: [...new Set(drawnFrames.map((frame) => frame.panel))],
      tabs: [...new Set(frames.map((frame) => frame.tabs))],
    },
    `${address}: the tab list and the panel from the first paint on`
  ).toEqual({
    firstPanel: expected.panel,
    lastPanel: expected.panel,
    panels: [expected.panel],
    tabs: [expected.tabs.join(" | ")],
  });
}

const conversationPanel = (page: Page) => viewPanel(page, "Conversation");

const todaysComposer = (page: Page) =>
  conversationPanel(page).getByRole("form", { name: "Comment composer" });

// SLOW(>=2s): one page load, settled.
test("conversation-rule-top: with no stored choice, an issue with no parent that is not done draws the tree and its Threads tab from the first paint", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  const key = await newIssue("An issue with no parent");
  await post(key, "A thought written in the tree.");
  await expectNothingSwapped(
    page,
    `/issues/${key}/conversation`,
    "issue-conversation-panel",
    { panel: "tree", tabs: TREE_TABS },
    async () => {
      await expect(page.getByTestId("tree-tab")).toContainText("A thought written in the tree.");
    }
  );
  await page.getByRole("tab", { exact: true, name: "Threads" }).click();
  await expect(page).toHaveURL(new RegExp(`/issues/${key}/threads$`));
  await expect(page.locator("#issue-threads-panel")).toBeVisible();
  await expect(page.getByRole("heading", { name: "Page not found" })).toHaveCount(0);
});

// SLOW(>=2s): two page loads, each settled.
test("conversation-rule-today: a child issue and a done issue whose trees hold nothing keep today's page and no Threads tab from the first paint", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  const parent = await newIssue("A parent");
  const child = await newIssue("A child with nothing in its tree", parent);
  await expectNothingSwapped(
    page,
    `/issues/${child}/conversation`,
    "issue-conversation-panel",
    { panel: "today", tabs: TODAYS_TABS },
    () => expect(todaysComposer(page)).toBeVisible()
  );
  await page.goto(`/issues/${child}/threads`);
  await expect(page.getByRole("heading", { name: "Page not found" })).toBeVisible();

  const done = await newIssue("A done issue with nothing in its tree");
  await patchIssue(done, { status: "done" });
  await expectNothingSwapped(
    page,
    `/issues/${done}/conversation`,
    "issue-conversation-panel",
    { panel: "today", tabs: TODAYS_TABS },
    () =>
      expect(conversationPanel(page).getByRole("region", { name: "Conversation" })).toBeVisible()
  );
});

// SLOW(>=2s): one page load, settled, and a move to another tab.
test("conversation-rule-asked-today: ?conversation=today keeps today's page and no Threads tab on an issue with no parent, and the move to another tab keeps it", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  const key = await newIssue("An issue read as today's page");
  await post(key, "A thought written in the tree.");
  await expectNothingSwapped(
    page,
    `/issues/${key}/conversation?conversation=today`,
    "issue-conversation-panel",
    { panel: "today", tabs: TODAYS_TABS },
    () => expect(todaysComposer(page)).toBeVisible()
  );
  await openView(page, "Spec");
  await expect(page).toHaveURL(new RegExp(`/issues/${key}/spec\\?conversation=today$`));
  await page.getByRole("tab", { exact: true, name: "Conversation" }).click();
  await expect(page).toHaveURL(new RegExp(`/issues/${key}/conversation\\?conversation=today$`));
  await expect(todaysComposer(page)).toBeVisible();
  await expect(page.getByTestId("tree-tab")).toHaveCount(0);
  await expect(page.getByRole("tab", { exact: true, name: "Threads" })).toHaveCount(0);
});

// SLOW(>=2s): one page load.
test("conversation-rule-asked-tree: ?conversation=tree draws the tree of a child issue that holds a post, with its Threads tab", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  const parent = await newIssue("A parent");
  const child = await newIssue("A child with a post in its tree", parent);
  await post(child, "A thought written in the child's tree.");
  await page.goto(`/issues/${child}/conversation?conversation=tree`);
  await expect(page.getByTestId("tree-tab")).toContainText(
    "A thought written in the child's tree."
  );
  const tabs = page.getByRole("tablist", { name: "Issue detail" }).getByRole("tab");
  await expect(tabs).toHaveText(TREE_TABS.map((name) => new RegExp(`^${name}(\\s*\\d+)?$`)));
});

// SLOW(>=2s): one page load, settled.
test("conversation-rule-views: on an issue with no parent whose tree holds no requirement and that has no written spec or verification, the Spec tab draws the tree's view from the first paint", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  const key = await newIssue("An issue with no spec document");
  await post(key, "A thought written in the tree.");
  await expectNothingSwapped(
    page,
    `/issues/${key}/spec`,
    "issue-spec-panel",
    { panel: "tree", tabs: TREE_TABS },
    async () => {
      await expect(viewPanel(page, "Spec")).toBeVisible();
      await expect(viewPanel(page, "Spec").locator('[data-tree-view="spec"]')).toBeVisible();
    }
  );
  await expect(viewPanel(page, "Spec").locator('article[aria-label="Document"]')).toHaveCount(0);
});

// SLOW(>=2s): one page load, settled, and two loads.
test("conversation-rule-off: with the tree turned off, an issue with no parent whose tree holds a requirement keeps today's page and no Threads tab from the first paint; ?conversation=tree still draws its tree", async ({
  page,
}) => {
  await page.route("**/auth/whoami", async (route) => {
    const response = await route.fetch();
    if (!response.ok()) return route.fulfill({ response });
    return route.fulfill({
      json: { ...(await response.json()), conversation_tree_off: true },
      response,
    });
  });
  await page.setViewportSize({ height: 900, width: 800 });
  const key = await newIssue("An issue whose tree holds a requirement");
  const written = await post(key, "A thought written in the tree.");
  await propose(key, `dispatch://${key}/comment/${written}`, "The page keeps its words.");
  await expectNothingSwapped(
    page,
    `/issues/${key}/conversation`,
    "issue-conversation-panel",
    { panel: "today", tabs: TODAYS_TABS },
    () => expect(todaysComposer(page)).toBeVisible()
  );
  await expect(page.getByTestId("tree-tab")).toHaveCount(0);
  await page.goto(`/issues/${key}/threads`);
  await expect(page.getByRole("heading", { name: "Page not found" })).toBeVisible();

  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  await expect(page.getByTestId("tree-tab")).toContainText("The page keeps its words.");
  const tabs = page.getByRole("tablist", { name: "Issue detail" }).getByRole("tab");
  await expect(tabs).toHaveText(TREE_TABS.map((name) => new RegExp(`^${name}(\\s*\\d+)?$`)));
});

// SLOW(>=2s): a parent and two children; one settled load and three loads.
test("conversation-rule-child-spec: a child whose tree holds a requirement of its own draws it in its Spec tab as its own, and none of the parent's; a child with none keeps today's Spec panel and Conversation page", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  const parent = await newIssue("A parent with a requirement");
  const parentPost = await post(parent, "A thought written in the parent's tree.");
  await propose(parent, `dispatch://${parent}/comment/${parentPost}`, "The parent's own rule.");
  const own = await newIssue("A child with a requirement of its own", parent);
  const ownPost = await post(own, "A thought written in the child's tree.");
  const ownRule = await propose(
    own,
    `dispatch://${own}/comment/${ownPost}`,
    "The child's own rule."
  );
  const none = await newIssue("A child with nothing in its tree", parent);
  const view = page.locator('[data-tree-view="spec"]');
  const rule = view.locator(`[data-view-requirement="${ownRule}"]`);

  await expectNothingSwapped(
    page,
    `/issues/${none}/spec`,
    "issue-spec-panel",
    { panel: "today", tabs: TODAYS_TABS },
    async () => {
      await expect(viewPanel(page, "Spec")).toBeVisible();
      await expect(viewPanel(page, "Spec")).not.toBeEmpty();
    }
  );
  await expect(view, "a child with nothing in its tree draws no tree view").toHaveCount(0);
  await page.goto(`/issues/${none}/conversation`);
  await expect(todaysComposer(page), "and keeps today's Conversation page").toBeVisible();
  await expect(page.getByTestId("tree-tab")).toHaveCount(0);

  await page.goto(`/issues/${own}/spec?conversation=tree`);
  await expect(rule).toContainText("The child's own rule.");
  await expect(view.locator("[data-view-requirement]")).toHaveCount(1);
  await expect(view, "none of the parent's requirements").not.toContainText(
    "The parent's own rule."
  );

  await test.step("with no parameter: waits for the issue read's conversation_nodes", async () => {
    await page.goto(`/issues/${own}/spec`);
    await expect(
      rule,
      "a child that works in its tree draws its own requirement in the Spec tab by default"
    ).toContainText("The child's own rule.");
    await expect(view.locator("[data-view-requirement]")).toHaveCount(1);
    await expect(view).not.toContainText("The parent's own rule.");
  });
});

// SLOW(>=2s): two page loads.
test("conversation-rule-outline: a stored choice of the outline page keeps it on an issue with no parent, and ?conversation=tree draws the tree", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  const key = await newIssue("An issue read on the outline page");
  await post(key, "A thought written in the tree.");
  await page.addInitScript(() => {
    localStorage.setItem("dispatch.issue.page:alice", "outline");
  });
  await page.goto(`/issues/${key}/conversation`);
  await expect(
    page.getByTestId("issue-column"),
    "the stored choice keeps the outline page"
  ).toBeVisible();
  await expect(page.getByTestId("tree-tab")).toHaveCount(0);
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  await expect(page.getByTestId("tree-tab"), "the address draws the tree").toContainText(
    "A thought written in the tree."
  );
  await expect(page.getByTestId("issue-column")).toHaveCount(0);
});
