/** @stack real the server refuses the close of an issue with an open part; the case holds the trial request that finds that out. */
import { createIssue, createProject } from "./api";
import { afterPress, holdRequests, pressHeld } from "./held-press";
import { withIssuePage } from "./issue-page-option";
import { expect, type Page, type Request, test } from "./test";

const trial = (request: Request) =>
  (request.postDataJSON() as { dry_run?: boolean } | null)?.dry_run === true;

const at = (page: Page) =>
  page.evaluate(() => {
    const own = document.activeElement as HTMLElement | null;
    if (own === null || own === document.body) return "BODY";
    return `${own.tagName} "${(own.getAttribute("aria-label") ?? own.textContent ?? "").trim().replace(/\s+/gu, " ").slice(0, 60)}"`;
  });

async function seedParent() {
  await createProject({ key: "CORE", name: "Core" }).catch(() => undefined);
  const parent = await createIssue({ project: "CORE", title: "Replace the relay" });
  const child = await createIssue({ parent: parent.key, project: "CORE", title: "Order the coil" });
  return { child: child.key, parent: parent.key };
}

const CLOSE = { new: '[data-issue-action="close"]', old: '[data-testid="issue-actions"] button[aria-label="Close issue"]' } as const;

for (const kind of ["new", "old"] as const) {
  for (const width of [1440, 390]) {
    const where = `own close trial on the ${kind} page at ${width} px`;
    const open = async (page: Page, parent: string) => {
      await page.setViewportSize({ height: width === 390 ? 844 : 900, width });
      if (kind === "new") await withIssuePage(page.context(), "alice");
      await page.goto(`/issues/${parent}`);
      const close = page.locator(CLOSE[kind]);
      await expect(close).toBeVisible();
      return close;
    };

    test(`${where}: Close issue of a parent keeps the focus and says Closing… while its trial request is out`, async ({ page }) => {
      const { child, parent } = await seedParent();
      const close = await open(page, parent);
      const held = await holdRequests(page, "POST", new RegExp(`/api/v1/issues/${parent}/status-change$`), trial);
      try {
        await pressHeld(page, close, held, { busy: /Closing/u, label: "Close issue" });
      } finally {
        await held.release();
      }
      const dialog = page.getByRole("dialog", { name: /^Move /u });
      await expect(dialog).toBeVisible();
      await expect(dialog).toContainText(child);
      console.log(`SAID ${kind} ${width} dialog: ${await at(page)}`);
      expect(await dialog.evaluate((own) => own.contains(document.activeElement))).toBe(true);
      await page.keyboard.press("Escape");
      await expect(dialog).toHaveCount(0);
      await expect.poll(() => at(page)).toMatch(/Clos/u);
      console.log(`SAID ${kind} ${width} after Escape: ${await at(page)}`);
    });

    test(`${where}: Closing… stays from the trial request to the answer of the close`, async ({ page }) => {
      const { parent } = await seedParent();
      const close = await open(page, parent);
      const words = () =>
        close.evaluate((own) => (own as HTMLElement).innerText.trim() || (own.getAttribute("aria-label") ?? ""));
      const first = Promise.withResolvers<void>();
      const second = Promise.withResolvers<void>();
      const sent: string[] = [];
      await page.route(new RegExp(`/api/v1/issues/${parent}/status-change$`), async (route) => {
        sent.push(trial(route.request()) ? "trial" : "change");
        await first.promise;
        await route.fulfill({ json: { changed: [] }, status: 200 });
      });
      await page.route(new RegExp(`/api/v1/issues/${parent}$`), async (route) => {
        if (route.request().method() !== "PATCH") return route.fallback();
        sent.push("close");
        await second.promise;
        await route.fulfill({ json: { code: "FORBIDDEN", message: "No." }, status: 403 });
      });
      await close.focus();
      await page.evaluate((selector) => {
        const seen: string[] = [];
        (window as never as { __words: string[] }).__words = seen;
        const look = () => {
          const own = document.querySelector<HTMLElement>(selector);
          const now = `${own?.innerText.trim() || own?.getAttribute("aria-label")} | ${own?.getAttribute("aria-disabled") ?? "free"} | ${document.activeElement === own ? "on it" : "off it"}`;
          if (seen.at(-1) !== now) seen.push(now);
          requestAnimationFrame(look);
        };
        look();
      }, CLOSE[kind]);
      await page.keyboard.press("Enter");
      await expect.poll(() => sent.length).toBe(1);
      await afterPress(page);
      const duringTrial = await words();
      first.resolve();
      await expect.poll(() => sent.length).toBe(2);
      await afterPress(page);
      const duringClose = await words();
      const seen = await page.evaluate(() => [...(window as never as { __words: string[] }).__words]);
      second.resolve();
      await expect.poll(words).toMatch(/^Close/u);
      const end = await at(page);
      console.log(`SAID ${kind} ${width} ${JSON.stringify({ duringClose, duringTrial, end, seen, sent })}`);
      expect(sent).toEqual(["trial", "close"]);
      expect([duringTrial, duringClose]).toEqual(["Closing…", "Closing…"]);
      expect(seen.filter((line) => line.endsWith("off it"))).toEqual([]);
      expect(seen.length, `the words changed back between the two requests: ${seen.join(" ; ")}`).toBe(2);
      expect(end).not.toBe("BODY");
    });
  }
}
