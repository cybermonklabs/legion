/** @stack real two readers editing beside stacked decision and comment cards */
// Arm before each change, then read the card boxes on the first reader's page after two
// completed rendering frames and again after twenty. Watch every card's height from the change's
// arrival until none has changed for a second, reading every box again two completed frames after
// each height change. Then hit-test every Keep/Change and each comment's reply/open control.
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
    __marginWatch?: Watch;
  }
}

test.use({ signedIn: READER });

// CARD_GAP in card-stack.ts, allowing only floating-point measurement noise.
const GAP = 8;
const SLACK = 0.001;
const SETTLED_FRAME = 2;
const LATER_FRAME = 20;
const ARRIVAL_MS = 20_000;
// The heights a change moves have settled once none has changed for a second, and a height
// still changing five seconds after the change arrived fails the run.
const QUIET_MS = 1_000;
const HEIGHTS_MS = 5_000;
const DECISION_CARDS = 5;
const COMMENT_CARD = 'article[data-testid^="margin-comment-"]';

const GROWTH = ` It goes on${" and on".repeat(60)}.`;
const ADDED = "A new paragraph above the decisions.";
const OWN_COMMENT = "A comment that comes and goes.";

type Arrival =
  | {
      readonly kind: "text";
      readonly shown: boolean;
      readonly text: string;
      /** A comment card that must also stand under Discussion before the change has arrived. */
      readonly orphan?: string;
    }
  | { readonly kind: "viewport"; readonly height: number; readonly width: number }
  | { readonly card: string; readonly kind: "composer"; readonly open: boolean }
  | { readonly kind: "comment cards"; readonly count: number };

interface Box {
  readonly bottom: number;
  readonly id: string;
  readonly region: string | null;
  readonly top: number;
}

/** A card whose height differed from the height last seen for it. */
interface Resize {
  readonly from: number;
  readonly id: string;
  readonly to: number;
}

/** One rendering step in which a card's height changed, with every card's box read after the 2nd
 *  completed rendering frame from it. */
interface HeightChange {
  readonly atMs: number;
  readonly boxes: readonly Box[];
  readonly readAtMs: number;
  readonly resized: readonly Resize[];
}

interface Recording {
  readonly arrivedAfterMs: number;
  readonly arrivedAtMs: number;
  readonly changes: readonly HeightChange[];
  readonly later: readonly Box[];
  readonly laterAtMs: number;
  readonly quietAtMs: number;
  readonly settled: readonly Box[];
  readonly settledAtMs: number;
}

interface StepRecord extends Recording {
  readonly covered: readonly string[];
  readonly overlaps: readonly string[];
  readonly scope: readonly string[];
  readonly step: string;
}

/** What stopping a watch answers: the height changes it saw after its recording resolved, each
 *  with its read, and why it failed, if it did. */
interface Watched {
  readonly changes: readonly HeightChange[];
  readonly failure: string | undefined;
}

/** The height watch of one change, from the change's arrival until the step stops it after the
 *  control hit-tests. */
interface Watch {
  /** Why the watch failed: a card's height changed `HEIGHTS_MS` or more after the arrival. */
  failure: string | undefined;
  /** The box reads not yet made, each due two completed rendering frames after its change. */
  readonly reading: Set<Promise<void>>;
  /** Resolves once frame twenty is read, no card's height has changed for `QUIET_MS` and each
   *  change's read is made. */
  readonly recording: Promise<Recording>;
  /** How many height changes the watch has seen. */
  seen: number;
  stop(): Promise<Watched>;
}

/** A task after rAF reads the completed frame, not the layout that preceded its paint. From the
 *  change's arrival, the recorder also watches every card's height and reads every card's box
 *  again two completed frames after each height change. */
function arm(page: Page, arrival: Arrival): Promise<void> {
  return page.evaluate(
    ({ arrival, arrivalMs, commentCard, heightsMs, laterFrame, quietMs, settledFrame }) => {
      const margin = document.querySelector('[data-testid="margin-sheet"]');
      if (margin === null) throw new Error("the page draws no margin");
      const arrived = (): boolean => {
        switch (arrival.kind) {
          case "text": {
            const editor = document.querySelector('[role="textbox"][aria-label="Document editor"]');
            const orphaned =
              arrival.orphan === undefined ||
              margin.querySelector(
                `section[aria-label="Discussion"] [data-margin-item="${CSS.escape(arrival.orphan)}"]`
              ) !== null;
            return (editor?.textContent ?? "").includes(arrival.text) === arrival.shown && orphaned;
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
      const completedFrame = (): Promise<void> => {
        const drawn = Promise.withResolvers<void>();
        requestAnimationFrame(() => setTimeout(drawn.resolve, 0));
        return drawn.promise;
      };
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
      // Each watched card's height when last seen, and every height change read so far.
      const heights = new Map<Element, number>();
      const changes: HeightChange[] = [];
      const resizes = new ResizeObserver(resized);
      // A card is watched from the height it has when first seen, and the resize observer's first
      // notification for it is compared with that height, so observing it is no change. A card
      // that leaves the margin is watched no more.
      const track = (): void => {
        for (const card of heights.keys()) {
          if (margin.contains(card)) continue;
          heights.delete(card);
          resizes.unobserve(card);
        }
        for (const card of margin.querySelectorAll("article[data-margin-item]")) {
          if (heights.has(card)) continue;
          heights.set(card, card.getBoundingClientRect().height);
          resizes.observe(card, { box: "border-box" });
        }
      };
      const added = new MutationObserver(track);
      const watchHeights = (): void => {
        track();
        added.observe(margin, { childList: true, subtree: true });
      };
      let arrivedAtMs = 0;
      let changedAtMs = 0;
      let recordedChanges = 0;
      // The cards resized in the rendering step running now, while that step's change is open.
      let resizing: Resize[] | undefined;
      const watch: Watch = {
        failure: undefined,
        reading: new Set<Promise<void>>(),
        recording: recorded.promise,
        seen: 0,
        stop,
      };
      function finish(): void {
        done = true;
        clearTimeout(deadline);
        observer.disconnect();
        window.removeEventListener("resize", check);
      }
      function check(): void {
        if (done || !arrived()) return;
        finish();
        arrivedAtMs = performance.now();
        changedAtMs = arrivedAtMs;
        watchHeights();
        void (async () => {
          let settled: Box[] = [];
          let settledAtMs = 0;
          for (let count = 1; count <= laterFrame; count += 1) {
            await completedFrame();
            if (count === settledFrame) {
              settled = read();
              settledAtMs = performance.now();
            }
          }
          const later = read();
          const laterAtMs = performance.now();
          // Heights have settled once none changed for quietMs and each change's read is made.
          for (;;) {
            if (watch.failure !== undefined) return;
            const stillFor = performance.now() - changedAtMs;
            if (stillFor < quietMs) {
              const quiet = Promise.withResolvers<void>();
              setTimeout(quiet.resolve, quietMs - stillFor);
              await quiet.promise;
            } else if (watch.reading.size > 0) {
              await Promise.all(watch.reading);
            } else {
              break;
            }
          }
          recordedChanges = changes.length;
          recorded.resolve({
            arrivedAfterMs: arrivedAtMs - armedAt,
            arrivedAtMs,
            changes: changes.slice(),
            later,
            laterAtMs,
            quietAtMs: performance.now(),
            settled,
            settledAtMs,
          });
        })();
      }
      function resized(entries: readonly ResizeObserverEntry[]): void {
        for (const entry of entries) {
          if (watch.failure !== undefined) return;
          const last = heights.get(entry.target);
          const height = entry.target.getBoundingClientRect().height;
          if (last === undefined || height === last) continue;
          heights.set(entry.target, height);
          (resizing ?? changed()).push({
            from: last,
            id: entry.target.getAttribute("data-margin-item") ?? "",
            to: height,
          });
        }
      }
      /** Opens the height change of the rendering step running now, and reads every card's box
       *  after the 2nd completed rendering frame from it. */
      function changed(): Resize[] {
        const atMs = performance.now();
        const sizes: Resize[] = [];
        if (atMs - arrivedAtMs >= heightsMs) {
          fail(
            `heights still changed ${Math.round(atMs - arrivedAtMs)} ms after the change arrived: ${JSON.stringify(arrival)}`
          );
          return sizes;
        }
        changedAtMs = atMs;
        resizing = sizes;
        watch.seen += 1;
        const due = Promise.withResolvers<void>();
        watch.reading.add(due.promise);
        void (async () => {
          const stepped = Promise.withResolvers<void>();
          requestAnimationFrame(() => {
            // This runs in the next rendering step, so the step that saw this change has ended.
            if (resizing === sizes) resizing = undefined;
            setTimeout(stepped.resolve, 0);
          });
          await stepped.promise;
          await completedFrame();
          changes.push({ atMs, boxes: read(), readAtMs: performance.now(), resized: sizes });
          watch.reading.delete(due.promise);
          due.resolve();
        })();
        return sizes;
      }
      function fail(why: string): void {
        watch.failure = why;
        unwatch();
        recorded.reject(new Error(why));
      }
      function unwatch(): void {
        resizes.disconnect();
        added.disconnect();
      }
      async function stop(): Promise<Watched> {
        unwatch();
        await Promise.all(watch.reading);
        return { changes: changes.slice(recordedChanges), failure: watch.failure };
      }
      observer.observe(document.body, {
        attributes: true,
        characterData: true,
        childList: true,
        subtree: true,
      });
      // A viewport the page lays out again changes no node: the resize event sees it.
      window.addEventListener("resize", check);
      window.__marginWatch = watch;
    },
    {
      arrival,
      arrivalMs: ARRIVAL_MS,
      commentCard: COMMENT_CARD,
      heightsMs: HEIGHTS_MS,
      laterFrame: LATER_FRAME,
      quietMs: QUIET_MS,
      settledFrame: SETTLED_FRAME,
    }
  );
}

/** Missing or hidden cards must fail, rather than leave an empty geometry check. `commentCount`
 *  counts every comment card; `orphans` names the ones whose anchor names no block, which the
 *  margin draws under Discussion rather than beside the text. */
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

/** Each height change's read, held to the gap rule and named by its time after arrival. */
function changeOverlaps(changes: readonly HeightChange[], arrivedAtMs: number): string[] {
  return changes.flatMap((change) => {
    const afterMs = Math.round(change.atMs - arrivedAtMs);
    return overlaps(change.boxes, `height change at ${afterMs} ms`);
  });
}

/** Scroll each control into view and hit-test its centre once the change's heights settled, in a
 *  task after a completed rendering frame. A hit-test made less than two completed frames after a
 *  height change is made again two completed frames after that change. */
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
  // The comment count above waited for every card, so one read lists them all.
  for (const comment of await comments.all()) {
    const reply = comment
      .locator(':scope > button[aria-expanded="false"]')
      .or(comment.getByRole("textbox", { name: "Reply" }));
    await expect(reply).toHaveCount(1);
    controls.push(reply);
  }
  const covered: string[] = [];
  for (const control of controls) {
    // The page hit-tests again two frames after each height change, so this answer is settled.
    const cover = await control.evaluate(async (element) => {
      const watch = window.__marginWatch;
      if (watch === undefined) throw new Error("no height watch is armed");
      const completedFrame = (): Promise<void> => {
        const drawn = Promise.withResolvers<void>();
        requestAnimationFrame(() => setTimeout(drawn.resolve, 0));
        return drawn.promise;
      };
      const card = element.closest("article[data-margin-item]")?.getAttribute("data-margin-item");
      const name = element.getAttribute("aria-label") ?? element.textContent?.trim().slice(0, 40);
      element.scrollIntoView({ block: "center" });
      await completedFrame();
      for (;;) {
        const seen = watch.seen;
        const fresh = watch.reading.size > 0;
        const box = element.getBoundingClientRect();
        const top = document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2);
        const shown = box.width > 0 && box.height > 0 && top !== null && element.contains(top);
        const over =
          top?.closest("article[data-margin-item]")?.getAttribute("data-margin-item") ??
          top?.tagName ??
          "nothing";
        const answer = shown ? null : `${name} of ${card} is under ${over}`;
        // A resize observer reports a height this layout changed only at the next rendering step.
        await completedFrame();
        if (watch.failure !== undefined) throw new Error(watch.failure);
        if (!fresh && watch.seen === seen) return answer;
        // Each pending box read is due two completed frames after its height change.
        await Promise.all(watch.reading);
      }
    });
    if (cover !== null) covered.push(cover);
  }
  return covered;
}

// SLOW(>=2s): two live readers, fifteen changes, and a second of still card heights per change.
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
  const steps: StepRecord[] = [];
  let commentCount = anchored.length;
  let orphans: readonly string[] = [];
  try {
    const other = await bob.newPage();
    await other.setViewportSize(viewportAt(1440));
    await openSpec(other, data.key, REQUIREMENTS.r1);

    // Keep geometry even when a later control assertion fails.
    const step = async (name: string, arrival: Arrival, change: () => Promise<unknown>) => {
      await arm(page, arrival);
      await change();
      // The armed recording resolves only after frame twenty and a quiet second, so it is final.
      const seen = await page.evaluate(() => window.__marginWatch?.recording);
      if (seen === undefined) throw new Error(`no recorder was armed for ${name}`);
      if (arrival.kind === "comment cards") commentCount = arrival.count;
      const changes = [...seen.changes];
      const covered: string[] = [];
      const found = [
        ...overlaps(seen.settled, "settled"),
        ...overlaps(seen.later, "later"),
        ...changeOverlaps(seen.changes, seen.arrivedAtMs),
      ];
      steps.push({
        ...seen,
        changes,
        covered,
        overlaps: found,
        scope: [
          ...scope(seen.settled, commentCount, orphans, "settled"),
          ...scope(seen.later, commentCount, orphans, "later"),
        ],
        step: name,
      });
      covered.push(...(await coveredControls(page, commentCount)));
      // Stopping the watch waits for each pending box read, so its answer lists every change.
      const watched = await page.evaluate(() => window.__marginWatch?.stop());
      if (watched === undefined) throw new Error(`no height watch was armed for ${name}`);
      changes.push(...watched.changes);
      found.push(...changeOverlaps(watched.changes, seen.arrivedAtMs));
      if (watched.failure !== undefined) throw new Error(watched.failure);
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
    // Deleting r3 orphans the comment on it, and with no block holding r3's id its anchor names no
    // block (spec R3), so the margin draws that card under Discussion, not beside the decisions.
    orphans = [onR3.id];
    await step(
      "block with decisions deleted",
      { kind: "text", orphan: onR3.id, shown: false, text: REQUIREMENTS.r3 },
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
    const orphan = margin
      .locator('section[aria-label="Discussion"]')
      .locator(`[data-margin-item="${onR3.id}"]`);
    await orphan.getByRole("button", { expanded: false }).click();
    await expect(orphan.getByText("Text changed.")).toBeVisible();
  } finally {
    await bob.close();
    await writeFile(testInfo.outputPath("margin-stack.json"), JSON.stringify(steps, null, 2));
  }
  expect(steps.flatMap((one) => one.scope.map((found) => `${one.step}: ${found}`))).toEqual([]);
  expect(steps.flatMap((one) => one.overlaps.map((found) => `${one.step}: ${found}`))).toEqual([]);
  expect(steps.flatMap((one) => one.covered.map((found) => `${one.step}: ${found}`))).toEqual([]);
});
