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


interface RowRead {
  readonly row: string;
  readonly words: readonly { readonly control: boolean; readonly size: string; readonly text: string }[];
}

async function rowSizes(page: Page): Promise<RowRead[]> {
  return page.evaluate(() => {
    const controls =
      'button, a[href], select, textarea, input:not([type="hidden"]), [role="button"], [role="combobox"], [role="checkbox"]';
    const rows = [...document.querySelectorAll<HTMLElement>("aside[data-details] [data-details-property]")];
    return rows
      .filter((row) => row.checkVisibility({ visibilityProperty: true }))
      .map((row) => {
        const words: { control: boolean; size: string; text: string }[] = [];
        const walker = document.createTreeWalker(row, NodeFilter.SHOW_TEXT);
        for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
          const text = (node.textContent ?? "").trim();
          const parent = node.parentElement;
          if (text === "" || parent === null) continue;
          if (parent.closest(".sr-only") !== null) continue;
          if (!parent.checkVisibility({ visibilityProperty: true })) continue;
          words.push({
            control: parent.closest(controls) !== null,
            size: getComputedStyle(parent).fontSize,
            text: text.slice(0, 40),
          });
        }
        for (const field of row.querySelectorAll<HTMLInputElement>("input:not([type=hidden]), textarea")) {
          if (!field.checkVisibility({ visibilityProperty: true })) continue;
          words.push({
            control: true,
            size: getComputedStyle(field).fontSize,
            text: `[field ${field.getAttribute("aria-label") ?? field.placeholder ?? ""} = ${field.value}]`.slice(0, 60),
          });
        }
        return { row: row.getAttribute("data-details-property") ?? "?", words };
      });
  });
}

async function measure(page: Page, tag: string): Promise<void> {
  const files = page.locator("aside[data-details] [data-details-property] button", { hasText: /^\d+$/ }).last();
  if (await files.isVisible().catch(() => false)) {
    await files.click().catch(() => undefined);
    await page.waitForTimeout(500);
  }
  const people = await page.evaluate(() => {
    const heading = [...document.querySelectorAll<HTMLElement>("aside[data-details] button")].find(
      (button) => (button.textContent ?? "").trim() === "People"
    );
    if (heading === undefined) return ["no People heading"];
    heading.scrollIntoView({ block: "center" });
    const box = heading.getBoundingClientRect();
    const x = box.left + box.width / 2;
    const y = box.top + box.height / 2;
    const out = [`face ${Math.round(box.left)},${Math.round(box.top)} ${Math.round(box.width)}x${Math.round(box.height)}`];
    for (const dx of [-21, 0, 21]) {
      for (const dy of [-21, 0, 21]) {
        const hit = document.elementFromPoint(x + dx, y + dy);
        const inside = hit !== null && heading.contains(hit);
        out.push(`${dx},${dy}:${inside ? "own" : `${hit?.tagName ?? "none"}.${(hit?.getAttribute("class") ?? "").slice(0, 60)} "${(hit?.textContent ?? "").trim().slice(0, 20)}"`}`);
      }
    }
    return out;
  });
  console.log(`SDB-PEOPLE ${tag} ${people.join(" | ")}`);
  for (const read of await rowSizes(page)) {
    const sizes = [...new Set(read.words.map((word) => word.size))];
    const controlSizes = [...new Set(read.words.filter((word) => word.control).map((word) => word.size))];
    const flag = sizes.length > 1 ? "MIXED" : "one";
    console.log(
      `SDB-ROW ${tag} ${flag} controls=${controlSizes.join("/")} ${read.row}: ${read.words
        .map((word) => `${word.control ? "*" : ""}${word.text}@${word.size}`)
        .join(" | ")}`
    );
  }
  for (const [name, root] of [
    ["header", "[data-issue-header] > *"],
    ["details", "aside[data-details]"],
  ] as const) {
    for (const audit of ["presses", "type", "glued"] as const) {
      const found = await designFindings(page, root, audit);
      console.log(`SDB-AUDIT ${tag} ${name} ${audit} ${found.length}: ${JSON.stringify(found).slice(0, 3000)}`);
    }
  }
  const named = await page.evaluate(() =>
    [...document.querySelectorAll<HTMLElement>("[data-issue-header] > * :is(button, a[href], [role=button])")]
      .filter((element) => element.checkVisibility({ visibilityProperty: true }))
      .map((element) => {
        const box = element.getBoundingClientRect();
        const name = (element.getAttribute("aria-label") ?? element.textContent ?? "").trim().slice(0, 40);
        const parts = ["::before", "::after"].map((part) => {
          const style = getComputedStyle(element, part);
          return style.content === "none" ? "-" : `${style.position} ${style.width}x${style.height} inset ${style.inset}`;
        });
        return `${name} @${Math.round(box.x)},${Math.round(box.y)} ${Math.round(box.width)}x${Math.round(box.height)} ${parts.join(" ; ")}`;
      })
  );
  for (const line of named) console.log(`SDB-HEADER ${tag} ${line}`);
}

test("sdb measures the sizes in Details' rows and the header's press areas", async ({ browser }) => {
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
      for (const touch of [false, true]) {
        const desk = await asUser(browser, "alice", { hasTouch: touch, viewport });
        await withIssuePage(desk, "alice");
        const page = await desk.newPage();
        await gotoIssue(page, path);
        await settle(page);
        if (!(await details(page).isVisible())) await openDetailsByItsOpener(page, `${what}-${viewport.width}`);
        await settle(page);
        const coarse = await page.evaluate(() => matchMedia("(any-pointer: coarse)").matches);
        await measure(page, `${what}-${viewport.width}-${touch ? "touch" : "mouse"}(coarse=${coarse})`);
        await desk.close();
      }
    }
    const phone = await asUser(browser, "alice", PHONE);
    await withIssuePage(phone, "alice");
    const handset = await phone.newPage();
    await gotoIssue(handset, path);
    await settle(handset);
    await measure(handset, `${what}-390-head`);
    await openDetailsByItsOpener(handset, `${what}-390`);
    await settle(handset);
    await measure(handset, `${what}-390-phone`);
    await phone.close();
  }
});
