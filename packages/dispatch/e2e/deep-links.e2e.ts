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
import { type HeldReads, holdReads } from "./single-reads";
import { serveWithoutDisplayTrees } from "./strip-trees";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

declare global {
  interface Window {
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

async function leaveThreadOverlay(page: Page, project: string): Promise<void> {
  if (project !== "iphone") {
    return;
  }
  const thread = page.getByRole("dialog", { name: "Thread" });
  await thread.getByRole("button", { name: "Back" }).click();
  await expect(thread).toHaveCount(0);
}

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
  await searchable("must show its quote", "comment", comment.id);
  return { comment, issue, markId: comment.anchor.mark_id };
}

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

const STILL_FRAMES = 10;

const LANDED_WITHIN_PX = 2;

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

async function markLanded(page: Page, markId: string): Promise<void> {
  await expect
    .poll(async () =>
      markSpan(page, markId)
        .first()
        .evaluate((element) => {
          const toGo = (scroll: number, limit: number, offset: number) =>
            Math.abs(Math.min(Math.max(scroll + offset, 0), Math.max(limit, 0)) - scroll);
          const mark = element.getBoundingClientRect();
          const middle = mark.top + mark.height / 2;
          let offBy = toGo(
            window.scrollY,
            document.documentElement.scrollHeight - window.innerHeight,
            middle - window.innerHeight / 2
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
                middle - (box.top + node.clientHeight / 2)
              )
            );
          }
          return offBy;
        })
    )
    .toBeLessThanOrEqual(LANDED_WITHIN_PX);
}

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
test("emitted document item hrefs select and scroll their anchored thread", async ({ browser }) => {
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
  await seedAsks(issue.key, 3);
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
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
    await expect(card).toBeInViewport();
    await expect(markSpan(page, markId)).toBeInViewport();
    await expectSettledInside(card, sheet);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a long seeded document, the landing scroll settled over it in WebKit and on a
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
    await expect(card).toBeInViewport();
    await expect(markSpan(page, markId)).toBeInViewport();
    await markLanded(page, markId);
    await landingSettled(sheet);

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
test("a press in the document while a comment link is still landing does not end the hold @webkit @firefox", async ({
  browser,
}) => {
  const { comment, issue, markId } = await seedLongDocument();
  await seedAsks(issue.key, 3);
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    const transport = await documentTransport(page, { holding: true });
    const asksHeld = Promise.withResolvers<void>();
    await page.route(/\/api\/v1\/(inbox|issues\/[^/]+\/asks)/, async (route) => {
      await asksHeld.promise;
      await route.continue();
    });
    await page.addInitScript(() => {
      const native = Element.prototype.scrollIntoView;
      const landing = { asked: false, landed: false };
      (window as unknown as { landing: typeof landing }).landing = landing;
      Element.prototype.scrollIntoView = function (this: Element, options?: boolean | ScrollIntoViewOptions) {
        const id = this.getAttribute("data-id");
        if (landing.landed || id === null) {
          native.call(this, options);
          return;
        }
        if (landing.asked) return;
        landing.asked = true;
        const land = () => {
          if (landing.landed) return;
          landing.landed = true;
          const mark = document.querySelector(`[data-id="${CSS.escape(id)}"]`);
          if (mark !== null) native.call(mark, options);
        };
        window.addEventListener("wheel", () => requestAnimationFrame(() => requestAnimationFrame(land)), {
          capture: true,
          once: true,
          passive: true,
        });
        window.setTimeout(land, 3_000);
      };
    });
    await page.goto(`/issues/${issue.key}/spec?comment=${comment.id}`);

    const sheet = page.getByTestId("margin-sheet");
    const card = sheet.locator(`[data-margin-item="${comment.id}"]`);
    const placement = card.locator("xpath=..");
    await card.waitFor();
    expect(await placement.evaluate((element) => (element as HTMLElement).style.top)).toBe("0px");
    await page.mouse.click(400, 400);

    await transport.release();
    await expect(markSpan(page, markId)).toBeInViewport();
    await markLanded(page, markId);
    await landingSettled(sheet);
    await expect(card).toBeInViewport();

    await page.waitForFunction(() => (window as unknown as { landing: { asked: boolean } }).landing.asked);
    await page.mouse.move(400, 400);
    await page.mouse.wheel(0, -2000);
    await page.waitForFunction(() => (window as unknown as { landing: { landed: boolean } }).landing.landed);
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
  test(`a press while a comment link reached from another document is landing and ${state.name} does not end the hold`, async ({
    browser,
  }) => {
    const { comment, issue, markId } = await seedLongDocument();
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

const hiddenEditorJourneys = [
  {
    name: "a hidden spec editor withdraws its report before Open in document returns to it",
    namedVersion: false,
    async hide(page: Page): Promise<() => Promise<void>> {
      await page.getByRole("tab", { name: "Conversation" }).click();
      const conversation = page.getByRole("tabpanel", { name: "Conversation" });
      await expect(conversation).toBeVisible();
      return async () => {
        await conversation.getByRole("link", { name: "Open in document" }).click();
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
  test(`${journey.name} @webkit @firefox`, async ({ browser }) => {
    const { comment, issue, markId } = await seedLongDocument();
    if (journey.namedVersion) {
      await createNamedVersion(issue.primary_artifact_id, "Initial long document");
    }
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

const MAX_SCROLL_FALL_PX = 64;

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
    await landingSettled(versionView);
    const offsets = (await page.evaluate(() => window.__scrollEachFrame)) ?? [];
    const started = offsets.findIndex((offset) => offset > 0);
    expect(started).toBeGreaterThanOrEqual(0);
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
test("a resolving reference above a linked card does not end the hold", async ({ browser }) => {
  const { comment, issue } = await seedLongDocument();
  const target = await createIssue({ project: "CORE", title: "Calibrate the astrolabe" });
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
  let reference: HeldReads | undefined;

  try {
    const page = await context.newPage();
    reference = await holdReads(
      page,
      (read) => read.pathname === `/api/v1/issues/${target.key}/summary`
    );
    await page.goto(`/issues/${issue.key}/spec?comment=${comment.id}`);

    const sheet = page.getByTestId("margin-sheet");
    const card = sheet.locator(`[data-margin-item="${comment.id}"]`);
    await expect(card).toBeInViewport();
    const resolved = sheet.getByRole("link", { exact: true, name: issueReferenceName(target) });
    await expect(sheet.getByRole("link", { exact: true, name: address }).first()).toBeVisible();
    await expect(resolved).toHaveCount(0);
    await reference.requested;
    await landingSettled(sheet);
    const firstAsk = sheet.locator(`[data-margin-item="${asks[0]}"]`);
    const heightOf = async () => (await firstAsk.boundingBox())?.height ?? 0;
    const written = await heightOf();
    expect(written).toBeGreaterThan(0);

    reference.release();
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
    reference?.release();
    await context.close();
  }
});

// SLOW(>=2s): the asks arrive one at a time through the API while the reader reads, and their
test("the margin stops holding a landed card once the reader works the document", async ({
  browser,
}) => {
  const { comment, issue, markId } = await seedLongDocument("Paragraph 1: surrounding context");
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await page.setViewportSize({ height: 800, width: 1280 });
    await page.goto(`/issues/${issue.key}/spec?comment=${comment.id}`);

    const sheet = page.getByTestId("margin-sheet");
    const card = sheet.locator(`[data-margin-item="${comment.id}"]`);
    await expect(card).toBeInViewport();
    await expect(markSpan(page, markId)).toBeInViewport();
    const landed = await landingSettled(sheet);
    expect(landed.scrollTop).toBe(0);

    for (const offset of [0, 40, 80]) {
      await page.mouse.click(400, 300 + offset);
    }
    await selectEditorText(page, "Paragraph 4: surrounding context");

    await seedAsks(issue.key, 3, async (askId) => {
      await expect(sheet.locator(`[data-margin-item="${askId}"]`)).toBeVisible();
    });

    const settled = await landingSettled(sheet);
    expect(settled.scrollTop).toBe(0);
    const [cardBounds, sheetBounds] = await Promise.all([
      card.evaluate((element) => element.getBoundingClientRect().toJSON()),
      sheet.evaluate((element) => element.getBoundingClientRect().toJSON()),
    ]);
    expect(cardBounds.top).toBeGreaterThan(sheetBounds.bottom);
  } finally {
    await context.close();
  }
});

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
test("a linked card's placement ignores the margin's own scroll @webkit @firefox", async ({
  browser,
}) => {
  const { comment, issue, markId } = await seedLongDocument();
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await page.goto(`/issues/${issue.key}/spec?comment=${comment.id}`);

    const sheet = page.getByTestId("margin-sheet");
    const card = sheet.locator(`[data-margin-item="${comment.id}"]`);

    await expect(card).toBeInViewport();
    await expect(markSpan(page, markId)).toBeInViewport();
    await landingSettled(sheet);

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

const ITEM_RETRY_WAITS_MS = 1_200;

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
    await page.clock.install();
    let cold = true;
    for (const id of ["00000000-0000-4000-8000-000000000000", "not-a-uuid"]) {
      for (const [segment, heading] of [
        ["comments", "Comment not found"],
        ["asks", "Ask not found"],
        ["messages", "Message not found"],
      ] as const) {
        const path = `/issues/${issue.key}/${segment}/${id}`;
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
  await searchable("quadrant", "comment", found.id);

  const marked = (page: Page) =>
    page
      .getByRole("list", { name: "Conversation turns" })
      .locator('li[data-turn][aria-current="true"]');

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.clock.install();

    await page.goto(`/issues/${issue.key}/comments/${askReply.id}`);
    await expect(marked(page)).toHaveCount(1);
    await expect(marked(page)).toHaveAttribute("data-turn", `ask:${ask.id}`);
    await expect(marked(page).locator('[data-reply][aria-current="true"]')).toHaveCount(1);

    await navigateInApp(page, `/issues/${issue.key}/asks/${retracted.id}`);
    await expect(marked(page)).toHaveCount(1);
    await expect(marked(page)).toHaveAttribute("data-turn", `ask:${retracted.id}`);

    await navigateInApp(page, `/issues/${issue.key}/comments/${resolvedReply.id}`);
    const resolvedThread = page.getByRole("dialog", { name: "Thread" });
    await expect(
      (isPhone ? resolvedThread : marked(page)).locator('[data-reply][aria-current="true"]')
    ).toHaveCount(1);
    await leaveThreadOverlay(page, testInfo.project.name);
    await expect(marked(page)).toHaveCount(1);
    await expect(marked(page)).toHaveAttribute("data-turn", `comment:${resolvedRoot.id}`);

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

    await navigateInApp(page, `/issues/${issue.key}/comments/${elsewhere.id}`);
    await expect(page).toHaveURL(`/issues/${otherIssue.key}/comments/${elsewhere.id}`);
    await navigateInApp(page, `/issues/${issue.key}/comments/00000000-0000-4000-8000-000000000000`);
    await untilNotFound(page, "Comment not found");
  } finally {
    await context.close();
  }
});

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
