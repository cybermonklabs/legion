/** @stack real throwaway pictures of the new issue page's properties on the accepted
 *  prototype: the sidebar beside the body at 1440 px, folded under the head at 1024 px, and after
 *  the body at 390 px. Never merged. */
import { mkdirSync } from "node:fs";

import type { Locator, Page } from "@playwright/test";

import { setLiveSessions } from "./agents";
import {
  claimIssue,
  createComment,
  createIssue,
  createProject,
  patchIssue,
  putProjectDefaultAssignee,
  requestApproval,
} from "./api";
import { seedFakeGithub } from "./fake-github-helpers";
import { gotoIssue, issueSidebar, sidebarFold } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { writePullRequestHead } from "./pull-request-heads";
import { expect, test } from "./test";
import { asUser } from "./users";

const DIR_VARIABLE = "SDB_PICS";
const PROJECT = "WEB";
const REPOSITORY = "acme/widgets";
const PULL = 101;
const PULL_URL = `https://github.com/${REPOSITORY}/pull/${PULL}`;
const OTHER_LINK = "https://example.com/design/issue-page-properties";
const PLANNER = "web-planner";
const PLANNER_TITLE = "Planner (web)";
const asPlanner = {
  actor: { id: PLANNER, kind: "session" as const, origin: { session_title: PLANNER_TITLE } },
  as: "agent" as const,
};
const SPEC = [
  "## Goal",
  "",
  "A reader sees every property of an issue without opening a drawer.",
  "",
  ":::requirement{#r1}",
  "From 1280 px the properties stand in a sidebar beside the body.",
  ":::",
  "",
  ":::requirement{#r2}",
  "From 761 to 1279 px they fold under the head, and at 760 px and below they follow the body.",
  ":::",
  "",
].join("\n");

/** Runs a seed step that the pictures can do without, and says in the log when it fails. */
async function optional(label: string, step: () => Promise<unknown>): Promise<void> {
  try {
    await step();
    console.log(`SDB-SEED ok ${label}`);
  } catch (error) {
    console.log(`SDB-SEED FAILED ${label}: ${String(error).slice(0, 400)}`);
  }
}

/** One realistic issue: a parent, two labels, an assignee, the planner's claim, a due date, a
 *  repository, a pull request and one other link, a blocker, two children (one done), a spec and
 *  an approval request of that spec that waits on alice, the signed-in reader. */
async function seedIssue(): Promise<string> {
  await createProject({ key: PROJECT, name: "Web" });
  await optional("default assignee", () =>
    putProjectDefaultAssignee(PROJECT, { assignee: "alice" } as never, { as: "user", login: "alice" })
  );
  await optional("fake GitHub", () =>
    seedFakeGithub({
      [REPOSITORY]: {
        contents: "read",
        installation_id: 412,
        pull_requests: "read",
        pulls: {
          [PULL]: {
            head_sha: String(PULL).padStart(40, "0"),
            state: "open",
            title: "Draw the issue's properties in a sidebar",
          },
        },
      },
    } as never)
  );
  await optional("live planner", () =>
    setLiveSessions([{ session_id: PLANNER, title: PLANNER_TITLE }] as never)
  );
  const parent = await createIssue({
    force: true,
    project: PROJECT,
    spec: "Redesign the issue page from the design research.",
    title: "Redesign the issue page from the design research",
  });
  const blocker = await createIssue({
    force: true,
    project: PROJECT,
    title: "Settle the page's column widths from 760 to 1440 px",
  });
  const issue = await createIssue({
    force: true,
    parent: parent.key,
    project: PROJECT,
    spec: SPEC,
    title: "Show every property of an issue beside its body",
  });
  await patchIssue(issue.key, { assignee: "alice", priority: 1, status: "in_progress" } as never);
  await optional("labels and due date", () =>
    patchIssue(issue.key, { due_date: "2027-01-15", labels: ["issue-page", "layout"] } as never)
  );
  await optional("blocker", () => patchIssue(issue.key, { blocked_by: [blocker.key] } as never));
  await optional("links", () =>
    patchIssue(issue.key, {
      external_links: [
        { kind: "github_pr", url: PULL_URL },
        { kind: "url", url: OTHER_LINK },
      ],
    } as never)
  );
  await optional("repository", () => patchIssue(issue.key, { repo: REPOSITORY } as never));
  await optional("pull request head", () =>
    writePullRequestHead({
      event: "2026-12-30T10:00:00Z",
      issue: issue.key,
      number: PULL,
      repo: REPOSITORY,
      state: "open",
      url: PULL_URL,
    } as never)
  );
  await optional("claim", () => claimIssue(issue.key, asPlanner as never));
  for (const [title, status] of [
    ["Draw the six property groups", "done"],
    ["Fold the properties under the head below 1280 px", "in_progress"],
  ] as const) {
    const child = await createIssue({ force: true, parent: issue.key, project: PROJECT, title });
    await optional(`child ${status}`, () => patchIssue(child.key, { status } as never));
  }
  await optional("comment", () =>
    createComment(
      issue.key,
      { body: "The fold at 1024 px reads well. Can the Review group name who the approval waits on?" },
      { login: "bob" } as never
    )
  );
  const requested = await requestApproval(
    issue.primary_artifact_id ?? "",
    { summary: "The groups follow the design's order. Please read the spec before the build starts." },
    asPlanner as never
  );
  console.log(
    `SDB-SEED issue=${issue.key} parent=${parent.key} blocker=${blocker.key} approval ask=${
      (requested as { ask?: { id?: string } | null }).ask?.id ?? "none"
    }`
  );
  return issue.key;
}

async function settle(page: Page): Promise<void> {
  await page.evaluate(() => document.fonts.ready.then(() => undefined));
  await page.waitForLoadState("networkidle", { timeout: 5_000 }).catch(() => undefined);
  await page.waitForTimeout(1_500);
}

async function toTop(page: Page): Promise<void> {
  await page.evaluate(() => {
    for (const box of document.querySelectorAll<HTMLElement>("*")) {
      if (box.scrollTop !== 0) box.scrollTop = 0;
    }
    window.scrollTo(0, 0);
  });
  await page.waitForTimeout(400);
}

async function shot(page: Page, dir: string, name: string, fullPage = true): Promise<void> {
  await page.screenshot({ animations: "disabled", caret: "hide", fullPage, path: `${dir}/${name}` });
  console.log(`SDB-SHOT ${name} viewport=${JSON.stringify(page.viewportSize())} fullPage=${fullPage}`);
}

async function report(page: Page, tag: string, panel: Locator): Promise<void> {
  const flat = (text: string) => text.replace(/\s+/g, " ").trim();
  const head = await page
    .locator("[data-issue-page] header[data-issue-header]")
    .first()
    .innerText({ timeout: 3_000 })
    .catch(() => "(no head)");
  console.log(`SDB-TEXT ${tag} HEAD: ${flat(head).slice(0, 700)}`);
  const text = await panel.innerText({ timeout: 3_000 }).catch(() => "(no panel)");
  console.log(`SDB-TEXT ${tag} PANEL: ${flat(text).slice(0, 2500)}`);
}

/** The page again with a window tall enough that `scope`, the boxes around it and, with `page`
 *  set, the window itself scroll no more, so the whole panel or page is in one picture; the window
 *  is put back after. */
async function wholeShot(
  page: Page,
  scope: Locator,
  dir: string,
  name: string,
  withPage = false
): Promise<void> {
  const start = page.viewportSize() ?? { height: 900, width: 1440 };
  let height = start.height;
  let previous = Number.POSITIVE_INFINITY;
  for (let round = 0; round < 5; round += 1) {
    const over = await scope.evaluate((root, countPage) => {
      let most = countPage ? document.documentElement.scrollHeight - window.innerHeight : 0;
      const consider = (element: Element) => {
        if (element === document.documentElement || element === document.body) return;
        const box = element as HTMLElement;
        if (!/(auto|scroll)/.test(getComputedStyle(box).overflowY)) return;
        most = Math.max(most, box.scrollHeight - box.clientHeight);
      };
      for (let up: Element | null = root; up !== null; up = up.parentElement) consider(up);
      for (const element of root.querySelectorAll("*")) consider(element);
      return most;
    }, withPage);
    console.log(`SDB-WHOLE ${name} round=${round} height=${height} overflow=${over}`);
    if (over <= 2) break;
    if (over >= previous - 2) {
      // A row at least a window tall grows with the window, so the overflow never shrinks: the
      // window of the round before already holds the whole page.
      console.log(`SDB-WHOLE ${name} the page grows with the window; taken at height=${height}`);
      break;
    }
    previous = over;
    height = Math.min(8_000, height + over + 24);
    await page.setViewportSize({ height, width: start.width });
    await page.waitForTimeout(800);
  }
  await toTop(page);
  await shot(page, dir, name, false);
  await page.setViewportSize(start);
  await page.waitForTimeout(500);
}

const PHONE = {
  deviceScaleFactor: 2,
  hasTouch: true,
  isMobile: true,
  viewport: { height: 844, width: 390 },
};

function sidebarSlot(page: Page): Locator {
  return page.locator("aside[data-issue-sidebar-slot]").first();
}

test("sdb pictures of the prototype's properties sidebar on the new issue page", async ({
  browser,
}) => {
  test.setTimeout(420_000);
  const dir = process.env[DIR_VARIABLE] ?? test.info().outputDir;
  mkdirSync(dir, { recursive: true });
  const key = await seedIssue();
  const path = `/issues/${key}/conversation`;

  const desk = await asUser(browser, "alice");
  await withIssuePage(desk, "alice");
  const page = await desk.newPage();
  await page.emulateMedia({ colorScheme: "light" });
  await page.setViewportSize({ height: 900, width: 1440 });
  await gotoIssue(page, path);
  await settle(page);
  await expect(issueSidebar(page), "1440: the sidebar is not drawn").toBeVisible();
  await toTop(page);
  await report(page, "proto-1440", issueSidebar(page));
  await shot(page, dir, "1440-sidebar.png", false);
  await wholeShot(page, sidebarSlot(page), dir, "1440-sidebar-whole.png");

  await page.setViewportSize({ height: 900, width: 1024 });
  await gotoIssue(page, path);
  await settle(page);
  await toTop(page);
  console.log(
    `SDB-FOLD 1024 before: ${await sidebarFold(page).getAttribute("aria-expanded").catch(() => "none")}`
  );
  await shot(page, dir, "1024-folded.png", false);
  await sidebarFold(page).click();
  await expect(sidebarFold(page)).toHaveAttribute("aria-expanded", "true");
  await settle(page);
  await toTop(page);
  await report(page, "proto-1024-open", issueSidebar(page));
  await shot(page, dir, "1024-fold-open.png", false);
  await wholeShot(page, issueSidebar(page), dir, "1024-fold-open-whole.png", true);
  await desk.close();

  const phone = await asUser(browser, "alice", PHONE);
  await withIssuePage(phone, "alice");
  const handset = await phone.newPage();
  await handset.emulateMedia({ colorScheme: "light" });
  await gotoIssue(handset, path);
  await settle(handset);
  await toTop(handset);
  await report(handset, "proto-390", issueSidebar(handset));
  await shot(handset, dir, "390-top.png", false);
  await sidebarSlot(handset).evaluate((slot) => slot.scrollIntoView({ block: "start" }));
  await handset.waitForTimeout(600);
  await shot(handset, dir, "390-sidebar.png", false);
  await wholeShot(handset, issueSidebar(handset), dir, "390-whole.png", true);
  await phone.close();
});
