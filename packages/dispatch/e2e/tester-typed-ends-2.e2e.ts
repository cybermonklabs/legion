/** @stack real A person types in a document that the server stores; the case refuses its reads for a while, and a live event starts the next one. */
import { createNamedVersion, createProject, createProjectDocument, getArtifactText } from "./api";
import { documentEditor, installEditorHandles, placeCaret } from "./editor";
import { afterPress } from "./held-press";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const TEXT = "# Notes\n\nFirst line.\n\nThe lanterns hang.\n";
const LINE = "This document takes no text now.";
const focusOf = (page: Page) =>
  page.evaluate(
    () =>
      `${document.activeElement?.tagName} ${document.activeElement?.getAttribute("aria-label") ?? document.activeElement?.textContent?.slice(0, 60)}`
  );
const inText = (page: Page) =>
  page.evaluate(
    () =>
      document.activeElement?.closest(".ProseMirror") !== null &&
      document.activeElement?.closest(".ProseMirror") !== undefined
  );
const lineOf = (page: Page) =>
  page.evaluate(() =>
    [...document.querySelectorAll<HTMLElement>("[data-held-keys]")]
      .filter((each) => each.checkVisibility())
      .map((each) => each.textContent ?? "")
  );

for (const end of ["by itself, with nothing pressed", "by itself, with one letter held"] as const) {
  // SLOW(>=2s): a document is typed in, and live events start the read that is refused and the one that is answered.
  test(`own typed then refused 2, the text comes back ${end}`, async ({ browser }) => {
    test.setTimeout(150_000);
    await createProject({ key: "CORE", name: "Core" });
    const doc = (await createProjectDocument("CORE", { content: TEXT, name: "runbook.md" }))
      .artifact;
    const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1280 } });
    try {
      const page: Page = await context.newPage();
      const state = { answered: 0, refused: 0, refuses: false };
      await page.route(
        ({ pathname }) =>
          pathname === `/api/v1/artifacts/${doc.id}` ||
          pathname === `/api/v1/projects/CORE/artifacts/${doc.slug}`,
        (route) => {
          if (route.request().method() !== "GET") return route.fallback();
          if (!state.refuses) {
            state.answered += 1;
            return route.fallback();
          }
          state.refused += 1;
          return route.fulfill({
            json: { code: "FORBIDDEN", error: "not your project" },
            status: 403,
          });
        }
      );
      await installEditorHandles(page);
      await page.goto(`/projects/CORE/documents/${doc.slug}`);
      await expect(documentEditor(page)).toContainText("The lanterns hang.");
      await placeCaret(page, "after", "The lan");
      await page.keyboard.type("XY");
      const stored = async () => (await getArtifactText(doc.id)).markdown;
      await expect.poll(stored).toContain("The lanXYterns hang.");
      state.refuses = true;
      await createNamedVersion(doc.id, "Second");
      await expect
        .poll(() => state.refused, { message: "STEP the read is refused", timeout: 20_000 })
        .toBeGreaterThanOrEqual(1);
      await expect(documentEditor(page), "STEP the text has left the page").toHaveCount(0);
      await expect(
        page.getByRole("alert").filter({ visible: true }).first(),
        "STEP the error is told"
      ).toBeVisible();
      await expect(
        page.getByRole("button", { exact: true, name: "Retry" }).filter({ visible: true }),
        "a refusal draws no Retry"
      ).toHaveCount(0);
      await afterPress(page);
      if (end === "by itself, with one letter held") {
        await page.keyboard.press("q");
        await afterPress(page);
        expect(
          (await lineOf(page)).join(" "),
          "STEP the line says that the letter was held"
        ).toContain(LINE);
      }
      console.log(
        "REFUSED",
        state.refused,
        "FOCUS",
        await focusOf(page),
        "LINE",
        JSON.stringify(await lineOf(page))
      );
      state.refuses = false;
      const before = state.answered;
      await createNamedVersion(doc.id, "Third");
      await expect(
        documentEditor(page),
        "STEP the text comes back with what was typed"
      ).toContainText("The lanXYterns hang.", { timeout: 40_000 });
      expect(state.answered, "a read brought it back").toBeGreaterThan(before);
      await afterPress(page);
      await page.waitForTimeout(1500);
      const at = await focusOf(page);
      console.log(
        "FOCUS ONCE THE TEXT IS BACK",
        at,
        "IN THE TEXT",
        await inText(page),
        "LINE",
        JSON.stringify(await lineOf(page))
      );
      expect(await lineOf(page), "STEP the line about the keys is gone").toEqual([]);
      expect(at, "STEP the focus is not on the page's body").not.toMatch(/^BODY/u);
      expect(await inText(page), "STEP the cursor is back in the text").toBe(true);
      await page.keyboard.type("Z");
      await expect
        .poll(stored, { message: "STEP the next letter lands at the old place" })
        .toContain("The lanXYZterns hang.");
      expect(await stored(), "STEP the held letter is not in the text").not.toContain("q");
    } finally {
      await context.close();
    }
  });
}
