/** @stack real throwaway record of what today's issue page draws in its header and its Details,
 *  at 1440 and 390 px, with many labels, an inherited repository, no components, links, blockers
 *  and a refused assignee write. Never merged. */
import { mkdirSync, writeFileSync } from "node:fs";

import type { Page } from "@playwright/test";

import { createIssue, createProject, patchIssue, putProjectDefaultRepository } from "./api";
import { openIssueDetails } from "./issue-details";
import { test } from "./test";
import { asUser } from "./users";

const DIR_VARIABLE = "SDB_PICS";
const PROJECT = "TDY";
const LABELS = Array.from(
  { length: 12 },
  (_, index) => `label-${String(index + 1).padStart(2, "0")}`
);
const PHONE = {
  deviceScaleFactor: 2,
  hasTouch: true,
  isMobile: true,
  viewport: { height: 844, width: 390 },
};

async function optional(label: string, step: () => Promise<unknown>): Promise<void> {
  try {
    await step();
    console.log(`SDB-SEED ok ${label}`);
  } catch (error) {
    console.log(`SDB-SEED FAILED ${label}: ${String(error).slice(0, 400)}`);
  }
}

async function seed(): Promise<{ full: string; inherits: string }> {
  await createProject({ key: PROJECT, name: "Today" });
  await optional("project repository", () =>
    putProjectDefaultRepository(PROJECT, "acme/widgets", { as: "user", login: "alice" } as never)
  );
  const parent = await createIssue({ force: true, project: PROJECT, title: "The parent" });
  await optional("parent repository", () =>
    patchIssue(parent.key, { repo: "acme/gadgets" } as never)
  );
  const first = await createIssue({ force: true, project: PROJECT, title: "The first blocker" });
  const second = await createIssue({ force: true, project: PROJECT, title: "The second blocker" });
  const full = await createIssue({
    force: true,
    parent: parent.key,
    project: PROJECT,
    title: "An issue with every property set",
  });
  await patchIssue(full.key, { assignee: "alice", priority: 1, status: "in_progress" } as never);
  await optional("labels", () => patchIssue(full.key, { labels: LABELS } as never));
  await optional("due date", () => patchIssue(full.key, { due_date: "2027-01-15" } as never));
  await optional("blockers", () =>
    patchIssue(full.key, { blocked_by: [first.key, second.key] } as never)
  );
  await optional("links", () =>
    patchIssue(full.key, {
      external_links: [
        { kind: "url", url: "https://github.com/acme/widgets/pull/7" },
        { kind: "url", url: "https://example.com/notes" },
      ],
    } as never)
  );
  const inherits = await createIssue({
    force: true,
    parent: parent.key,
    project: PROJECT,
    title: "An issue that takes its repository from above",
  });
  await patchIssue(inherits.key, { assignee: "alice" } as never);
  console.log(`SDB-SEED full=${full.key} inherits=${inherits.key} parent=${parent.key}`);
  return { full: full.key, inherits: inherits.key };
}

async function settle(page: Page): Promise<void> {
  await page.evaluate(() => document.fonts.ready.then(() => undefined));
  await page.waitForLoadState("networkidle", { timeout: 5_000 }).catch(() => undefined);
  await page.waitForTimeout(1_500);
}

async function record(page: Page, dir: string, tag: string): Promise<void> {
  const head = page.getByTestId("issue-header");
  const aria = await head.ariaSnapshot({ timeout: 5_000 }).catch((error) => `(none: ${error})`);
  writeFileSync(`${dir}/${tag}.aria.txt`, aria);
  for (const line of aria.split("\n")) console.log(`SDB-ARIA ${tag} | ${line}`);
  const alerts = await page.getByRole("alert").allInnerTexts();
  console.log(`SDB-ALERTS ${tag} | ${JSON.stringify(alerts)}`);
  await page.screenshot({ animations: "disabled", caret: "hide", path: `${dir}/${tag}.png` });
  console.log(`SDB-SHOT ${tag}.png`);
}

test("sdb record of today's issue page", async ({ browser }) => {
  test.setTimeout(600_000);
  const dir = `${process.env[DIR_VARIABLE] ?? test.info().outputDir}/today`;
  mkdirSync(dir, { recursive: true });
  const keys = await seed();
  const widths = [
    { options: {}, tag: "1440", viewport: { height: 900, width: 1440 } },
    { options: PHONE, tag: "390", viewport: PHONE.viewport },
  ];
  for (const { options, tag, viewport } of widths) {
    for (const [name, key] of Object.entries(keys)) {
      const context = await asUser(browser, "alice", options);
      const page = await context.newPage();
      await page.setViewportSize(viewport);
      await page.goto(`/issues/${key}`);
      await settle(page);
      await record(page, dir, `${tag}-${name}-head`);
      await openIssueDetails(page);
      await settle(page);
      await record(page, dir, `${tag}-${name}-details`);
      await context.close();
    }

    const context = await asUser(browser, "alice", options);
    const page = await context.newPage();
    await page.setViewportSize(viewport);
    await page.route(`**/api/v1/issues/${keys.full}`, (route) =>
      route.request().method() === "PATCH"
        ? route.fulfill({
            body: JSON.stringify({
              code: "ASSIGNEE_NOT_ALLOWED",
              error: "The assignee may not take issues in this project.",
            }),
            contentType: "application/json",
            status: 400,
          })
        : route.fallback()
    );
    await page.goto(`/issues/${keys.full}`);
    await settle(page);
    const control = page.getByLabel(`Assignee of ${keys.full}`);
    await control.click();
    await page
      .getByRole("listbox", { name: `Assignee of ${keys.full} options` })
      .getByRole("option", { exact: true, name: "Unassigned" })
      .click();
    await settle(page);
    await record(page, dir, `${tag}-refused-head`);
    await openIssueDetails(page);
    await settle(page);
    await record(page, dir, `${tag}-refused-details`);
    await context.close();
  }
});
