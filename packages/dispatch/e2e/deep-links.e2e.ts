/** @stack real document landings need the live room and server-settled anchored marks */
import {
  createArtifactComment,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createNamedVersion,
  createProject,
  createProjectDocument,
  dashboardOrigin,
  editArtifact,
  getIssue,
  putIssueState,
  resolveAsk,
  resolveComment,
  search,
} from "./api";
import {
  barAction,
  documentEditor,
  documentTransport,
  holdFirstRequest,
  markSpan,
  pickVersion,
  selectEditorText,
} from "./editor";
import { nextFrames, scrollOffsets, withAnimationFramesHeld } from "./frames";
import { issueReferenceName } from "./reference-surfaces";
import { searchable } from "./search";
import { navigateInApp } from "./sends";
import { serveWithoutDisplayTrees } from "./strip-trees";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

// What this file's init scripts keep on the page's window.
declare global {
  interface Window {
    /** The page's scroll offset at every frame since it loaded (`recordScrollEachFrame`). */
    __scrollEachFrame?: number[];
  }
}

const spec = "# Instruments\n\nThe astrolabe measures altitude.\n";
const agentSession = {
  actor: { kind: "session" as const, id: "e2e-deep-links" },
  as: "agent" as const,
};
const secondaryName = "expert-message-v4.md";
const secondarySlug = "expert-message-v4-md";
const secondaryBody = "Secondary document: please link the astrolabe handbook here.";
/** A document whose quotation is thousands of pixels below the fold on every viewport. */
const longDocument = [
  "# Long document",
  ...Array.from(
    { length: 35 },
    (_, index) => `Paragraph ${index}: surrounding context for a long document.`
  ),
  "Unique faraway quotation.",
].join("\n\n");

async function seedIssue() {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec, title: "Astrolabe calibration" });
  const secondary = await createIssueArtifact(issue.key, {
    content: secondaryBody,
    name: secondaryName,
  });
  return { issue, secondary };
}

/** Below the phone breakpoint a link to a comment opens its thread full-screen over the
 *  Conversation (`features/conversation/usePhoneThread.ts`), and the turns list behind it is
 *  inert while it shows. Back closes it and leaves the reader on the card the landing marked. */
async function leaveThreadOverlay(page: Page, project: string): Promise<void> {
  if (project !== "iphone") {
    return;
  }
  const thread = page.getByRole("dialog", { name: "Thread" });
  await thread.getByRole("button", { name: "Back" }).click();
  await expect(thread).toHaveCount(0);
}

/** The long-document fixture every landing test shares: the quotation is thousands of pixels
 *  below the fold, and the comment anchored to it is what the link names. */
async function seedLongDocument(quote = "Unique faraway quotation.") {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: longDocument,
    title: "Long document link",
  });
  const comment = await createComment(issue.key, {
    anchor: { artifact: "spec", quote },
    body: "This route must show its quote.",
  });
  if (comment.anchor === null) {
    throw new Error("Expected anchored comment");
  }
  // The rows that reach the comment through the search bar find it by these words, so it is
  // searchable before a row types them.
  await searchable("must show its quote", "comment", comment.id);
  return { comment, issue, markId: comment.anchor.mark_id };
}

/** Open asks the reader owns, seeded one at a time: each holds its transaction across the
 *  document work that stamps its mark, and concurrent ones exhaust a small runner's pool.
 *  `onCreated` runs between them, for a test whose subject is what each arrival does. */
async function seedAsks(
  issueKey: string,
  count: number,
  onCreated?: (id: string) => Promise<void>
): Promise<string[]> {
  const ids: string[] = [];
  for (let index = 0; index < count; index += 1) {
    const ask = await createAsk(issueKey, {
      options: [{ label: "Yes" }, { label: "No" }],
      question: `Decision ${index}: does the astrolabe reading need a second observer, a longer baseline, or both before the calibration is signed off?`,
    });
    ids.push(ask.id);
    await onCreated?.(ask.id);
  }
  return ids;
}

/**
 * How many frames without a scroll or a change of the margin's scroll height count as the
 * landing having stopped. A smooth scroll emits a scroll event every frame it runs, and the
 * margin's own corrections follow the render that moved its cards, so the thing being waited
 * for is measured in frames; a machine under load stretches them and stretches this with them,
 * which a wall-clock window cannot do. Ten covers the gap between the document reporting its
 * mark offsets and the margin re-placing the cards those offsets moved.
 */
const STILL_FRAMES = 10;

/** How many pixels of travel left still read as arrived: sub-pixel layout and a fractional
 *  scroll offset leave a landing a shade short of its mark. */
const LANDED_WITHIN_PX = 2;

/**
 * Waits until the landing has stopped moving and reports where it stopped. A link's scroll to
 * its quote is smooth, and the margin corrects its own scroll as it fills in, so the target is
 * in view well before either finishes; clicking something while the page is still travelling
 * never settles, and a scroll height read mid-flight is not the one the reader is left with.
 */
async function landingSettled(
  sheet: Locator
): Promise<{ scrollHeight: number; scrollTop: number; windowScrollY: number }> {
  return await sheet.evaluate(
    (element, stillFrames) =>
      new Promise<{ scrollHeight: number; scrollTop: number; windowScrollY: number }>((resolve) => {
        let still = 0;
        let height = element.scrollHeight;
        const moved = () => {
          still = 0;
        };
        element.addEventListener("scroll", moved, { passive: true });
        window.addEventListener("scroll", moved, { passive: true });
        const frame = () => {
          if (element.scrollHeight !== height) {
            height = element.scrollHeight;
            still = 0;
          }
          still += 1;
          if (still < stillFrames) {
            requestAnimationFrame(frame);
            return;
          }
          element.removeEventListener("scroll", moved);
          window.removeEventListener("scroll", moved);
          resolve({
            scrollHeight: element.scrollHeight,
            scrollTop: element.scrollTop,
            windowScrollY: window.scrollY,
          });
        };
        requestAnimationFrame(frame);
      }),
    STILL_FRAMES
  );
}

/**
 * Waits until the mark a link names has arrived where the document's scroll to it promises to
 * leave it: centred in every scrollport between it and the page, or at the end of a scroll that
 * cannot centre it. `focusMark` (`packages/proof-editor/src/lib.ts`) scrolls to the mark with
 * `scrollIntoView({ behavior: 'smooth', block: 'center' })`, and a smooth scroll the engine has
 * not begun yet emits no scroll event and moves nothing: stillness reads the same before the
 * landing starts and after it ends, and a mark already in the viewport reads the same mid-flight.
 * This is the reading that is true only once the landing has arrived, which is what a row that
 * acts on the document - a selection, a press on the action bar fixed beside it - needs before
 * it acts, since a scroll still to come carries both away.
 */
async function markLanded(page: Page, markId: string): Promise<void> {
  await expect
    .poll(async () =>
      markSpan(page, markId)
        .first()
        .evaluate((element) => {
          /** How far a scrollport still has to travel to put `offset` at its middle. */
          const toGo = (scroll: number, limit: number, offset: number) =>
            Math.abs(Math.min(Math.max(scroll + offset, 0), Math.max(limit, 0)) - scroll);
          /** How far down a port of `height` the place it centres on stands: the middle of its
           *  scroll-padding box, which is what `block: 'center'` centres in, and not the middle
           *  of the port. Today's page keeps 5rem of scroll padding at the foot below 1280 px,
           *  for the review sheet standing there, and the new issue page keeps the band its view
           *  row stays in at the top (`web/src/styles.css`), so a mark that has arrived stands
           *  40 px off the port's own middle and no scroll will move it back. A padding the
           *  engine leaves as a `max()` of lengths reads as the largest of them, which is what
           *  `max()` resolves to; one given in anything but pixels, `auto` among them, as none. */
          const centre = (height: number, style: CSSStyleDeclaration) => {
            const pixels = (value: string) =>
              Math.max(
                0,
                ...[...value.matchAll(/(-?[\d.]+)px/g)].map(([, found]) => Number(found))
              );
            const top = pixels(style.scrollPaddingTop);
            return top + (height - top - pixels(style.scrollPaddingBottom)) / 2;
          };
          const mark = element.getBoundingClientRect();
          const middle = mark.top + mark.height / 2;
          let offBy = toGo(
            window.scrollY,
            document.documentElement.scrollHeight - window.innerHeight,
            middle - centre(window.innerHeight, getComputedStyle(document.documentElement))
          );
          for (let node = element.parentElement; node !== null; node = node.parentElement) {
            const overflow = getComputedStyle(node).overflowY;
            if (overflow !== "auto" && overflow !== "scroll" && overflow !== "overlay") continue;
            const box = node.getBoundingClientRect();
            offBy = Math.max(
              offBy,
              toGo(
                node.scrollTop,
                node.scrollHeight - node.clientHeight,
                middle - (box.top + centre(node.clientHeight, getComputedStyle(node)))
              )
            );
          }
          return offBy;
        })
    )
    .toBeLessThanOrEqual(LANDED_WITHIN_PX);
}

/** Polls until `inner` has settled wholly inside `outer`'s box - the margin's own scrollport,
 *  which `toBeInViewport` cannot see: it measures the window. */
async function expectSettledInside(inner: Locator, outer: Locator): Promise<void> {
  await expect
    .poll(async () => {
      const [innerBounds, outerBounds] = await Promise.all([
        inner.evaluate((element) => element.getBoundingClientRect().toJSON()),
        outer.evaluate((element) => element.getBoundingClientRect().toJSON()),
      ]);
      return innerBounds.top >= outerBounds.top && innerBounds.bottom <= outerBounds.bottom;
    })
    .toBe(true);
}

/** Searches the issue tracker for `query` from the shell's search dialog and returns its one
 *  comment hit. */
async function searchHit(page: Page, query: string): Promise<Locator> {
  await page.getByRole("button", { name: /^search/i }).click();
  await page.getByRole("combobox", { name: "Search" }).fill(query);
  const hit = page.getByRole("dialog", { name: "Search" }).getByRole("option", {
    name: /^comment /,
  });
  await expect(hit).toHaveCount(1);
  return hit;
}

async function expectSelectedMarginItem(page: Page, id: string) {
  const item = page.getByTestId("margin-sheet").locator(`[data-margin-item="${id}"]`);
  await expect(item).toHaveAttribute("aria-current", "true");
  await expect(item).toBeInViewport();
}

// SLOW(>=2s): four anchored writes, each seeded on its own transaction, and the four links the
// row lands on in turn, in WebKit.
// @pr: The deep-link family's one row on the lane: an emitted document item href selects and scrolls its anchored thread.
test("emitted document item hrefs select and scroll their anchored thread @pr", async ({
  browser,
}) => {
  const { issue } = await seedIssue();
  // Anchored writes are seeded one at a time. Each holds its transaction across the document
  // work that stamps the mark, so concurrent ones queue on the server's connection pool
  // instead of overlapping (LEGION-215).
  const comments = [
    await createComment(issue.key, {
      anchor: { artifact: "spec", quote: "astrolabe" },
      body: "Comment on the spec.",
    }),
    await createComment(issue.key, {
      anchor: { artifact: secondarySlug, quote: "link" },
      body: "Comment on the secondary document.",
    }),
  ];
  const asks = [
    await createAsk(issue.key, {
      anchor: { artifact: "spec", quote: "astrolabe" },
      question: "Ask on the spec?",
    }),
    await createAsk(issue.key, {
      anchor: { artifact: secondarySlug, quote: "link" },
      question: "Ask on the secondary document?",
    }),
  ];
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    const targets = [
      { id: comments[0].id, path: `/issues/${issue.key}/spec?comment=${comments[0].id}` },
      {
        id: comments[1].id,
        path: `/issues/${issue.key}/artifacts/${secondarySlug}?comment=${comments[1].id}`,
      },
      { id: asks[0].id, path: `/issues/${issue.key}/spec?ask=${asks[0].id}` },
      {
        id: asks[1].id,
        path: `/issues/${issue.key}/artifacts/${secondarySlug}?ask=${asks[1].id}`,
      },
    ];
    for (const [index, target] of targets.entries()) {
      // Cold entry is proved once, by the first href; the rest are followed as a link in the
      // app follows one, which drives the same `parseIssuePath` and the same margin selection
      // without reloading the shell four times.
      if (index === 0) {
        await page.goto(target.path);
      } else {
        await navigateInApp(page, target.path);
      }
      await expectSelectedMarginItem(page, target.id);
    }
  } finally {
    await context.close();
  }
});

// @webkit @firefox: the engine's cancellation of a chunk the navigation away from it left
// downloading.
test("a document link followed while the page before it is still downloading its document opens the link @webkit @firefox", async ({
  browser,
}) => {
  const { issue } = await seedIssue();
  const comments = [
    await createComment(issue.key, {
      anchor: { artifact: "spec", quote: "astrolabe" },
      body: "Comment on the spec.",
    }),
    await createComment(issue.key, {
      anchor: { artifact: secondarySlug, quote: "link" },
      body: "Comment on the secondary document.",
    }),
  ];
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    // The first page's document transport is still downloading when the reader follows the next
    // link. WebKit and Firefox cancel that download as the navigation starts, and the page must
    // not answer the failed chunk by reloading itself over the navigation. The first page's
    // download stays held until the link is followed, and the next page downloads its own.
    const transportCode = await holdFirstRequest(page, /\/assets\/transport-[^/]+\.js$/u);
    await page.goto(`/issues/${issue.key}/spec?comment=${comments[0].id}`);
    const held = await transportCode.held;

    const link = `/issues/${issue.key}/artifacts/${secondarySlug}?comment=${comments[1].id}`;
    await page.goto(link);
    await expectSelectedMarginItem(page, comments[1].id);
    const opened = new URL(page.url());
    expect(`${opened.pathname}${opened.search}`).toBe(link);
    await held.abort().catch(() => undefined);
  } finally {
    await context.close();
  }
});

test("a linked card the margin's later cards push down is scrolled back into view", async ({
  browser,
}) => {
  const { issue } = await seedIssue();
  const comment = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "astrolabe" },
    body: "Comment on the spec.",
  });
  // Open asks the reader owns render in a "Needs you" group above the anchored comments, and
  // their cards are tall. The margin fills in over several renders, so on a slower machine they
  // arrive after the linked comment has already been scrolled to.
  await seedAsks(issue.key, 3);
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    // Hold the asks until the comment card has landed, then release them: this is the render
    // order CI produces, made deterministic.
    const asksHeld = Promise.withResolvers<void>();
    await page.route(/\/api\/v1\/(inbox|issues\/[^/]+\/asks)/, async (route) => {
      await asksHeld.promise;
      await route.continue();
    });
    await page.goto(`/issues/${issue.key}/spec?comment=${comment.id}`);
    await expectSelectedMarginItem(page, comment.id);

    const sheet = page.getByTestId("margin-sheet");
    const card = sheet.locator(`[data-margin-item="${comment.id}"]`);
    asksHeld.resolve();
    await expect(sheet.getByRole("heading", { name: "Needs you" })).toBeVisible();
    await expect(card).toBeInViewport();
    await expectSettledInside(card, sheet);
  } finally {
    await context.close();
  }
});

test("a desktop document item link shows its far-away card and its quote", async ({ browser }) => {
  const { comment, issue, markId } = await seedLongDocument();
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await page.goto(`/issues/${issue.key}/spec?comment=${comment.id}`);

    const sheet = page.getByTestId("margin-sheet");
    const card = sheet.locator(`[data-margin-item="${comment.id}"]`);
    await expect(card).toHaveAttribute("aria-current", "true");
    // The card's placement follows the document's mark offsets, which arrive after the card,
    // and the quote is thousands of pixels below the fold until the link scrolls to it.
    await expect(card).toBeInViewport();
    await expect(markSpan(page, markId)).toBeInViewport();
    await expectSettledInside(card, sheet);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a long seeded document, the landing scroll settled over it in WebKit and on a
// phone, and the editor selection that opens the margin's composer.
// @webkit @firefox: the landing scroll's own frame order, which is the engine's. Every one of
// this row's five measured CI failures was in Firefox, where the selection bar - fixed beside a
// selection the landing had carried off screen - stood above the viewport and no scroll could
// reach it. The tags are what keeps the row on those engines now that they select rows by tag
// rather than by file (`firefoxTagged`, `webkitTagged`, `e2e/playwright.config.ts`); without
// them it would run only where its defect was never seen.
test("a composer opened from the document is in the margin's view after a comment link @phone @webkit @firefox", async ({
  browser,
}, testInfo) => {
  const { comment, issue, markId } = await seedLongDocument();
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await page.goto(`/issues/${issue.key}/spec?comment=${comment.id}`);

    const sheet = page.getByTestId("margin-sheet");
    const card = sheet.locator(`[data-margin-item="${comment.id}"]`);
    if (testInfo.project.name === "iphone") {
      await sheet.getByRole("button", { name: "Open review panel" }).click();
      await expect(sheet).toHaveAttribute("data-expanded", "true");
    }
    // The margin lands held on the linked card, far down its own scroll, and the composer
    // renders at the top of that scroll: opening one from the document has to end the hold
    // and bring the form back. Both halves of the landing come first: the card, and the quote
    // the document scrolls to once the editor has projected its mark, which on a loaded machine
    // is later than the card. A selection made before that scroll is carried off screen by it,
    // and so is the fixed action bar placed beside the selection - and the quote is in the
    // viewport both while that scroll is still to come and once it has run, so the mark's
    // arrival at the place `block: 'center'` promises is what says the document is done moving.
    await expect(card).toBeInViewport();
    await expect(markSpan(page, markId)).toBeInViewport();
    await markLanded(page, markId);
    await landingSettled(sheet);

    // The landing leaves this paragraph 921 px above the viewport, and the action bar is
    // `position: fixed` beside the selection, so a selection made from there puts the bar above
    // the viewport too - where Playwright's "scroll into view" moves nothing, a fixed element
    // having nowhere to be scrolled from. What rescued it was never this row: it was
    // prosemirror-view scrolling to its own selection when `selectEditorText` focuses the
    // editor, measured here as a single `window.scrollBy(0, -1062)` from `scrollToSelection` on
    // the DOMObserver's flush, which happens to leave the document's first paragraphs on screen.
    // A reader drags over text they are looking at, so this row scrolls to the paragraph first
    // and the bar is beside something on screen however that focus scroll falls.
    const selected = "Paragraph 2: surrounding context";
    await documentEditor(page).getByText(selected).scrollIntoViewIfNeeded();
    await selectEditorText(page, selected);
    await barAction(page, "Comment");

    const composer = sheet.locator("[data-margin-composer]");
    await expect(composer).toBeVisible();
    await expect(composer).toBeInViewport();
    await expect
      .poll(async () => {
        const [composerBounds, sheetBounds] = await Promise.all([
          composer.evaluate((element) => element.getBoundingClientRect().toJSON()),
          sheet.evaluate((element) => element.getBoundingClientRect().toJSON()),
        ]);
        return composerBounds.top >= sheetBounds.top - 1 && composerBounds.top < sheetBounds.bottom;
      })
      .toBe(true);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the long document and three seeded asks are both halves of the hold this row
// proves - the transport held so the editor reports no layout, the asks held so their group
// relays the margin out after the press - and each half ends in a settle measured in the
// engine's own still frames, not in wall-clock time.
// @webkit @firefox: the margin hold's frame order, where the press races the landing's own
// frames.
test("a press in the document while a comment link is still landing does not end the hold @webkit @firefox", async ({
  browser,
}) => {
  const { comment, issue, markId } = await seedLongDocument();
  await seedAsks(issue.key, 3);
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    // Both halves of the landing are held, not raced. The document's transport keeps the editor
    // from syncing, so it reports no layout and the card stays unplaced; the asks keep the
    // "Needs you" group that relays out the margin until after the press.
    const transport = await documentTransport(page, { holding: true });
    const asksHeld = Promise.withResolvers<void>();
    await page.route(/\/api\/v1\/(inbox|issues\/[^/]+\/asks)/, async (route) => {
      await asksHeld.promise;
      await route.continue();
    });
    await page.goto(`/issues/${issue.key}/spec?comment=${comment.id}`);

    const sheet = page.getByTestId("margin-sheet");
    const card = sheet.locator(`[data-margin-item="${comment.id}"]`);
    const placement = card.locator("xpath=..");
    await card.waitFor();
    // Unplaced: the open document has reported no layout, so every anchored card is stacked at
    // the top of the margin and the hold has had nothing to correct. A press now is the reader
    // arriving, not leaving, and must leave the hold armed.
    expect(await placement.evaluate((element) => (element as HTMLElement).style.top)).toBe("0px");
    await page.mouse.click(400, 400);

    await transport.release();
    await landingSettled(sheet);
    await expect(card).toBeInViewport();

    // Reading on: a wheel over the document is not taking over, and it carries the quote below
    // the fold, so the cards the asks bring re-place this one far outside the margin. Only a
    // hold that survived the press puts it back.
    await page.mouse.move(400, 400);
    await page.mouse.wheel(0, -2000);
    await expect(markSpan(page, markId)).not.toBeInViewport();
    asksHeld.resolve();
    await expect(sheet.getByRole("heading", { name: "Needs you" })).toBeVisible();

    await expect(card).toBeInViewport();
    await expectSettledInside(card, sheet);
  } finally {
    await context.close();
  }
});

const crossDocumentLandingStates = [
  {
    holdIssuePageCode: false,
    name: "the issue page is shown with the document transport held",
  },
  { holdIssuePageCode: true, name: "the issue page code is held" },
] as const;

for (const state of crossDocumentLandingStates) {
  // SLOW(>=2s): two documents are loaded by design. The margin provider must already be mounted,
  // carrying another document's offsets, when the link lands - which is the stale report the
  // press must not be answered from - so neither load can go.
  test(`a press while a comment link reached from another document is landing and ${state.name} does not end the hold`, async ({
    browser,
  }) => {
    const { comment, issue, markId } = await seedLongDocument();
    // A document the reader is already on, whose own offsets the margin has. Following a link out
    // of it is a client-side navigation: the margin provider never unmounts, so offsets left
    // behind would tell the next landing it was already over.
    const handbook = await createProjectDocument("CORE", {
      content: "The handbook explains the calibration.",
      name: "handbook.md",
    });
    const context = await asUser(browser, "alice");
    const pageCodeHeld = Promise.withResolvers<void>();

    try {
      const page = await context.newPage();
      const transport = await documentTransport(page);
      await page.goto(`/projects/CORE/documents/${handbook.artifact.slug}`);
      await expect(
        page.getByRole("textbox", { name: "Document editor" }).getByText("The handbook explains")
      ).toBeVisible();
      await landingSettled(page.getByTestId("margin-sheet"));

      // The document transport stays held in both states, so the issue editor has not reported
      // layout. The loop pins whether its route has rendered yet, rather than racing the press
      // against the Suspense reveal.
      transport.hold();
      if (state.holdIssuePageCode) {
        await page.route(/\/assets\/IssuePage-[^/]+\.js$/, async (route) => {
          await pageCodeHeld.promise;
          await route.continue();
        });
      }
      await (await searchHit(page, "must show its quote")).click();
      await expect(page).toHaveURL(`/issues/${issue.key}/spec?comment=${comment.id}`);
      if (!state.holdIssuePageCode) {
        await expect(page.getByRole("tab", { name: "Spec" })).toHaveAttribute(
          "aria-selected",
          "true"
        );
      }

      const sheet = page.getByTestId("margin-sheet");
      const card = sheet.locator(`[data-margin-item="${comment.id}"]`);
      const placement = card.locator("xpath=..");
      await card.waitFor();
      expect(await placement.evaluate((element) => (element as HTMLElement).style.top)).toBe("0px");
      await page.mouse.click(400, 400);

      pageCodeHeld.resolve();
      await transport.release();
      // The document's half of the landing first: `landingSettled` reports stillness, and a
      // margin that has not started moving yet is still. Waiting for the released transport to
      // project the mark is waiting for the landing to have begun, not guessing that it has.
      await expect(markSpan(page, markId)).toBeInViewport();
      await landingSettled(sheet);
      await expect(card).toBeInViewport();
      await expectSettledInside(card, sheet);
    } finally {
      pageCodeHeld.resolve();
      await context.close();
    }
  });
}

/** Two views of the issue that keep the live editor mounted and registered but hidden. `hide` leaves
 *  the editor of the issue `issueKey` hidden, opened at `link`, and returns the way back to it. */
const hiddenEditorJourneys = [
  {
    name: "a hidden spec editor withdraws its report before View in document returns to it",
    namedVersion: false,
    async hide(page: Page): Promise<() => Promise<void>> {
      await page.getByRole("tab", { name: "Conversation" }).click();
      const conversation = page.getByRole("tabpanel", { name: "Conversation" });
      await expect(conversation).toBeVisible();
      return async () => {
        await conversation.getByRole("link", { name: "View in document" }).click();
        await expect(page.getByRole("tabpanel", { name: "Spec" })).toBeVisible();
      };
    },
  },
  {
    name: "a hidden live editor withdraws its report before returning from a historical version",
    namedVersion: true,
    async hide(page: Page, issueKey: string, link: string): Promise<() => Promise<void>> {
      await pickVersion(page, 1);
      await expect(page.getByTestId("version-view")).toBeVisible();
      await expect(page).toHaveURL(`/issues/${issueKey}/artifacts/spec?v=1`);
      const hit = await searchHit(page, "must show its quote");
      return async () => {
        await hit.click();
        await expect(page).toHaveURL(link);
      };
    },
  },
] as const;

for (const journey of hiddenEditorJourneys) {
  // SLOW(>=2s): the journey is the property. A long document's landing, a tab switch or a
  // version switch that hides the editor, and the return are each a real editor mount and a real
  // smooth-scroll landing; there is no step here that is not the thing being proved.
  // @webkit @firefox: the margin hold's frame order, read with the page's animation frames held.
  test(`${journey.name} @webkit @firefox`, async ({ browser }) => {
    const { comment, issue, markId } = await seedLongDocument();
    if (journey.namedVersion) {
      await createNamedVersion(issue.primary_artifact_id, "Initial long document");
    }
    // Alice has read the issue, so its Conversation shows no New mark and writes no read mark.
    // That write lands a second after the Conversation opens, and its answer drops the New mark
    // and moves the cards up: a press on View in document caught between its down and its up
    // releases off the link, and the click navigates nowhere.
    await putIssueState(issue.key, { last_read_seq: (await getIssue(issue.key)).last_seq });
    const context = await asUser(browser, "alice");

    try {
      const page = await context.newPage();
      const link = `/issues/${issue.key}/spec?comment=${comment.id}`;
      await page.goto(link);
      const sheet = page.getByTestId("margin-sheet");
      const card = sheet.locator(`[data-margin-item="${comment.id}"]`);
      const placement = card.locator("xpath=..");
      await expect(markSpan(page, markId)).toBeInViewport();
      await landingSettled(sheet);

      const returnToDocument = await journey.hide(page, issue.key, link);
      await expect
        .poll(() => placement.evaluate((element) => (element as HTMLElement).style.top))
        .toBe("0px");

      // The press lands before the shown editor reports its layout, which waits for a frame.
      await withAnimationFramesHeld(page, async () => {
        await returnToDocument();
        await expect(page.getByRole("article", { name: "Document" })).toBeVisible();
        await page.mouse.click(400, 400);
      });
      await expect(markSpan(page, markId)).toBeInViewport();
      await landingSettled(sheet);
      await expect(card).toBeInViewport();
      await expectSettledInside(card, sheet);
    } finally {
      await context.close();
    }
  });
}

/** Records the page's scroll offset (`window.__scrollEachFrame`) at every animation frame from
 *  the moment it loads, so a row can see a fall that no single read would. */
async function recordScrollEachFrame(page: Page): Promise<void> {
  await page.addInitScript(() => {
    const offsets: number[] = [];
    window.__scrollEachFrame = offsets;
    const sample = () => {
      offsets.push(Math.round(window.scrollY));
      requestAnimationFrame(sample);
    };
    requestAnimationFrame(sample);
  });
}

/** How far below the highest offset it has reached the page may fall while it lands on the
 *  quote. Measured at the head over 80 runs of the row below, 20 in each of chromium, iphone,
 *  webkit and firefox: the largest fall any of them showed is 0 px, because the landing scroll
 *  only goes down. The collapse this row guards against falls about 990 px on the same page
 *  (half the landing offset of 1980), so this bound is above every legitimate adjustment with
 *  room to spare and more than fifteen times below the fault. */
const MAX_SCROLL_FALL_PX = 64;

// The past version's first landing with no diagram at all, so nothing runs it again: when every
// render of the page rebuilt the version's editor, the last scroll could run before the last
// editor had laid out and leave the reader at the top of the page.
// @webkit @firefox: the margin hold's scroll order, read at every frame of the landing.
test("a past version's comment link lands on its quote in a document with no diagram @webkit @firefox", async ({
  browser,
}) => {
  const filler = Array.from({ length: 50 }, (_, index) => `Filler paragraph ${index + 1}.`);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: `Plain document:\n\n${filler.join("\n\n")}\n\nTarget paragraph holds the quoted words.\n`,
    title: "Highlighted mark in a plain document",
  });
  const comment = await createComment(
    issue.key,
    { anchor: { artifact: "spec", quote: "quoted words" }, body: "Read this." },
    agentSession
  );

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await recordScrollEachFrame(page);
    await page.goto(
      `/issues/${issue.key}/artifact/spec?v=1&comment=${encodeURIComponent(comment.id)}`
    );
    const versionView = page.getByRole("region", { name: "Document version 1" });
    const highlight = versionView.locator(`[data-id="${comment.id}"]`);
    await expect(highlight).toHaveText("quoted words");
    await expect(highlight).toBeInViewport();
    // A page that rebuilt the version's editor collapsed to the viewport's height between builds,
    // throwing the reader back after the scroll to the quote began. Stillness is how a jump that
    // does not come is shown: `landingSettled` returns after ten frames with no scroll and no
    // change of the version view's own scroll height - the very measurement a rebuild disturbs -
    // and a loaded machine stretches those frames, which a wall-clock window cannot do.
    await landingSettled(versionView);
    // The landing settled above, so the frames recorded up to here are every scroll it made.
    const offsets = (await page.evaluate(() => window.__scrollEachFrame)) ?? [];
    const started = offsets.findIndex((offset) => offset > 0);
    expect(started).toBeGreaterThanOrEqual(0);
    // The scroll to the quote only goes down, so the one fall a reader sees is the collapse: the
    // page rebuilt the version's editor and threw them back. A fall to the top is one of these,
    // and so is one to the middle of the page.
    let peak = 0;
    const falls: { from: number; to: number }[] = [];
    for (const offset of offsets) {
      if (peak - offset > MAX_SCROLL_FALL_PX) falls.push({ from: peak, to: offset });
      peak = Math.max(peak, offset);
    }
    expect(falls).toEqual([]);
    await expect(highlight).toBeInViewport();
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a long seeded document with two referencing asks, the reference read held through
// the landing, and thirty paragraphs inserted above the linked quote.
test("a resolving reference above a linked card does not end the hold", async ({ browser }) => {
  const { comment, issue } = await seedLongDocument();
  const target = await createIssue({ project: "CORE", title: "Calibrate the astrolabe" });
  // Each ask cites the target by its dashboard address three times: the address as written is
  // long, and the issue it resolves to is drawn as its status mark and its key alone, so the
  // resolution shortens each ask by lines.
  const address = `${dashboardOrigin}/issues/${target.key}`;
  const asks: string[] = [];
  for (const index of [1, 2]) {
    const ask = await createAsk(issue.key, {
      options: [{ label: "Yes" }, { label: "No" }],
      question: `Does ${address} need observer ${index} before this document can ship? ${address} and ${address} hold its readings.`,
    });
    asks.push(ask.id);
  }
  const context = await asUser(browser, "alice");
  const referenceHeld = Promise.withResolvers<void>();

  try {
    const page = await context.newPage();
    await page.route(new RegExp(`/api/v1/issues/${target.key}/summary$`), async (route) => {
      await referenceHeld.promise;
      await route.continue();
    });
    await page.goto(`/issues/${issue.key}/spec?comment=${comment.id}`);

    const sheet = page.getByTestId("margin-sheet");
    const card = sheet.locator(`[data-margin-item="${comment.id}"]`);
    await expect(card).toBeInViewport();
    // Each ask above the card cites the target issue. The summary read is held, so until it
    // lands the words the author wrote stand, and once it lands each reference draws the
    // issue's mark and its key, named by its key, its status's words and its title, which is
    // the change of height above the card this test is about.
    const resolved = sheet.getByRole("link", { exact: true, name: issueReferenceName(target) });
    await expect(sheet.getByRole("link", { exact: true, name: address }).first()).toBeVisible();
    await expect(resolved).toHaveCount(0);
    await landingSettled(sheet);
    const firstAsk = sheet.locator(`[data-margin-item="${asks[0]}"]`);
    const heightOf = async () => (await firstAsk.boundingBox())?.height ?? 0;
    const written = await heightOf();
    expect(written).toBeGreaterThan(0);

    referenceHeld.resolve();
    await expect(resolved).toHaveCount(6);
    await expect
      .poll(heightOf, { message: "the resolution moves the asks above the card" })
      .toBeLessThan(written);
    const before = "Paragraph 34: surrounding context for a long document.";
    const inserted = Array.from(
      { length: 30 },
      (_, index) => `Inserted paragraph ${index}: the linked quote moves farther down.`
    );
    await editArtifact(
      issue.primary_artifact_id,
      { ops: [{ after: before, markdown: inserted.join("\n\n"), op: "insert" }] },
      agentSession
    );
    await expect(page.getByRole("textbox", { name: "Document editor" })).toContainText(
      "Inserted paragraph 29"
    );
    await landingSettled(sheet);
    await expect(card).toBeInViewport();
    await expectSettledInside(card, sheet);
  } finally {
    referenceHeld.resolve();
    await context.close();
  }
});

// SLOW(>=2s): the asks arrive one at a time through the API while the reader reads, and their
// arrival is what pushes the card out. Seeding them concurrently exhausts the server's pool
// (LEGION-215, `seedAsks` above), so three sequential arrivals are the row's real time.
test("the margin stops holding a landed card once the reader works the document", async ({
  browser,
}) => {
  // Anchored near the top: the quote and its whole card are on screen from the first frame, so
  // the landing needs no correction at all. A hold that only lets go once it has corrected
  // something never lets go here, and the asks below drag the margin thousands of pixels while
  // the reader reads. The landed card holds its Reply box, and the row reads it at 800 px rather
  // than the default 720 px, so the whole margin is on screen and the landing corrects nothing: a
  // landing that corrected the margin would test a hold that did.
  const { comment, issue, markId } = await seedLongDocument("Paragraph 1: surrounding context");
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await page.setViewportSize({ height: 800, width: 1280 });
    await page.goto(`/issues/${issue.key}/spec?comment=${comment.id}`);

    const sheet = page.getByTestId("margin-sheet");
    const card = sheet.locator(`[data-margin-item="${comment.id}"]`);
    await expect(card).toBeInViewport();
    // The presses below must land in the document: its editor mounts, and the landing its mark
    // starts, only after the card, and a press before that works nothing.
    await expect(markSpan(page, markId)).toBeInViewport();
    const landed = await landingSettled(sheet);
    // Today's page draws the sidebar's groups over the cards in the margin's own scroll (the
    // design's 11.2), and the landing scrolls that room out of the way so the linked card
    // stands at its mark (`margin/useCardHold.ts`). Where the margin rests is therefore the
    // room over the cards, not 0: what this row holds is that the margin stays there once the
    // reader works the document, so it reads that resting scroll here and holds the later one
    // to it.
    const resting = landed.scrollTop;
    const [markTop, cardTop] = await Promise.all([
      markSpan(page, markId)
        .first()
        .evaluate((element) => element.getBoundingClientRect().top),
      card.evaluate((element) => element.getBoundingClientRect().top),
    ]);
    expect(Math.abs(cardTop - markTop), "the landed card does not stand at its mark").toBeLessThan(
      2
    );

    // The reader works the document: three presses and a selection, none of them in the margin.
    for (const offset of [0, 40, 80]) {
      await page.mouse.click(400, 300 + offset);
    }
    await selectEditorText(page, "Paragraph 4: surrounding context");

    await seedAsks(issue.key, 3, async (askId) => {
      await expect(sheet.locator(`[data-margin-item="${askId}"]`)).toBeVisible();
    });

    // Those asks push the card out of the margin's scrollport. The reader has taken over, so the
    // margin leaves its scroll exactly where they left it.
    const settled = await landingSettled(sheet);
    expect(settled.scrollTop).toBe(resting);
    const [cardBounds, sheetBounds] = await Promise.all([
      card.evaluate((element) => element.getBoundingClientRect().toJSON()),
      sheet.evaluate((element) => element.getBoundingClientRect().toJSON()),
    ]);
    expect(cardBounds.top).toBeGreaterThan(sheetBounds.bottom);
  } finally {
    await context.close();
  }
});

/** Lets another anchored comment arrive above the linked one - which re-measures the whole
 *  column - and reports where the linked card landed, with the document's own scroll so the
 *  caller can hold that constant: a card follows its mark when the document moves. */
async function placementAfterArrival(
  page: Page,
  sheet: Locator,
  card: Locator,
  issueKey: string,
  paragraph: number
): Promise<{ top: string; windowScrollY: number }> {
  const arrival = await createComment(issueKey, {
    anchor: {
      artifact: "spec",
      quote: `Paragraph ${paragraph}: surrounding context for a long document.`,
    },
    body: `Another anchored thread ${paragraph}.`,
  });
  await expect(sheet.locator(`[data-margin-item="${arrival.id}"]`)).toBeVisible();
  await landingSettled(sheet);
  return {
    top: await card.evaluate((element) => (element.parentElement as HTMLElement).style.top),
    windowScrollY: await page.evaluate(() => window.scrollY),
  };
}

// SLOW(>=2s): two real anchored arrivals, each re-measuring the whole margin column, are the two
// measurements the row compares; cutting one leaves nothing to compare.
// @webkit @firefox: the margin hold's scroll order, which the margin's own scroll must not move.
test("a linked card's placement ignores the margin's own scroll @webkit @firefox", async ({
  browser,
}) => {
  // Only the desktop margin places cards by mark, so this row is not tagged `@phone`.
  // The compact sheet stacks its cards from the top of its column rather than tracking marks -
  // measured here, the linked card sits at 102 px and an arrival above it moves it to 204 px,
  // the arriving card's own height - so a placement is not a mark's offset there and holding one
  // equal across arrivals is not the sheet's contract. The sheet's landing and hold are covered
  // by the phone tests above.
  const { comment, issue, markId } = await seedLongDocument();
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await page.goto(`/issues/${issue.key}/spec?comment=${comment.id}`);

    const sheet = page.getByTestId("margin-sheet");
    const card = sheet.locator(`[data-margin-item="${comment.id}"]`);

    // Both halves of the landing: the card in the margin and the quote on screen. The mark
    // renders once the editor has projected it, which on a loaded machine is later than the
    // card, and a measurement taken before that scroll is of a different document position.
    await expect(card).toBeInViewport();
    await expect(markSpan(page, markId)).toBeInViewport();
    await landingSettled(sheet);

    // Each arrival re-measures the column while the margin sits wherever the hold left it, and
    // the document stands still throughout - so the linked card's placement, its mark's offset
    // in the document's own layout, is the same measurement both times. Measured against the
    // margin's scrolled region instead it carries that scroll and moves with it: 5,566 px then
    // 5,358 px, for a mark 277 px down the column, each correction feeding the next placement.
    const first = await placementAfterArrival(page, sheet, card, issue.key, 7);
    const second = await placementAfterArrival(page, sheet, card, issue.key, 11);

    expect(second.windowScrollY).toBe(first.windowScrollY);
    expect(second.top).toBe(first.top);
  } finally {
    await context.close();
  }
});

test("an iPhone document item link brings its far-away mark above the closed review sheet @phone @phone-only", async ({
  browser,
}) => {
  const { comment, issue, markId } = await seedLongDocument();
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await page.goto(`/issues/${issue.key}/spec?comment=${comment.id}`);

    const sheet = page.getByTestId("margin-sheet");
    const mark = markSpan(page, markId);
    await expect(mark.locator(".dispatch-mark-active")).toHaveCount(1);
    await expect(mark).toBeInViewport();
    await expect(sheet).toHaveAttribute("data-expanded", "false");

    await expect
      .poll(async () => {
        const [markBottom, sheetTop] = await Promise.all([
          mark.evaluate((element) => element.getBoundingClientRect().bottom),
          sheet.evaluate((element) => element.getBoundingClientRect().top),
        ]);
        return markBottom <= sheetTop;
      })
      .toBe(true);
  } finally {
    await context.close();
  }
});

test("an iPhone secondary-document link scrolls its selected card after opening the review sheet @phone @phone-only", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "# Primary\n\nnavmatrix primary quote\n\n# primary-decision",
    title: "Secondary document link",
  });
  const secondary = await createIssueArtifact(issue.key, {
    content: "# Secondary\n\nnavmatrix secondary quote\n\n# secondary-decision",
    name: secondaryName,
  });
  const ask = { options: [{ label: "Yes" }], question: "navmatrix choose?" };
  await createAsk(issue.key, { ...ask, anchor: { artifact: "spec", quote: "primary quote" } });
  await createAsk(issue.key, {
    ...ask,
    anchor: { artifact: secondary.artifact.slug, quote: "secondary quote" },
  });
  await createAsk(issue.key, { ...ask, anchor: { artifact: "spec", quote: "primary quote" } });
  await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "primary quote" },
    body: "Primary comment.",
  });
  await createComment(issue.key, { body: "Unanchored comment." });
  const comment = await createComment(issue.key, {
    anchor: { artifact: secondary.artifact.slug, quote: "secondary quote" },
    body: "Secondary comment.",
  });
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await page.goto(
      `/issues/${issue.key}/artifacts/${secondary.artifact.slug}?comment=${comment.id}`
    );

    const sheet = page.getByTestId("margin-sheet");
    const card = sheet.locator(`[data-margin-item="${comment.id}"]`);
    await expect(card).toHaveAttribute("aria-current", "true");
    await expect(sheet).toHaveAttribute("data-expanded", "false");
    await sheet.getByRole("button", { name: "Open review panel" }).click();
    await expect(sheet).toHaveAttribute("data-expanded", "true");
    await expect(card).toBeInViewport();

    await expectSettledInside(card, sheet);
  } finally {
    await context.close();
  }
});

test("an unanchored project-document comment is selected in its only discussion surface", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const document = await createProjectDocument("CORE", {
    content: "The astrolabe handbook is a project document.",
    name: "handbook.md",
  });
  const comment = await createArtifactComment(document.artifact.id, {
    body: "Document-level note without a quote.",
  });
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await page.goto(`/projects/CORE/documents/${document.artifact.slug}?comment=${comment.id}`);
    await expect(page).toHaveURL(
      `/projects/CORE/documents/${document.artifact.slug}?comment=${comment.id}`
    );
    await expectSelectedMarginItem(page, comment.id);
    await expect(
      page.getByTestId("margin-sheet").locator(`[data-margin-item="${comment.id}"]`)
    ).toContainText("Document-level note without a quote.");
  } finally {
    await context.close();
  }
});

test("an unanchored comment deep link still focuses its Conversation turn", async ({ browser }) => {
  const { issue } = await seedIssue();
  const comment = await createComment(issue.key, { body: "No quote, just a note." });
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await page.goto(`/issues/${issue.key}/comments/${comment.id}`);
    await expect(page).toHaveURL(`/issues/${issue.key}/comments/${comment.id}`);
    const turn = page.locator(`li[data-turn="comment:${comment.id}"][aria-current="true"]`);
    await expect(turn).toContainText("No quote, just a note.");
    await expect(turn).toBeInViewport();
  } finally {
    await context.close();
  }
});

/** Two retry waits (`QUERY_RETRY_DELAY_MS`, `web/src/api/query-client.ts`) and the asks between
 *  them: what an item lookup that cannot resolve costs before the page names it missing. A 404
 *  and a 400 are both retryable (`isRetryableQueryError`, `web/src/api/client.ts`), so
 *  `useItemLanding` asks three times over. */
const ITEM_RETRY_WAITS_MS = 1_200;

/** Waits for the page to name `heading`, firing the page's own retry waits rather than outliving
 *  them: when the navigation returns the first ask has not failed yet, so the clock is driven
 *  again each time round until the heading the retries stand in front of is there. */
async function untilNotFound(page: Page, heading: string): Promise<void> {
  const title = page.getByRole("heading", { name: heading });
  await expect
    .poll(
      async () => {
        await page.clock.runFor(ITEM_RETRY_WAITS_MS);
        return await title.isVisible();
      },
      { intervals: [50, 50, 100, 200, 500] }
    )
    .toBe(true);
}

test("an item link the SPA cannot resolve names what is missing, inside the shell", async ({
  browser,
}) => {
  const { issue } = await seedIssue();
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    // Every link below is unresolvable, and an unresolvable lookup is retried twice before the
    // page may call it missing: those waits are page timers, so the page's clock fires them.
    await page.clock.install();
    let cold = true;
    // The id is the outer loop so that no two links in a row end on the same heading: a heading
    // left over from the link before would satisfy the assertion before the new one landed.
    for (const id of ["00000000-0000-4000-8000-000000000000", "not-a-uuid"]) {
      for (const [segment, heading] of [
        ["comments", "Comment not found"],
        ["asks", "Ask not found"],
        ["messages", "Message not found"],
      ] as const) {
        const path = `/issues/${issue.key}/${segment}/${id}`;
        // The first link is the cold entry the row is about - the server serves the shell for a
        // deep link it cannot resolve - and the rest are followed as a link in the app is, which
        // reaches the same `parseIssuePath` and the same `useItemLanding`.
        if (cold) {
          await page.goto(path);
          cold = false;
        } else {
          await navigateInApp(page, path);
        }
        await untilNotFound(page, heading);
        await expect(page.getByTestId("app-shell")).toBeVisible();
        await expect(page.getByRole("link", { exact: true, name: "Inbox" })).toBeVisible();
      }
    }
  } finally {
    await context.close();
  }
});

// A landing marks exactly one conversation card, whatever bucket that conversation is in, and
// where the link names a reply rather than the root it marks that reply's own row inside it.
test("every item link lands on exactly one marked card, and a reply link marks its row too @phone", async ({
  browser,
}, testInfo) => {
  const isPhone = testInfo.project.name === "iphone";
  const { issue } = await seedIssue();
  const otherIssue = await createIssue({ project: "CORE", title: "Another issue" });

  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }], question: "Which sextant?" },
    agentSession
  );
  const askReply = await createComment(
    issue.key,
    { ask_id: ask.id, body: "A reply under the ask." },
    agentSession
  );
  const retracted = await createAsk(issue.key, { question: "Withdrawn sextant?" }, agentSession);
  await resolveAsk(retracted.id, { kind: "retracted", reason: "Superseded." }, agentSession);
  const resolvedRoot = await createComment(issue.key, { body: "A resolved thread." }, agentSession);
  const resolvedReply = await createComment(
    issue.key,
    { body: "A reply in the resolved thread.", reply_to: resolvedRoot.id },
    agentSession
  );
  await resolveComment(resolvedRoot.id);
  const found = await createComment(issue.key, { body: "Search me: quadrant note." });
  const elsewhere = await createComment(otherIssue.key, { body: "Belongs to another issue." });
  // The search below finds the comment by its word, so it is searchable before then.
  await searchable("quadrant", "comment", found.id);

  const marked = (page: Page) =>
    page
      .getByRole("list", { name: "Conversation turns" })
      .locator('li[data-turn][aria-current="true"]');

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    // The last link below cannot resolve, and the page retries an unresolvable lookup twice
    // before it may say so; its clock fires those waits.
    await page.clock.install();

    // A reply written under an ask marks that ask's card and the reply's own row.
    await page.goto(`/issues/${issue.key}/comments/${askReply.id}`);
    await expect(marked(page)).toHaveCount(1);
    await expect(marked(page)).toHaveAttribute("data-turn", `ask:${ask.id}`);
    await expect(marked(page).locator('[data-reply][aria-current="true"]')).toHaveCount(1);

    // A retracted ask: Closed, and the landing resets the filter so the link never fails.
    // Every landing after the first is reached as a link in the app reaches it: the cold entry
    // is proved once above, and each of these drives the same router and the same landing.
    await navigateInApp(page, `/issues/${issue.key}/asks/${retracted.id}`);
    await expect(marked(page)).toHaveCount(1);
    await expect(marked(page)).toHaveAttribute("data-turn", `ask:${retracted.id}`);

    // A reply in a resolved comment thread marks the thread's card and that reply's row. Below
    // the phone breakpoint the link opens that thread full-screen over the Conversation
    // (`features/conversation/usePhoneThread.ts`), which inerts the turns list behind it: the
    // reply's row is marked in the thread the reader lands on, and the card behind it once
    // Back closes the thread.
    await navigateInApp(page, `/issues/${issue.key}/comments/${resolvedReply.id}`);
    const resolvedThread = page.getByRole("dialog", { name: "Thread" });
    await expect(
      (isPhone ? resolvedThread : marked(page)).locator('[data-reply][aria-current="true"]')
    ).toHaveCount(1);
    await leaveThreadOverlay(page, testInfo.project.name);
    await expect(marked(page)).toHaveCount(1);
    await expect(marked(page)).toHaveAttribute("data-turn", `comment:${resolvedRoot.id}`);

    // A search hit opens the very path the palette's row carries.
    const hits = await search("quadrant");
    const hit = (hits.results ?? []).find((result) => result.id === found.id);
    expect(hit?.href).toBe(`/issues/${issue.key}/comments/${found.id}`);
    await navigateInApp(page, hit?.href ?? "");
    if (isPhone) {
      await expect(page.getByRole("dialog", { name: "Thread" })).toContainText(
        "Search me: quadrant note."
      );
    }
    await leaveThreadOverlay(page, testInfo.project.name);
    await expect(marked(page)).toHaveCount(1);
    await expect(marked(page)).toHaveAttribute("data-turn", `comment:${found.id}`);

    // The negative controls: an item that lives on another issue still redirects to it, and an
    // id that names nothing still renders the missing page.
    await navigateInApp(page, `/issues/${issue.key}/comments/${elsewhere.id}`);
    await expect(page).toHaveURL(`/issues/${otherIssue.key}/comments/${elsewhere.id}`);
    await navigateInApp(page, `/issues/${issue.key}/comments/00000000-0000-4000-8000-000000000000`);
    await untilNotFound(page, "Comment not found");
  } finally {
    await context.close();
  }
});

// The same link from a server that answers no reading of the version's text, which is what a
// pod of the build before this one serves while a deploy rolls. The page parses the markdown
// and embeds the quote in its own reading of it, so the reader lands on the words the comment
// names rather than being told the range is gone - the message this row refuses by name.
// No `@pr` tag: the pull-request lane's real-stack budget is full, and of this round's two
// rows this is the one the lane answers least - its claim is also made by a unit row, which
// asserts the mark and the absence of the changed-text message, while the approval's marks have
// no unit row that draws them on a real server. It runs on the full lane at the merge queue.
test("a past version's comment link marks its quote where the answer carried no reading", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Plain document:\n\nTarget paragraph holds the quoted words.\n",
    title: "Highlighted mark with no reading",
  });
  const comment = await createComment(
    issue.key,
    { anchor: { artifact: "spec", quote: "quoted words" }, body: "Read this." },
    agentSession
  );

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await serveWithoutDisplayTrees(page);
    await page.goto(
      `/issues/${issue.key}/artifact/spec?v=1&comment=${encodeURIComponent(comment.id)}`
    );
    const versionView = page.getByRole("region", { name: "Document version 1" });
    await expect(versionView.locator(`[data-id="${comment.id}"]`)).toHaveText("quoted words");
    await expect(
      page.getByText("Text changed. The selected range no longer exists in this document.")
    ).toHaveCount(0);
    await expect(page.getByText("Could not load this document version.")).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

// @webkit: Exercises "Delayed margin disclosures" in README.md's Playwright configuration.
// Holds the document's comments through the reader's Close and Tab, then reads the sheet and
// focus; see the module doc of `components/focus-place.ts`.
// SLOW(>=2s): seeds a project document and comment, holds its read through a Close and Tab, then waits for the marked card.
test("a document item that reaches the phone's review sheet after the reader's first act leaves the sheet closed and preserves the focus @webkit", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const handbook = await createProjectDocument("CORE", {
    content: "The astrolabe handbook is a project document.",
    name: "handbook.md",
  });
  const comment = await createArtifactComment(handbook.artifact.id, {
    anchor: { artifact: handbook.artifact.slug, quote: "astrolabe handbook" },
    body: "A note on the handbook.",
  });
  const alice = await asUser(browser, "alice");
  const released = Promise.withResolvers<void>();
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 844, width: 390 });
    const commentsRead = `/api/v1/artifacts/${handbook.artifact.id}/comments`;
    let held = 0;
    await page.route(
      (url) => url.pathname === commentsRead,
      async (route) => {
        if (route.request().method() === "GET") {
          held += 1;
          await released.promise;
        }
        await route.continue();
      }
    );
    await page.goto(`/projects/CORE/documents/${handbook.artifact.slug}?comment=${comment.id}`);
    const sheet = page.getByTestId("margin-sheet");
    await expect(sheet).toHaveCount(1);
    await expect.poll(() => held, { message: "the comments read was not held" }).toBeGreaterThan(0);
    await expect(sheet).toHaveAttribute("data-expanded", "true");
    const card = sheet.locator(`[data-margin-item="${comment.id}"]`);
    await expect(card, "the marked card arrived while its read was held").toHaveCount(0);
    await sheet.getByRole("button", { name: /^Close review panel \(/ }).click();
    await expect(sheet).toHaveAttribute("data-expanded", "false");
    const skip = page.getByRole("link", { exact: true, name: "Skip to content" });
    await skip.focus();
    await expect(skip).toBeFocused();
    await page.keyboard.press("Tab");
    const placed = page.getByRole("link", { exact: true, name: "Dispatch" });
    await expect(placed, "Tab did not reach the rail's Dispatch link").toBeFocused();
    const offsets = await scrollOffsets(page);
    const before = await offsets();
    const answered = page.waitForResponse(
      (response) =>
        new URL(response.url()).pathname === commentsRead && response.request().method() === "GET"
    );
    released.resolve();
    const response = await answered;
    expect(response.ok(), `the comments read answered ${response.status()}`).toBe(true);
    await expect(card, "the address's card was not rendered").toHaveAttribute(
      "aria-current",
      "true"
    );
    await expect(sheet.locator('[aria-label="Margin review items"]')).not.toHaveAttribute(
      "aria-busy",
      "true"
    );
    await nextFrames(page);
    await expect(placed, "the late card took the reader's focus").toBeFocused();
    await expect(sheet, "the late card reopened the sheet").toHaveAttribute(
      "data-expanded",
      "false"
    );
    await nextFrames(page);
    await expect(placed, "the late card took the focus a frame later").toBeFocused();
    expect(await offsets(), "the late card scrolled the page").toEqual(before);
  } finally {
    released.resolve();
    await alice.close();
  }
});
