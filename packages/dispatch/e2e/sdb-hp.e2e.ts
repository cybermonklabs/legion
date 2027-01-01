/** @stack real throwaway pictures of the new issue page's properties in the Details drawer
 *  that opens beside the body on arrival, at 1440 and 1280 px, over the page at 1024 px, and as a sheet at 390 px. Never
 *  merged. */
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
import { designFindings } from "./design-audits";
import { detailsControl, gotoIssue } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { details } from "./issue-page-p";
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

async function openDetailsByItsOpener(page: Page, tag: string): Promise<void> {
  try {
    await detailsControl(page).click({ timeout: 5_000 });
    console.log(`SDB-OPEN ${tag} by the opener`);
  } catch (error) {
    console.log(`SDB-OPEN ${tag} the opener failed (${String(error).slice(0, 200)}); Shift+M`);
    await page.keyboard.press("Shift+M");
  }
  await expect(details(page), `${tag}: Details did not open`).toBeVisible();
}

const BESIDE_THE_BODY = [
  { height: 900, width: 1440 },
  { height: 720, width: 1280 },
] as const;



async function headerPresses(page: Page, tag: string): Promise<void> {
  const lines = await page.evaluate(() => {
    const controls =
      'button, a[href], input:not([type="hidden"]), select, textarea, [role="button"], [role="combobox"]';
    const drawn = [...document.querySelectorAll<HTMLElement>(`[data-issue-header] > * :is(${controls})`)].filter(
      (element) => element.checkVisibility({ visibilityProperty: true }) && element.getBoundingClientRect().width > 0
    );
    const nameOf = (element: Element) =>
      (element.getAttribute("aria-label") ?? element.textContent ?? element.tagName).trim().replace(/\s+/g, " ").slice(0, 40) ||
      element.tagName.toLowerCase();
    const press = (element: Element): DOMRect => {
      const face = element.getBoundingClientRect();
      let { height, width } = face;
      for (const part of ["::before", "::after"]) {
        const style = getComputedStyle(element, part);
        if (style.content === "none" || style.position !== "absolute") continue;
        height = Math.max(height, Number.parseFloat(style.height) || 0);
        width = Math.max(width, Number.parseFloat(style.width) || 0);
      }
      return new DOMRect(face.x + face.width / 2 - width / 2, face.y + face.height / 2 - height / 2, width, height);
    };
    const out: string[] = [];
    for (const element of drawn) {
      element.scrollIntoView({ block: "nearest" });
    }
    for (const element of drawn) {
      const face = element.getBoundingClientRect();
      const own = press(element);
      const square = new DOMRect(
        face.x + face.width / 2 - Math.max(own.width, 44) / 2,
        face.y + face.height / 2 - Math.max(own.height, 44) / 2,
        Math.max(own.width, 44),
        Math.max(own.height, 44)
      );
      const misses: string[] = [];
      for (const x of [square.left + 1, square.left + square.width / 2, square.right - 1]) {
        for (const y of [square.top + 1, square.top + square.height / 2, square.bottom - 1]) {
          if (x === square.left + square.width / 2 && y === square.top + square.height / 2) continue;
          const hit = document.elementFromPoint(x, y);
          if (hit !== null && element.contains(hit)) continue;
          const control = hit?.closest(controls);
          misses.push(control ? `"${nameOf(control)}"` : `${hit?.tagName.toLowerCase() ?? "none"}`);
        }
      }
      const overlaps: string[] = [];
      for (const other of drawn) {
        if (other === element || other.contains(element) || element.contains(other)) continue;
        const theirs = other.getBoundingClientRect();
        const across = Math.min(square.right, theirs.right) - Math.max(square.left, theirs.left);
        const down = Math.min(square.bottom, theirs.bottom) - Math.max(square.top, theirs.top);
        if (across > 0 && down > 0) overlaps.push(`"${nameOf(other)}" ${across.toFixed(1)} x ${down.toFixed(1)} px`);
      }
      out.push(
        `"${nameOf(element)}" face ${face.width.toFixed(0)}x${face.height.toFixed(0)} press ${own.width.toFixed(0)}x${own.height.toFixed(0)} misses ${misses.length}/8 [${[...new Set(misses)].join(", ")}] square over: ${overlaps.join("; ") || "none"}`
      );
    }
    return out;
  });
  for (const line of lines) console.log(`SDB-HP ${tag} ${line}`);
}

test("sdb header press areas on touch", async ({ browser }) => {
  test.setTimeout(420_000);
  const key = await seedIssue();
  const bare = await createIssue({ force: true, project: PROJECT, title: "An issue with no priority and no labels" });
  for (const [issueKey, what] of [
    [key, "full"],
    [bare.key, "bare"],
  ] as const) {
    const path = `/issues/${issueKey}/conversation`;
    for (const viewport of [
      { height: 900, width: 1440 },
      { height: 768, width: 1024 },
    ]) {
      const desk = await asUser(browser, "alice", { hasTouch: true, viewport });
      await withIssuePage(desk, "alice");
      const page = await desk.newPage();
      await gotoIssue(page, path);
      await settle(page);
      await headerPresses(page, `${what}-${viewport.width}-touch`);
      await desk.close();
    }
    const phone = await asUser(browser, "alice", PHONE);
    await withIssuePage(phone, "alice");
    const handset = await phone.newPage();
    await gotoIssue(handset, path);
    await settle(handset);
    await headerPresses(handset, `${what}-390-phone`);
    await phone.close();
  }
});
