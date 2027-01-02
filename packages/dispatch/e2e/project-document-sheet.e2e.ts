/** @stack real a project document's live editor and asks the server keeps and answers, under the
 *  review sheet the compact layout draws */
import { createArtifactAsk, createProject, createProjectDocument } from "./api";
import {
  actionBar,
  composer,
  connectedDot,
  documentEditor,
  needsYouCards,
  selectEditorText,
} from "./editor";
import { everySelectionBarButton, phoneScreens } from "./phone-screens";
import { expect, type Locator, type Page, test } from "./test";
import { expectTintedShadow } from "./tinted-shadow";
import { asUser } from "./users";

const session = {
  actor: { kind: "session" as const, id: "e2e-project-document-sheet" },
  as: "agent" as const,
};
const firstLine = "The quick brown fox jumps over the lazy dog";
const initialMarkdown =
  `${firstLine}\n\n` +
  "| One | Two | Three | Four | Five | Six |\n" +
  "| --- | --- | --- | --- | --- | --- |\n" +
  "| 1 | 2 | 3 | 4 | 5 | 6 |";

async function seedDocument() {
  await createProject({ key: "CORE", name: "Core" });
  const { artifact } = await createProjectDocument("CORE", {
    content: initialMarkdown,
    name: "Sheet notes",
  });
  return artifact;
}

async function openDocument(page: Page, slug: string): Promise<Locator> {
  await page.goto(`/projects/CORE/documents/${slug}`);
  await expect(documentEditor(page)).toContainText(firstLine);
  await expect(connectedDot(page)).toHaveText("connected");
  return page.getByTestId("margin-sheet");
}

async function openReview(sheet: Locator): Promise<void> {
  await sheet.getByRole("button", { name: /^Open review panel/ }).click();
  await expect(sheet).toHaveAttribute("data-expanded", "true");
}

// SLOW(>=2s): a project document and two asks seeded, the document's live editor connected, and one ask answered through its card.
test("a project document's review panel toggle names its open asks and counts them as Review (N)", async ({
  browser,
}) => {
  const artifact = await seedDocument();
  const answered = await createArtifactAsk(
    artifact.id,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship the release?" },
    session
  );
  await createArtifactAsk(artifact.id, { question: "Who publishes the release?" }, session);
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1024 });
    const sheet = await openDocument(page, artifact.slug);
    const shut = sheet.getByRole("button", { name: "Open review panel (2 open asks)" });
    await expect(shut).toHaveText("Review (2)");
    await shut.click();
    await expect(sheet).toHaveAttribute("data-expanded", "true");
    await expect(
      sheet.getByRole("button", { name: "Close review panel (2 open asks)" })
    ).toHaveText("Review (2)");

    const card = needsYouCards(page).getByTestId(`ask-${answered.id}`);
    await card.getByRole("radio", { name: "Ship" }).check();
    await card.getByRole("button", { exact: true, name: "Answer" }).click();
    await expect(card).toHaveCount(0);
    await expect(sheet.getByRole("button", { name: "Close review panel (1 open ask)" })).toHaveText(
      "Review (1)"
    );
  } finally {
    await alice.close();
  }
});

type BarAndSheetEdges = { barBottom: number; sheetTop: number };

async function barAndSheetEdges(page: Page, sheet: Locator): Promise<BarAndSheetEdges> {
  const bar = await actionBar(page).boundingBox();
  const box = await sheet.boundingBox();
  if (bar === null || box === null) throw new Error("expected the bar and the sheet on screen");
  return { barBottom: bar.y + bar.height, sheetTop: box.y };
}

function growTheSheetAndReadTheEdges(sheet: Locator, height: number): Promise<BarAndSheetEdges> {
  return sheet.evaluate((element, grow) => {
    const { promise, reject, resolve } = Promise.withResolvers<BarAndSheetEdges>();
    const reading = new ResizeObserver(() => {
      reading.disconnect();
      const bar = document.querySelector(".dispatch-action-bar");
      if (bar === null || !bar.checkVisibility()) {
        reject(new Error("the selection bar is not on screen"));
        return;
      }
      resolve({
        barBottom: bar.getBoundingClientRect().bottom,
        sheetTop: element.getBoundingClientRect().top,
      });
    });
    reading.observe(element);
    const block = document.createElement("div");
    block.style.height = `${grow}px`;
    element.append(block);
    return promise;
  }, height);
}

// SLOW(>=2s): it seeds a project document, signs in, loads it at 390 px, opens the review panel, selects a word and grows the panel.
test("on a phone the selection bar stays above a project document's open review panel that grows @phone", async ({
  browser,
}) => {
  const artifact = await seedDocument();
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 844, width: 390 });
    const sheet = await openDocument(page, artifact.slug);
    await openReview(sheet);
    await selectEditorText(page, "brown", { behindDialog: true });
    await expect(actionBar(page)).toBeVisible();
    const before = await barAndSheetEdges(page, sheet);
    expect(before.barBottom).toBeLessThanOrEqual(before.sheetTop + 0.5);

    const after = await growTheSheetAndReadTheEdges(sheet, 240);
    expect(after.sheetTop).toBeLessThan(before.sheetTop - 100);
    expect(after.barBottom).toBeLessThanOrEqual(after.sheetTop + 0.5);
  } finally {
    await alice.close();
  }
});

function readTheBar(sheet: Locator) {
  return sheet.evaluate((element) => {
    const bar = document.querySelector(".dispatch-action-bar");
    if (bar === null) throw new Error("the page holds no selection bar");
    const over = bar.getBoundingClientRect();
    const names = (elements: Element[]) =>
      elements.map((each) => each.ariaLabel ?? each.firstChild?.textContent ?? "");
    const shown = (within: Element, selector: string) =>
      [...within.querySelectorAll(selector)].filter((each) => each.checkVisibility());
    const buttons = shown(bar, "button");
    const controls = shown(element, "a, button, input, textarea, [contenteditable], [tabindex]");
    return {
      buttons: names(buttons),
      coveredInThePanel: names(
        controls.filter((control) => {
          const box = control.getBoundingClientRect();
          return (
            box.top < over.bottom &&
            box.bottom > over.top &&
            box.left < over.right &&
            box.right > over.left
          );
        })
      ),
      outOfReach: names(
        buttons.filter((button) => {
          const { bottom, left, right, top } = button.getBoundingClientRect();
          const inside = top >= 0 && left >= 0 && right <= innerWidth && bottom <= innerHeight;
          const drawn = document.elementFromPoint((left + right) / 2, (top + bottom) / 2);
          return !inside || !button.contains(drawn);
        })
      ),
    };
  });
}

// SLOW(>=2s): it seeds a project document, signs in and reads the bar over a full panel on five screens.
test("on a phone a full review panel leaves every button of a project document's selection bar in the window, and the bar leaves every control of the panel free @phone @phone-only", async ({
  browser,
}) => {
  const artifact = await seedDocument();
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    const sheet = await openDocument(page, artifact.slug);
    await openReview(sheet);
    await selectEditorText(page, "brown", { behindDialog: true });
    await growTheSheetAndReadTheEdges(sheet, 1000);
    for (const screen of phoneScreens) {
      await page.setViewportSize(screen);
      await expect
        .poll(async () => ((await sheet.boundingBox())?.height ?? 0) / screen.height)
        .toBeCloseTo(0.85, 2);
      await expect
        .poll(() => readTheBar(sheet), { message: `${screen.width} x ${screen.height}` })
        .toEqual({ buttons: everySelectionBarButton, coveredInThePanel: [], outOfReach: [] });
    }
    for (const small of [true, false]) {
      await sheet.evaluate((element, hidden) => {
        element.lastElementChild?.toggleAttribute("hidden", hidden);
      }, small);
      await expect
        .poll(async () => ((await sheet.boundingBox())?.height ?? 0) < 500, {
          message: `the panel is ${small ? "small" : "full again"}`,
        })
        .toBe(small);
      await expect
        .poll(() => readTheBar(sheet), { message: `over the ${small ? "small" : "full"} panel` })
        .toEqual({ buttons: everySelectionBarButton, coveredInThePanel: [], outOfReach: [] });
    }
    await actionBar(page)
      .getByRole("button", { exact: true, includeHidden: true, name: "Comment" })
      .tap();
    await expect(composer(page)).toBeInViewport();

    await page.setViewportSize({ height: 568, width: 320 });
    await selectEditorText(page, "lazy", { behindDialog: true });
    await expect.poll(() => readTheBar(sheet)).toMatchObject({ outOfReach: [] });
    await sheet
      .getByRole("button", { name: /Close review panel/ })
      .tap({ position: { x: 130, y: 2 } });
    await expect(sheet).toHaveAttribute("data-expanded", "false");
  } finally {
    await alice.close();
  }
});

test("a project document's open review sheet at 390 px casts the sheet's tinted shadow @firefox", async ({
  browser,
}) => {
  const artifact = await seedDocument();
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 844, width: 390 });
    const sheet = await openDocument(page, artifact.slug);
    await openReview(sheet);
    await expectTintedShadow(sheet, "--color-sheet-shadow");
  } finally {
    await alice.close();
  }
});
