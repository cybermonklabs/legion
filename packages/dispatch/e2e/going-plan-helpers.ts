import type { GoingRunWithPlan } from "@legion/contracts/dispatch-api-v2";
import { createIssue, getIssue } from "./api";
import { pressOnceTheShellListens } from "./keyboard";
import { modKey } from "./keyboard-palette";
import { standingValue } from "./settled";
import { expect, type Locator, type Page, type TestInfo, test } from "./test";

export const TITLES_ASKED = 'Answer with JSON alone: {"issues"';

export function titlesReply(...titles: readonly string[]): string {
  return JSON.stringify({ issues: titles.map((title) => ({ title })) });
}

export function needsStandIns(): void {
  test.skip(
    process.env.DISPATCH_E2E_MODELS !== "fake" || process.env.DISPATCH_E2E_DECISIONS !== "fake",
    "the server plans and names a line only with its two models: DISPATCH_E2E_MODELS=fake and DISPATCH_E2E_DECISIONS=fake"
  );
}

export function bar(page: Page): Locator {
  return page.getByRole("dialog", { name: "Search" });
}

export function box(page: Page): Locator {
  return bar(page).getByRole("combobox");
}

export function hintOf(page: Page): Locator {
  return bar(page)
    .locator("[data-bar-hint]")
    .filter({ hasText: /^Enter to / });
}

export function planRow(plan: Locator, key: string): Locator {
  return plan.locator("[data-plan-row]").filter({ hasText: key });
}

export function newIssueRow(plan: Locator, title: string): Promise<Locator> {
  return standingValue(`the row of the plan that files a new issue titled “${title}”`, async () => {
    const rows = plan.locator("[data-plan-row]");
    const count = await rows.count();
    for (let at = 0; at < count; at += 1) {
      const titleBox = rows.nth(at).getByRole("textbox");
      if ((await titleBox.count()) === 1 && (await titleBox.inputValue()) === title) {
        return rows.nth(at);
      }
    }
    return null;
  });
}

export async function priorityOf(key: string): Promise<number | null | undefined> {
  return (await getIssue(key)).priority;
}

export async function issuesOf(
  project: string,
  titles: readonly string[]
): Promise<readonly string[]> {
  const keys: string[] = [];
  for (const title of titles) keys.push((await createIssue({ project, title })).key);
  return keys;
}

export async function ask(page: Page, words: string): Promise<string> {
  await box(page).fill(words);
  if ((await bar(page).getByTestId("plan-run").count()) === 0) {
    await expect(
      bar(page).locator("#search-option-do"),
      `the Do row, chosen for “${words}” before Enter`
    ).toHaveAttribute("aria-selected", "true");
  }
  const started = runStart(page);
  await page.keyboard.press("Enter");
  const id = await started;
  expect(id, `the run the bar started for “${words}”`).toEqual(expect.any(String));
  return id ?? "";
}

export async function closeBar(page: Page): Promise<void> {
  if (!(await box(page).evaluate((element) => element === document.activeElement))) {
    await page.keyboard.press("Escape");
    await expect(box(page), "the box after Escape in the plan").toBeFocused();
  }
  await page.keyboard.press("Escape");
  await expect(bar(page), "the bar after Escape in the box").toBeHidden();
}

export async function openBar(page: Page): Promise<void> {
  await expect
    .poll(
      async () => {
        if (await bar(page).isVisible()) return true;
        await pressOnceTheShellListens(page, `${await modKey(page)}+k`);
        return bar(page).isVisible();
      },
      { message: "the bar after Ctrl+K" }
    )
    .toBe(true);
}

// While a run works or its plan waits, Ctrl+K opens that conversation; New brings the search back.
export async function openSearchOverRun(page: Page): Promise<void> {
  await openBar(page);
  await bar(page).getByRole("button", { name: "New conversation" }).click();
  await expect(bar(page).getByTestId("plan-run"), "the search, with no conversation").toHaveCount(
    0
  );
}

export function runStart(page: Page): Promise<string | undefined> {
  return page
    .waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        new URL(response.url()).pathname === "/api/v2/going-runs"
    )
    .then(async (response) => {
      const body = (await response.json()) as { id?: string };
      return body.id;
    });
}

export async function latencyOf(page: Page): Promise<(ms: number) => Promise<unknown>> {
  const network = await page.context().newCDPSession(page);
  return (ms) =>
    network.send("Network.emulateNetworkConditions", {
      downloadThroughput: -1,
      latency: ms,
      offline: false,
      uploadThroughput: -1,
    });
}

export async function untick(plan: Locator, tick: Locator): Promise<void> {
  const id = await tick.getAttribute("id");
  await plan.locator(`label[for="${id}"]`).click();
  await expect(tick, "the row after its tick is pressed").not.toBeChecked();
}

export function focusInBar(page: Page): Promise<boolean> {
  return page.evaluate(() => {
    const at = document.activeElement;
    const dialog = document.querySelector('[role="dialog"][aria-label="Search"]');
    return at !== null && at !== document.body && dialog?.contains(at) === true;
  });
}

export function planReviews(page: Page): string[] {
  const sent: string[] = [];
  page.on("request", (request) => {
    if (request.method() === "PUT" && /\/plan-review$/u.test(new URL(request.url()).pathname)) {
      sent.push(new URL(request.url()).pathname);
    }
  });
  return sent;
}

export function storedRun(
  shape: Partial<GoingRunWithPlan> & Pick<GoingRunWithPlan, "id">
): GoingRunWithPlan {
  return {
    continues: null,
    conversation: "conversation-1",
    created_at: new Date().toISOString(),
    finished_at: null,
    first_step_at: null,
    first_text_at: null,
    issues: [],
    level: "standard",
    line: "ask",
    mode: "ask",
    state: "working",
    stop_reason: null,
    undoable: false,
    used: { calls: 0, tokens: 0, working_ms: 0 },
    words: "",
    ...shape,
  };
}

export async function shots(page: Page, info: TestInfo, name: string): Promise<void> {
  for (const colorScheme of ["light", "dark"] as const) {
    await page.emulateMedia({ colorScheme });
    const path = info.outputPath(`${name}-${info.project.name}-${colorScheme}.png`);
    await page.screenshot({ fullPage: true, path });
    await info.attach(`${name} (${info.project.name}, ${colorScheme})`, {
      contentType: "image/png",
      path,
    });
  }
  await page.emulateMedia({ colorScheme: "light" });
}
