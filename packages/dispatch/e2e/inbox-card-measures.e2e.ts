/** @stack real R2's measured parts of the Inbox's card (dispatch://INFRA-6758/spec#b-r-fixes), each read on a
 *  question, a decision block's ask, an approval request and a comment thread that the server holds: the card's head
 *  is lower than `main`'s column header, over a thread lower than that header with the subject line that stood under
 *  it, and each of its lines is no lower than the smallest control, every control of a line one height; at 1024x768
 *  and 1180x820 the opened card starts within 128 px of the window's top and the list's first row within 176 px,
 *  under the first band's heading; the question keeps at least half the card's width at each width the two layouts
 *  draw; and at 1440, 1024 and 390 px nothing the card draws moves between its first drawing and the settled one,
 *  after a load and a reload, also when the decision block's own wording answers after the document's own text has
 *  landed.
 *  `main`'s column header (`ReadingPaneHead` in the pane's `header`) at 1440x900, read once at origin/main 807a53ea179
 *  on 2026-12-29 over the same four items: 98 px over a question, 94 px over a decision, 104 px over an approval
 *  request and 62 px over a thread, whose subject line under it ended at 94 px (origin/main 54b4fb9494d, 2026-12-30).
 *  On `main` from 768 to 1279 px no column header is drawn: the item opens over the list under a 44 px strip. */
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
const CARD_AT_MOST = 128;
const FIRST_ROW_AT_MOST = 176;

const OPTIONS = [
  { description: "The mirror retries for up to 60 seconds.", label: "Keep retrying" },
  { description: "The mirror asks again on its next cycle.", label: "Hand back at once" },
];

interface Item {
  readonly card: string;
  readonly row: string;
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
    approval: { card: `[data-ask-card="${approval}"]`, row: approval },
    decision: { card: `[data-ask-card="${decision.askId}"]`, row: decision.askId },
    question: { card: `[data-ask-card="${question.id}"]`, row: question.id },
    thread: { card: `article[data-inbox-thread-card="${thread}"]`, row: replyRowId(thread) },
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
    const heads = [...frame.querySelectorAll<HTMLElement>("[data-ask-card-head]")].filter(
      (part) => part.checkVisibility() && part.getBoundingClientRect().height > 0
    );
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
        const question = card.locator(QUESTION_WORDS).filter({ visible: true }).first();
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

const QUESTION_WORDS =
  '[data-ask-question], [data-proof-block-type="ask"] [data-proof-block-content]';

const PARTS = {
  button: "[data-held-foot] button",
  card: ":is(article[data-ask-card], [data-ask-record], article[data-inbox-thread-card])",
  foot: "[data-held-foot]",
  head: "[data-ask-card-head]",
  kind: "[data-ask-kind]",
  options: "[data-ask-card] fieldset",
  question: QUESTION_WORDS,
  reply: "[data-held-foot] textarea",
  state: "[data-inbox-approval-state], [data-ask-state]",
} as const;

type Drawn = Record<string, { readonly at: number[]; readonly boxes: { x: number; y: number }[] }>;

async function watchParts(page: Page): Promise<void> {
  await page.addInitScript((parts) => {
    const drawn: Record<string, { at: number[]; boxes: { x: number; y: number }[] }> = {};
    let changed = 0;
    Reflect.set(window, "cardParts", () => ({ changed, drawn, now: performance.now() }));
    const read = () => {
      const root =
        document.querySelector('[data-testid="inbox-reading-view"]') ??
        document.querySelector('[data-testid="inbox-pane"]');
      if (root !== null) {
        for (const [part, css] of Object.entries(parts)) {
          const seen = new Map<string, number>();
          for (const node of root.querySelectorAll<HTMLElement>(css)) {
            const box = node.getBoundingClientRect();
            if (box.height === 0 || !node.checkVisibility({ visibilityProperty: true })) continue;
            const name =
              part === "button"
                ? `button ${(node.getAttribute("aria-label") ?? node.textContent ?? "").trim()}`
                : part;
            const count = (seen.get(name) ?? 0) + 1;
            seen.set(name, count);
            const key = count === 1 ? name : `${name} ${count}`;
            const place = { x: Math.round(box.left), y: Math.round(box.top) };
            const entry = drawn[key];
            const last = entry?.boxes.at(-1);
            if (entry === undefined) {
              drawn[key] = { at: [performance.now()], boxes: [place] };
              changed = performance.now();
            } else if (last === undefined || last.x !== place.x || last.y !== place.y) {
              entry.boxes.push(place);
              entry.at.push(performance.now());
              changed = performance.now();
            }
          }
        }
      }
      requestAnimationFrame(read);
    };
    requestAnimationFrame(read);
  }, PARTS);
}

async function settledParts(page: Page, what: string): Promise<Drawn> {
  await page.waitForLoadState("networkidle");
  await expect
    .poll(
      () =>
        page.evaluate(() => {
          const read = Reflect.get(window, "cardParts") as () => { changed: number; now: number };
          const { changed, now } = read();
          return now - changed;
        }),
      { message: `${what}: a second with nothing redrawn`, timeout: 20_000 }
    )
    .toBeGreaterThan(1000);
  return page.evaluate(() => {
    const read = Reflect.get(window, "cardParts") as () => { drawn: Drawn };
    return read().drawn;
  });
}

const STILL_WIDTHS = [
  { height: 900, width: 1440 },
  { height: 768, width: 1024 },
  { height: 844, width: 390 },
] as const;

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

interface ReadHold {
  readonly held: () => number;
  readonly hold: () => void;
  readonly release: () => void;
  readonly what: string;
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
  held?: ReadHold,
  widths: readonly { readonly height: number; readonly width: number }[] = STILL_WIDTHS
): Promise<void> {
  for (const { height, width } of widths) {
    await page.setViewportSize({ height, width });
    for (const load of ["load", "reload"] as const) {
      const at = `${width} px, a ${kind} after a ${load}`;
      const heldBefore = held?.held() ?? 0;
      held?.hold();
      if (load === "load") await openItem(page, item, "/", held === undefined);
      else {
        await page.reload();
        await expect(
          itemView(page).locator(item.card).filter({ visible: true }).first()
        ).toBeVisible();
      }
      if (held !== undefined) {
        await expect
          .poll(() => held.held(), {
            message: `${at}: ${held.what} is held while the card is drawn`,
          })
          .toBeGreaterThan(heldBefore);
        await frames(page, 3);
        held.release();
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

function readsItem(url: URL, key: string): boolean {
  return url.searchParams.getAll("read").some((read) => read.includes(`/issues/${key}`));
}

async function holdRead(page: Page, what: string, reads: (url: URL) => boolean): Promise<ReadHold> {
  let gate = Promise.withResolvers<void>();
  gate.resolve();
  let held = 0;
  await page.route(reads, async (route) => {
    held += 1;
    await gate.promise;
    await route.continue().catch(() => undefined);
  });
  return {
    held: () => held,
    hold: () => {
      gate = Promise.withResolvers<void>();
    },
    release: () => gate.resolve(),
    what,
  };
}

function holdDocumentText(page: Page): Promise<ReadHold> {
  return holdRead(page, "the document's text", (url) => DOCUMENT_TEXT.test(url.pathname));
}

for (const kind of KINDS) {
  // SLOW(>=2s): four items seeded, then one opened and reloaded at three widths, each held until nothing is redrawn for a second.
  test(`nothing a ${kind}'s card draws moves between its first drawing and the settled one at 1440, 1024 and 390 px`, async ({
    page,
  }, testInfo: TestInfo) => {
    const items = await seedItems();
    await watchParts(page);
    const text = kind === "decision" ? await holdDocumentText(page) : undefined;
    const numbers: Record<string, number> = {};
    try {
      await expectStill(page, items[kind], kind, numbers, text);
    } finally {
      await recordNumbers(testInfo, numbers, "moves");
    }
  });
}

async function seedDecisionNamingItems(page: Page): Promise<{ item: Item; names: ReadHold }> {
  const named = [1, 2, 3, 4].map((number) => `dispatch://${PROJECT}-${number}`).join(", ");
  const { askId } = await seedSurface("decision block", {
    question: `Which of these moves first: ${named}, and does it wait for ${named}?`,
    title: "Lease order",
  });
  return {
    item: { card: `[data-ask-card="${askId}"]`, row: askId },
    names: await holdRead(page, "the names' read", (url) => readsItem(url, `${PROJECT}-3`)),
  };
}

// SLOW(>=2s): five issues seeded, then a decision opened and reloaded at three widths, each held until nothing is redrawn for a second.
test("nothing a decision's card draws moves when the names in its question land after its text, at 1440, 1024 and 390 px", async ({
  page,
}, testInfo: TestInfo) => {
  await seedItems();
  const { item, names } = await seedDecisionNamingItems(page);
  await watchParts(page);
  const numbers: Record<string, number> = {};
  try {
    await expectStill(page, item, "decision", numbers, names);
  } finally {
    await recordNumbers(testInfo, numbers, "names");
  }
});

// SLOW(>=2s): five issues seeded, then two decisions opened and reloaded, each held until nothing is redrawn for a second.
test("on a phone nothing a decision's card draws moves when its document's text lands late, or the names in its question do @phone @phone-only", async ({
  page,
}) => {
  const phone = STILL_WIDTHS.filter(({ width }) => width === 390);
  const items = await seedItems();
  const { item, names } = await seedDecisionNamingItems(page);
  await watchParts(page);
  const text = await holdDocumentText(page);
  await expectStill(page, items.decision, "decision", {}, text, phone);
  await expectStill(page, item, "decision", {}, names, phone);
});
