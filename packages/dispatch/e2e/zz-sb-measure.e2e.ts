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
import { plannerSession, seedAgents } from "./agents";
import { navigateInApp } from "./sends";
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


test("scratch 7: the late lines that are drawn by hand", async ({ browser }) => {
  test.setTimeout(900_000);
  await createProject({ key: "CORE", name: "Core" });
  await seedAgents();
  const down = (page: Page) =>
    page.route("**/api/v1/**", (route) =>
      route.request().method() === "GET" || route.request().url().includes("/me/")
        ? route.fallback()
        : route.fulfill({ json: { code: "UNAVAILABLE", error: "Dispatch is down." }, status: 503 })
    );
  const dialogOf = (page: Page) => page.getByRole("dialog", { name: "New message" });
  const pick = async (page: Page, count: number) => {
    await dialogOf(page).getByRole("button", { name: /^Recipients/ }).click();
    const options = page.getByRole("listbox", { name: "Recipients options" }).getByRole("option");
    await expect(options.first()).toBeVisible();
    console.log(`READ 7 options: ${(await options.allInnerTexts()).join(" | ").replaceAll("\n", " ")}`);
    if (count === 1) {
      await options.filter({ hasText: plannerSession.title }).first().click();
    } else {
      for (let at = 0; at < count; at += 1) await options.nth(at).click();
    }
    await page.keyboard.press("Escape");
  };
  for (const width of [1280, 1000, 390] as const) {
    await attempt(`7 ${width} blocker`, () =>
      touchPage(browser, width, async (page) => {
        await down(page);
        await page.clock.install();
        await page.goto(`/agents/${plannerSession.session_id}/live`);
        const input = page.getByTestId("agent-composer").locator("textarea");
        await input.fill("The first one.");
        await page.getByRole("button", { exact: true, name: "Send" }).click();
        const first = page.getByRole("button", { exact: true, name: "Stop trying" }).first();
        await runClockUntil(page, expect(first).toBeVisible({ timeout: 90_000 }));
        await read(`7 ${width} live view`, page.locator("main"));
        await navigateInApp(page, "/");
        await page.getByRole("button", { exact: true, name: "New message" }).first().click();
        await pick(page, 1);
        const dialog = dialogOf(page);
        await dialog.getByRole("textbox", { name: "Comment" }).fill("The second one.");
        await dialog.getByRole("button", { exact: true, name: "Send" }).click();
        await expect(dialog.getByText("Waiting for an earlier message to this agent.")).toBeVisible();
        await tops(`7 ${width} blocker`, dialog.locator("button, textarea, p"));
        await read(`7 ${width} blocker`, dialog);
      })
    );
    await attempt(`7 ${width} broadcast`, () =>
      touchPage(browser, width, async (page) => {
        await down(page);
        await page.clock.install();
        await page.goto("/");
        await page.getByRole("button", { exact: true, name: "New message" }).first().click();
        await pick(page, 2);
        const dialog = dialogOf(page);
        await dialog.locator("textarea").first().fill("To both.");
        await dialog.getByRole("button", { name: /^Send/ }).last().click();
        const stop = dialog.getByRole("button", { exact: true, name: "Stop trying" });
        await runClockUntil(page, expect(stop).toBeVisible({ timeout: 90_000 }));
        await tops(`7 ${width} broadcast`, dialog.locator("button, textarea, p"));
        await read(`7 ${width} broadcast`, dialog);
      })
    );
  }
});
