/** @stack real scratch: press areas of the small buttons at the places of review points 1 to 5 */
import type { Locator, Page } from "@playwright/test";

import { presetPath } from "../web/src/features/issue-page/issue-address";
import { CONTROL_LABELS, NODE_REFERENCES_WORDS } from "../web/src/features/issue-page/page-words";
import {
  createAsk,
  createComment,
  createIssue,
  createProject,
  patchIssue,
  requestApproval,
} from "./api";
import { loadThreads, openRow } from "./issue-page-threads";
import { expiredCredentialRequest, setPendingCredentialRequests } from "./fake-broker-helpers";
import { gotoIssue, marginShell, openDetails } from "./issue-page";
import { composer, composerField } from "./issue-page-l";
import { expectIssuePageDrawn } from "./issue-page-g";
import { seedDetailsIssue } from "./issue-page-h";
import { primarySpec, putPlan, rowFacts } from "./issue-page-m";
import { withIssuePage } from "./issue-page-option";
import { runClockUntil } from "./keyed-writes";
import { readPresses } from "./press-areas";
import { expect, test } from "./test";
import { asUser } from "./users";

const WIDTHS = [1280, 390] as const;

async function small(within: Locator): Promise<Locator> {
  await within.page().evaluate(() => {
    for (const old of document.querySelectorAll("[data-sb-read]")) old.removeAttribute("data-sb-read");
  });
  await within.locator("button").evaluateAll((all) => {
    for (const one of all) {
      const drawn = getComputedStyle(one, "::before");
      if (drawn.position !== "absolute" || drawn.content === "none") continue;
      one.setAttribute("data-sb-read", "");
    }
  });
  return within.locator("[data-sb-read]");
}

async function read(where: string, within: Locator): Promise<void> {
  const all = await readPresses(await small(within));
  console.log(`READ ${where}: ${all.length} small buttons`);
  for (const one of all) {
    const boxes = `face ${one.face.width}x${one.face.height} press ${one.press.width}x${one.press.height}`;
    console.log(`READ ${where} | ${one.name} | ${boxes} | ${one.faults.join("; ") || "clear"}`);
  }
}

async function tops(where: string, controls: Locator): Promise<void> {
  const all = await controls.evaluateAll((nodes) =>
    nodes.map((node) => {
      const box = node.getBoundingClientRect();
      const name = (node.textContent ?? "").trim().slice(0, 30);
      return `${name} x${Math.round(box.left)}-${Math.round(box.right)} y${box.top.toFixed(1)}-${box.bottom.toFixed(1)}`;
    })
  );
  console.log(`READ ${where} boxes: ${all.join(" || ") || "NONE FOUND"}`);
}

async function attempt(what: string, run: () => Promise<void>): Promise<void> {
  try {
    await run();
  } catch (error) {
    console.log(`READ ${what} FAILED: ${String(error).split("\n").slice(0, 3).join(" / ")}`);
  }
}

async function touchPage(
  browser: Parameters<typeof asUser>[0],
  width: number,
  body: (page: Page) => Promise<void>
): Promise<void> {
  const context = await asUser(browser, "alice", { hasTouch: true, viewport: { height: 900, width } });
  try {
    await withIssuePage(context, "alice");
    const page = await context.newPage();
    page.setDefaultTimeout(30_000);
    await body(page);
  } finally {
    await context.close();
  }
}

test("scratch 4: a late write under a box", async ({ browser }) => {
  test.setTimeout(900_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "The spec.", title: "Late writes" });
  const ask = await createAsk(issue.key, {
    options: [{ label: "Ship" }, { label: "Hold" }],
    question: "Ship it?",
  });
  const asked = await requestApproval(issue.primary_artifact_id ?? "", { summary: "Read it." });
  const approval = asked.ask?.id ?? "";
  const down = (page: Page) =>
    page.route("**/api/v1/**", (route) =>
      route.request().method() === "GET" || route.request().url().includes("/me/")
        ? route.fallback()
        : route.fulfill({ json: { code: "UNAVAILABLE", error: "Dispatch is down." }, status: 503 })
    );
  const late = async (page: Page, within: Locator) => {
    const stop = within.getByRole("button", { exact: true, name: "Stop trying" }).first();
    await runClockUntil(page, expect(stop).toBeVisible({ timeout: 90_000 }));
  };
  for (const width of [1280, 1000] as const) {
    await attempt(`4 ${width} answer on the issue page`, () =>
      touchPage(browser, width, async (page) => {
        await down(page);
        await page.clock.install();
        await loadThreads(page, issue.key);
        await openRow(page, issue.key, ask.id);
        const body = page.locator("[data-issue-page]");
        await body.locator("[data-ask-answer]").first().fill("Ship it.");
        console.log(`READ 4 ${width} page buttons: ${(await body.getByRole("button").allInnerTexts()).join(" | ").replaceAll("\n", " ")}`);
        await body.getByRole("button", { exact: true, name: "Answer" }).first().click();
        await late(page, body);
        await tops(`4 ${width} page answer`, body.locator("[data-acts-at-once], [data-acts-at-once] ~ *"));
        await read(`4 ${width} page answer`, body);
      })
    );
    await attempt(`4 ${width} approval in the Inbox`, () =>
      touchPage(browser, width, async (page) => {
        await down(page);
        await page.clock.install();
        await page.goto(`/?item=${approval}&assignee=everyone`);
        const main = page.locator("main");
        await main.getByRole("button", { name: /^Approve/ }).first().click();
        await late(page, main);
        await read(`4 ${width} approval`, main);
      })
    );
    await attempt(`4 ${width} approval on the document`, () =>
      touchPage(browser, width, async (page) => {
        await down(page);
        await page.clock.install();
        await page.goto(`/issues/${issue.key}/artifacts/${(await primarySpec(issue.key)).slug}`);
        const body = page.locator("main");
        await body.getByRole("button", { name: /^Approve/ }).first().click();
        await late(page, body);
        await read(`4 ${width} document approval`, body);
      })
    );
  }
});

