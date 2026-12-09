/** @stack real two readers editing beside stacked decision and comment cards */
// Arm before each change, then read the card boxes on the first reader's page after two
// completed rendering frames and again after twenty. Check every Keep/Change and each comment's
// reply/open control.
import { writeFile } from "node:fs/promises";

import { createComment, editArtifact } from "./api";
import { mainHolds, READER, REQUIREMENTS, seedAskToday } from "./dashboard-seed";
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

declare global {
  interface Window {
    __marginRecording?: Promise<Recording>;
  }
}

test.use({ signedIn: READER });

// CARD_GAP in card-stack.ts, allowing only floating-point measurement noise.
const GAP = 8;
const SLACK = 0.001;
const SETTLED_FRAME = 2;
const LATER_FRAME = 20;
const ARRIVAL_MS = 20_000;
const DECISION_CARDS = 5;
const COMMENT_CARD = 'article[data-testid^="margin-comment-"]';

const GROWTH = ` It goes on${" and on".repeat(60)}.`;
const ADDED = "A new paragraph above the decisions.";
const OWN_COMMENT = "A comment that comes and goes.";

type Arrival =
  | { readonly kind: "text"; readonly shown: boolean; readonly text: string }
  | { readonly kind: "viewport"; readonly height: number; readonly width: number }
  | { readonly card: string; readonly kind: "composer"; readonly open: boolean }
  | { readonly kind: "comment cards"; readonly count: number };

interface Box {
  readonly bottom: number;
  readonly id: string;
  readonly region: string | null;
  readonly top: number;
}

interface Recording {
  readonly arrivedAfterMs: number;
  readonly arrivedAtMs: number;
  readonly later: readonly Box[];
  readonly laterAtMs: number;
  readonly settled: readonly Box[];
  readonly settledAtMs: number;
}

interface StepRecord extends Recording {
  readonly covered: readonly string[];
  readonly overlaps: readonly string[];
  readonly scope: readonly string[];
  readonly step: string;
}

/** A task after rAF reads the completed frame, not the layout that preceded its paint. */
function arm(page: Page, arrival: Arrival): Promise<void> {
  return page.evaluate(
    ({ arrival, arrivalMs, commentCard, laterFrame, settledFrame }) => {
      const margin = document.querySelector('[data-testid="margin-sheet"]');
      if (margin === null) throw new Error("the page draws no margin");
      const arrived = (): boolean => {
        switch (arrival.kind) {
          case "text": {
            const editor = document.querySelector('[role="textbox"][aria-label="Document editor"]');
            return (editor?.textContent ?? "").includes(arrival.text) === arrival.shown;
          }
          case "viewport":
            return window.innerWidth === arrival.width && window.innerHeight === arrival.height;
          case "composer":
            return (
              (margin.querySelector(
                `[data-margin-item="${CSS.escape(arrival.card)}"] form[aria-label="Comment composer"]`
              ) !==
                null) ===
              arrival.open
            );
          case "comment cards":
            return margin.querySelectorAll(commentCard).length === arrival.count;
        }
      };
      const read = (): Box[] =>
        [...margin.querySelectorAll<HTMLElement>("article[data-margin-item]")].map((card) => {
          const box = card.getBoundingClientRect();
          return {
            bottom: box.bottom,
            id: card.dataset.marginItem ?? "",
            region: card.closest("section[aria-label]")?.getAttribute("aria-label") ?? null,
            top: box.top,
          };
        });
      if (arrived()) {
        throw new Error(`the change already reached the page: ${JSON.stringify(arrival)}`);
      }
      const armedAt = performance.now();
      const recorded = Promise.withResolvers<Recording>();
      let done = false;
      const observer = new MutationObserver(() => check());
      const deadline = setTimeout(() => {
        finish();
        recorded.reject(new Error(`the change never reached the page: ${JSON.stringify(arrival)}`));
      }, arrivalMs);
      function finish(): void {
        done = true;
        clearTimeout(deadline);
        observer.disconnect();
        window.removeEventListener("resize", check);
      }
      function check(): void {
        if (done || !arrived()) return;
        finish();
        const arrivedAtMs = performance.now();
        void (async () => {
          let settled: Box[] = [];
          let settledAtMs = 0;
          for (let count = 1; count <= laterFrame; count += 1) {
            const drawn = Promise.withResolvers<void>();
            requestAnimationFrame(() => setTimeout(drawn.resolve, 0));
            await drawn.promise;
            if (count === settledFrame) {
              settled = read();
              settledAtMs = performance.now();
            }
          }
          recorded.resolve({
            arrivedAfterMs: arrivedAtMs - armedAt,
            arrivedAtMs,
            later: read(),
            laterAtMs: performance.now(),
            settled,
            settledAtMs,
          });
        })();
      }
      observer.observe(document.body, {
        attributes: true,
        characterData: true,
        childList: true,
        subtree: true,
      });
      // A viewport the page lays out again changes no node: the resize event sees it.
      window.addEventListener("resize", check);
      window.__marginRecording = recorded.promise;
    },
    {
      arrival,
      arrivalMs: ARRIVAL_MS,
      commentCard: COMMENT_CARD,
      laterFrame: LATER_FRAME,
      settledFrame: SETTLED_FRAME,
    }
  );
}

/** Missing or hidden cards must fail, rather than leave an empty geometry check. */
function scope(boxes: readonly Box[], commentCount: number, at: string): string[] {
  const found: string[] = [];
  const decisions = boxes.filter((box) => box.region === "Decisions");
  const comments = boxes.filter((box) => box.region === "Anchored comments");
  if (decisions.length !== DECISION_CARDS) {
    found.push(`${at}: expected ${DECISION_CARDS} decisions, saw ${decisions.length}`);
  }
  if (comments.length !== commentCount) {
    found.push(`${at}: expected ${commentCount} anchored comments, saw ${comments.length}`);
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

/** Scroll each control into view and hit-test its centre after the geometry samples. */
async function coveredControls(page: Page, commentCount: number): Promise<string[]> {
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
      .locator(':scope > button[aria-expanded="false"]')
      .or(comment.getByRole("textbox", { name: "Reply" }));
    await expect(reply).toHaveCount(1);
    controls.push(reply);
  }
  const covered: string[] = [];
  for (const control of controls) {
    const cover = await control.evaluate(async (element) => {
      element.scrollIntoView({ block: "center" });
      const drawn = Promise.withResolvers<void>();
      requestAnimationFrame(() => drawn.resolve());
      await drawn.promise;
      const box = element.getBoundingClientRect();
      const top = document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2);
      if (box.width > 0 && box.height > 0 && top !== null && element.contains(top)) return null;
      const card = element.closest("article[data-margin-item]")?.getAttribute("data-margin-item");
      const over =
        top?.closest("article[data-margin-item]")?.getAttribute("data-margin-item") ??
        top?.tagName ??
        "nothing";
      const name = element.getAttribute("aria-label") ?? element.textContent?.trim().slice(0, 40);
      return `${name} of ${card} is under ${over}`;
    });
    if (cover !== null) covered.push(cover);
  }
  return covered;
}

// SLOW(>=2s): two live readers, fifteen changes, and twenty rendering frames per change.
test("the margin's decision and comment cards stay stacked through every change beside them", async ({
  browser,
  page,
}, testInfo) => {
  test.setTimeout(240_000);
  const data = await seedAskToday(await mainHolds());
  // Each quote stands once in the spec: the decisions' own words repeat parts of r3.
  // The anchored comments are seeded one at a time, in this order. Each holds its transaction
  // across the document work that stamps its mark, so concurrent ones queue on the server's
  // connection pool instead of overlapping.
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
  const [replied] = anchored;
  if (replied === undefined) throw new Error("no comment was seeded");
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
  const steps: StepRecord[] = [];
  let commentCount = anchored.length;
  try {
    const other = await bob.newPage();
    await other.setViewportSize(viewportAt(1440));
    await openSpec(other, data.key, REQUIREMENTS.r1);

    // Keep geometry even when a later control assertion fails.
    const step = async (name: string, arrival: Arrival, change: () => Promise<unknown>) => {
      await arm(page, arrival);
      await change();
      const seen = await page.evaluate(() => window.__marginRecording);
      if (seen === undefined) throw new Error(`no recorder was armed for ${name}`);
      if (arrival.kind === "comment cards") commentCount = arrival.count;
      const covered: string[] = [];
      steps.push({
        ...seen,
        covered,
        overlaps: [...overlaps(seen.settled, "settled"), ...overlaps(seen.later, "later")],
        scope: [
          ...scope(seen.settled, commentCount, "settled"),
          ...scope(seen.later, commentCount, "later"),
        ],
        step: name,
      });
      covered.push(...(await coveredControls(page, commentCount)));
    };

    const grown = `${REQUIREMENTS.r1}${GROWTH}`;
    await step("grown", { kind: "text", shown: true, text: grown }, async () => {
      await placeCaret(other, "after", REQUIREMENTS.r1);
      await other.keyboard.insertText(GROWTH);
    });
    let typed = "";
    for (const character of "abcde") {
      typed += character;
      await step(
        `typed ${character}`,
        { kind: "text", shown: true, text: `${grown}${typed}` },
        () => other.keyboard.type(character)
      );
    }
    await step("shrunk", { kind: "text", shown: false, text: "and on and on" }, async () => {
      await selectEditorQuote(other, GROWTH.trim());
      await other.keyboard.press("Backspace");
    });
    await step("block added", { kind: "text", shown: true, text: ADDED }, async () => {
      await other.keyboard.press("Enter");
      await other.keyboard.insertText(ADDED);
    });
    await step(
      "block with decisions deleted",
      { kind: "text", shown: false, text: REQUIREMENTS.r3 },
      () =>
        editArtifact(
          data.specArtifactId,
          { ops: [{ block: "r3", op: "delete" }], summary: "Drop r3" },
          { login: "bob" }
        )
    );
    await step("window narrowed", { kind: "viewport", ...viewportAt(1280) }, () =>
      page.setViewportSize(viewportAt(1280))
    );
    await step("window widened", { kind: "viewport", ...viewportAt(1440) }, () =>
      page.setViewportSize(viewportAt(1440))
    );
    await step("reply composer opened", { card: replied.id, kind: "composer", open: true }, () =>
      marginCard(page, replied.id).getByRole("button", { expanded: false }).click()
    );
    await step(
      "reply composer closed",
      { card: replied.id, kind: "composer", open: false },
      async () => {
        await marginCard(page, replied.id).getByRole("textbox", { name: "Reply" }).focus();
        await page.keyboard.press("Escape");
      }
    );
    await documentEditor(page).locator(':scope > [data-block-id="r2"]').scrollIntoViewIfNeeded();
    await selectEditorText(page, "answered where it is drawn");
    await barAction(page, "Comment");
    const form = composer(page);
    await form.getByLabel("Comment", { exact: true }).fill(OWN_COMMENT);
    await step("comment card added", { count: 4, kind: "comment cards" }, () =>
      form.getByRole("button", { exact: true, name: "Send" }).click()
    );
    const added = margin.locator(COMMENT_CARD).filter({ hasText: OWN_COMMENT });
    await expect(added).toHaveCount(1);
    if ((await expandedState("the new comment card", added)) === "shut") {
      await added.getByRole("button", { expanded: false }).click();
    }
    await step("comment card removed", { count: 3, kind: "comment cards" }, () =>
      added.getByRole("button", { exact: true, name: "Resolve" }).click()
    );
  } finally {
    await bob.close();
    await writeFile(testInfo.outputPath("margin-stack.json"), JSON.stringify(steps, null, 2));
  }
  expect(steps.flatMap((one) => one.scope.map((found) => `${one.step}: ${found}`))).toEqual([]);
  expect(steps.flatMap((one) => one.overlaps.map((found) => `${one.step}: ${found}`))).toEqual([]);
  expect(steps.flatMap((one) => one.covered.map((found) => `${one.step}: ${found}`))).toEqual([]);
});
