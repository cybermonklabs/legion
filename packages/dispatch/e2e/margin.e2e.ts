/** @stack real two contexts, live document marks, suggestion accepts */
import { RECONNECT_SPREAD_MS } from "../web/src/api/live-socket";
import {
  acceptSuggestion,
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createProject,
  getArtifact,
  getArtifactText,
  getAsk,
  listComments,
} from "./api";
import {
  actionBar,
  barAction,
  connectedDot,
  conversationFilter,
  deleteEditorText,
  documentEditor,
  documentTransport,
  expectMark,
  marginCard,
  markSpan,
  needsYouCards,
  selectEditorText,
  setSheet,
} from "./editor";
import { nextFrames } from "./frames";
import { commentWithBody } from "./margin-helpers";
import { setCommentAuthorService } from "./seed";
import { navigateInApp } from "./sends";
import { holdReads, readAnswered } from "./single-reads";
import { type Browser, expect, type Locator, type Page, type TestInfo, test } from "./test";
import { pressFinger } from "./touch";
import { asUser } from "./users";

const session = {
  actor: { kind: "session" as const, id: "e2e-margin", origin: { tmux: "dispatch:1.4" } },
  as: "agent" as const,
};
const initialMarkdown = "The quick brown fox";

async function expandedConversationThread(page: Page, rootId: string): Promise<Locator> {
  const turn = page.locator(`[data-turn="comment:${rootId}"]`);
  await turn.getByRole("button", { name: "Expand thread" }).click();
  return turn;
}

test("the Spec margin reads its thread and replies without downloading unanchored comments", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: initialMarkdown,
    title: "Margin reads",
  });
  const root = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "brown" },
    body: "Visible margin thread",
  });
  await createComment(issue.key, { body: "Visible margin reply", reply_to: root.id });
  for (let index = 0; index < 12; index += 1) {
    await createComment(issue.key, {
      body: `Unanchored comment ${index}\n\n${"This comment belongs in Conversation. ".repeat(256)}`,
    });
  }

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const path = `/api/v1/issues/${issue.key}/comments`;
    const reads: URL[] = [];
    page.on("request", (request) => {
      const url = new URL(request.url());
      if (request.method() === "GET" && url.pathname === path) reads.push(url);
    });
    const [answer] = await Promise.all([
      page.waitForResponse(
        (response) =>
          response.request().method() === "GET" && new URL(response.url()).pathname === path
      ),
      page.goto(`/issues/${issue.key}/spec`),
    ]);
    expect(answer.ok()).toBe(true);
    const card = marginCard(page, root.id);
    await expect(card.getByText("Visible margin thread", { exact: true })).toBeVisible();
    await card.getByRole("button", { expanded: false }).click();
    await expect(card.getByText("Visible margin reply", { exact: true })).toBeVisible();
    const bytes = (await answer.body()).length;
    console.log(`Spec margin: ${reads.length} comment reads, ${bytes} decoded body bytes`);
    expect(reads.map((url) => url.searchParams.get("artifact"))).toEqual([
      issue.primary_artifact_id,
    ]);
    expect(bytes).toBeLessThan(50_000);
  } finally {
    await context.close();
  }
});

async function pressThroughMarkArrival(
  browser: Browser,
  testInfo: TestInfo,
  pointerType: "mouse" | "touch"
): Promise<void> {
  await createProject({ key: "CORE", name: "Core" });
  const quote = "The pressed comment belongs here.";
  const otherQuote = "The other comment belongs here.";
  const contextParagraphs = Array.from({ length: 8 }, (_, i) => `Context paragraph ${i + 1}.`);
  const issue = await createIssue({
    project: "CORE",
    spec: [...contextParagraphs, quote, otherQuote].join("\n\n"),
    title: "Late margin marks",
  });
  const root = await createComment(issue.key, {
    anchor: { artifact: "spec", quote },
    body: "Pressed margin comment",
  });
  const other = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: otherQuote },
    body: "Other margin comment",
  });
  const markId = root.anchor?.mark_id ?? "";
  expect(markId).not.toBe("");
  const context = await asUser(browser, "alice", { hasTouch: pointerType === "touch" });
  try {
    const page = await context.newPage();
    const transport = await documentTransport(page, { holding: true });
    await page.addInitScript((id) => {
      window.__dispatchPlacementReport = (report) => {
        if (report.marks.has(id)) document.documentElement.dataset.testReportedMark = id;
      };
    }, markId);
    const mark = markSpan(page, markId);
    const card = marginCard(page, root.id);
    const otherCard = marginCard(page, other.id);
    const toggle = card.getByRole("button", { expanded: false });
    const pageRoot = page.locator("html");
    await page.goto(`/issues/${issue.key}/spec`);
    await expect.poll(() => transport.clientFrames().length).toBeGreaterThan(0);
    await expect(otherCard).toHaveAttribute("aria-expanded", "false");
    await expect(mark).toHaveCount(0);
    await expect(pageRoot).not.toHaveAttribute("data-test-reported-mark", markId);
    const point = await marginPressPoint(toggle);
    let releasePress: () => Promise<void>;
    if (pointerType === "touch") {
      await toggle.evaluate((button) => {
        button.addEventListener(
          "pointerup",
          (event) => {
            if (
              event instanceof PointerEvent &&
              event.isTrusted &&
              event.isPrimary &&
              event.pointerType === "touch"
            ) {
              document.documentElement.dataset.testTouchReleased = "true";
            }
          },
          { once: true }
        );
      });
      const finger = await pressFinger(page, point);
      releasePress = () => finger.lift();
    } else {
      await page.mouse.move(point.x, point.y);
      await page.mouse.down();
      releasePress = () => page.mouse.up();
    }
    await expect(toggle).toHaveAttribute("data-test-press-type", pointerType);
    await expect(card).toHaveAttribute("aria-expanded", "false");
    expect(await transport.release()).toBeGreaterThan(0);
    await expect(pageRoot).toHaveAttribute("data-test-reported-mark", markId);
    await expect(mark).toBeVisible();
    await nextFrames(page);
    const markY = await mark.evaluate((element) => element.getBoundingClientRect().top);
    expect(markY - point.y).toBeGreaterThan(80);
    const atRelease = await card.evaluate(
      (element, { x, y }) => ({
        expanded: element.getAttribute("aria-expanded"),
        cardY: element.getBoundingClientRect().top,
        threadAtPointer:
          document
            .elementFromPoint(x, y)
            ?.closest("[data-margin-item]")
            ?.getAttribute("data-margin-item") ?? null,
      }),
      point
    );
    expect(atRelease.expanded).toBe("false");
    await releasePress();
    await testInfo.attach("margin pointer sequence", {
      body: JSON.stringify({ pressed: root.id, other: other.id, point, markY, atRelease }),
      contentType: "application/json",
    });
    if (pointerType === "touch") {
      expect(
        atRelease.threadAtPointer,
        "the pressed comment remains under the touch as its mark arrives"
      ).toBe(root.id);
      await expect(pageRoot).toHaveAttribute("data-test-touch-released", "true");
    }
    await expect(card, "the first release opens the pressed comment").toHaveAttribute(
      "aria-expanded",
      "true"
    );
    await expect(otherCard).toHaveAttribute("aria-expanded", "false");
    await expect
      .poll(async () => {
        const cardY = await card.evaluate((element) => element.getBoundingClientRect().top);
        const currentMarkY = await mark.evaluate((element) => element.getBoundingClientRect().top);
        return Math.abs(cardY - currentMarkY);
      })
      .toBeLessThan(8);
  } finally {
    await context.close();
  }
}

// SLOW(>=2s): signed-in page startup and a live document sync between pointer down and up.
test("a margin press opens its comment when marks arrive before release @webkit @firefox", async ({
  browser,
}, testInfo) => {
  await pressThroughMarkArrival(browser, testInfo, "mouse");
});

// SLOW(>=2s): signed-in page startup and a live document sync during a native touch.
test("a margin touch opens its comment when marks arrive before release", async ({
  browser,
}, testInfo) => {
  await pressThroughMarkArrival(browser, testInfo, "touch");
});

test("the keyboard opens an anchored margin comment while its mark is unavailable", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: initialMarkdown,
    title: "Missing mark",
  });
  const root = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "brown" },
    body: "Available before the document",
  });
  const markId = root.anchor?.mark_id ?? "";
  expect(markId).not.toBe("");
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const transport = await documentTransport(page, { holding: true });
    await page.goto(`/issues/${issue.key}/spec`);
    await expect.poll(() => transport.clientFrames().length).toBeGreaterThan(0);
    const card = marginCard(page, root.id);
    const mark = markSpan(page, markId);
    const toggle = card.getByRole("button", { expanded: false });
    await expect(toggle).toBeInViewport();
    await expect(mark).toHaveCount(0);
    await toggle.focus();
    await page.keyboard.press("Shift+Tab");
    await expect(toggle).not.toBeFocused();
    await page.keyboard.press("Tab");
    await expect(toggle).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(card).toHaveAttribute("aria-expanded", "true");
    await expect(mark).toHaveCount(0);
    expect(transport.serverFrames()).toHaveLength(0);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a signed-in page loads the document and positions the collapsed card.
test("an anchored margin comment aligns to its mark without a press", async ({ page }) => {
  await createProject({ key: "CORE", name: "Core" });
  const quote = "A comment goes beside this sentence.";
  const paragraphs = Array.from({ length: 8 }, (_, i) => `Reading paragraph ${i + 1}.`);
  const issue = await createIssue({
    project: "CORE",
    spec: [...paragraphs, quote].join("\n\n"),
    title: "Ordinary margin placement",
  });
  const root = await createComment(issue.key, {
    anchor: { artifact: "spec", quote },
    body: "A collapsed comment beside its mark",
  });
  const markId = root.anchor?.mark_id ?? "";
  expect(markId).not.toBe("");
  await page.goto(`/issues/${issue.key}/spec`);
  const card = marginCard(page, root.id);
  const mark = markSpan(page, markId);
  const stack = page.getByRole("region", { name: "Anchored comments" });
  await expect(card).toBeVisible();
  await expect(mark).toBeVisible();
  await expect
    .poll(async () => {
      const [stackY, cardY, markY] = await Promise.all([
        stack.evaluate((element) => element.getBoundingClientRect().top),
        card.evaluate((element) => element.getBoundingClientRect().top),
        mark.evaluate((element) => element.getBoundingClientRect().top),
      ]);
      return markY - stackY > 80 && Math.abs(cardY - markY) < 8;
    })
    .toBe(true);
  await expect(card).toHaveAttribute("aria-expanded", "false");
});

async function marginPressPoint(toggle: Locator): Promise<{ x: number; y: number }> {
  await expect(toggle).toBeInViewport();
  return toggle.evaluate((button) => {
    button.addEventListener(
      "pointerdown",
      (event) => {
        if (
          event instanceof PointerEvent &&
          event.isTrusted &&
          event.isPrimary &&
          event.button === 0
        ) {
          button.setAttribute("data-test-press-type", event.pointerType);
        }
      },
      { once: true }
    );
    const { x, y, width, height } = button.getBoundingClientRect();
    return { x: x + width / 2, y: y + height / 2 };
  });
}

// SLOW(>=2s): the issue loads first, then three real ask rows arrive between down and up.
test("a margin press opens its comment when asks arrive before release @webkit @firefox", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: initialMarkdown, title: "Late asks" });
  const root = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "brown" },
    body: "Comment below incoming asks",
  });
  for (const index of [1, 2, 3]) {
    await createAsk(issue.key, {
      options: [{ label: "Yes" }, { label: "No" }],
      question: `Decision ${index}: should this document be approved?`,
    });
  }
  const context = await asUser(browser, "alice");
  const asksHeld = Promise.withResolvers<void>();
  try {
    const page = await context.newPage();
    await documentTransport(page, { holding: true });
    await page.route(/\/api\/v1\/(inbox|issues\/[^/]+\/asks)/, async (route) => {
      await asksHeld.promise;
      await route.continue();
    });
    await page.goto(`/issues/${issue.key}/spec`);
    const card = marginCard(page, root.id);
    const toggle = card.getByRole("button", { expanded: false });
    const stack = page.getByRole("region", { name: "Anchored comments" });
    const heading = page.getByRole("heading", { name: "Needs you" });
    await expect(heading).toHaveCount(0);
    const point = await marginPressPoint(toggle);
    const stackBefore = await stack.evaluate((element) => element.getBoundingClientRect().top);
    await page.mouse.move(point.x, point.y);
    await page.mouse.down();
    await expect(toggle).toHaveAttribute("data-test-press-type", "mouse");
    asksHeld.resolve();
    await expect(heading).toBeVisible();
    await nextFrames(page);
    const stackAfter = await stack.evaluate((element) => element.getBoundingClientRect().top);
    expect(stackAfter - stackBefore).toBeGreaterThan(80);
    const atRelease = await card.evaluate(
      (element, { x, y }) => ({
        cardY: element.getBoundingClientRect().top,
        expanded: element.getAttribute("aria-expanded"),
        underPointer: element.contains(document.elementFromPoint(x, y)),
      }),
      point
    );
    expect(atRelease.expanded).toBe("false");
    await page.mouse.up();
    await testInfo.attach("margin ask sequence", {
      body: JSON.stringify({ point, stackBefore, stackAfter, atRelease }),
      contentType: "application/json",
    });
    await expect(card, "the first release opens the comment beneath arriving asks").toHaveAttribute(
      "aria-expanded",
      "true"
    );
  } finally {
    asksHeld.resolve();
    await context.close();
  }
});

// SLOW(>=2s): the signed-in page settles, then an ask and its real replies arrive separately.
test("a margin press opens its comment when ask replies arrive after the ask", async ({
  page,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: initialMarkdown, title: "Late replies" });
  const root = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "brown" },
    body: "Comment below incoming replies",
  });
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Yes" }, { label: "No" }], question: "Should we approve the document?" },
    session
  );
  const replyStarts = [
    "The first reply lists what is ready.",
    "The second reply records the review.",
  ];
  for (const start of replyStarts) {
    await createComment(
      issue.key,
      {
        ask_id: ask.id,
        body: [
          start,
          "The document describes the choice.",
          "The examples cover the ordinary case.",
          "The open question still needs an answer.",
        ].join("\n\n"),
      },
      session
    );
  }
  const markId = root.anchor?.mark_id ?? "";
  expect(markId).not.toBe("");
  const asksHeld = Promise.withResolvers<void>();
  const askRead = (url: URL) => url.pathname === `/api/v1/asks/${ask.id}`;
  const repliesHeld = await holdReads(page, askRead);
  try {
    await page.route(
      (url) =>
        url.pathname === "/api/v1/inbox" || url.pathname === `/api/v1/issues/${issue.key}/asks`,
      async (route) => {
        await asksHeld.promise;
        await route.continue();
      }
    );
    await page.goto(`/issues/${issue.key}/spec`);
    const card = marginCard(page, root.id);
    const toggle = card.getByRole("button", { expanded: false });
    const askCard = marginCard(page, ask.id);
    const replies = askCard.getByTestId(`thread-${ask.id}`).locator("[data-reply]");
    await expect(markSpan(page, markId)).toBeVisible();
    await expect(askCard).toHaveCount(0);
    const point = await marginPressPoint(toggle);
    const measure = () =>
      card.evaluate(
        (element, { askId, point: { x, y } }) => {
          const stack = element.closest('section[aria-label="Anchored comments"]');
          const sheet = element.closest("[data-margin-sheet]");
          if (stack === null || sheet === null) throw new Error("the comment is outside its margin");
          const toggle = element.querySelector('button[aria-expanded="false"]');
          const ask = sheet.querySelector(`[data-margin-item="${askId}"]`);
          return {
            askHeight: ask?.getBoundingClientRect().height ?? 0,
            cardY: element.getBoundingClientRect().top,
            expanded: element.getAttribute("aria-expanded"),
            hitToggle: toggle?.contains(document.elementFromPoint(x, y)) ?? false,
            focused: toggle === document.activeElement,
            scroll: { margin: sheet.scrollTop, window: window.scrollY },
            stackY: stack.getBoundingClientRect().top,
          };
        },
        { askId: ask.id, point }
      );

    await page.mouse.move(point.x, point.y);
    await page.mouse.down();
    await expect(toggle).toHaveAttribute("data-test-press-type", "mouse");
    const before = await measure();
    expect(before).toMatchObject({ expanded: "false", hitToggle: true });

    asksHeld.resolve();
    await expect(askCard).toBeVisible();
    await repliesHeld.requested;
    await expect(replies).toHaveCount(0);
    await expect.poll(async () => (await measure()).stackY - before.stackY).toBeGreaterThan(80);
    await nextFrames(page);
    const afterAsk = await measure();
    expect(afterAsk).toMatchObject({ expanded: "false", hitToggle: true, scroll: before.scroll });

    const answered = readAnswered(page, askRead, 200);
    repliesHeld.release();
    const response = await answered;
    expect(response.request().method()).toBe("GET");
    await expect(replies).toHaveCount(2);
    for (const start of replyStarts) {
      await expect(askCard.getByText(start, { exact: true })).toBeVisible();
    }
    await expect.poll(async () => (await measure()).stackY - afterAsk.stackY).toBeGreaterThan(80);
    await nextFrames(page);
    const afterReplies = await measure();
    await page.mouse.up();
    await testInfo.attach("margin ask reply sequence", {
      body: JSON.stringify({ point, before, afterAsk, afterReplies, read: response.url() }),
      contentType: "application/json",
    });
    expect(afterReplies.expanded).toBe("false");
    expect(afterReplies.scroll).toEqual(afterAsk.scroll);
    expect(afterReplies.askHeight - afterAsk.askHeight).toBeGreaterThan(80);
    expect(
      afterReplies.hitToggle,
      "the pressed toggle stays under the pointer after ask replies arrive"
    ).toBe(true);
    if (before.focused) {
      expect(afterAsk.focused).toBe(true);
      expect(afterReplies.focused).toBe(true);
    }
    await expect(
      card,
      "the first release opens the comment after ask replies arrive"
    ).toHaveAttribute("aria-expanded", "true");
  } finally {
    asksHeld.resolve();
    repliesHeld.release();
  }
});

for (const ending of ["touch cancellation", "a mouse release over another frame"] as const) {
  // SLOW(>=2s): the page holds live document sync until the first press ends.
  test(`margin placement resumes after ${ending}`, async ({ browser }, testInfo) => {
    await createProject({ key: "CORE", name: "Core" });
    const quote = "The comment after the interrupted press.";
    const paragraphs = Array.from({ length: 8 }, (_, i) => `Reading paragraph ${i + 1}.`);
    const issue = await createIssue({
      project: "CORE",
      spec: [...paragraphs, quote].join("\n\n"),
      title: "Interrupted margin press",
    });
    const root = await createComment(issue.key, {
      anchor: { artifact: "spec", quote },
      body: "Comment after a press ends",
    });
    const markId = root.anchor?.mark_id ?? "";
    expect(markId).not.toBe("");
    const context = await asUser(browser, "alice", { hasTouch: ending === "touch cancellation" });
    try {
      const page = await context.newPage();
      const transport = await documentTransport(page, { holding: true });
      await page.goto(`/issues/${issue.key}/spec`);
      const card = marginCard(page, root.id);
      const toggle = card.getByRole("button", { expanded: false });
      const mark = markSpan(page, markId);
      await expect.poll(() => transport.clientFrames().length).toBeGreaterThan(0);
      await expect(mark).toHaveCount(0);
      const point = await marginPressPoint(toggle);
      const witnessed = await page.evaluateHandle(() => {
        const events: string[] = [];
        for (const type of ["pointerup", "pointercancel", "blur"]) {
          window.addEventListener(
            type,
            (event) => {
              if (event.isTrusted) events.push(event.type);
            },
            true
          );
        }
        return events;
      });
      if (ending === "touch cancellation") {
        const cdp = await context.newCDPSession(page);
        await cdp.send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: [point] });
        await expect(toggle).toHaveAttribute("data-test-press-type", "touch");
        await cdp.send("Input.dispatchTouchEvent", { type: "touchCancel", touchPoints: [] });
        expect(await witnessed.jsonValue()).toContain("pointercancel");
      } else {
        await page.evaluate(() => {
          const frame = document.createElement("iframe");
          frame.title = "Separate input frame";
          frame.srcdoc = "<p>Outside the comment margin</p>";
          frame.style.cssText =
            "position:fixed;left:20px;top:100px;width:240px;height:160px;z-index:1000";
          document.body.append(frame);
        });
        const frameBody = page.frameLocator('iframe[title="Separate input frame"]').locator("body");
        await expect(frameBody.getByText("Outside the comment margin")).toBeVisible();
        await frameBody.evaluate((body) => {
          body.ownerDocument.addEventListener("pointerup", (event) => {
            if (event.isTrusted) body.dataset.released = "true";
          });
        });
        await page.mouse.move(point.x, point.y);
        await page.mouse.down();
        await expect(toggle).toHaveAttribute("data-test-press-type", "mouse");
        await page.mouse.move(70, 135);
        await page.mouse.up();
        await expect(frameBody).toHaveAttribute("data-released", "true");
        expect(await witnessed.jsonValue()).toEqual([]);
        await page.evaluate(() => {
          window.addEventListener(
            "pointermove",
            (event) => {
              if (event.isTrusted && event.buttons === 0) {
                document.documentElement.dataset.testPointerReturned = "true";
              }
            },
            { once: true }
          );
        });
        await page.mouse.move(400, 240);
        await expect(page.locator("html")).toHaveAttribute("data-test-pointer-returned", "true");
      }
      const events = await witnessed.jsonValue();
      await testInfo.attach("margin press ending", {
        body: JSON.stringify({ ending, point, events }),
        contentType: "application/json",
      });
      expect(await transport.release()).toBeGreaterThan(0);
      await expect(mark).toBeVisible();
      await expect
        .poll(
          async () => {
            const cardY = await card.evaluate((element) => element.getBoundingClientRect().top);
            const markY = await mark.evaluate((element) => element.getBoundingClientRect().top);
            return Math.abs(cardY - markY);
          },
          { message: "placement catches up after the press ends" }
        )
        .toBeLessThan(8);
      await expect(card).toHaveAttribute("aria-expanded", "false");
    } finally {
      await context.close();
    }
  });
}

// SLOW(>=2s): two browser contexts, three document loads and three composer round trips.
test("the selection bar comments, suggests, and asks on marks that both users see", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: initialMarkdown,
    title: "Review the spec",
  });
  const artifactId = issue.primary_artifact_id;
  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");

  try {
    const alicePage = await alice.newPage();
    const bobPage = await bob.newPage();
    await Promise.all([
      alicePage.goto(`/issues/${issue.key}/spec`),
      bobPage.goto(`/issues/${issue.key}/spec`),
    ]);
    await expect(documentEditor(alicePage)).toContainText(initialMarkdown);
    await expect(documentEditor(bobPage)).toContainText(initialMarkdown);
    await expect(connectedDot(alicePage)).toHaveText("connected");
    await expect(connectedDot(bobPage)).toHaveText("connected");

    await selectEditorText(alicePage, "brown");
    await expect(actionBar(alicePage).getByRole("button")).toHaveText([
      "Comment",
      "Suggest",
      "Ask",
      "Define",
    ]);
    await barAction(alicePage, "Comment");
    const cancelledComposer = alicePage.getByRole("form", { name: "Comment composer" });
    await expect(cancelledComposer).toContainText("brown");
    await alicePage.keyboard.press("Escape");
    await expect(documentEditor(alicePage).locator("span[data-proof][data-id]")).toHaveCount(0);
    await expect(documentEditor(bobPage).locator("span[data-proof][data-id]")).toHaveCount(0);

    await selectEditorText(alicePage, "brown");
    await barAction(alicePage, "Comment");
    const commentComposer = alicePage.getByRole("form", { name: "Comment composer" });
    await commentComposer.getByLabel("Comment").fill("why?");
    await commentComposer.getByRole("button", { exact: true, name: "Send" }).click();
    const comment = await commentWithBody(issue.key, artifactId, "why?");
    if (comment.anchor === null) {
      throw new Error("The selection-bar comment has no anchor.");
    }
    expect(typeof comment.anchor.mark_id).toBe("string");
    expect(comment.anchor.quote).toBe("brown");
    await Promise.all([
      expectMark(alicePage, comment.anchor.mark_id, "brown"),
      expectMark(bobPage, comment.anchor.mark_id, "brown"),
    ]);
    await Promise.all([
      navigateInApp(alicePage, `/issues/${issue.key}/conversation`),
      navigateInApp(bobPage, `/issues/${issue.key}/conversation`),
    ]);
    await Promise.all([
      expect(alicePage.locator(`[data-turn="comment:${comment.id}"]`)).toContainText("brown"),
      expect(bobPage.locator(`[data-turn="comment:${comment.id}"]`)).toContainText("brown"),
      expect(alicePage.locator(`[data-turn="comment:${comment.id}"]`)).toContainText("why?"),
      expect(bobPage.locator(`[data-turn="comment:${comment.id}"]`)).toContainText("why?"),
    ]);
    await alicePage.goto(`/issues/${issue.key}/comments/${comment.id}`);
    await expect(alicePage).toHaveURL(`/issues/${issue.key}/spec?comment=${comment.id}`);
    await alicePage.goto(`/issues/${issue.key}/spec`);
    await navigateInApp(bobPage, `/issues/${issue.key}/spec`);
    await expect(documentEditor(alicePage)).toContainText(initialMarkdown);

    await selectEditorText(alicePage, "quick");
    await barAction(alicePage, "Suggest");
    const suggestionComposer = alicePage.getByRole("form", { name: "Comment composer" });
    await suggestionComposer.getByLabel("Replacement").fill("red");
    await suggestionComposer.getByRole("button", { exact: true, name: "Send" }).click();
    const suggestion = await commentWithBody(issue.key, artifactId, "Suggested replacement.");
    if (suggestion.anchor === null) {
      throw new Error("The selection-bar suggestion has no anchor.");
    }
    expect(suggestion.anchor.quote).toBe("quick");
    await Promise.all([
      expectMark(alicePage, suggestion.anchor.mark_id, "quick"),
      expectMark(bobPage, suggestion.anchor.mark_id, "quick"),
    ]);

    await selectEditorText(alicePage, "fox");
    await barAction(alicePage, "Ask");
    const askComposer = alicePage.getByRole("form", { name: "Comment composer" });
    await askComposer.getByLabel("Question").fill("Why fox?");
    await askComposer.locator('button[type="submit"]').click();
    const askCard = needsYouCards(alicePage).filter({ hasText: "Why fox?" });
    await expect(askCard).toBeVisible();
    const askId = await askCard.getAttribute("data-margin-item");
    if (askId === null) {
      throw new Error("The selection-bar ask has no margin id.");
    }
    const ask = await getAsk(askId);
    if (ask.ask.anchor === null) {
      throw new Error("The selection-bar ask has no anchor.");
    }
    expect(ask.ask.anchor.quote).toBe("fox");
    await Promise.all([
      expectMark(alicePage, ask.ask.anchor.mark_id, "fox"),
      expectMark(bobPage, ask.ask.anchor.mark_id, "fox"),
    ]);
  } finally {
    await bob.close();
    await alice.close();
  }
});

test("a bar Comment focuses its composer from the margin's rail and from its Pinned tab", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: initialMarkdown, title: "Focus" });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/spec`);
    await expect(documentEditor(page)).toContainText(initialMarkdown);
    await expect(connectedDot(page)).toHaveText("connected");
    const form = page.getByRole("form", { name: "Comment composer" });

    await page.getByRole("button", { name: "Hide margin" }).click();
    await expect(page.getByTestId("margin-rail")).toBeVisible();
    await selectEditorText(page, "brown");
    await barAction(page, "Comment");
    await expect(page.getByTestId("margin-rail")).toHaveCount(0);
    await expect(form.getByLabel("Comment")).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(form).toHaveCount(0);

    await page.getByRole("tab", { name: "Pinned" }).click();
    await selectEditorText(page, "fox");
    await barAction(page, "Comment");
    await expect(page.getByRole("tab", { name: "Comments" })).toHaveAttribute(
      "aria-selected",
      "true"
    );
    await expect(form.getByLabel("Comment")).toBeFocused();
  } finally {
    await alice.close();
  }
});

test("an agent's quote-anchored comment and ask render as highlights in open editors", async ({
  browser,
}) => {
  await createProject({ key: "AGENT", name: "Agent marks" });
  const issue = await createIssue({
    project: "AGENT",
    spec: initialMarkdown,
    title: "Agent marks",
  });
  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");

  try {
    const alicePage = await alice.newPage();
    const bobPage = await bob.newPage();
    await Promise.all([
      alicePage.goto(`/issues/${issue.key}/spec`),
      bobPage.goto(`/issues/${issue.key}/spec`),
    ]);
    await expect(connectedDot(alicePage)).toHaveText("connected");
    await expect(connectedDot(bobPage)).toHaveText("connected");

    const comment = await createComment(
      issue.key,
      { anchor: { artifact: "spec", quote: "brown" }, body: "agent comment" },
      session
    );
    const ask = await createAsk(
      issue.key,
      { anchor: { artifact: "spec", quote: "fox" }, question: "agent ask" },
      session
    );
    if (comment.anchor === null || ask.anchor === null) {
      throw new Error("The agent-created review items have no anchors.");
    }
    await Promise.all([
      expectMark(alicePage, comment.anchor.mark_id, "brown"),
      expectMark(bobPage, comment.anchor.mark_id, "brown"),
      expectMark(alicePage, ask.anchor.mark_id, "fox"),
      expectMark(bobPage, ask.anchor.mark_id, "fox"),
    ]);
  } finally {
    await bob.close();
    await alice.close();
  }
});

test("highlights follow edits in the other browser and preserve their anchor state", async ({
  browser,
}) => {
  await createProject({ key: "FOLLOW", name: "Following highlights" });
  const issue = await createIssue({
    project: "FOLLOW",
    spec: initialMarkdown,
    title: "Follow edits",
  });
  const artifactId = issue.primary_artifact_id;
  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");

  try {
    const alicePage = await alice.newPage();
    const bobPage = await bob.newPage();
    await Promise.all([
      alicePage.goto(`/issues/${issue.key}/spec`),
      bobPage.goto(`/issues/${issue.key}/spec`),
    ]);
    const aliceEditor = documentEditor(alicePage);
    const bobEditor = documentEditor(bobPage);
    await expect(connectedDot(alicePage)).toHaveText("connected");
    await expect(connectedDot(bobPage)).toHaveText("connected");
    const brown = await createComment(
      issue.key,
      { anchor: { artifact: "spec", quote: "brown" }, body: "brown note" },
      session
    );
    const fox = await createComment(
      issue.key,
      { anchor: { artifact: "spec", quote: "fox" }, body: "fox note" },
      session
    );
    if (brown.anchor === null || fox.anchor === null) {
      throw new Error("The following-highlight comments have no anchors.");
    }
    await Promise.all([
      expectMark(alicePage, brown.anchor.mark_id, "brown"),
      expectMark(bobPage, brown.anchor.mark_id, "brown"),
      expectMark(alicePage, fox.anchor.mark_id, "fox"),
      expectMark(bobPage, fox.anchor.mark_id, "fox"),
    ]);

    await aliceEditor.click();
    await alicePage.keyboard.press("Control+Home");
    await alicePage.keyboard.type("Note: ");
    await expect(bobEditor).toContainText("Note:");
    await expectMark(bobPage, brown.anchor.mark_id, "brown");
    await expect
      .poll(() =>
        listComments(issue.key, artifactId).then((items) =>
          items.find((item) => item.id === brown.id)
        )
      )
      .toMatchObject({ anchor: { orphaned: false, quote: "brown" } });

    await deleteEditorText(alicePage, "fox");
    await expect(bobEditor).not.toContainText("fox");
    await expect
      .poll(() =>
        listComments(issue.key, artifactId).then((items) =>
          items.find((item) => item.id === fox.id)
        )
      )
      .toMatchObject({ anchor: { orphaned: true, version: 1 } });
    await navigateInApp(bobPage, `/issues/${issue.key}/conversation`);
    const orphanedTurn = bobPage.locator(`li[data-turn="comment:${fox.id}"]`);
    await orphanedTurn.getByRole("button", { name: "Expand thread" }).click();
    await expect(orphanedTurn).toContainText("Text changed.");
    await orphanedTurn.getByRole("link", { name: "View original text" }).click();
    const versionView = bobPage.getByRole("region", { name: "Document version 1" });
    await expect(versionView.locator(`[data-id="${fox.id}"]`)).toHaveText("fox");
  } finally {
    await bob.close();
    await alice.close();
  }
});

// SLOW(>=2s): two browser contexts, two suggestion sends and the accept and reject round trips.
test("accepting a suggestion changes the text in both browsers and names a version; rejecting leaves the text", async ({
  browser,
}) => {
  await createProject({ key: "SUG", name: "Suggestions" });
  const issue = await createIssue({
    project: "SUG",
    spec: initialMarkdown,
    title: "Suggestion actions",
  });
  const artifactId = issue.primary_artifact_id;
  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");

  try {
    const alicePage = await alice.newPage();
    const bobPage = await bob.newPage();
    await Promise.all([
      alicePage.goto(`/issues/${issue.key}/spec`),
      bobPage.goto(`/issues/${issue.key}/spec`),
    ]);
    const aliceEditor = documentEditor(alicePage);
    const bobEditor = documentEditor(bobPage);
    await expect(connectedDot(alicePage)).toHaveText("connected");
    await expect(connectedDot(bobPage)).toHaveText("connected");

    await selectEditorText(bobPage, "brown");
    await barAction(bobPage, "Suggest");
    const acceptComposer = bobPage.getByRole("form", { name: "Comment composer" });
    await acceptComposer.getByLabel("Replacement").fill("red");
    await acceptComposer.getByRole("button", { exact: true, name: "Send" }).click();
    const accepted = await commentWithBody(issue.key, artifactId, "Suggested replacement.");
    if (accepted.anchor === null) {
      throw new Error("The accepted suggestion has no anchor.");
    }

    await navigateInApp(alicePage, `/issues/${issue.key}/conversation`);
    await alicePage
      .locator(`[data-turn="comment:${accepted.id}"]`)
      .getByTestId(`margin-comment-${accepted.id}`)
      .getByRole("button", { name: "Accept suggestion" })
      .click();
    await expect(
      alicePage
        .locator(`[data-turn="comment:${accepted.id}"]`)
        .getByTestId(`margin-comment-${accepted.id}`)
        .getByRole("button", { name: "Accept suggestion" })
    ).toHaveCount(0);
    await conversationFilter(alicePage, "Open").click();
    await expect(alicePage.locator(`[data-turn="comment:${accepted.id}"]`)).toHaveCount(0);
    await conversationFilter(alicePage, "Closed").click();
    await expect(
      alicePage
        .locator(`[data-turn="comment:${accepted.id}"]`)
        .getByTestId(`margin-comment-${accepted.id}`)
        .getByRole("button", { name: "Reopen" })
    ).toHaveCount(0);
    await navigateInApp(alicePage, `/issues/${issue.key}/spec`);
    await Promise.all([
      expect(aliceEditor).toContainText("The quick red fox"),
      expect(bobEditor).toContainText("The quick red fox"),
    ]);
    await Promise.all([
      expect(markSpan(alicePage, accepted.anchor.mark_id)).toHaveCount(0),
      expect(markSpan(bobPage, accepted.anchor.mark_id)).toHaveCount(0),
    ]);
    await expect
      .poll(() =>
        getArtifact(artifactId).then(({ versions }) =>
          (versions ?? []).some((version) => version.named)
        )
      )
      .toBe(true);

    await selectEditorText(bobPage, "quick");
    await barAction(bobPage, "Suggest");
    const rejectComposer = bobPage.getByRole("form", { name: "Comment composer" });
    await rejectComposer.getByLabel("Replacement").fill("slow");
    const submitSuggestion = rejectComposer.getByRole("button", { exact: true, name: "Send" });
    await submitSuggestion.click();
    await expect
      .poll(() =>
        listComments(issue.key, artifactId).then((items) =>
          items.find((item) => item.suggestion?.replace_with === "slow")
        )
      )
      .toBeDefined();
    const rejected = (await listComments(issue.key, artifactId)).find(
      (item) => item.suggestion?.replace_with === "slow"
    );
    if (rejected === undefined || rejected.anchor === null) {
      throw new Error("The rejected suggestion was not created with an anchor.");
    }

    await alicePage.goto(`/issues/${issue.key}/conversation`);
    const rejectButton = alicePage
      .locator(`[data-turn="comment:${rejected.id}"]`)
      .getByTestId(`margin-comment-${rejected.id}`)
      .getByRole("button", { name: "Reject suggestion" });
    const [response] = await Promise.all([
      alicePage.waitForResponse(
        (response) =>
          response.url().endsWith(`/comments/${rejected.id}/reject`) &&
          response.request().method() === "POST"
      ),
      rejectButton.click(),
    ]);
    expect(response.ok()).toBe(true);
    await navigateInApp(alicePage, `/issues/${issue.key}/spec`);
    await Promise.all([
      expect(aliceEditor).toContainText("The quick red fox"),
      expect(bobEditor).toContainText("The quick red fox"),
      expect(markSpan(alicePage, rejected.anchor.mark_id)).toHaveCount(0),
      expect(markSpan(bobPage, rejected.anchor.mark_id)).toHaveCount(0),
    ]);
    await expect
      .poll(() =>
        listComments(issue.key, artifactId).then((items) =>
          items.find((item) => item.id === rejected.id)
        )
      )
      .toMatchObject({ resolved: true, suggestion: { accepted: false } });
  } finally {
    await bob.close();
    await alice.close();
  }
});

// SLOW(>=2s): both viewers are the claim, so the row pays two browser contexts and a Conversation
test("anchored and unanchored comments reach Conversation for both viewers", async ({
  browser,
}) => {
  await createProject({ key: "COMMENT", name: "Issue comments" });
  const issue = await createIssue({
    project: "COMMENT",
    spec: initialMarkdown,
    title: "No selection needed",
  });
  const anchored = await createComment(
    issue.key,
    { anchor: { artifact: "spec", quote: "brown" }, body: "anchored first" },
    session
  );
  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");

  try {
    const alicePage = await alice.newPage();
    const bobPage = await bob.newPage();
    await Promise.all([
      alicePage.goto(`/issues/${issue.key}/conversation`),
      bobPage.goto(`/issues/${issue.key}/conversation`),
    ]);
    await Promise.all([
      expect(alicePage.locator(`[data-turn="comment:${anchored.id}"]`)).toContainText(
        "anchored first"
      ),
      expect(bobPage.locator(`[data-turn="comment:${anchored.id}"]`)).toContainText(
        "anchored first"
      ),
      expect(
        alicePage.getByTestId("margin-sheet").locator(`[data-margin-item="${anchored.id}"]`)
      ).toContainText("anchored first"),
      expect(
        bobPage.getByTestId("margin-sheet").locator(`[data-margin-item="${anchored.id}"]`)
      ).toContainText("anchored first"),
    ]);

    const comment = await createComment(issue.key, { body: "General remark" }, session);
    expect(comment.anchor).toBeNull();
    await Promise.all([
      expect(alicePage.locator(`[data-turn="comment:${comment.id}"]`)).toContainText(
        "General remark"
      ),
      expect(bobPage.locator(`[data-turn="comment:${comment.id}"]`)).toContainText(
        "General remark"
      ),
    ]);
  } finally {
    await bob.close();
    await alice.close();
  }
});

test("a document mark opens its thread in the margin and stays on the document", async ({
  browser,
}) => {
  await createProject({ key: "FOCUS", name: "Focus marks" });
  const issue = await createIssue({
    project: "FOCUS",
    spec: initialMarkdown,
    title: "Focus marks",
  });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/spec`);
    await expect(connectedDot(page)).toHaveText("connected");
    const comment = await createComment(
      issue.key,
      { anchor: { artifact: "spec", quote: "brown" }, body: "focus this" },
      session
    );
    if (comment.anchor === null) {
      throw new Error("The focus comment has no anchor.");
    }
    const span = markSpan(page, comment.anchor.mark_id);
    await expectMark(page, comment.anchor.mark_id, "brown");
    await span.click();
    const card = marginCard(page, comment.id);
    await expect(card).toHaveAttribute("aria-current", "true");
    await expect(card).toContainText("focus this");
    await expect(card).toContainText("brown");
    await expect(card).toBeInViewport();
    await expect(
      page.getByTestId("margin-sheet").getByRole("tab", { name: "Comments" })
    ).toHaveAttribute("aria-selected", "true");
    await expect(page).toHaveURL(`/issues/${issue.key}/spec`);
    await expect(connectedDot(page)).toHaveText("connected");

    await page.goto(`/issues/${issue.key}/comments/${comment.id}`);
    await expect(page).toHaveURL(`/issues/${issue.key}/spec?comment=${comment.id}`);
    const deepLinked = page.getByTestId("margin-sheet").getByTestId(`margin-comment-${comment.id}`);
    await expect(deepLinked).toHaveAttribute("aria-current", "true");
    await expect(deepLinked).toContainText("focus this");
  } finally {
    await alice.close();
  }
});

test("a Conversation reply to an agent's anchored comment carries no anchor and stays in one thread", async ({
  browser,
}) => {
  await createProject({ key: "REPLY", name: "Anchored replies" });
  const issue = await createIssue({
    project: "REPLY",
    spec: initialMarkdown,
    title: "Reply threads",
  });
  const root = await createComment(
    issue.key,
    { anchor: { artifact: "spec", quote: "brown" }, body: "agent root" },
    session
  );
  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");

  try {
    const alicePage = await alice.newPage();
    const bobPage = await bob.newPage();
    await Promise.all([
      alicePage.goto(`/issues/${issue.key}/conversation`),
      bobPage.goto(`/issues/${issue.key}/conversation`),
    ]);
    const aliceThread = await expandedConversationThread(alicePage, root.id);
    const composer = aliceThread.getByRole("form", { name: "Comment composer" });
    await composer.getByRole("textbox", { name: "Reply" }).fill("ok");
    await composer.getByRole("button", { name: "Send" }).click();
    const reply = await commentWithBody(issue.key, undefined, "ok");
    expect(reply.reply_to).toBe(root.id);
    expect(reply.anchor).toBeNull();
    const bobThread = await expandedConversationThread(bobPage, root.id);
    await Promise.all([
      expect(aliceThread).toContainText("ok"),
      expect(bobThread).toContainText("ok"),
    ]);
    await Promise.all([
      expect(aliceThread.getByText("ok").locator("..")).toHaveCSS("margin-left", "0px"),
      expect(bobThread.getByText("ok").locator("..")).toHaveCSS("margin-left", "0px"),
    ]);
  } finally {
    await bob.close();
    await alice.close();
  }
});

test("margin ask composer sends option choices that the inbox records as a selected answer", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "ASK", name: "Ask options" });
  const issue = await createIssue({
    project: "ASK",
    spec: initialMarkdown,
    title: "Choose a direction",
  });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}`);
    await page.getByRole("tab", { name: "Spec" }).click();
    await selectEditorText(page, "brown");
    await barAction(page, "Ask");

    const composer = page.getByRole("form", { name: "Comment composer" });
    await composer.getByLabel("Question").fill("Which direction should we take?");
    await composer.getByRole("button", { name: "High" }).click();
    await composer.getByLabel("Allow multiple").check();
    await composer.getByLabel("Option 1 label").fill("Ship");
    await composer.getByLabel("Option 1 description").fill("Proceed this week");
    await composer.getByRole("button", { name: "Add option" }).click();
    await composer.getByLabel("Option 2 label").fill("Hold");
    await page.screenshot({
      path: testInfo.outputPath("ask-composer-options.png"),
      fullPage: true,
    });
    await composer.getByRole("button", { exact: true, name: "Ask" }).last().click();

    const createdCard = needsYouCards(page).filter({
      hasText: "Which direction should we take?",
    });
    await expect(createdCard).toHaveAttribute("data-margin-item", /./);
    const askId = await createdCard.getAttribute("data-margin-item");
    if (askId === null) {
      throw new Error("The created ask has no margin id.");
    }
    await expect
      .poll(() => getAsk(askId))
      .toMatchObject({
        ask: {
          multiple: true,
          options: [{ description: "Proceed this week", label: "Ship" }, { label: "Hold" }],
          urgency: "high",
        },
      });

    await navigateInApp(page, "/");
    const inboxCard = page.getByTestId(`ask-${askId}`);
    await inboxCard.getByRole("checkbox", { name: "Ship" }).check();
    await inboxCard.getByRole("button", { exact: true, name: "Answer" }).click();
    await expect
      .poll(() => getAsk(askId))
      .toMatchObject({
        ask: { answer: { selected: ["Ship"], user: "alice" }, state: "answered" },
      });
  } finally {
    await alice.close();
  }
});

test("a viewer who opens the issue after an anchored ask is answered sees it in the margin", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "SEES", name: "Sees answered asks" });
  const issue = await createIssue({
    project: "SEES",
    spec: initialMarkdown,
    title: "Answered ask visibility",
  });
  const ask = await createAsk(
    issue.key,
    {
      anchor: { artifact: "spec", quote: "brown" },
      question: "Why brown?",
    },
    session
  );
  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");

  try {
    const alicePage = await alice.newPage();
    await alicePage.goto(`/issues/${issue.key}`);
    await alicePage.getByRole("tab", { name: "Spec" }).click();
    const aliceCard = marginCard(alicePage, ask.id);
    await expect(aliceCard).toContainText("brown");
    await aliceCard.getByLabel("Your answer").fill("Because it is precise.");
    await aliceCard.getByRole("button", { exact: true, name: "Answer" }).click();
    await expect.poll(() => getAsk(ask.id)).toMatchObject({ ask: { state: "answered" } });

    const bobPage = await bob.newPage();
    await bobPage.goto(`/issues/${issue.key}`);
    await bobPage.getByRole("tab", { name: "Spec" }).click();
    const bobCard = marginCard(bobPage, ask.id);
    await expect(bobCard).toBeVisible();
    await expect(bobCard).toContainText("brown");
    await expect(bobCard).toContainText("Why brown?");
    await expect(bobCard).toContainText("Answered by alice");
    await expect(bobCard).toContainText("Because it is precise.");
    const timestamps = bobCard.locator("time");
    await expect(timestamps).toHaveCount(2);
    for (const timestamp of await timestamps.all()) {
      await expect(timestamp).toHaveAttribute("datetime", /.+/);
    }
    await bobPage.screenshot({
      path: testInfo.outputPath("fresh-viewer-answered-anchored-ask.png"),
      fullPage: true,
    });
  } finally {
    await alice.close();
    await bob.close();
  }
});

test("on Dashboard the margin shows an answered ask from its document's read and reads every ask only once the reader reaches for the margin", async ({
  browser,
}) => {
  await createProject({ key: "DASH", name: "Dashboard margin" });
  const issue = await createIssue({
    project: "DASH",
    spec: initialMarkdown,
    title: "Answered ask on Dashboard",
  });
  const ask = await createAsk(
    issue.key,
    { anchor: { artifact: "spec", quote: "brown" }, question: "Why brown?" },
    session
  );
  await answerAsk(
    ask.id,
    { expected_edited_at: null, selected: [], text: "Because it is precise." },
    { login: "alice" }
  );
  const bob = await asUser(browser, "bob");

  try {
    const page = await bob.newPage();
    const everyAsk: string[] = [];
    page.on("request", (request) => {
      const url = new URL(request.url());
      if (
        request.method() === "GET" &&
        url.pathname === `/api/v1/issues/${issue.key}/asks` &&
        url.searchParams.get("state") === "all" &&
        !url.searchParams.has("document")
      ) {
        everyAsk.push(`${url.pathname}${url.search}`);
      }
    });
    await page.goto(`/issues/${issue.key}`);
    const dashboard = page.getByRole("tab", { exact: true, name: "Dashboard" });
    await dashboard.click();
    await expect(dashboard).toHaveAttribute("aria-selected", "true");
    const margin = page.getByRole("complementary", { name: "Review margin" });
    const card = marginCard(page, ask.id);
    await expect(card).toContainText("Why brown?");
    await expect(card).toContainText("Answered by alice");
    await expect(card).toContainText("Because it is precise.");
    await page.waitForLoadState("networkidle");
    expect(everyAsk, "the margin read every ask before the reader reached for it").toEqual([]);

    await margin.getByRole("tab", { name: "Comments" }).click();
    await expect.poll(() => everyAsk.length).toBe(1);
    await expect(card).toContainText("Answered by alice");
  } finally {
    await bob.close();
  }
});

test("long option labels and descriptions wrap inside the margin ask card @phone", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: initialMarkdown,
    title: "Severity table shape",
  });
  const matrix =
    "one table per model: a row per published result, a column per selected scorer, cells the score with its confidence interval";
  const perResult =
    "one small table per published result (rows = selected scorers, columns = the models in that engagement)";
  const unbroken =
    "Supercalifragilisticexpialidocious_unbroken_identifier_that_is_very_long_indeed";
  const ask = await createAsk(
    issue.key,
    {
      options: [
        {
          description:
            "Wrong grain: a publish is per engagement and a scorer setting is per engagement, so a per-model table repeats the same selection on every row and hides which engagement chose it.",
          label: matrix,
        },
        {
          description:
            "Cheapest; every new engagement needs an engineer to add its scorers, and the page grows one table per published result.",
          label: perResult,
        },
        { label: unbroken },
      ],
      question:
        "Slice 2, decision 5 — the endpoint report's severity table shape. Recommendation: the matrix — the selection is small by construction.",
    },
    session
  );
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}`);
    await setSheet(page, testInfo.project.name, true);
    const card = needsYouCards(page).getByTestId(`ask-${ask.id}`);
    await expect(card).toContainText("severity table shape");
    await expect(card.getByLabel("Ask a question back")).toBeVisible();
    await page.screenshot({
      path: testInfo.outputPath(`margin-long-options-${testInfo.project.name}.png`),
    });

    const options = card.getByRole("group", { name: "Answer options" });
    await expect(options.getByRole("radio")).toHaveCount(4);
    await expect(card).toBeVisible();
    const cardBox = await card.boundingBox();
    if (cardBox === null) throw new Error("the ask card has no layout box");
    const rows = await options.locator("label").all();
    expect(rows).toHaveLength(4);
    for (const row of rows) {
      const [box, textBox] = await Promise.all([
        row.boundingBox(),
        row.locator("> span").boundingBox(),
      ]);
      if (box === null || textBox === null) throw new Error("an option row has no layout box");
      expect(box.x + box.width).toBeLessThanOrEqual(cardBox.x + cardBox.width);
      expect(textBox.x + textBox.width).toBeLessThanOrEqual(box.x + box.width);
      expect(box.height).toBeLessThanOrEqual(Math.max(44, textBox.height + 26));
    }
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)
    ).toBe(true);

    await options.getByRole("radio", { name: /one small table per published result/ }).check();
    await card.getByRole("button", { exact: true, name: "Answer" }).click();
    await expect
      .poll(() => getAsk(ask.id))
      .toMatchObject({
        ask: { answer: { selected: [perResult], user: "alice" }, state: "answered" },
      });
  } finally {
    await alice.close();
  }
});

test("a comment a verified service token wrote names its service account in the margin", async ({
  browser,
}) => {
  await createProject({ key: "SVC", name: "Service" });
  const issue = await createIssue({
    project: "SVC",
    spec: "Rotate the projected token.",
    title: "Service-token attribution",
  });
  const comment = await createComment(
    issue.key,
    { anchor: { artifact: "spec", quote: "projected token" }, body: "Rotated it." },
    {
      actor: {
        id: "legion-worker-session",
        kind: "session",
        origin: { session_title: "Implementer" },
      },
      as: "agent",
    }
  );
  await setCommentAuthorService(comment.id, "system:serviceaccount:legion:legion-worker");
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/spec`);
    const thread = marginCard(page, comment.id);
    await thread.locator('button[aria-expanded="false"]').click();
    await expect(thread).toContainText("Implementer (as legion/legion-worker)");
  } finally {
    await alice.close();
  }
});

test("a browser reconnecting after an accept keeps the accepted text", async ({ browser }) => {
  await createProject({ key: "RCN", name: "Reconnect" });
  const issue = await createIssue({ project: "RCN", spec: initialMarkdown, title: "Reconnect" });
  const suggestion = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "brown" },
    body: "Suggested replacement.",
    suggestion: { replace_with: "red" },
  });
  if (suggestion.anchor === null) {
    throw new Error("the suggestion has no anchor");
  }
  const bob = await asUser(browser, "bob");
  try {
    const page = await bob.newPage();
    const transport = await documentTransport(page);
    await page.clock.install();
    await page.goto(`/issues/${issue.key}/spec`);
    const connected = connectedDot(page);
    await expect(connected).toHaveText("connected");
    await expect(markSpan(page, suggestion.anchor.mark_id)).not.toHaveCount(0);

    transport.hold();
    await transport.sever();
    await expect(connected).toHaveCount(0);
    await acceptSuggestion(suggestion.id, { login: "alice" });
    await expect
      .poll(async () => (await getArtifactText(issue.primary_artifact_id)).markdown)
      .toBe("The quick red fox\n");

    await transport.release();
    await page.clock.fastForward(RECONNECT_SPREAD_MS);
    await expect(connected).toHaveText("connected");
    await expect(documentEditor(page)).toHaveText("The quick red fox");
  } finally {
    await bob.close();
  }
});
