import { expect, type Locator, type Page } from "@playwright/test";
import {
  createAsk,
  createIssue,
  createPriority,
  createProject,
  patchIssue,
  putIssueState,
  putProjectDefaultRepository,
} from "./api";
import { type TooltipCaseSeed, type TooltipCaseSurface, tabTo } from "./foundation-tooltip-driver";

const project = "TTIP";
const projectName = "Foundation tooltip project name";
const issueTitle = "An issue title whose complete words belong to its own tooltip";
const excerpt = "The priority description stays available from the keyboard.";

type Listing = "project" | "priority" | "none" | "backlog";
type TableCaller = "unread" | "queue" | "title" | "status";

function tabSurface(page: Page, target: Locator, words: string): TooltipCaseSurface {
  return {
    trigger: target,
    focusTarget: target,
    words,
    reachByKeyboard: () => tabTo(page, target, words),
  };
}

async function settingsField(
  page: Page,
  selector: string,
  words: string
): Promise<TooltipCaseSurface> {
  await createProject({ key: project, name: projectName });
  await page.goto("/settings");
  const target = page.locator(selector);
  await expect(target).toBeVisible();
  await tabTo(page, target, `Settings ${selector}`);
  await page.keyboard.press("ControlOrMeta+A");
  await page.keyboard.type(words);
  await expect(target).toHaveValue(words);
  await page.keyboard.press("Tab");
  await page.keyboard.press("Escape");
  await expect(page.getByRole("tooltip")).toHaveCount(0);
  return tabSurface(page, target, words);
}

async function tableCase(
  page: Page,
  listing: Listing,
  caller: TableCaller
): Promise<TooltipCaseSurface> {
  await createProject({ key: project, name: projectName });
  const priority = await createPriority({ title: "Tooltip work priority" });
  const issue = await createIssue({ force: true, project, title: issueTitle });
  const status = listing === "none" ? "in_progress" : listing === "backlog" ? "backlog" : "todo";
  await patchIssue(issue.key, {
    status,
    labels: ["legion"],
    ...(listing === "priority" || listing === "backlog" ? { advances: [priority.id] } : {}),
  });
  await putIssueState(issue.key, { last_read_seq: 0 });
  await page.goto(
    listing === "project"
      ? `/projects/${project}/issues`
      : listing === "priority"
        ? `/priorities/${priority.id}`
        : `/priorities?tab=${listing}`
  );
  const row = page.locator(`[data-issue-row="${issue.key}"]`);
  await expect(row).toBeVisible();
  if (caller === "queue" && listing === "priority") {
    const columns = page.getByRole("button", { name: "Columns", exact: true });
    await tabTo(page, columns, "Priority work Columns");
    await page.keyboard.press("Enter");
    const queue = page.getByRole("checkbox", { name: "Queue", exact: true });
    await tabTo(page, queue, "Queue column");
    await page.keyboard.press("Space");
    await expect(queue).toBeChecked();
    await page.keyboard.press("Escape");
  }
  if (caller === "unread") {
    const trigger = row.locator("[data-unread-dot]");
    await expect(trigger).toHaveAttribute("aria-hidden", "true");
    await expect(row).toHaveAttribute("tabindex", "-1");
    return {
      trigger,
      focusTarget: row,
      words: "Unread",
      reachByKeyboard: async () => {
        await page.reload();
        await expect(row).toBeVisible();
        await page.keyboard.press("j");
      },
    };
  }
  if (caller === "title") {
    const link = row.locator("[data-issue-link]");
    return {
      trigger: link.locator(":scope > span"),
      focusTarget: link,
      words: issueTitle,
      reachByKeyboard: () => tabTo(page, link, `${issue.key} title link`),
    };
  }
  if (caller === "status") {
    const statusName =
      status === "in_progress" ? "In progress" : status === "backlog" ? "Backlog" : "Todo";
    const target = page
      .getByRole("group", { name: "Issues by status", exact: true })
      .getByRole("button", { name: `${statusName} 1`, exact: true });
    return tabSurface(page, target, `${statusName}: 1`);
  }
  const queue = row.locator("span").filter({ hasText: /^#1$/u });
  return tabSurface(page, queue, "Legion starts issues in this order");
}

async function boardCase(page: Page, caller: "asks" | "unread"): Promise<TooltipCaseSurface> {
  await createProject({ key: project, name: projectName });
  const issue = await createIssue({ force: true, project, title: issueTitle });
  await patchIssue(issue.key, { status: "todo" });
  const following = await createIssue({ force: true, project, title: "Following board card" });
  await patchIssue(following.key, { status: "todo" });
  await createAsk(issue.key, { question: "Proceed with this tooltip proof?" }, { as: "agent" });
  await putIssueState(issue.key, { last_read_seq: 0 });
  await page.goto(`/projects/${project}/issues`);
  const board = page.getByRole("button", { name: "Board", exact: true });
  await tabTo(page, board, "Board view");
  await page.keyboard.press("Enter");
  const card = page.locator(`[data-board-card="${issue.key}"]`);
  await expect(card).toBeVisible();
  await expect(card).toHaveAttribute("tabindex", "-1");
  if (caller === "unread") {
    const trigger = card.locator("[data-unread-dot]");
    await expect(trigger).toHaveAttribute("aria-hidden", "true");
    return {
      trigger,
      focusTarget: card,
      words: "Unread",
      reachByKeyboard: async () => {
        await page.reload();
        await expect(card).toBeVisible();
        await page.keyboard.press("j");
      },
    };
  }
  return tabSurface(page, card.locator("[data-open-asks-tooltip]"), "1 open asks");
}

export const tooltipSeeds: Readonly<Record<string, TooltipCaseSeed>> = {
  "priority-owner-input": async (page) => {
    const priority = await createPriority({ title: "Tooltip owner priority", owner: "alice" });
    await page.goto(`/priorities/${priority.id}`);
    const header = page.getByTestId("priority-header");
    const chip = header.getByRole("button", { name: "Owner alice", exact: true });
    await tabTo(page, chip, "Priority Owner chip");
    await page.keyboard.press("Enter");
    const input = header.getByRole("combobox", { name: "Owner", exact: true });
    await expect(input).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(page.getByRole("tooltip")).toHaveCount(0);
    return {
      ...tabSurface(page, input, "alice"),
      leaveHover: async () => {
        await page.keyboard.press("Tab");
        await expect(chip).toBeVisible();
      },
      reachByKeyboard: async () => {
        await tabTo(page, chip, "Priority Owner chip");
        await page.keyboard.press("Enter");
      },
    };
  },
  "priorities-description-excerpt": async (page) => {
    const priority = await createPriority({
      title: "Tooltip excerpt priority",
      description: excerpt,
    });
    await createPriority({ title: "Following tooltip priority" });
    await page.goto("/priorities");
    const row = page.locator(`[data-priority-row="${priority.id}"]`);
    await expect(row).toHaveAttribute("tabindex", "-1");
    return tabSurface(page, row.locator("p").filter({ hasText: excerpt }), excerpt);
  },
  "project-board-open-asks": (page) => boardCase(page, "asks"),
  "project-name-heading": async (page) => {
    await createProject({ key: project, name: projectName });
    await page.goto(`/projects/${project}/issues`);
    return tabSurface(
      page,
      page.getByRole("heading", { level: 1, name: projectName, exact: true }),
      projectName
    );
  },
  "project-list-unread": (page) => tableCase(page, "project", "unread"),
  "project-board-unread": (page) => boardCase(page, "unread"),
  "priority-work-unread": (page) => tableCase(page, "priority", "unread"),
  "priorities-none-unread": (page) => tableCase(page, "none", "unread"),
  "priorities-backlog-unread": (page) => tableCase(page, "backlog", "unread"),
  "project-list-queue": (page) => tableCase(page, "project", "queue"),
  "priority-work-queue": (page) => tableCase(page, "priority", "queue"),
  "priority-work-title": (page) => tableCase(page, "priority", "title"),
  "priorities-none-title": (page) => tableCase(page, "none", "title"),
  "priorities-backlog-title": (page) => tableCase(page, "backlog", "title"),
  "project-list-status": (page) => tableCase(page, "project", "status"),
  "priority-work-status": (page) => tableCase(page, "priority", "status"),
  "priorities-none-status": (page) => tableCase(page, "none", "status"),
  "priorities-backlog-status": (page) => tableCase(page, "backlog", "status"),
  "settings-source-repository": (page) =>
    settingsField(page, "#architecture-source-repository", "acme/widgets"),
  "settings-source-branch": (page) => settingsField(page, "#architecture-source-branch", "main"),
  "settings-legion-state-url": (page) =>
    settingsField(page, "#legion-state-url", "https://daemon.example/state"),
  "settings-project-key": (page) => settingsField(page, "#project-key", "PROOF"),
  "settings-project-name": (page) => settingsField(page, "#project-name", "Tooltip draft project"),
  "settings-default-repository": async (page) => {
    await createProject({ key: project, name: projectName });
    await putProjectDefaultRepository(project, "acme/widgets");
    await page.goto("/settings");
    return tabSurface(
      page,
      page.getByRole("textbox", { name: `Default repository of ${project}`, exact: true }),
      "acme/widgets"
    );
  },
};
