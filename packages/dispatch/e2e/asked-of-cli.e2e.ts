/** @stack real scratch: the title row of a project's documents, measured and drawn */
import { createAsk, createIssue, createProject } from "./api";
import { expect, test } from "./test";
import { asUser } from "./users";

const PROJECTS = [
  ["CORE", "Core"],
  ["HALF", "A project whose name fills half of its head"],
  ["LONG", "A project whose name is so long that it takes more than one line at most widths of a window"],
] as const;

test("the title row", async ({ browser }, info) => {
  test.setTimeout(280_000);
  for (const [key, name] of PROJECTS) {
    await createProject({ key, name });
    const waiting = await createIssue({ project: key, title: "Needs an answer" });
    await createAsk(waiting.key, { question: "Does this need review?" }, { actor: { id: "e2e-title-row", kind: "session" }, as: "agent" });
  }
  for (const hasTouch of [false, true]) {
    const context = await asUser(browser, "alice", { hasTouch, viewport: { height: 900, width: 1280 } });
    const page = await context.newPage();
    for (const [key] of PROJECTS) {
      await page.goto(`/projects/${key}/documents`);
      const create = page.getByRole("button", { exact: true, name: "New document" });
      await expect(create).toBeVisible();
      await expect(page.getByRole("link", { exact: true, name: "Blocked on you · 1" })).toBeVisible();
      for (const letters of [16, 32]) {
        await page.evaluate((px) => { document.documentElement.style.fontSize = `${px}px`; }, letters);
        for (const width of letters === 16 ? [1280, 1024, 900, 820, 768, 390, 320] : [820, 390, 280]) {
          await page.setViewportSize({ height: 900, width });
          await page.evaluate(() => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done))));
          const read = await page.evaluate(() => {
            const box = (element: Element | null | undefined) => {
              if (!element) return null;
              const { bottom, left, right, top } = element.getBoundingClientRect();
              return [left, top, right, bottom].map((n) => Math.round(n * 10) / 10);
            };
            const buttons = [...document.querySelectorAll("button")];
            const button = buttons.find((b) => b.textContent?.trim() === "New document");
            const pill = [...document.querySelectorAll("a")].find((a) => a.textContent?.includes("Blocked on you"));
            return {
              button: box(button), cut: button ? button.scrollWidth > button.clientWidth + 1 : null,
              h1: box(document.querySelector("h1")), page: [document.documentElement.scrollWidth, window.innerWidth],
              panel: box(document.querySelector('[role="tabpanel"]')), pill: box(pill), tabs: box(document.querySelector('[role="tablist"]')),
            };
          });
          const at = `${key}-${hasTouch ? "touch" : "mouse"}-${letters}-${width}`;
          console.log(`TITLEROW ${JSON.stringify({ at, ...read })}`);
          await page.screenshot({ clip: { height: Math.min(420, 900), width, x: 0, y: 0 }, path: info.outputPath(`${at}.png`) });
        }
      }
    }
    await context.close();
  }
  expect("kept").toBe("drawn");
});
