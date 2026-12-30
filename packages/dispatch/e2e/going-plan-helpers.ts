import { createIssue, getIssue } from "./api";
import { pressOnceTheShellListens } from "./keyboard";
import { modKey } from "./keyboard-palette";
import { expect, type Locator, type Page, test } from "./test";

export const TITLES_ASKED = 'Answer with JSON alone: {"issues"';

export function titlesReply(...titles: readonly string[]): string {
  return JSON.stringify({ issues: titles.map((title) => ({ title })) });
}

export function needsStandIns(): void {
  test.skip(
    process.env.DISPATCH_E2E_MODELS !== "fake",
    "the server makes changes only with a writing model: DISPATCH_E2E_MODELS=fake"
  );
}

export function bar(page: Page): Locator {
  return page.getByRole("dialog", { name: "Search" });
}

export function box(page: Page): Locator {
  return bar(page).getByRole("combobox");
}

export function planRow(plan: Locator, key: string): Locator {
  return plan.locator("[data-plan-row]").filter({ hasText: key });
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

export async function typeRequest(page: Page, words: string): Promise<void> {
  await box(page).fill(words);
  if ((await bar(page).getByRole("combobox", { exact: true, name: "Search" }).count()) > 0) {
    await expect(
      bar(page).locator('[id="search-option-do"]'),
      `the Do row that Enter takes for “${words}”`
    ).toHaveAttribute("aria-selected", "true");
  }
}

export async function ask(page: Page, words: string): Promise<string> {
  await typeRequest(page, words);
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

export function runStart(page: Page): Promise<string | undefined> {
  return page
    .waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        new URL(response.url()).pathname === "/api/v2/going-runs"
    )
    .then(async (response) => {
      const body: unknown = await response.json();
      return body !== null &&
        typeof body === "object" &&
        "id" in body &&
        typeof body.id === "string"
        ? body.id
        : undefined;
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
