/** @stack real the server's decisions read places each decision in its part; a Keep and a Change are re-read */
import type { Browser } from "@playwright/test";

import {
  DECISION_ACT_WORDS,
  DECISION_STATE_WORDS,
} from "../web/src/features/decision-card/decision-card-words";
import { presetPath } from "../web/src/features/issue-page/issue-address";
import { DECISIONS_WORDS } from "../web/src/features/issue-page/page-words";
import {
  createIssue,
  getIssue,
  getIssueDecisions,
  keepDecision,
  listComments,
  patchIssue,
} from "./api";
import { expectStillOnBody, scrollOffsets } from "./frames";
import { type ReviewListSeed, seedDecisionsFilter, seedReviewList } from "./issue-layout-seed";
import { gotoIssue, openDetails, phase } from "./issue-page";
import { DESKTOP, PHONE } from "./issue-page-g";
import { liveUpdateTakesTheParentLink } from "./issue-page-h";
import { withIssuePage } from "./issue-page-option";
import { seedDecisionsLayout } from "./issue-page-q";
import { onBody } from "./keyboard-issue";
import { expect, type Locator, type Page, test } from "./test";
import { expectNothingLater, watchLoad } from "./traffic";
import { asUser } from "./users";

const PARTS = DECISIONS_WORDS.parts;
const AGENTS = new RegExp(
  `^\\d+ (${DECISIONS_WORDS.agents_one}|${DECISIONS_WORDS.agents_many})$`,
  "u"
);
const ORDER: readonly (string | RegExp)[] = [
  PARTS.open_questions,
  PARTS.review,
  PARTS.yours,
  PARTS.others,
  AGENTS,
];

function panel(page: Page): Locator {
  return page.locator("#issue-decisions-panel");
}

function part(page: Page, heading: string | RegExp): Locator {
  return panel(page).getByRole("region", { exact: typeof heading === "string", name: heading });
}

function card(scope: Locator, block: string): Locator {
  return scope.locator(`li[data-decision="${block}"]`);
}

function cardsIn(scope: Locator): Promise<string[]> {
  return scope
    .locator("li[data-decision]")
    .evaluateAll((items) => items.map((item) => item.getAttribute("data-decision") ?? ""));
}

function headingLink(scope: Locator): Locator {
  return scope.locator("[data-decision-card] h3 a");
}

function stateOf(scope: Locator): Locator {
  return scope.locator("[data-decision-state]");
}

async function partsDrawn(page: Page): Promise<{ heading: string; cards: number }[]> {
  return panel(page)
    .locator("section[aria-labelledby]")
    .filter({ visible: true })
    .evaluateAll((sections) =>
      sections.map((section) => ({
        cards: section.querySelectorAll(":scope > ul > li").length,
        heading: section.querySelector(":scope > h2")?.textContent?.trim() ?? "",
      }))
    );
}

function orderOf(heading: string): number {
  return ORDER.findIndex((name) =>
    typeof name === "string" ? name === heading : name.test(heading)
  );
}

async function expectSignedParts(page: Page, at: string): Promise<void> {
  const drawn = await partsDrawn(page);
  expect(drawn.length, `${at}: no part is drawn`).toBeGreaterThan(0);
  expect(
    drawn.filter(({ heading }) => orderOf(heading) < 0).map(({ heading }) => heading),
    `${at}: a part is drawn under a heading that is not R2's`
  ).toEqual([]);
  const places = drawn.map(({ heading }) => orderOf(heading));
  expect(places, `${at}: the parts are not in R2's order`).toEqual(
    [...places].sort((first, second) => first - second)
  );
  expect(
    drawn.filter(({ cards }) => cards === 0).map(({ heading }) => heading),
    `${at}: a part is drawn with no entry`
  ).toEqual([]);
}

async function openDecisions(page: Page, key: string, search = ""): Promise<void> {
  await gotoIssue(page, `${presetPath(key, "decisions")}${search}`);
}

async function specOf(key: string): Promise<string> {
  return (await getIssue(key)).primary_artifact_id ?? "";
}

async function textSum(key: string, block: string): Promise<string> {
  return (
    ((await getIssueDecisions(key)).entries ?? []).find(
      (entry) => entry.document?.block_id === block
    )?.text_sha256 ?? ""
  );
}

// SLOW(>=2s): the whole issue seeded with an answered, a declined and a kept decision, read at two widths.
test("the Decisions tab draws R2's parts in order, a declined ask as declined, and each state", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await phase(browser, seedDecisionsFilter, async (page, seeded) => {
    const replaced = seeded.decisions[6] ?? "";
    for (const size of [DESKTOP, PHONE]) {
      const at = `at ${size.width} px`;
      await page.setViewportSize(size);
      await openDecisions(page, seeded.key);
      const yours = part(page, PARTS.yours);
      await expect(yours, `${at}: no part holds the reader's own decisions`).toBeVisible();
      await expectSignedParts(page, at);

      const declined = yours
        .locator("li[data-decision]")
        .filter({ hasText: "On a phone, where does the box you write in sit?" });
      await expect(declined, `${at}: the declined ask is not among the reader's own`).toHaveCount(
        1
      );
      await expect(stateOf(declined)).toHaveText(`${DECISION_STATE_WORDS.declined_by} alice`);
      await expect(declined, `${at}: the declined ask draws no note`).toContainText(
        "The release owner decides this one."
      );

      const kept = card(yours, seeded.keptBlock);
      await expect(kept, `${at}: the kept decision is not among the reader's own`).toHaveCount(1);
      await expect(stateOf(kept)).toHaveText(`${DECISION_STATE_WORDS.kept_by} alice`);

      const foot = part(page, AGENTS);
      await expect(
        card(foot, replaced),
        `${at}: the replaced decision is not at the foot`
      ).toHaveCount(1);
      await expect(stateOf(card(foot, replaced))).toHaveText(DECISION_STATE_WORDS.replaced);
      await expect(
        foot.locator("[data-decision-act]"),
        `${at}: a decision at the foot draws Keep or Change`
      ).toHaveCount(0);

      const review = part(page, PARTS.review);
      for (const block of await cardsIn(review)) {
        await expect(stateOf(card(review, block))).toHaveText(DECISION_STATE_WORDS.waiting_review);
      }
    }
  });
});

// SLOW(>=2s): a seeded issue whose Decisions tab is read at two widths, with one decision kept by another person.
test("only a decision that rests on a statement waits for review, and the foot holds the rest, unfolded", async ({
  browser,
}) => {
  test.setTimeout(150_000);
  await phase(browser, seedReviewList, async (page, seeded) => {
    const spec = await specOf(seeded.key);
    await keepDecision(spec, seeded.tiedOlder, await textSum(seeded.key, seeded.tiedOlder), {
      login: "bob",
    });
    for (const size of [DESKTOP, PHONE]) {
      const at = `at ${size.width} px`;
      await page.setViewportSize(size);
      await openDecisions(page, seeded.key);
      const review = part(page, PARTS.review);
      await expect
        .poll(() => cardsIn(review), { message: `${at}: the review part` })
        .toEqual([seeded.tiedNewer]);
      await expect(
        card(review, seeded.tiedNewer).locator("[data-decision-act]"),
        `${at}: the waiting decision draws no Keep and Change`
      ).toHaveText([DECISION_ACT_WORDS.keep, DECISION_ACT_WORDS.change]);

      const others = part(page, PARTS.others);
      await expect(card(others, seeded.tiedOlder), `${at}: Decided by others`).toHaveCount(1);
      await expect(stateOf(card(others, seeded.tiedOlder))).toHaveText(
        `${DECISION_STATE_WORDS.kept_by} bob`
      );

      const foot = part(page, AGENTS);
      await expect(foot, `${at}: the foot is folded or missing`).toBeVisible();
      await expect(foot.getByRole("heading", { level: 2 })).toHaveText(
        `2 ${DECISIONS_WORDS.agents_many}`
      );
      expect((await cardsIn(foot)).sort(), `${at}: the foot's decisions`).toEqual(
        [seeded.tiedToNote, seeded.untied].sort()
      );
      await expect(foot.locator("[data-decision-act]")).toHaveCount(0);
      await expect(foot.locator("li[data-decision]").first()).toBeVisible();
      await expectSignedParts(page, at);
    }
  });
});

// SLOW(>=2s): a seeded issue whose Decisions tab sends a Change and is read again at two widths.
test("a sent Change moves its decision to the reader's own with Changed by, and its words stand once, in its thread beside it", async ({
  browser,
}) => {
  test.setTimeout(150_000);
  await phase(browser, seedReviewList, async (page, seeded) => {
    const words = "Tie it to the first statement instead.";
    await page.setViewportSize(DESKTOP);
    await openDecisions(page, seeded.key);
    const review = part(page, PARTS.review);
    await expect
      .poll(() => cardsIn(review), { message: "the review part before the Change" })
      .toEqual([seeded.tiedNewer, seeded.tiedOlder]);
    const waiting = card(review, seeded.tiedNewer);
    await waiting.locator('[data-decision-act="change"]').click();
    await waiting.getByLabel(DECISION_ACT_WORDS.your_change).fill(words);
    await waiting
      .getByRole("button", { exact: true, name: DECISION_ACT_WORDS.send_change })
      .click();

    await expect
      .poll(async () => (await listComments(seeded.key)).some((one) => one.body === words), {
        message: "the server holds no comment for the Change",
      })
      .toBe(true);
    for (const size of [DESKTOP, PHONE]) {
      const at = `at ${size.width} px`;
      if (size !== DESKTOP) {
        await page.setViewportSize(size);
        await openDecisions(page, seeded.key);
      }
      await expect
        .poll(() => cardsIn(part(page, PARTS.review)), { message: `${at}: the review part` })
        .toEqual([seeded.tiedOlder]);
      const changed = card(part(page, PARTS.yours), seeded.tiedNewer);
      await expect(
        changed,
        `${at}: the changed decision is not among the reader's own`
      ).toHaveCount(1);
      await expect(stateOf(changed)).toHaveText(`${DECISION_STATE_WORDS.changed_by} alice`);
      if (size === DESKTOP) {
        await expect(
          headingLink(changed),
          `${at}: the focus did not stay on the changed decision where it now stands`
        ).toBeFocused();
      }
      await expect(changed.locator("[data-decision-act]")).toHaveCount(0);
      const thread = changed.locator("[data-decision-change-thread]");
      await expect(thread, `${at}: the Change's thread is not beside its decision`).toContainText(
        words
      );
      await expect(
        changed.locator("[data-decision-card]"),
        `${at}: the card draws the Change's words`
      ).not.toContainText(words);
      await expect(
        page.getByText(words, { exact: true }).filter({ visible: true }),
        `${at}: the Change's words do not stand once on the page`
      ).toHaveCount(1);
      if (size === PHONE) {
        const cardBox = await changed.locator("[data-decision-card]").boundingBox();
        const threadBox = await thread.boundingBox();
        expect(
          (threadBox?.y ?? 0) >= (cardBox?.y ?? 0) + (cardBox?.height ?? 0) - 1,
          `${at}: the Change's thread does not stand under its decision`
        ).toBe(true);
        expect(
          await page.evaluate(
            () => document.documentElement.scrollWidth <= document.documentElement.clientWidth
          ),
          `${at}: the page runs past the screen`
        ).toBe(true);
      }
    }
  });
});

async function keepsAndKeys(page: Page, seeded: ReviewListSeed, at: string): Promise<void> {
  await openDecisions(page, seeded.key);
  const review = part(page, PARTS.review);
  await expect
    .poll(() => cardsIn(review), { message: `${at}: the review part` })
    .toEqual([seeded.tiedNewer, seeded.tiedOlder]);
  expect(await onBody(page), `${at}: the load moved the focus off the page's body`).toBe(true);

  await card(review, seeded.tiedNewer).locator('[data-decision-act="keep"]').click();
  const yours = part(page, PARTS.yours);
  const kept = card(yours, seeded.tiedNewer);
  await expect(kept, `${at}: Keep did not move the decision to the reader's own`).toHaveCount(1);
  await expect(stateOf(kept)).toHaveText(`${DECISION_STATE_WORDS.kept_by} alice`);
  await expect(
    headingLink(kept),
    `${at}: the focus did not stay on the kept decision where it now stands`
  ).toBeFocused();
  await expect
    .poll(
      async () =>
        ((await getIssueDecisions(seeded.key)).entries ?? []).find(
          (entry) => entry.document?.block_id === seeded.tiedNewer
        )?.kept_by,
      { message: "the server holds no Keep by alice" }
    )
    .toBe("alice");

  const older = card(review, seeded.tiedOlder);
  await headingLink(older).focus();
  await page.keyboard.press("Shift+C");
  const field = older.getByLabel(DECISION_ACT_WORDS.your_change);
  await expect(
    field,
    `${at}: Shift+C did not put the caret in ${DECISION_ACT_WORDS.your_change}`
  ).toBeFocused();
  await older.getByRole("button", { exact: true, name: DECISION_ACT_WORDS.cancel }).click();
  await expect(field).toHaveCount(0);

  await headingLink(older).focus();
  await page.keyboard.press("Shift+K");
  await expect(review, `${at}: Shift+K did not keep the last decision that waits`).toHaveCount(0);
  const keptByKey = card(yours, seeded.tiedOlder);
  await expect(stateOf(keptByKey)).toHaveText(`${DECISION_STATE_WORDS.kept_by} alice`);
  await expect(headingLink(keptByKey)).toBeFocused();
}

// SLOW(>=2s): a seeded issue whose two waiting decisions are kept, by a press and by Shift+K, at two widths.
test("Keep, Shift+K and Shift+C act on the focused decision, and a kept decision keeps the focus where it now stands", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await phase(browser, seedReviewList, async (page, seeded) => {
    await page.setViewportSize(DESKTOP);
    await keepsAndKeys(page, seeded, `at ${DESKTOP.width} px`);
  });
  await phase(browser, seedReviewList, async (page, seeded) => {
    await page.setViewportSize(PHONE);
    await keepsAndKeys(page, seeded, `at ${PHONE.width} px`);
  });
});

// SLOW(>=2s): the whole issue seeded with two long questions, read at two widths.
test("under Decisions a long question is drawn whole, a statement is named by its words, and nothing runs past the screen", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await phase(browser, seedDecisionsLayout, async (page, seeded) => {
    const addresses = new RegExp(`dispatch://|${seeded.key} \\S+( block)?$|-md\\b`, "u");
    for (const size of [DESKTOP, PHONE]) {
      const at = `at ${size.width} px`;
      await page.setViewportSize(size);
      await openDecisions(page, seeded.key);
      const open = part(page, PARTS.open_questions);
      await expect(open, `${at}: no part holds the open questions`).toBeVisible();
      await expect(open, `${at}: the long waiting question is cut`).toContainText("waits1 waits2");
      await expect(open).toContainText("waits160.");
      await expect(panel(page), `${at}: the long answered question is cut`).toContainText(
        "asked160."
      );
      await expectSignedParts(page, at);
      const names = await panel(page)
        .locator("[data-decision-statements] a")
        .filter({ visible: true })
        .allInnerTexts();
      expect(names.length, `${at}: no decision names a statement`).toBeGreaterThan(0);
      expect(
        names.filter((name) => addresses.test(name.trim())),
        `${at}: a statement is named by an address`
      ).toEqual([]);
      expect(
        await page.evaluate(
          () => document.documentElement.scrollWidth <= document.documentElement.clientWidth
        ),
        `${at}: the page runs past the screen`
      ).toBe(true);
    }
  });
});

type Late = "address" | "first" | "foot";

async function lateParts(browser: Browser, late: Late): Promise<void> {
  const seeded = await seedReviewList();
  const project = seeded.key.split("-")[0] ?? "";
  const parent = await createIssue({ project, title: "Parent" });
  await patchIssue(seeded.key, { parent: parent.key });
  const asked = ((await getIssueDecisions(seeded.key)).entries ?? []).find(
    (entry) => entry.answer_state === "open"
  );
  const reader = await asUser(browser, "alice");
  try {
    await withIssuePage(reader, "alice");
    const page = await reader.newPage();
    await page.setViewportSize(DESKTOP);
    const released = Promise.withResolvers<void>();
    let held = 0;
    await page.route(
      (url) => url.pathname === `/api/v1/issues/${seeded.key}/decisions`,
      async (route) => {
        if (route.request().method() === "GET") {
          held += 1;
          await released.promise;
        }
        await route.continue();
      }
    );
    const traffic = await watchLoad(page);
    await openDecisions(page, seeded.key, late === "address" ? `?ask=${asked?.node.id ?? ""}` : "");
    await expect.poll(() => held).toBeGreaterThan(0);
    const landed =
      late === "foot"
        ? part(page, AGENTS)
        : late === "first"
          ? card(part(page, PARTS.review), seeded.tiedNewer)
          : part(page, PARTS.open_questions);
    await expect(landed).toHaveCount(0);
    await openDetails(page);
    await liveUpdateTakesTheParentLink(page, seeded.key, parent.key);
    const offsets = await scrollOffsets(page);
    const before = await offsets();
    released.resolve();
    await expectNothingLater(page, traffic, () => expect(landed).toBeVisible());
    await expectSignedParts(page, `late ${late}`);
    await expectStillOnBody(page, offsets, before, `the late ${late} was drawn`);
  } finally {
    await reader.close();
  }
}

// SLOW(>=2s): seeds decisions, holds their read, and waits for a live parent removal.
test("a late Decisions foot after a reader act and a live focus loss keeps focus on the body and scrolls nothing @webkit", async ({
  browser,
}) => {
  await lateParts(browser, "foot");
});

// SLOW(>=2s): seeds decisions, holds their read, and waits for a live parent removal.
test("a late decision address after a reader act and a live focus loss keeps focus on the body and scrolls nothing @webkit", async ({
  browser,
}) => {
  await lateParts(browser, "address");
});

// SLOW(>=2s): seeds decisions, holds their read, and waits for a live parent removal.
test("a late first decision after a reader act and a live focus loss keeps focus on the body and scrolls nothing @webkit", async ({
  browser,
}) => {
  await lateParts(browser, "first");
});

test("an address whose record no view draws says so in the place of Verification, Decisions and Plan", () => {
  test.skip(
    true,
    "The line of a record that a view does not draw lands with the addresses of an item"
  );
});
