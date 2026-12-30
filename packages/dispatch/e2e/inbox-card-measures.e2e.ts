/** @stack real R2's measured parts of the Inbox's card (dispatch://INFRA-6758/spec#b-r-fixes), each read on a
 *  question, a decision block's ask, an approval request and a comment thread that the server holds: the card's head
 *  is lower than `main`'s column header, over a thread lower than that header with the subject line that stood under
 *  it, and each of its lines is no lower than the smallest control, every control of a line one height; at 1024x768
 *  and 1180x820 the opened card starts within 128 px of the window's top and the list's first row within 176 px,
 *  under the first band's heading; on a phone an item of an issue's Threads tab has the Inbox's one head line, and an
 *  ask's body starts as high there; in the split pane a finger presses each control of the head over at least 44 by
 *  44 px, and on a phone, where the head's line and the asker's link share 81 px, each control over 41 px of height and
 *  the link under them over 40 px; the question keeps at least half the card's width at each width the two layouts
 *  draw; and at 1440, 1024 and 390 px nothing the card draws moves between its first drawing and the settled one,
 *  after a load and a reload, also when the decision block's own wording answers after the document's own text has
 *  landed.
 *  `main`'s column header (`ReadingPaneHead` in the pane's `header`) at 1440x900, read once at origin/main 807a53ea179
 *  on 2026-12-29 over the same four items: 98 px over a question, 94 px over a decision, 104 px over an approval
 *  request and 62 px over a thread, whose subject line under it ended at 94 px (origin/main 54b4fb9494d, 2026-12-30).
 *  On `main` from 768 to 1279 px no column header is drawn: the item opens over the list under a 44 px strip. */
import { buildIssuePath } from "../web/src/features/refs/page-routes";
import {
  createAsk,
  createComment,
  createIssue,
  patchIssue,
  requestApproval,
  withOpenedAsk,
} from "./api";
import { asTester, PROJECT, seedProject, seedSurface } from "./ask-card";
import { CARD_PARTS, expectOnePlaceEach, settledParts, watchParts } from "./card-parts";
import { recordNumbers } from "./inbox-layout-widths";
import { inboxPane, readingView } from "./inbox-pane";
import { replyRowId, seedCommentThread } from "./inbox-threads";
import { SPLIT_WIDTH } from "./reading-pane";
import { expect, type Locator, type Page, type TestInfo, test } from "./test";
import { asUser } from "./users";

const KINDS = ["question", "decision", "approval", "thread"] as const;
type Kind = (typeof KINDS)[number];

const MAIN_COLUMN_HEADER: Record<Kind, number> = {
  approval: 104,
  decision: 94,
  question: 98,
  thread: 94,
};
const CONTROL_HEIGHT = 28;
const PHONE_ABOVE_BODY: Record<Kind, number> = {
  approval: 92,
  decision: 92,
  question: 92,
  thread: 93,
};
const PHONE_HEAD_LINE = 36;
const CARD_AT_MOST = 128;
const FIRST_ROW_AT_MOST = 176;

const OPTIONS = [
  { description: "The mirror retries for up to 60 seconds.", label: "Keep retrying" },
  { description: "The mirror asks again on its next cycle.", label: "Hand back at once" },
];

interface Item {
  readonly card: string;
  readonly issueKey: string;
  readonly row: string;
  readonly thread: string;
}

async function seedItems(): Promise<Record<Kind, Item>> {
  await seedProject();
  const lease = await createIssue({
    assignee: "alice",
    force: true,
    project: PROJECT,
    spec: "# Lease mirror\n\nThe mirror retries refused leases.\n",
    title: "Lease mirror: hand a refused lease back",
  });
  await patchIssue(lease.key, { priority: 1 });
  const question = await createAsk(
    lease.key,
    {
      options: OPTIONS,
      question: "Should the mirror keep retrying a refused lease, or hand it back at once?",
    },
    asTester
  );
  const decision = await seedSurface("decision block", { title: "Lease handover window" });
  const moved = await createIssue({
    assignee: "alice",
    force: true,
    project: PROJECT,
    spec: "# Ledger cluster move\n\nThe mirror moves first and the ledger one day later.\n",
    title: "Ledger cluster move",
  });
  const approval = withOpenedAsk(
    await requestApproval(
      moved.primary_artifact_id,
      { summary: "The mirror-first plan." },
      asTester
    )
  ).ask.id;
  await createComment(
    moved.key,
    { ask_id: approval, body: "Step 2 says about 25 minutes. Is that measured?" },
    { login: "alice" }
  );
  const replay = await createIssue({
    assignee: "alice",
    force: true,
    project: PROJECT,
    title: "Replay budget for cold starts",
  });
  const thread = await seedCommentThread(
    replay.key,
    "How far back does a cold start replay?",
    "One hour, then it gives up."
  );
  return {
    approval: {
      card: `[data-ask-card="${approval}"]`,
      issueKey: moved.key,
      row: approval,
      thread: approval,
    },
    decision: {
      card: `[data-ask-card="${decision.askId}"]`,
      issueKey: decision.issueKey,
      row: decision.askId,
      thread: decision.askId,
    },
    question: {
      card: `[data-ask-card="${question.id}"]`,
      issueKey: lease.key,
      row: question.id,
      thread: question.id,
    },
    thread: {
      card: `article[data-inbox-thread-card="${thread}"]`,
      issueKey: replay.key,
      row: replyRowId(thread),
      thread,
    },
  };
}

function itemView(page: Page): Locator {
  return (page.viewportSize()?.width ?? 0) >= SPLIT_WIDTH ? inboxPane(page) : readingView(page);
}

async function openItem(page: Page, item: Item, path = "/", settle = true): Promise<Locator> {
  const join = path.includes("?") ? "&" : "?";
  await page.goto(`${path}${join}${new URLSearchParams({ item: item.row })}`);
  const card = itemView(page).locator(item.card).filter({ visible: true }).first();
  await expect(card, `the opened card ${item.card}`).toBeVisible();
  if (settle) await page.waitForLoadState("networkidle");
  return card;
}

async function openInThreadsTab(page: Page, { card, issueKey, thread }: Item): Promise<Locator> {
  await page.goto(
    `${buildIssuePath({ key: issueKey, kind: "threads", record: thread })}?threads=1`
  );
  const opened = itemView(page).locator(card).filter({ visible: true }).first();
  await expect(opened, `the Threads tab's opened card ${card}`).toBeVisible();
  await page.waitForLoadState("networkidle");
  return opened;
}

interface HeadReading {
  readonly body: number;
  readonly bottom: number;
  readonly lines: number[];
  readonly top: number;
  readonly view: number;
}

async function readHead(view: Locator, card: Locator): Promise<HeadReading> {
  const root = await view.elementHandle();
  return card.evaluate((frame, scope) => {
    const heads = [
      ...frame.querySelectorAll<HTMLElement>(
        "[data-pane-head-line], [data-pane-head-second], [data-ask-card-head]"
      ),
    ].filter((part) => part.checkVisibility() && part.getBoundingClientRect().height > 0);
    if (heads.length === 0) throw new Error("the card draws no head");
    const bottom = Math.max(...heads.map((part) => part.getBoundingClientRect().bottom));
    const body = [...frame.querySelectorAll<HTMLElement>("*")]
      .filter(
        (part) =>
          part.childElementCount === 0 &&
          ((part.textContent ?? "").trim() !== "" || part.matches("textarea, input, button")) &&
          !heads.some((head) => head.contains(part)) &&
          part.checkVisibility() &&
          part.getBoundingClientRect().height > 0 &&
          part.getBoundingClientRect().top >= bottom - 0.5
      )
      .map((part) => part.getBoundingClientRect().top);
    return {
      body: Math.min(...body),
      bottom,
      lines: heads.map((part) => part.getBoundingClientRect().height),
      top: Math.min(...heads.map((part) => part.getBoundingClientRect().top)),
      view: scope.getBoundingClientRect().top,
    };
  }, root);
}

function expectLines(
  head: HeadReading,
  kind: Kind,
  width: number,
  numbers: Record<string, number>
): void {
  for (const [index, line] of head.lines.entries()) {
    const height = Math.round(line);
    numbers[`head line ${index + 1} ${kind} ${width}`] = height;
    expect
      .soft(
        height,
        `${width} px: line ${index + 1} of the ${kind}'s head against the smallest control`
      )
      .toBeGreaterThanOrEqual(CONTROL_HEIGHT);
  }
}

// SLOW(>=2s): four items seeded, each opened at 1440 px and at 390 px.
test("the card's head is lower than main's column header, over a thread lower than main's with its subject line, and each of its lines no lower than a control, and on a phone the card's body starts within 92 px of the top, a thread's within 93 px", async ({
  page,
}, testInfo) => {
  const items = await seedItems();
  const numbers: Record<string, number> = {};
  try {
    for (const kind of KINDS) {
      await page.setViewportSize({ height: 900, width: 1440 });
      const wide = await readHead(inboxPane(page), await openItem(page, items[kind]));
      const height = Math.round(wide.bottom - wide.top);
      numbers[`head ${kind} 1440`] = height;
      numbers[`main's column header ${kind} 1440`] = MAIN_COLUMN_HEADER[kind];
      expect
        .soft(height, `1440 px: the ${kind}'s head against main's ${MAIN_COLUMN_HEADER[kind]} px`)
        .toBeLessThan(MAIN_COLUMN_HEADER[kind]);
      expectLines(wide, kind, 1440, numbers);

      await page.setViewportSize({ height: 844, width: 390 });
      const phone = await readHead(readingView(page), await openItem(page, items[kind]));
      const above = Math.round(phone.body - phone.view);
      numbers[`head ${kind} 390`] = Math.round(phone.bottom - phone.top);
      numbers[`above the body ${kind} 390`] = above;
      expect
        .soft(above, `390 px: the space above the ${kind}'s body`)
        .toBeLessThanOrEqual(PHONE_ABOVE_BODY[kind]);
      expectLines(phone, kind, 390, numbers);
    }
  } finally {
    await recordNumbers(testInfo, numbers);
  }
});

// SLOW(>=2s): four items seeded, each opened in the Threads tab at two widths with a mouse and with a finger.
test("on a phone the head of an item in an issue's Threads tab is one 36 px line, and an ask's body starts within 92 px of the top, as in the Inbox", async ({
  browser,
}, testInfo) => {
  const items = await seedItems();
  const numbers: Record<string, number> = {};
  try {
    for (const hasTouch of [false, true]) {
      const pointer = hasTouch ? "finger" : "mouse";
      const context = await asUser(browser, "alice", { hasTouch });
      const page = await context.newPage();
      try {
        for (const width of [390, 360]) {
          await page.setViewportSize({ height: 844, width });
          for (const kind of KINDS) {
            const opened = await openInThreadsTab(page, items[kind]);
            const head = await readHead(readingView(page), opened);
            const at = `${width} px with a ${pointer}`;
            const above = Math.round(head.body - head.view);
            const height = Math.round(head.bottom - head.top);
            numbers[`above the body ${kind} ${width} ${pointer}`] = above;
            numbers[`head ${kind} ${width} ${pointer}`] = height;
            expect
              .soft(height, `${at}: the ${kind}'s head in the Threads tab`)
              .toBe(PHONE_HEAD_LINE);
            if (kind === "thread") continue;
            expect
              .soft(above, `${at}: the space above the ${kind}'s body in the Threads tab`)
              .toBeLessThanOrEqual(PHONE_ABOVE_BODY[kind]);
          }
        }
      } finally {
        await context.close();
      }
    }
  } finally {
    await recordNumbers(testInfo, numbers, "threads");
  }
});

const MIDDLE_WINDOWS = [
  { height: 768, width: 1024 },
  { height: 820, width: 1180 },
] as const;

// SLOW(>=2s): four items seeded, each opened in two windows with a mouse and with a finger.
test("at 1024x768 and 1180x820 the opened card starts within 128 px of the top and the list's first row within 176 px, under its band's heading", async ({
  browser,
}, testInfo) => {
  const items = await seedItems();
  const numbers: Record<string, number> = {};
  try {
    for (const hasTouch of [false, true]) {
      const pointer = hasTouch ? "finger" : "mouse";
      const context = await asUser(browser, "alice", { hasTouch });
      const page = await context.newPage();
      try {
        for (const size of MIDDLE_WINDOWS) {
          await page.setViewportSize(size);
          for (const kind of KINDS) {
            const at = `${size.width}x${size.height} with a ${pointer}, a ${kind}`;
            const card = await openItem(page, items[kind], "/?group=type");
            const cardTop = Math.round((await card.boundingBox())?.y ?? Number.POSITIVE_INFINITY);
            numbers[`card ${kind} ${size.width} ${pointer}`] = cardTop;
            expect.soft(cardTop, `${at}: the card's top`).toBeLessThanOrEqual(CARD_AT_MOST);
          }
          const list = page.getByTestId("inbox-list");
          const first = list.locator("[data-inbox-row]").first();
          const heading = list.locator("li:has(> h2)").first();
          await expect(
            heading,
            `${size.width}x${size.height}: the first band's heading`
          ).toBeVisible();
          const row = Math.round((await first.boundingBox())?.y ?? Number.POSITIVE_INFINITY);
          const headingBox = await heading.boundingBox();
          numbers[`first row ${size.width} ${pointer}`] = row;
          expect
            .soft(row, `${size.width}x${size.height} with a ${pointer}: the list's first row`)
            .toBeLessThanOrEqual(FIRST_ROW_AT_MOST);
          expect
            .soft(
              Math.round((headingBox?.y ?? 0) + (headingBox?.height ?? 0)),
              `${size.width}x${size.height} with a ${pointer}: the band's heading above the first row`
            )
            .toBeLessThanOrEqual(row);
        }
      } finally {
        await context.close();
      }
    }
  } finally {
    await recordNumbers(testInfo, numbers);
  }
});

const HEAD_CONTROL = { finger: 36, mouse: CONTROL_HEIGHT } as const;
const STILL_WIDTHS = [
  { height: 900, width: 1440 },
  { height: 768, width: 1024 },
  { height: 844, width: 390 },
] as const;
const DRAWN_CONTROLS: Record<Kind, readonly string[]> = {
  approval: ["Priority", "Snooze", "More"],
  decision: ["Priority", "Snooze", "More"],
  question: ["Priority", "Snooze", "More"],
  thread: ["Priority", "Dismiss", "More"],
};

// SLOW(>=2s): four items seeded, each opened at three widths with a mouse and with a finger.
test("every control of a card's head is as high as the others, 28 px with a mouse and 36 px with a finger, at 1440, 1024 and 390 px", async ({
  browser,
}, testInfo) => {
  const items = await seedItems();
  const numbers: Record<string, number> = {};
  try {
    for (const pointer of ["mouse", "finger"] as const) {
      const context = await asUser(browser, "alice", { hasTouch: pointer === "finger" });
      const page = await context.newPage();
      try {
        for (const size of STILL_WIDTHS) {
          await page.setViewportSize(size);
          for (const kind of KINDS) {
            const at = `${size.width} px with a ${pointer}, a ${kind}`;
            const card = await openItem(page, items[kind]);
            const controls = await card
              .locator("[data-ask-head-controls] :is(a, button)")
              .filter({ visible: true })
              .evaluateAll((parts) =>
                parts.map((part) => ({
                  height: part.getBoundingClientRect().height,
                  name:
                    part.closest("[data-ask-head-priority]") === null
                      ? (part.getAttribute("aria-label") ?? part.textContent ?? "").split(
                          /[: ]/u
                        )[0]
                      : "Priority",
                }))
              );
            for (const { height, name } of controls) {
              numbers[`${name} ${kind} ${size.width} ${pointer}`] = height;
            }
            expect
              .soft(controls, `${at}: the head's controls`)
              .toEqual(
                DRAWN_CONTROLS[kind].map((name) => ({ height: HEAD_CONTROL[pointer], name }))
              );
          }
        }
      } finally {
        await context.close();
      }
    }
  } finally {
    await recordNumbers(testInfo, numbers, "control");
  }
});

const TOUCH_TARGET = 44;
const PHONE_HEAD_REACH = 41;
const PHONE_LINK_REACH = 40;
const HEAD_CONTROLS = "[data-ask-head-controls] :is(a, button)";
const TOUCH_WINDOWS = [...STILL_WIDTHS, { height: 844, width: 360 }] as const;

interface PressArea {
  readonly bottom: number;
  readonly left: number;
  readonly name: string;
  readonly right: number;
  readonly top: number;
}

async function pressAreas(card: Locator, controls: string, column?: number): Promise<PressArea[]> {
  return card
    .locator(controls)
    .filter({ visible: true })
    .evaluateAll(
      (parts, at) =>
        parts.map((part) => {
          const face = part.getBoundingClientRect();
          const x = at ?? face.left + face.width / 2;
          const y = face.top + face.height / 2;
          const reach = (across: number, down: number) => {
            let far = 0;
            while (
              far < 500 &&
              part.contains(
                document.elementFromPoint(x + across * (far + 0.5), y + down * (far + 0.5))
              )
            ) {
              far += 0.5;
            }
            return far;
          };
          return {
            bottom: y + reach(0, 1),
            left: x - reach(-1, 0),
            name: (part.getAttribute("aria-label") ?? part.textContent ?? "").slice(0, 24),
            right: x + reach(1, 0),
            top: y - reach(0, -1),
          };
        }),
      column
    );
}

async function countTaps(page: Page): Promise<void> {
  await page.evaluate(() => {
    for (const type of ["pointerdown", "pointerup", "mousedown", "mouseup", "click"]) {
      window.addEventListener(
        type,
        (event) => {
          event.stopImmediatePropagation();
          if (type !== "click" || !(event.target instanceof Element)) return;
          event.preventDefault();
          const pressed = event.target.closest("a, button") ?? event.target;
          const before = Number(pressed.getAttribute("data-taps") ?? 0);
          pressed.setAttribute("data-taps", String(before + 1));
        },
        { capture: true }
      );
    }
  });
}

// SLOW(>=2s): four items seeded, each opened at four widths with a finger, two of them in the Threads tab too.
test("a finger presses every control of a card's head over 44 by 44 px in the split pane, and on a phone over 41 px of height, the asker's link under them over 40 px", async ({
  browser,
}, testInfo) => {
  const items = await seedItems();
  const numbers: Record<string, string> = {};
  const context = await asUser(browser, "alice", { hasTouch: true });
  try {
    const page = await context.newPage();
    for (const size of TOUCH_WINDOWS) {
      await page.setViewportSize(size);
      for (const [host, kind] of [
        ...KINDS.map((each) => ["Inbox", each] as const),
        ["Threads tab", "question"],
        ["Threads tab", "thread"],
      ] as const) {
        const at = `${size.width} px, a ${kind} in the ${host}`;
        const card =
          host === "Inbox"
            ? await openItem(page, items[kind])
            : await openInThreadsTab(page, items[kind]);
        const phone = size.width < SPLIT_WIDTH;
        const areas = await pressAreas(card, HEAD_CONTROLS);
        expect(areas.length, `${at}: the head's controls`).toBeGreaterThanOrEqual(2);
        for (const { bottom, left, name, right, top } of areas) {
          numbers[`${name} ${kind} ${host} ${size.width}`] = `${right - left} by ${bottom - top}`;
          expect
            .soft(bottom - top, `${at}: the height ${name} takes`)
            .toBeGreaterThanOrEqual(phone ? PHONE_HEAD_REACH : TOUCH_TARGET);
          expect
            .soft(right - left, `${at}: the width ${name} takes`)
            .toBeGreaterThanOrEqual(TOUCH_TARGET);
        }
        if (size.width < 1280 && kind !== "thread") {
          const [asker] = await pressAreas(card, "[data-byline-name] a");
          if (asker === undefined) throw new Error(`${at}: the byline draws no link to its asker`);
          numbers[`asker ${kind} ${host} ${size.width}`] =
            `${asker.right - asker.left} by ${asker.bottom - asker.top}`;
          expect
            .soft(asker.bottom - asker.top, `${at}: the height of the asker's link`)
            .toBeGreaterThanOrEqual(TOUCH_TARGET);
          const over = areas.filter(({ left, right }) => left < asker.right && right > asker.left);
          if (phone) expect(over.length, `${at}: the controls over the link`).toBeGreaterThan(0);
          for (const { left, name, right } of over) {
            const column = (Math.max(left, asker.left) + Math.min(right, asker.right)) / 2;
            const [under] = await pressAreas(card, "[data-byline-name] a", column);
            const height = under === undefined ? 0 : under.bottom - under.top;
            numbers[`asker under ${name} ${kind} ${host} ${size.width}`] = String(height);
            expect
              .soft(height, `${at}: the height the asker's link keeps under ${name}`)
              .toBeGreaterThanOrEqual(phone ? PHONE_LINK_REACH : TOUCH_TARGET);
          }
        }
        await countTaps(page);
        for (const { bottom, left, right, top } of areas) {
          for (const x of [left + 1, right - 1]) {
            for (const y of [top + 1, bottom - 1]) await page.touchscreen.tap(x, y);
          }
        }
        await expect
          .soft(
            card.locator(`:is(${HEAD_CONTROLS})[data-taps="4"]`),
            `${at}: the controls that took a tap at each corner of their area`
          )
          .toHaveCount(areas.length);
      }
    }
  } finally {
    await context.close();
    await testInfo.attach("press-areas", {
      body: JSON.stringify(numbers),
      contentType: "application/json",
    });
    console.log(`press areas: ${JSON.stringify(numbers)}`);
  }
});

const QUESTION_WIDTHS = [390, SPLIT_WIDTH - 1, SPLIT_WIDTH, 1180, 1440, 2560] as const;

// SLOW(>=2s): three asks seeded, each opened at six widths.
test("the question keeps at least half the card's width at each width the two layouts draw", async ({
  page,
}, testInfo) => {
  const items = await seedItems();
  const numbers: Record<string, number> = {};
  try {
    for (const width of QUESTION_WIDTHS) {
      await page.setViewportSize({ height: 900, width });
      for (const kind of ["question", "decision", "approval"] as const) {
        const card = await openItem(page, items[kind]);
        const question = card.locator("[data-ask-question]").filter({ visible: true }).first();
        await expect(question, `${width} px: the ${kind}'s question`).toBeVisible();
        const cardWidth = (await card.boundingBox())?.width ?? 0;
        const questionWidth = (await question.boundingBox())?.width ?? 0;
        numbers[`question ${kind} ${width}`] = Math.round(questionWidth);
        numbers[`card ${kind} ${width}`] = Math.round(cardWidth);
        expect
          .soft(
            questionWidth,
            `${width} px: the ${kind}'s question against half the card's ${cardWidth} px`
          )
          .toBeGreaterThanOrEqual(cardWidth / 2);
      }
    }
  } finally {
    await recordNumbers(testInfo, numbers);
  }
});

const DRAWN_PARTS: Record<Kind, readonly string[]> = {
  approval: [
    "card",
    "head",
    "kind",
    "question",
    "foot",
    "reply",
    "button Approve",
    "button Request changes",
  ],
  decision: ["card", "head", "kind", "question", "options", "foot", "reply"],
  question: ["card", "head", "kind", "question", "options", "foot", "reply"],
  thread: ["card", "head", "kind", "foot", "reply"],
};

interface WordingHold {
  readonly held: () => number;
  readonly hold: () => void;
  readonly release: () => void;
  readonly textLanded: () => number;
}

async function frames(page: Page, count: number): Promise<void> {
  for (let index = 0; index < count; index += 1) {
    await page.evaluate(() => {
      const painted = Promise.withResolvers<void>();
      requestAnimationFrame(() => painted.resolve());
      return painted.promise;
    });
  }
}

async function expectStill(
  page: Page,
  item: Item,
  kind: Kind,
  numbers: Record<string, number>,
  wording?: WordingHold
): Promise<void> {
  for (const { height, width } of STILL_WIDTHS) {
    await page.setViewportSize({ height, width });
    for (const load of ["load", "reload"] as const) {
      const at = `${width} px, a ${kind} after a ${load}`;
      const heldBefore = wording?.held() ?? 0;
      const textBefore = wording?.textLanded() ?? 0;
      wording?.hold();
      if (load === "load") await openItem(page, item, "/", wording === undefined);
      else {
        await page.reload();
        await expect(
          itemView(page).locator(item.card).filter({ visible: true }).first()
        ).toBeVisible();
      }
      if (wording !== undefined) {
        await expect
          .poll(() => wording.held(), {
            message: `${at}: the block's own wording is held while the card is drawn`,
          })
          .toBeGreaterThan(heldBefore);
        await expect
          .poll(() => wording.textLanded(), {
            message: `${at}: the document's own text lands while the block's wording is held`,
          })
          .toBeGreaterThan(textBefore);
        await frames(page, 3);
        wording.release();
      }
      const drawn = await settledParts(page, at);
      for (const part of DRAWN_PARTS[kind]) {
        expect.soft(Object.keys(drawn), `${at}: the parts drawn`).toContain(part);
      }
      for (const [part, moved] of Object.entries(expectOnePlaceEach(drawn, at))) {
        numbers[`${kind} ${width} ${load} ${part}`] = moved;
      }
    }
  }
}

const DOCUMENT_TEXT = /^\/api\/v1\/artifacts\/[^/]+\/text$/u;

async function holdBlockWording(page: Page): Promise<WordingHold> {
  let gate = Promise.withResolvers<void>();
  gate.resolve();
  let held = 0;
  let textLanded = 0;
  page.on("requestfinished", (request) => {
    const url = new URL(request.url());
    if (DOCUMENT_TEXT.test(url.pathname) && url.searchParams.get("blocks") !== "true") {
      textLanded += 1;
    }
  });
  await page.route(
    (url) => DOCUMENT_TEXT.test(url.pathname) && url.searchParams.get("blocks") === "true",
    async (route) => {
      held += 1;
      await gate.promise;
      await route.continue().catch(() => undefined);
    }
  );
  return {
    held: () => held,
    hold: () => {
      gate = Promise.withResolvers<void>();
    },
    release: () => gate.resolve(),
    textLanded: () => textLanded,
  };
}

for (const kind of KINDS) {
  // SLOW(>=2s): four items seeded, then one opened and reloaded at three widths, each held until nothing is redrawn for a second.
  test(`nothing a ${kind}'s card draws moves between its first drawing and the settled one at 1440, 1024 and 390 px`, async ({
    page,
  }, testInfo: TestInfo) => {
    const items = await seedItems();
    await watchParts(page, CARD_PARTS);
    const wording = kind === "decision" ? await holdBlockWording(page) : undefined;
    const numbers: Record<string, number> = {};
    try {
      await expectStill(page, items[kind], kind, numbers, wording);
    } finally {
      await recordNumbers(testInfo, numbers, "moves");
    }
  });
}
