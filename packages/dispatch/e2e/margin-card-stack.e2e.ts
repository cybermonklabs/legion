/** @stack real two readers editing beside stacked decision and comment cards */
import { createComment, documentBase, editArtifact } from "./api";
import { READER, REQUIREMENTS, seedAskToday } from "./dashboard-seed";
import {
  barAction,
  composer,
  documentEditor,
  marginCard,
  openSpec,
  placeCaret,
  selectEditorQuote,
  selectEditorText,
} from "./editor";
import { viewportAt } from "./issue-page";
import { expandedState } from "./settled";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

test.use({ signedIn: READER });

const GAP = 8;
const SLACK = 0.001;
const DECISION_CARDS = 5;
const COMMENT_CARD = 'article[data-testid^="margin-comment-"]';

const GROWTH = ` It goes on${" and on".repeat(60)}.`;
const ADDED = "A new paragraph above the decisions.";
const OWN_COMMENT = "A comment that comes and goes.";

async function settledBoxes(page: Page): Promise<Box[]> {
  return page.getByTestId("margin-sheet").evaluate(async (margin) => {
    const painted = Promise.withResolvers<void>();
    requestAnimationFrame(() => requestAnimationFrame(() => painted.resolve()));
    await painted.promise;
    const boxes = Promise.withResolvers<Box[]>();
    const paint = new IntersectionObserver((cards) => {
      paint.disconnect();
      boxes.resolve(
        cards.map(({ boundingClientRect: { bottom, top }, target }) => ({
          bottom,
          id: target.getAttribute("data-margin-item") ?? "",
          region: target.closest("section[aria-label]")?.getAttribute("aria-label") ?? null,
          top,
        }))
      );
    });
    for (const card of margin.querySelectorAll("article[data-margin-item]")) paint.observe(card);
    return boxes.promise;
  });
}

interface Box {
  readonly bottom: number;
  readonly id: string;
  readonly region: string | null;
  readonly top: number;
}

function scope(
  boxes: readonly Box[],
  commentCount: number,
  orphans: readonly string[],
  at: string
): string[] {
  const found: string[] = [];
  const decisions = boxes.filter((box) => box.region === "Decisions");
  const comments = boxes.filter((box) => box.region === "Anchored comments");
  const discussion = boxes.filter((box) => box.region === "Discussion").map((box) => box.id);
  if (decisions.length !== DECISION_CARDS) {
    found.push(`${at}: expected ${DECISION_CARDS} decisions, saw ${decisions.length}`);
  }
  if (comments.length !== commentCount - orphans.length) {
    found.push(
      `${at}: expected ${commentCount - orphans.length} anchored comments, saw ${comments.length}`
    );
  }
  if (discussion.join(" ") !== orphans.join(" ")) {
    found.push(
      `${at}: expected [${orphans.join(", ")}] under Discussion, saw [${discussion.join(", ")}]`
    );
  }
  if (boxes.length !== DECISION_CARDS + commentCount) {
    found.push(`${at}: unexpected cards or regions`);
  }
  if (new Set(boxes.map((box) => box.id)).size !== boxes.length) {
    found.push(`${at}: duplicate card ids`);
  }
  for (const box of boxes) {
    if (box.id === "" || box.bottom <= box.top) found.push(`${at}: empty card ${box.id}`);
  }
  return found;
}

function overlaps(boxes: readonly Box[], at: string): string[] {
  const sorted = [...boxes].sort((a, b) => a.top - b.top);
  const found: string[] = [];
  let above: Box | undefined;
  for (const box of sorted) {
    if (above !== undefined && box.top < above.bottom + GAP - SLACK) {
      found.push(
        `${at}: ${box.id} (${box.region}) top ${box.top} is ${box.top - above.bottom} px below ${above.id} (${above.region}) bottom ${above.bottom}`
      );
    }
    if (above === undefined || box.bottom > above.bottom) above = box;
  }
  return found;
}

async function expectReachableControls(page: Page, commentCount: number): Promise<void> {
  const margin = page.getByTestId("margin-sheet");
  const decisions = margin.locator('article[data-margin-item^="decision:"]');
  const comments = margin.locator(COMMENT_CARD);
  const keep = decisions.getByRole("button", { exact: true, name: "Keep" });
  const change = decisions.getByRole("button", { exact: true, name: "Change" });
  await expect(decisions).toHaveCount(DECISION_CARDS);
  await expect(keep).toHaveCount(3);
  await expect(change).toHaveCount(3);
  await expect(comments).toHaveCount(commentCount);
  const controls = [...(await keep.all()), ...(await change.all())];
  for (const comment of await comments.all()) {
    const reply = comment
      .and(page.locator('[aria-expanded="false"]'))
      .getByRole("button", { expanded: false })
      .or(comment.getByRole("textbox", { name: "Reply" }));
    await expect(reply).toHaveCount(1);
    controls.push(reply);
  }
  for (const control of controls) {
    await control.click({ trial: true });
  }
}

test("the margin's decision and comment cards stay stacked through every change beside them", async ({
  browser,
  page,
}) => {
  test.setTimeout(240_000);
  const data = await seedAskToday();
  const anchored = [
    await createComment(data.key, {
      anchor: { artifact: "spec", quote: "Dashboard lists what waits" },
      body: "A comment on r1, beside its decisions.",
    }),
    await createComment(data.key, {
      anchor: { artifact: "spec", quote: "The list draws five items" },
      body: "A comment on r3, beside its decisions.",
    }),
    await createComment(data.key, {
      anchor: { artifact: "spec", quote: "The count above the list is the number" },
      body: "A comment on r4, beside its decisions.",
    }),
  ];
  const [replied, onR3] = anchored;
  if (replied === undefined || onR3 === undefined) throw new Error("no comment was seeded");
  await page.setViewportSize(viewportAt(1440));
  await openSpec(page, data.key, REQUIREMENTS.r1);
  const margin = page.getByTestId("margin-sheet");
  await expect(
    margin.getByRole("article", { name: `Decision: ${data.decisions.first.heading}` })
  ).toHaveCount(2);
  await expect(margin.locator('article[data-margin-item^="decision:"]')).toHaveCount(
    DECISION_CARDS
  );
  await expect(margin.locator(COMMENT_CARD)).toHaveCount(3);
  for (const comment of anchored) {
    await expect(marginCard(page, comment.id)).toBeVisible();
  }
  const bob = await asUser(browser, "bob");
  let orphans: readonly string[] = [];
  try {
    const other = await bob.newPage();
    await other.setViewportSize(viewportAt(1440));
    await openSpec(other, data.key, REQUIREMENTS.r1);

    const editor = documentEditor(page);
    const replyCard = marginCard(page, replied.id);
    const check = async (name: string, commentCount = anchored.length) => {
      await test.step(name, async () => {
        await expectReachableControls(page, commentCount);
        const boxes = await settledBoxes(page);
        expect(scope(boxes, commentCount, orphans, name)).toEqual([]);
        expect(overlaps(boxes, name)).toEqual([]);
      });
    };

    const grown = `${REQUIREMENTS.r1}${GROWTH}`;
    await placeCaret(other, "after", REQUIREMENTS.r1);
    await other.keyboard.insertText(GROWTH);
    await expect(editor).toContainText(grown);
    await check("paragraph grew");

    let typed = "";
    for (const character of "abcde") {
      await other.keyboard.type(character);
      typed += character;
      await expect(editor).toContainText(`${grown}${typed}`);
      await check(`typed ${character}`);
    }

    await selectEditorQuote(other, GROWTH.trim());
    await other.keyboard.press("Backspace");
    await expect(editor).not.toContainText("and on and on");
    await check("paragraph shrank");

    await other.keyboard.press("Enter");
    await other.keyboard.insertText(ADDED);
    await expect(editor).toContainText(ADDED);
    await check("paragraph added");

    await editArtifact(
      data.specArtifactId,
      {
        ops: [{ block: "r3", op: "delete" }],
        precondition: await documentBase(data.specArtifactId),
        summary: "Drop r3",
      },
      { login: "bob" }
    );
    orphans = [onR3.id];
    const orphan = margin
      .locator('section[aria-label="Discussion"]')
      .locator(`[data-margin-item="${onR3.id}"]`);
    await expect(orphan).toBeVisible();
    await expect(editor).not.toContainText(REQUIREMENTS.r3);
    await check("block with decisions deleted");

    await page.setViewportSize(viewportAt(1280));
    await check("window narrowed");
    await page.setViewportSize(viewportAt(1440));
    await check("window widened");

    await replyCard.getByRole("button", { expanded: false }).click();
    const reply = replyCard.getByRole("textbox", { name: "Reply" });
    await expect(reply).toBeVisible();
    await check("reply composer opened");
    await reply.press("Escape");
    await expect(reply).toHaveCount(0);
    await expect(replyCard.getByRole("button", { expanded: false })).toBeVisible();
    await check("reply composer closed");

    await documentEditor(page).locator(':scope > [data-block-id="r2"]').scrollIntoViewIfNeeded();
    await selectEditorText(page, "answered where it is drawn");
    await barAction(page, "Comment");
    const form = composer(page);
    await form.getByLabel("Comment", { exact: true }).fill(OWN_COMMENT);
    await form.getByRole("button", { exact: true, name: "Send" }).click();
    const added = margin.locator(COMMENT_CARD).filter({ hasText: OWN_COMMENT });
    await expect(added).toHaveCount(1);
    await check("comment card added", 4);
    if ((await expandedState("the new comment card", added)) === "shut") {
      await added.getByRole("button", { expanded: false }).click();
    }
    await added.getByRole("button", { exact: true, name: "Resolve" }).click();
    await expect(added).toHaveCount(0);
    await check("comment card removed");
    await orphan.getByRole("button", { expanded: false }).click();
    await expect(orphan.getByText("Text changed.")).toBeVisible();
  } finally {
    await bob.close();
  }
});
