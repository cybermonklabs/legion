/** @stack real
 *  Another session closes and reopens the issue through the server, and the live feed draws the
 *  ask's answer form again. */
import type { JSHandle, Page } from "@playwright/test";

import { createAsk, createComment, createIssue, createProject, patchIssue } from "./api";
import { nextFrames } from "./frames";
import { onBody } from "./keyboard-issue";
import { settledScrollTop, withoutScrollAnchoring } from "./mermaid-helpers";
import { expect, test } from "./test";
import { asUser } from "./users";

const QUESTION_DRAFT = "Can we try the smaller batch first?";

/** Newer comments than the ask, so the ask is the oldest card, at the foot of the Conversation,
 *  and the page overflows the viewport in every state the row passes through. */
const NEWER_COMMENTS = 20;

/** How far below the follow's first placement the reader scrolls: past the newest card, so
 *  `Jump to latest` shows, and well clear of the placement the follow would keep. */
const READER_BELOW_FOLLOW = 700;

/** The issue header's height while the issue is closed is 76 px more than while it is open (236
 *  px against 160 px at 1440 px, Job e2e-rows-p7p2z). The fixture reserves more than either, so
 *  the close and the reopen move nothing below the header, and no anchoring has a shift to
 *  answer. */
const RESERVED_HEADER = 320;

/** Records each scroll call the page makes from its first script on, with the window's offset
 *  before it, so a stage can say what moved the page. Each call still runs. */
async function recordScrollCalls(page: Page): Promise<void> {
  await page.addInitScript(() => {
    const calls: unknown[] = [];
    Object.assign(window, { __testerAskBackScrollCalls: calls });
    const note = (fn: string, args: unknown[]) =>
      calls.push({
        args: JSON.stringify(args).slice(0, 120),
        fn,
        stack: (new Error().stack ?? "").split("\n").slice(2, 12).join(" | ").slice(0, 1200),
        y: window.scrollY,
      });
    const windowBy = window.scrollBy.bind(window);
    const windowTo = window.scrollTo.bind(window);
    window.scrollBy = ((...args: unknown[]) => {
      note("window.scrollBy", args);
      return (windowBy as (...a: unknown[]) => void)(...args);
    }) as typeof window.scrollBy;
    window.scrollTo = ((...args: unknown[]) => {
      note("window.scrollTo", args);
      return (windowTo as (...a: unknown[]) => void)(...args);
    }) as typeof window.scrollTo;
    for (const name of ["scrollIntoView", "scrollTo", "scrollBy"] as const) {
      const original = Element.prototype[name] as (...a: unknown[]) => void;
      Object.defineProperty(Element.prototype, name, {
        configurable: true,
        value(this: Element, ...args: unknown[]) {
          note(`${name} ${this.tagName}`, args);
          return original.apply(this, args);
        },
        writable: true,
      });
    }
  });
}

/** Every element of `page` that scrolls, other than the document's own scroller, which carries
 *  the Conversation at this width: held, so a later read reads the same elements. */
function otherScrollingBoxes(page: Page): Promise<JSHandle<Element[]>> {
  return page.evaluateHandle(() =>
    Array.from(document.querySelectorAll("*")).filter((element) => {
      if (
        element === document.scrollingElement ||
        element === document.documentElement ||
        element === document.body
      ) {
        return false;
      }
      const tall = element.scrollHeight > element.clientHeight;
      const wide = element.scrollWidth > element.clientWidth;
      if (!tall && !wide) return false;
      const style = getComputedStyle(element);
      return (tall && style.overflowY !== "visible") || (wide && style.overflowX !== "visible");
    })
  );
}

/** The viewport top of the Conversation card whose `data-turn` is `turnKey`. */
function rowTop(page: Page, turnKey: string): Promise<number | null> {
  return page.evaluate(
    (key) => document.querySelector(`[data-turn="${key}"]`)?.getBoundingClientRect().top ?? null,
    turnKey
  );
}

/** Where the page stands at one stage of the row, with the scroll calls made since the last
 *  stage. */
async function stage(page: Page, name: string, askId: string) {
  const at = await page.evaluate((id) => {
    const record = "__testerAskBackScrollCalls" in window ? window.__testerAskBackScrollCalls : [];
    const calls = Array.isArray(record) ? record.splice(0) : [];
    const composer = document.querySelector('[aria-label="Comment composer"]');
    return {
      askTop:
        document.querySelector(`[data-turn="ask:${id}"]`)?.getBoundingClientRect().top ?? null,
      calls,
      composer: composer?.getBoundingClientRect().height ?? null,
      header:
        document.querySelector('[data-testid="issue-header"]')?.getBoundingClientRect().height ??
        null,
      range: document.documentElement.scrollHeight - window.innerHeight,
      scrollY: window.scrollY,
    };
  }, askId);
  console.log(`TESTER-ASKBACK-STAGE ${test.info().project.name} ${name} ${JSON.stringify(at)}`);
  return at;
}

// SLOW(>=2s): keep a question-shaped choice across another session's close and reopen of its issue.
test("tester probe reopening an ask after an unrelated live focus loss leaves focus on the body and scrolls nothing @webkit", async ({
  browser,
}, testInfo) => {
  // The row writes twenty comments one at a time, so their order is fixed, and waits for two live
  // changes of the issue: in WebKit that can take longer than the default 60 s.
  test.setTimeout(120_000);
  await createProject({ key: "QRMT", name: "Ask back remount probe" });
  const issue = await createIssue({
    assignee: "alice",
    project: "QRMT",
    title: "The question choice survives an external close",
  });
  const ask = await createAsk(
    issue.key,
    { question: "Describe the batch size." },
    {
      actor: { id: "tester-question-choice-asker", kind: "session" },
      as: "agent",
    }
  );
  expect(ask).toMatchObject({ state: "open", waiting_on_person: "alice" });
  for (let n = 1; n <= NEWER_COMMENTS; n += 1) {
    await createComment(issue.key, {
      body: `Newer note ${n}. The batch planner keeps every run's settings beside its results, so a later reader can compare two runs without asking which flags the first one used. This sentence is here so that each card takes several lines.`,
    });
  }
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await recordScrollCalls(page);
    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto(`/issues/${issue.key}/conversation`);
    const conversation = page.getByRole("tabpanel", { name: "Conversation", exact: true });
    await expect(conversation).toBeVisible();
    // Only the Conversation's own anchor (`ViewportAnchor`) keeps the reader's place below, as in
    // a browser with no scroll anchoring, and the header's growth on the close is taken up by its
    // reserved height rather than moving the cards.
    await withoutScrollAnchoring(page);
    await page.addStyleTag({
      content: `[data-testid="issue-header"] { min-height: ${RESERVED_HEADER}px !important; }`,
    });
    const turn = conversation.locator(`[data-turn="ask:${ask.id}"]`);
    await expect(turn).toContainText("Describe the batch size.");
    const turns = conversation.locator("[data-turn]");
    await expect(turns.first()).toContainText(`Newer note ${NEWER_COMMENTS}.`);
    await expect(turns.last(), "the ask is not the oldest card").toHaveAttribute(
      "data-turn",
      `ask:${ask.id}`
    );
    const followed = await settledScrollTop(page);

    const answer = turn.locator("[data-ask-answer]");
    await expect(answer).toBeVisible();
    await answer.fill(QUESTION_DRAFT);
    await expect(answer).toBeFocused();
    await expect(answer).toHaveValue(QUESTION_DRAFT);
    await page.keyboard.press("ControlOrMeta+Enter");
    const askBack = turn.getByRole("button", { name: "Ask back instead", exact: true });
    await expect(
      turn.getByRole("group", { name: "Your answer reads as a question", exact: true })
    ).toBeVisible();
    await expect(askBack).toBeVisible();
    await expect(askBack).toBeFocused();

    // The reader has left the ask before the close. That close removes this unrelated control.
    const header = page.getByTestId("issue-header");
    const editTitle = header.getByRole("button", { name: "Edit title", exact: true });
    await expect(editTitle).toBeVisible();
    await editTitle.focus();
    await expect(editTitle).toBeFocused();
    await page.keyboard.press("Tab");
    await page.keyboard.press("Shift+Tab");
    await expect(
      editTitle,
      "the reader's Tab sequence did not return to the title control"
    ).toBeFocused();

    // The reader then scrolls up the Conversation, off the newest card and above the ask, with
    // the wheel, which moves no focus.
    const list = conversation.getByRole("list", { name: "Conversation turns", exact: true });
    const box = await list.boundingBox();
    expect(box, "the Conversation's list has no box").not.toBeNull();
    const target = followed + READER_BELOW_FOLLOW;
    await page.mouse.move((box?.x ?? 0) + 40, 700);
    await page.mouse.wheel(0, target - (await page.evaluate(() => window.scrollY)));
    const readerAt = await settledScrollTop(page);
    await expect(editTitle, "the reader's scroll moved the focus").toBeFocused();
    const jump = page.getByTestId("jump-to-latest");
    await expect(jump, "the reader's place still follows the newest card").toBeVisible();
    // The reader's hand rests on a card in the middle of the screen: that card is the reader's
    // own row, which the Conversation's anchor keeps in place (`ViewportAnchor`). A point in the
    // gap between two cards would name none.
    const held = await page.evaluate((askKey) => {
      // The sticky header and composer cover the top of the screen: a card under them is not
      // where the reader's hand can rest.
      const covered = Math.max(
        document.querySelector('[aria-label="Comment composer"]')?.getBoundingClientRect().bottom ??
          0,
        document.querySelector('[data-testid="issue-header"]')?.getBoundingClientRect().bottom ?? 0
      );
      const middle = (covered + window.innerHeight) / 2;
      const placed = Array.from(document.querySelectorAll<HTMLElement>("[data-turn]"))
        .filter(
          (card) =>
            card.parentElement?.closest("[data-turn]") === null &&
            card.getAttribute("data-turn") !== askKey
        )
        .map((card) => {
          const rect = card.getBoundingClientRect();
          const top = Math.max(rect.top, covered);
          const bottom = Math.min(rect.bottom, window.innerHeight);
          return { bottom, card, left: rect.left, top };
        })
        .filter(({ bottom, top }) => bottom - top > 60)
        .sort(
          (one, other) =>
            Math.abs((one.top + one.bottom) / 2 - middle) -
            Math.abs((other.top + other.bottom) / 2 - middle)
        );
      const nearest = placed[0];
      if (nearest === undefined) return null;
      return {
        key: nearest.card.getAttribute("data-turn") ?? "",
        x: nearest.left + 24,
        y: Math.round((nearest.top + nearest.bottom) / 2),
      };
    }, `ask:${ask.id}`);
    expect(held, "no Conversation card stands in the middle of the screen").not.toBeNull();
    const pointer = { x: held?.x ?? 0, y: held?.y ?? 0 };
    const rowKey = held?.key ?? "";
    await page.mouse.move(pointer.x, pointer.y);
    await expect(editTitle, "the pointer's move moved the focus").toBeFocused();
    const placed = await stage(page, "S1-reader-placed", ask.id);
    expect(
      readerAt,
      "the reader stands at the follow's own placement, where the follow keeps them"
    ).toBeGreaterThan(followed + 100);
    expect(placed.askTop, "the ask is not below the reader's place").toBeGreaterThan(900);
    expect(
      placed.range - readerAt,
      "the page cannot keep the reader's place once the ask's form goes"
    ).toBeGreaterThan(600);
    await nextFrames(page);
    await page.evaluate(() => {
      const moves: string[] = [];
      Object.assign(window, { __testerAskBackRemountMoves: moves });
      document.addEventListener(
        "focusin",
        (event) => {
          const at = event.target;
          if (at instanceof HTMLElement) {
            moves.push(
              `${at.tagName}#${at.id} ${at.getAttribute("aria-label") ?? at.textContent?.trim().slice(0, 80) ?? ""}`
            );
          }
        },
        { capture: true }
      );
    });

    await patchIssue(issue.key, { status: "done" }, { login: "bob" });
    await expect(header.getByRole("button", { name: "Reopen issue", exact: true })).toBeVisible();
    await expect(editTitle, "the close did not remove the reader's title control").toHaveCount(0);
    const state = turn
      .locator(`[data-ask-card="${ask.id}"]`)
      .locator("[data-ask-card-head] [data-ask-state]");
    await expect(state).toHaveCount(1);
    await expect(state).toBeVisible();
    await expect(state).toHaveText("Withdrawn");
    await expect(answer).toHaveCount(0);
    await expect
      .poll(() => page.evaluate(() => document.activeElement === document.body), {
        message: "the unrelated control's live removal did not leave focus on the body",
      })
      .toBe(true);
    await nextFrames(page);
    expect(await page.evaluate(() => document.activeElement === document.body)).toBe(true);
    const closed = await stage(page, "S2-after-close", ask.id);
    expect(closed.header, "the close changed the reserved header's height").toBe(placed.header);
    await expect(jump, "the close put the reader back on the follow").toBeVisible();
    // The reader's own row is the one under the pointer, which the Conversation's anchor keeps
    // in place (`ViewportAnchor`): the close moved the withdrawn ask above it, and the anchor
    // held the row with a scroll of its own, so the row's top is the baseline, not the window's
    // offset.
    expect(
      await page.evaluate(
        ({ x, y }) =>
          document.elementFromPoint(x, y)?.closest("[data-turn]")?.getAttribute("data-turn"),
        pointer
      ),
      "the reader's row is no longer under the pointer after the close"
    ).toBe(rowKey);
    expect(
      await list.evaluate((element) => {
        for (let at = element.parentElement; at !== null; at = at.parentElement) {
          if (at === document.body || at === document.documentElement) return true;
          const style = getComputedStyle(at);
          if (/(auto|scroll)/.test(style.overflowY) && at.scrollHeight > at.clientHeight) {
            return false;
          }
        }
        return true;
      }),
      "a box other than the page carries the Conversation"
    ).toBe(true);
    const rowBefore = await rowTop(page, rowKey);
    expect(rowBefore, "the reader's row has no top").not.toBeNull();
    const boxes = await otherScrollingBoxes(page);
    const readBoxes = () =>
      page.evaluate(
        (scrolling) => scrolling.map((element) => [element.scrollTop, element.scrollLeft]),
        boxes
      );
    const boxesBefore = await readBoxes();

    // No reader press follows the loss. The same AskCard's form state survives its record.
    await patchIssue(issue.key, { status: "backlog" }, { login: "bob" });
    await expect(editTitle, "the live reopen did not reach the page").toBeVisible();
    await expect(state).toHaveCount(0);
    await expect(answer).toBeVisible();
    await expect(answer).toHaveValue(QUESTION_DRAFT);
    await nextFrames(page);
    const rowAfter = await rowTop(page, rowKey);
    const reopened = await stage(page, "S3-after-reopen", ask.id);
    const observed = await page.evaluate(() => {
      if (
        !("__testerAskBackRemountMoves" in window) ||
        !Array.isArray(window.__testerAskBackRemountMoves)
      ) {
        throw new Error("the probe did not install its focus recorder");
      }
      return {
        focused: `${document.activeElement?.tagName}#${document.activeElement?.id} ${document.activeElement?.textContent?.trim().slice(0, 80) ?? ""}`,
        moves: window.__testerAskBackRemountMoves,
        window: [window.scrollX, window.scrollY],
      };
    });
    const moved = (rowAfter ?? Number.NaN) - (rowBefore ?? Number.NaN);
    console.log(
      "TESTER-ASKBACK-REMOUNT " +
        testInfo.project.name +
        " " +
        JSON.stringify({ ...observed, readerRow: rowKey, rowBefore, rowAfter, moved })
    );
    const landed = "another session reopened the ask after the reader's unrelated loss";
    await expect
      .poll(() => onBody(page), `the focus did not stay on the page's body as ${landed}`)
      .toBe(true);
    await nextFrames(page);
    expect(await onBody(page), `the focus left the page's body a frame after ${landed}`).toBe(true);
    // Nothing scrolls: the content the reader sees does not move. A subpixel layout difference
    // under 1 px is no move.
    expect(Math.abs(moved), `the reader's row moved as ${landed}`).toBeLessThan(1);
    const lateMoved = ((await rowTop(page, rowKey)) ?? Number.NaN) - (rowBefore ?? Number.NaN);
    expect(Math.abs(lateMoved), `the reader's row moved a frame after ${landed}`).toBeLessThan(1);
    for (const call of reopened.calls) {
      expect(
        JSON.stringify(call),
        `a scroll call other than the Conversation anchor's ran as ${landed}`
      ).toContain("putPlaceBack");
    }
    expect(await readBoxes(), `a box other than the page scrolled as ${landed}`).toEqual(
      boxesBefore
    );
    expect(reopened.header, "the reopen changed the reserved header's height").toBe(placed.header);
    await expect(jump, "the reopen put the reader back on the follow").toBeVisible();
  } finally {
    await alice.close();
  }
});
