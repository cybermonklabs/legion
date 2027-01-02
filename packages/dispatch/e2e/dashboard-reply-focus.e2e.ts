/** @stack real a drawing of four chips, never committed */
import { mkdirSync, writeFileSync } from "node:fs";
import { plannerMention, plannerSession, setLiveSessions } from "./agents";
import { createIssueArtifact } from "./api";
import { DASHBOARD_PROJECT, seedPhaseIssue, SEEDED_LEGION, writeRounds } from "./dashboard-seed";
import { commentField } from "./ref-picker";
import { type Locator, type Page, test } from "./test";
import { asUser } from "./users";

let OUT = "";

async function facts(locator: Locator) {
  return await locator.evaluateAll((all) =>
    all.slice(0, 9).map((one) => {
      const face = one.querySelector<HTMLElement>('span[class*="rounded-xl"]') ?? (one as HTMLElement);
      const style = getComputedStyle(face);
      const { height, width } = face.getBoundingClientRect();
      return {
        words: face.textContent?.trim(),
        size: `${Math.round(width)}x${Math.round(height)}`,
        edge: `${style.borderTopWidth} ${style.borderTopStyle} ${style.borderTopColor}`,
        ground: style.backgroundColor,
        ink: style.color,
        type: `${style.fontSize}/${style.lineHeight} ${style.fontWeight}`,
      };
    })
  );
}

test("draw four chips", async ({ browser }) => {
  test.setTimeout(900_000);
  OUT = test.info().outputPath("four");
  mkdirSync(OUT, { recursive: true });
  await setLiveSessions([plannerSession]);
  const key = await seedPhaseIssue(SEEDED_LEGION);
  await writeRounds(key);
  await createIssueArtifact(key, { content: "How it is built.\n", name: "design.md" });
  const all: Record<string, unknown> = {};
  const alice = await asUser(browser, "alice");
  const page: Page = await alice.newPage();
  for (const colorScheme of ["light", "dark"] as const) {
    for (const width of [1440, 390]) {
      await page.emulateMedia({ colorScheme });
      await page.setViewportSize({ height: 900, width });
      const shoot = async (name: string, part: Locator, chips: Locator, link?: Locator) => {
        const id = `${name}-${width}-${colorScheme}`;
        await part.first().waitFor({ timeout: 20_000 }).catch(() => console.log(`UNKNOWN: no ${id}`));
        await page.waitForTimeout(600);
        if ((await part.count()) === 0) {
          await page.screenshot({ path: `${OUT}/missing-${id}.png` });
          return;
        }
        await part.first().scrollIntoViewIfNeeded();
        all[id] = await facts(chips);
        await part.first().screenshot({ path: `${OUT}/${id}.png` });
        if (link !== undefined && (await link.count()) > 0) {
          await link.first().hover();
          await page.waitForTimeout(200);
          await part.first().screenshot({ path: `${OUT}/${id}-hover.png` });
          await page.mouse.move(0, 0);
          await link.first().focus();
          await page.keyboard.press("Shift+Tab");
          await page.keyboard.press("Tab");
          await page.waitForTimeout(200);
          await part.first().screenshot({ path: `${OUT}/${id}-focus.png` });
        }
        writeFileSync(`${OUT}/facts.json`, JSON.stringify(all, null, 1));
      };
      await page.goto(`/issues/${key}/dashboard?issue_page=new`);
      const steps = page.locator("ol:has(> li[data-track-step])");
      await shoot("track", steps, steps.locator("> li"), steps.locator("a"));
      await page.goto(`/projects/${DASHBOARD_PROJECT}/documents`);
      const row = page.locator(`li:has(a[href="/issues/${key}"])`);
      await shoot("document", row, row.locator(`a[href="/issues/${key}"]`), row.locator(`a[href="/issues/${key}"]`));
      for (const query of ["", "?issue_page=new"]) {
        await page.goto(`/issues/${key}/conversation${query}`);
        const field = commentField(page);
        await field.waitFor({ timeout: 20_000 }).catch(() => undefined);
        if ((await field.count()) === 0) {
          console.log(`UNKNOWN: no comment box at ${width} px ${query}`);
          continue;
        }
        await field.fill(`${plannerMention} see dispatch://${key} and dispatch://${key}/design first.`);
        const name = query === "" ? "app" : "page";
        const references = page.getByRole("region", { name: "References" });
        await shoot(`references-${name}`, references, references.locator("a"), references.locator("a"));
        const targets = page.getByRole("list", { name: "Mention targets" });
        await shoot(`targets-${name}`, targets, targets.locator("> li"));
        await field.fill("");
      }
    }
  }
  await alice.close();
  throw new Error("drawn: red on purpose, so that the pictures are kept");
});
