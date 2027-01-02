/** @stack real R2's measured parts of the Inbox's card (dispatch://INFRA-6758/spec#b-r-fixes), each read on a
 *  question, a decision block's ask, an approval request and a comment thread that the server holds: the card's head
 *  is lower than `main`'s column header, over a thread lower than that header with the subject line that stood under
 *  it, and each of its lines is no lower than the smallest control, every control of a line one height; at 1024x768
 *  and 1180x820 the opened card starts within 128 px of the window's top and the list's first row within 176 px,
 *  under the first band's heading; on a phone an item of an issue's Threads tab has the Inbox's one head line, and an
 *  ask's body starts as high there; a finger presses each control of the head, the asker's link and the rewrite badge
 *  under them over at least 44 by 44 px, in the split pane and on a phone, and a link at the question's start keeps
 *  its whole face under the badge; a title of 160 characters keeps at least half the head, over one line of
 *  controls, in the reading pane from 1024 to 2560 px and in the drawer, where the kind keeps its word only beside
 *  a title that leaves it the room, with no owner and with no priority too; the question keeps at least half the
 *  card's width at each width the two layouts draw; and at 1440, 1024 and 390 px nothing the card draws moves
 *  between its first drawing and the settled one, after a load and a reload, also when the decision block's own
 *  wording answers after the document's own text has landed.
 *  `main`'s column header (`ReadingPaneHead` in the pane's `header`) at 1440x900, read once at origin/main 807a53ea179
 *  on 2026-12-29 over the same four items: 98 px over a question, 94 px over a decision, 104 px over an approval
 *  request and 62 px over a thread, whose subject line under it ended at 94 px (origin/main 54b4fb9494d, 2026-12-30).
 *  On `main` from 768 to 1279 px no column header is drawn: the item opens over the list under a 44 px strip. */
import { buildIssuePath } from "../web/src/features/refs/page-routes";
import {
  createAsk,
  createComment,
  createIssue,
  createProject,
  listMyReplies,
  patchIssue,
  requestApproval,
  rewriteAsk,
  snoozeAsk,
  withOpenedAsk,
} from "./api";
import {
  asTester,
  badgeOf,
  PROJECT,
  rewriteRule,
  rewriteText,
  seedProject,
  seedSurface,
} from "./ask-card";
import {
  CARD_PARTS,
  expectOnePlaceEach,
  QUESTION_WORDS,
  settledParts,
  watchParts,
} from "./card-parts";
import { indexedBlockAsk } from "./editor";
import { setModelRules } from "./fake-model-helpers";
import { drawer } from "./inbox-drawer";
import { recordNumbers } from "./inbox-layout-widths";
import { inboxPane, openCardMore, readingView } from "./inbox-pane";
import { replyRowId, seedAskThread, seedCommentThread } from "./inbox-threads";
import { openInboxDrawer } from "./pick-writes";
import { sql } from "./psql";
import { SPLIT_WIDTH } from "./reading-pane";
import { sqlLiteral } from "./seed";
import { navigateInApp } from "./sends";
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
const MUTE_ROOM = 516;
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

function threadsTabPath({ issueKey, thread }: Item): string {
  return `${buildIssuePath({ key: issueKey, kind: "threads", record: thread })}?threads=1`;
}

async function openInThreadsTabFromInbox(page: Page, item: Item): Promise<Locator> {
  await openItem(page, item, "/?assignee=everyone");
  await navigateInApp(page, threadsTabPath(item));
  const opened = itemView(page).locator(item.card).filter({ visible: true }).first();
  await expect(opened, `the Threads tab's opened card ${item.card}`).toBeVisible();
  await page.waitForLoadState("networkidle");
  return opened;
}

async function openInThreadsTab(page: Page, item: Item): Promise<Locator> {
  await page.goto(threadsTabPath(item));
  const { card } = item;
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
          (part.childElementCount === 0 || part.matches("[data-inbox-approval-state]")) &&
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

for (const hasTouch of [false, true]) {
  const pointer = hasTouch ? "finger" : "mouse";
  // SLOW(>=2s): four items seeded, each opened in the Threads tab at two widths with one pointer.
  test(`on a phone the head of an item in an issue's Threads tab is one 36 px line, and an ask's body starts within 92 px of the top, as in the Inbox, with a ${pointer}`, async ({
    browser,
  }, testInfo) => {
    const items = await seedItems();
    const numbers: Record<string, number> = {};
    const context = await asUser(browser, "alice", { hasTouch });
    try {
      const page = await context.newPage();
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
          expect.soft(height, `${at}: the ${kind}'s head in the Threads tab`).toBe(PHONE_HEAD_LINE);
          if (kind === "thread") continue;
          expect
            .soft(above, `${at}: the space above the ${kind}'s body in the Threads tab`)
            .toBeLessThanOrEqual(PHONE_ABOVE_BODY[kind]);
        }
      }
    } finally {
      await context.close();
      await recordNumbers(testInfo, numbers, "threads");
    }
  });
}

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

for (const pointer of ["mouse", "finger"] as const) {
  for (const size of STILL_WIDTHS) {
    // SLOW(>=2s): four items seeded, each opened at one width with one pointer.
    test(`every control of a card's head is as high as the others, ${HEAD_CONTROL[pointer]} px with a ${pointer}, at ${size.width} px`, async ({
      browser,
    }, testInfo) => {
      const items = await seedItems();
      const numbers: Record<string, number> = {};
      const context = await asUser(browser, "alice", { hasTouch: pointer === "finger" });
      try {
        const page = await context.newPage();
        await page.setViewportSize(size);
        for (const kind of KINDS) {
          const at = `${size.width} px with a ${pointer}, a ${kind}`;
          const card = await openItem(page, items[kind]);
          const controls = await card
            .locator("[data-ask-head-controls] :is(a, button):not([data-ask-head-issue] *)")
            .filter({ visible: true })
            .evaluateAll((parts) =>
              parts.map((part) => ({
                height: part.getBoundingClientRect().height,
                name:
                  part.closest("[data-ask-head-priority]") === null
                    ? (part.getAttribute("aria-label") ?? part.textContent ?? "").split(/[: ]/u)[0]
                    : "Priority",
              }))
            );
          for (const { height, name } of controls) {
            numbers[`${name} ${kind} ${size.width} ${pointer}`] = height;
          }
          const drawn =
            kind === "thread" && size.width >= 768 && (await headSpace(card)) >= MUTE_ROOM
              ? ["Priority", "Mute", "Dismiss", "More"]
              : DRAWN_CONTROLS[kind];
          expect
            .soft(controls, `${at}: the head's controls`)
            .toEqual(drawn.map((name) => ({ height: HEAD_CONTROL[pointer], name })));
        }
      } finally {
        await context.close();
        await recordNumbers(testInfo, numbers, "control");
      }
    });
  }
}

const CORNER_INSET = 4;
const HEAD_CONTROLS = "[data-ask-head-controls] :is(a, button)";

interface PressArea {
  readonly bottom: number;
  readonly left: number;
  readonly name: string;
  readonly right: number;
  readonly top: number;
}

async function pressAreas(card: Locator, controls: string): Promise<PressArea[]> {
  return card
    .locator(controls)
    .filter({ visible: true })
    .evaluateAll(
      (parts, corner) =>
        parts.map((part) => {
          const face = part.getBoundingClientRect();
          const middle = Math.floor(face.left + face.width / 2);
          const row = Math.floor(face.top + face.height / 2);
          const last = (x: number, y: number, across: number, down: number) => {
            let far = 0;
            while (
              far < 500 &&
              part.contains(document.elementFromPoint(x + across * (far + 1), y + down * (far + 1)))
            ) {
              far += 1;
            }
            return far;
          };
          const first = middle - last(middle, row, -1, 0);
          const end = middle + last(middle, row, 1, 0);
          const columns = [first + corner, middle, end - corner];
          return {
            bottom: Math.min(...columns.map((x) => row + last(x, row, 0, 1))) + 1,
            left: first,
            name: (part.getAttribute("aria-label") ?? part.textContent ?? "").slice(0, 24),
            right: end + 1,
            top: Math.max(...columns.map((x) => row - last(x, row, 0, -1))),
          };
        }),
      CORNER_INSET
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

for (const { where, windows } of [
  {
    where: "from 768 px",
    windows: [...STILL_WIDTHS.slice(0, 2), { height: 900, width: 800 }],
  },
  { where: "on a phone", windows: [390, 360].map((width) => ({ height: 844, width })) },
]) {
  for (const size of windows) {
    for (const { host, kinds } of [
      { host: "Inbox", kinds: KINDS },
      { host: "Threads tab", kinds: ["question", "thread"] },
    ] as const) {
      // SLOW(>=2s): four items seeded, then in one place each card opened at one width with a finger and tapped in each corner of each control.
      test(`${where} a finger presses every control of a card's head over 44 by 44 px, and below 1280 px the asker's link under them over 44 px of height, at ${size.width} px in the ${host}`, async ({
        browser,
      }, testInfo) => {
        const items = await seedItems();
        const numbers: Record<string, number> = {};
        const context = await asUser(browser, "alice", { hasTouch: true });
        try {
          const page = await context.newPage();
          await watchParts(page, { controls: HEAD_CONTROLS });
          await page.setViewportSize(size);
          for (const kind of kinds) {
            const at = `${size.width} px, a ${kind} in the ${host}`;
            const card =
              host === "Inbox"
                ? await openItem(page, items[kind])
                : await openInThreadsTab(page, items[kind]);
            await settledParts(page, at);
            await page.locator("[data-inbox-pane-scroller]").evaluateAll((scrollers) => {
              for (const scroller of scrollers) scroller.scrollTo(0, 0);
            });
            await settledParts(page, `${at}, scrolled to its head`);
            const controls = await pressAreas(card, HEAD_CONTROLS);
            expect(controls.length, `${at}: the head's controls`).toBeGreaterThanOrEqual(2);
            for (const { bottom, left, name, right, top } of controls) {
              numbers[`${name} width ${kind} ${host} ${size.width}`] = right - left;
              numbers[`${name} height ${kind} ${host} ${size.width}`] = bottom - top;
              expect
                .soft(bottom - top, `${at}: the height ${name} takes`)
                .toBeGreaterThanOrEqual(44);
              expect
                .soft(right - left, `${at}: the width ${name} takes`)
                .toBeGreaterThanOrEqual(44);
            }
            const pressed = [...controls];
            if (size.width < 1280 && kind !== "thread") {
              const [asker] = await pressAreas(card, "[data-byline-name] a");
              if (asker === undefined) {
                throw new Error(`${at}: the byline draws no link to its asker`);
              }
              const height = asker.bottom - asker.top;
              numbers[`asker height ${kind} ${host} ${size.width}`] = height;
              expect
                .soft(height, `${at}: the height the asker's link takes`)
                .toBeGreaterThanOrEqual(44);
              pressed.push(asker);
            }
            await countTaps(page);
            for (const { bottom, left, right, top } of pressed) {
              for (const x of [left + CORNER_INSET, right - 1 - CORNER_INSET]) {
                for (const y of [top + CORNER_INSET, bottom - 1 - CORNER_INSET])
                  await page.touchscreen.tap(x, y);
              }
            }
            await expect
              .soft(
                card.locator('[data-taps="4"]'),
                `${at}: the controls and links that took a tap ${CORNER_INSET} px inside each corner of their area`
              )
              .toHaveCount(pressed.length);
          }
        } finally {
          await context.close();
          await recordNumbers(testInfo, numbers, "press");
        }
      });
    }
  }
}

for (const { badgeTakes, question, size, where } of [
  {
    badgeTakes: 44,
    question: "https://ci.example.test/runbook says to retry. Keep retrying a refused lease?",
    size: { height: 844, width: 390 },
    where: "on a phone",
  },
  {
    badgeTakes: 36,
    question:
      "https://ci.example.test/runbooks/leases/refused-leases-and-their-retries says to retry. Keep retrying a refused lease?",
    size: { height: 900, width: 1280 },
    where: "at 1280 px",
  },
]) {
  // SLOW(>=2s): one question seeded and rewritten, then its card read at one width with a finger.
  test(`${where} a finger presses the rewrite badge over ${badgeTakes} px of height under the head's controls, and a link that opens the question keeps its whole face`, async ({
    browser,
  }) => {
    await seedProject();
    const issue = await createIssue({
      assignee: "alice",
      force: true,
      project: PROJECT,
      title: "Lease retries",
    });
    const { id } = await createAsk(issue.key, { options: OPTIONS, question }, asTester);
    await setModelRules([rewriteRule(rewriteText(question, OPTIONS.slice(0, 1)))]);
    const context = await asUser(browser, "alice", { hasTouch: true });
    try {
      const page = await context.newPage();
      await page.setViewportSize(size);
      await page.goto(`/?item=${id}`);
      const card = itemView(page).locator(`[data-ask-card="${id}"]`).first();
      await expect(card).toBeVisible();
      await rewriteAsk(id);
      await expect(badgeOf(card)).toHaveText("Rewrite failed", { timeout: 20_000 });
      await frames(page, 4);
      for (const { bottom, name, top } of await pressAreas(card, HEAD_CONTROLS)) {
        expect.soft(bottom - top, `the height ${name} takes`).toBeGreaterThanOrEqual(44);
      }
      const [badge] = await pressAreas(card, "[data-byline-badge] > button");
      if (badge === undefined) throw new Error("the byline draws no rewrite badge");
      expect
        .soft(badge.bottom - badge.top, "the height the badge takes")
        .toBeGreaterThanOrEqual(badgeTakes);
      const link = card.locator("[data-ask-question] a").first();
      const lines = await link.evaluate((node) =>
        Array.from(node.getClientRects(), ({ bottom, left, right, top }) => ({
          bottom,
          left,
          right,
          top,
        }))
      );
      const [first] = lines;
      if (first === undefined) throw new Error("the question draws no link");
      const over = await card
        .locator(size.width < 768 ? "[data-byline-name] a" : "[data-byline-badge] > button")
        .boundingBox();
      if (over === null) throw new Error("the byline draws no control over the question's link");
      expect(first.left, "the question's link starts under the byline's control").toBeLessThan(
        over.x + 8
      );
      expect(first.right, "the question's link reaches under the byline's control").toBeGreaterThan(
        over.x + 8
      );
      expect(first.top, "the question's link starts in the 8 px under that control").toBeLessThan(
        over.y + over.height + 8
      );
      const elsewhere = await link.evaluate((node, boxes) => {
        const lost: string[] = [];
        for (const { bottom, left, right, top } of boxes) {
          for (let x = Math.ceil(left) + 1; x < right - 1; x += 4) {
            for (let y = Math.ceil(top) + 1; y < bottom - 1; y += 2) {
              if (!node.contains(document.elementFromPoint(x, y))) lost.push(`${x},${y}`);
            }
          }
        }
        return lost;
      }, lines);
      expect(elsewhere, "the points of the question's link that another control takes").toEqual([]);
    } finally {
      await context.close();
    }
  });
}

const LONG_TITLE =
  "Move the ledger cluster to the mirror before the export window closes on Sunday, keep the old replicas readable for one week and hand every refused lease back at once";
const SHORT_TITLE = "Lease log";

interface TitledItem extends Item {
  readonly assigns: boolean;
  readonly at: string;
  readonly dismisses: boolean;
  readonly muteGivesWay: boolean;
  readonly snoozes: boolean;
}

async function seedTitled(
  title: string,
  facts: { readonly owned: boolean; readonly priority?: number; readonly urgency: string }
): Promise<TitledItem[]> {
  const { owned, priority, urgency } = facts;
  const issue = await createIssue({
    assignee: "alice",
    force: true,
    project: "INFRA",
    spec: `# Move order\n\n:::ask{#move-order urgency="${urgency}" multiple="false"}\nWhich one moves first?\n\n- The mirror: It holds no lease.\n- The ledger: It holds every lease.\n:::\n`,
    title,
  });
  if (priority !== undefined) await patchIssue(issue.key, { priority });
  const question = await createAsk(
    issue.key,
    { options: OPTIONS, question: "Keep retrying a refused lease?" },
    asTester
  );
  const decision = await indexedBlockAsk(issue.key, "move-order");
  const approval = withOpenedAsk(
    await requestApproval(issue.primary_artifact_id, { summary: "The plan." }, asTester)
  ).ask;
  const asked = await createAsk(issue.key, { question: "Hand the lease back?" }, asTester);
  await createComment(issue.key, { ask_id: asked.id, body: "Is it measured?" }, { login: "alice" });
  await createComment(issue.key, { ask_id: asked.id, body: "Yes, 23 minutes." }, asTester);
  const thread = await seedCommentThread(issue.key, "How far back?", "One hour.");
  const asks = [question, decision, approval, asked].map(({ id }) => sqlLiteral(id));
  await sql(`UPDATE asks SET urgency = ${sqlLiteral(urgency)} WHERE id IN (${asks.join(", ")})`);
  if (!owned) await sql(`UPDATE issues SET assignee = '' WHERE key = ${sqlLiteral(issue.key)}`);
  const of = owned ? "an issue with no priority" : "an issue with no owner";
  const ask = (kind: string, id: string): TitledItem => ({
    assigns: !owned,
    at: `${kind} of ${of}`,
    card: `[data-ask-card="${id}"]`,
    dismisses: false,
    issueKey: issue.key,
    muteGivesWay: false,
    row: id,
    snoozes: true,
    thread: id,
  });
  return [
    ask("a question", question.id),
    ask("a decision", decision.id),
    ask("an approval", approval.id),
    ...(owned
      ? []
      : [
          {
            ...ask("a question's thread", asked.id),
            card: "article",
            dismisses: true,
            row: replyRowId(asked.id),
          },
        ]),
    {
      ...ask("a thread", thread),
      assigns: false,
      card: `article[data-inbox-thread-card="${thread}"]`,
      dismisses: true,
      muteGivesWay: true,
      row: replyRowId(thread),
      snoozes: false,
    },
  ];
}

async function seedLongTitles(): Promise<TitledItem[]> {
  await createProject({ default_assignee: "alice", key: "INFRA", name: "Infra" });
  await sql("UPDATE projects SET next_number = 6758 WHERE key = 'INFRA'");
  return [
    ...(await seedTitled(LONG_TITLE, { owned: false, priority: 1, urgency: "high" })),
    ...(await seedTitled(LONG_TITLE, { owned: true, urgency: "blocking" })),
  ];
}

interface ControlsLine {
  readonly assign: readonly string[];
  readonly clear: readonly string[];
  readonly lines: number;
  readonly mute: readonly string[];
  readonly names: readonly string[];
}

async function readControlsLine(card: Locator): Promise<ControlsLine> {
  const line = await card.evaluate((frame) => {
    const controls = frame.querySelector<HTMLElement>("[data-ask-head-controls]");
    if (controls === null) throw new Error("the head draws no controls");
    const box = (node: Element) => node.getBoundingClientRect();
    const drawn = [...controls.querySelectorAll("a, button")].filter((control) =>
      control.checkVisibility()
    );
    const inHead = drawn.some((control) => control.matches("[data-inbox-assign]"));
    const muteInHead = drawn.some((control) => control.matches("[data-inbox-mute]"));
    const band = box(controls);
    const head = box(controls.closest("[data-ask-card-head]") ?? frame);
    const group = controls.lastElementChild;
    const margin = group === null ? 0 : Number.parseFloat(getComputedStyle(group).marginRight) || 0;
    const edge = Math.min(band.right + Math.max(0, -margin), box(frame).right);
    const apart = (a: DOMRect, b: DOMRect) =>
      a.right <= b.left + 0.5 ||
      b.right <= a.left + 0.5 ||
      a.bottom <= b.top + 0.5 ||
      b.bottom <= a.top + 0.5;
    const named = (control: Element) =>
      (control.getAttribute("aria-label") ?? control.textContent ?? "").slice(0, 32);
    const clear = drawn.flatMap((control, at) => {
      const own = box(control);
      const clashes = drawn
        .slice(at + 1)
        .filter((other) => !apart(own, box(other)))
        .map(
          (other) =>
            `${named(control)} and ${named(other)} share ${Math.round(Math.min(own.right, box(other).right) - Math.max(own.left, box(other).left))} px`
        );
      if (own.left < head.left - 0.5) {
        clashes.push(`${named(control)} leaves the head by ${Math.round(head.left - own.left)} px`);
      }
      if (own.right > edge + 0.5) {
        clashes.push(`${named(control)} leaves the line by ${Math.round(own.right - edge)} px`);
      }
      return clashes;
    });
    return {
      assign: inHead ? ["head"] : [],
      clear,
      lines: new Set(
        drawn.map((control) => Math.round((box(control).top + box(control).bottom) / 2))
      ).size,
      mute: muteInHead ? ["head"] : [],
      names: drawn.map(
        (control) => control.getAttribute("aria-label") ?? control.textContent ?? ""
      ),
    };
  });
  const menu = await openCardMore(card);
  const rows = await menu.getByRole("menuitem", { name: /^Assign / }).count();
  const muteRows = await menu.getByRole("menuitem", { name: /^Mute: / }).count();
  await card.page().keyboard.press("Escape");
  await expect(menu).toBeHidden();
  return {
    ...line,
    assign: [...line.assign, ...(rows === 0 ? [] : ["More"])],
    mute: [...line.mute, ...(muteRows === 0 ? [] : ["More"])],
  };
}

interface TitledHead {
  readonly controlsBeside: boolean;
  readonly head: number;
  readonly issue: number;
  readonly kindName: string;
  readonly kindTooltip: string | null;
  readonly kindWord: boolean;
  readonly room: number;
  readonly space: number;
  readonly title: number;
  readonly titleLines: number;
  readonly wordNeeds: number;
}

const ASSIGN_ROOM = 1024;
const KIND_WORD_ROOM = 816;
const SNOOZED_WORDS_ROOM = 576;
const TIGHT_ROOM = 592;
const UNSNOOZE_WORD_ROOM = 640;

function headSpace(card: Locator): Promise<number> {
  return card.evaluate((frame) => {
    let node = frame.querySelector<HTMLElement>("[data-ask-head-controls]");
    while (node !== null && !getComputedStyle(node).containerName.includes("askhead")) {
      node = node.parentElement;
    }
    if (node === null) throw new Error("the head stands in no askhead container");
    const style = getComputedStyle(node);
    return (
      node.getBoundingClientRect().width -
      Number.parseFloat(style.paddingLeft) -
      Number.parseFloat(style.paddingRight)
    );
  });
}

async function readTitledHead(card: Locator): Promise<TitledHead> {
  const space = await headSpace(card);
  const read = await card.evaluate((frame) => {
    const part = (selector: string): HTMLElement => {
      const found = frame.querySelector<HTMLElement>(`[data-ask-card-head] ${selector}`);
      if (found === null) throw new Error(`the head draws no ${selector}`);
      return found;
    };
    const box = (node: Element) => node.getBoundingClientRect();
    const title = part("[data-card-issue-title]");
    const head = title.closest("[data-pane-head-line]") ?? title.closest("[data-ask-card-head]");
    if (head === null) throw new Error("the title stands in no head");
    const kind = part("[data-ask-kind]");
    const word = part("[data-ask-kind-word]");
    const controls = part("[data-ask-head-controls]");
    const drawn = [...controls.querySelectorAll("a, button")].filter(
      (control) => control.checkVisibility() && control.closest("[data-ask-head-issue]") === null
    );
    const words = document.createRange();
    words.selectNodeContents(word);
    const wordNeeds =
      words.getBoundingClientRect().width + Number.parseFloat(getComputedStyle(kind).columnGap);
    const kindWord = box(word).width > 1.5;
    const titleBox = box(title);
    const middle = (rect: DOMRect) => (rect.top + rect.bottom) / 2;
    return {
      controlsBeside: drawn.every(
        (control) => Math.abs(middle(box(control)) - middle(titleBox)) <= 4
      ),
      head: box(head).width,
      issue: box(part("[data-ask-head-issue]")).width,
      kindName: word.textContent ?? "",
      kindTooltip: kind.getAttribute("title"),
      kindWord,
      room: titleBox.width + (kindWord ? wordNeeds : 0),
      title: titleBox.width,
      titleLines: Math.round(
        titleBox.height / Number.parseFloat(getComputedStyle(title).lineHeight)
      ),
      wordNeeds,
    };
  });
  return { ...read, space };
}

function expectTitledHead(
  read: TitledHead,
  line: ControlsLine,
  { assigns, at: item, dismisses, muteGivesWay }: TitledItem,
  {
    at,
    controlLines,
    numbers,
    phone,
    share,
  }: {
    at: string;
    controlLines: number;
    numbers: Record<string, number>;
    phone: boolean;
    share: number;
  }
): void {
  const where = `${at}, ${item}`;
  numbers[`head ${where}`] = Math.round(read.head);
  numbers[`issue ${where}`] = Math.round(read.issue);
  numbers[`percent ${where}`] = Math.round((100 * read.issue) / read.head);
  expect
    .soft(read.issue / read.head, `${where}: the issue's share of the head`)
    .toBeGreaterThanOrEqual(share);
  const assign = !phone && read.space >= ASSIGN_ROOM ? "head" : "More";
  expect
    .soft(
      {
        assign: line.assign,
        clear: line.clear,
        controlLines: line.lines,
        controlsBeside: read.controlsBeside,
        mute: line.mute,
        titleLines: read.titleLines,
      },
      `${where}: the title's one line, the controls ${phone ? "under" : "beside"} it, and where Assign to me and Mute stand`
    )
    .toEqual({
      assign: assigns ? [assign] : [],
      clear: [],
      controlLines,
      controlsBeside: !phone,
      mute: dismisses ? [!phone && muteGivesWay && read.space >= MUTE_ROOM ? "head" : "More"] : [],
      titleLines: 1,
    });
  if (phone) {
    const spare = read.room - read.wordNeeds - read.head / 2;
    if (Math.abs(spare) > 1) {
      expect
        .soft(read.kindWord, `${where}: the kind's word is drawn where half the head stays free`)
        .toBe(spare > 0);
    }
  } else {
    expect
      .soft(read.kindWord, `${where}: the kind's word by the head's width alone`)
      .toBe(read.space >= KIND_WORD_ROOM);
  }
  if (!read.kindWord) {
    expect.soft(read.kindTooltip, `${where}: the glyph's tooltip`).toBe(read.kindName);
  }
}

const TITLE_WIDTHS = [1024, 1146, 1440, 1920, 2560] as const;

for (const of of ["an issue with no owner", "an issue with no priority"]) {
  for (const pointer of ["mouse", "finger"] as const) {
    // SLOW(>=2s): nine items seeded, the five or four of one issue each opened once with one pointer and read at five widths.
    test(`a long title keeps at least 30% of the head on its one line, with every control beside it, in the reading pane from 1024 to 2560 px, on ${of}, with a ${pointer}`, async ({
      browser,
    }, testInfo) => {
      const items = (await seedLongTitles()).filter(({ at }) => at.endsWith(` of ${of}`));
      expect(items.length, `the items seeded on ${of}`).toBe(
        of === "an issue with no owner" ? 5 : 4
      );
      const listed = ((await listMyReplies({ kind: ["reply"] })).rows ?? []).map(
        ({ thread_id }) => thread_id
      );
      expect(
        items
          .filter(({ row, thread }) => row === replyRowId(thread) && !listed.includes(thread))
          .map(({ at }) => at),
        `the Reply threads seeded on ${of} that the Reply list leaves out, so that the reading pane opens another item`
      ).toEqual([]);
      const numbers: Record<string, number> = {};
      const context = await asUser(browser, "alice", { hasTouch: pointer === "finger" });
      try {
        const page = await context.newPage();
        for (const item of items) {
          await page.setViewportSize({ height: 900, width: TITLE_WIDTHS[0] });
          const card = await openItem(page, item, "/?assignee=everyone");
          for (const width of TITLE_WIDTHS) {
            await page.setViewportSize({ height: 900, width });
            await frames(page, 4);
            const read = await readTitledHead(card);
            const line = await readControlsLine(card);
            const at = `${width} px with a ${pointer}`;
            expectTitledHead(read, line, item, {
              at,
              controlLines: 1,
              numbers,
              phone: false,
              share: 0.3,
            });
          }
        }
      } finally {
        await context.close();
        await recordNumbers(testInfo, numbers, "title");
      }
    });
  }
}

// SLOW(>=2s): seventeen items seeded, two of them snoozed, and fourteen read in the drawer at three widths.
test("in the drawer a long title keeps at least 25% of the head on its one line in every state, snoozed too, the kind is a named glyph beside a short title too, and Assign to me stands in More", async ({
  page,
}, testInfo) => {
  const items = (await seedLongTitles()).filter(
    ({ assigns, dismisses, snoozes }) => assigns || !dismisses || !snoozes
  );
  const short = await seedTitled(SHORT_TITLE, { owned: false, priority: 1, urgency: "high" });
  const [, , approval, asked] = await seedTitled(LONG_TITLE, {
    owned: false,
    priority: 1,
    urgency: "high",
  });
  if (approval === undefined || asked === undefined)
    throw new Error("no item to snooze was seeded");
  const snoozed = [approval, asked].map((item) => ({ ...item, at: `${item.at}, snoozed` }));
  for (const { thread } of snoozed) await snoozeAsk(thread, "9999-12-31T00:00:00.000Z");
  const numbers: Record<string, number> = {};
  await page.addInitScript(() =>
    window.localStorage.setItem("dispatch.inbox.view:alice", "?assignee=everyone")
  );
  try {
    for (const width of [1440, 1024, 390]) {
      const phone = width < 768;
      await page.setViewportSize({ height: 900, width });
      await page.goto("/agents");
      await openInboxDrawer(page);
      const cardOf = async (item: TitledItem) => {
        const card = drawer(page).locator(`[data-inbox-row="${item.row}"]`);
        await card.scrollIntoViewIfNeeded();
        await expect(card.locator("[data-ask-head-controls]"), item.at).toBeVisible();
        await frames(page, 4);
        return card;
      };
      for (const item of items) {
        const card = await cardOf(item);
        const read = await readTitledHead(card);
        const at = `the drawer at ${width} px`;
        const line = await readControlsLine(card);
        const controlLines = phone && item.dismisses && item.snoozes ? 2 : 1;
        expectTitledHead(read, line, item, {
          at,
          controlLines,
          numbers,
          phone,
          share: phone ? 0.5 : 0.25,
        });
      }
      for (const item of short) {
        const card = await cardOf(item);
        const at = `the drawer at ${width} px, ${item.at} with a short title`;
        await expect
          .soft(card.locator("[data-ask-head-issue] a").first(), `${at}: the issue's name`)
          .toHaveAccessibleName(new RegExp(` ${SHORT_TITLE}$`, "u"));
        if (item === short[0]) {
          await expect
            .soft(card.locator("[data-card-issue-title]"), `${at}: the title drawn whole`)
            .toHaveText(SHORT_TITLE);
        }
        expect.soft((await readTitledHead(card)).kindWord, `${at}: the kind's word`).toBe(phone);
      }
      const fold = drawer(page).getByRole("button", { name: /^Snoozed \(\d+\)/u });
      if ((await fold.getAttribute("aria-expanded")) === "false") await fold.click();
      for (const item of snoozed) {
        const card = await cardOf(item);
        const at = `the drawer at ${width} px`;
        const where = `${at}, ${item.at}`;
        const back = card
          .locator("[data-ask-card-head]")
          .getByRole("button", { name: /^Un-snooze INFRA-\d+/u });
        await expect.soft(back, `${where}: Un-snooze`).toBeVisible();
        await expect
          .soft(card.locator("[data-ask-card-head] [data-inbox-snoozed-until] > span"), where)
          .toHaveText("Snoozed until you clear it");
        if (!phone) {
          await expect
            .soft(back, `${where}: Un-snooze's tooltip`)
            .toHaveAttribute("title", /\. Snoozed until you clear it$/u);
        }
        expectTitledHead(await readTitledHead(card), await readControlsLine(card), item, {
          at,
          controlLines: phone && item.dismisses ? 2 : 1,
          numbers,
          phone,
          share: phone ? 0.5 : 0.25,
        });
      }
    }
  } finally {
    await recordNumbers(testInfo, numbers, "drawer");
  }
});

// SLOW(>=2s): one question the reader replied to seeded, then its card read in the drawer at 1440 px with a mouse and with a finger, in a head of 477, 596 and 588 px.
test("below 37 rem the head takes its tight form: 4 px gaps, Snooze as its clock alone and the priority without its arrow, with a mouse Snooze and More 28 px wide, Snooze keeping its name, its menu and its tooltip; from 37 rem both keep their arrows", async ({
  browser,
}) => {
  await createProject({ default_assignee: "alice", key: "INFRA", name: "Infra" });
  const [, , , asked] = await seedTitled(LONG_TITLE, {
    owned: false,
    priority: 1,
    urgency: "high",
  });
  if (asked === undefined) throw new Error("no question the reader replied to was seeded");
  for (const pointer of ["mouse", "finger"] as const) {
    const context = await asUser(browser, "alice", { hasTouch: pointer === "finger" });
    try {
      const page = await context.newPage();
      await page.addInitScript(() =>
        window.localStorage.setItem("dispatch.inbox.view:alice", "?assignee=everyone")
      );
      await page.setViewportSize({ height: 900, width: 1440 });
      await page.goto("/agents");
      await openInboxDrawer(page);
      const card = drawer(page).locator(`[data-inbox-row="${asked.row}"]`);
      await card.scrollIntoViewIfNeeded();
      const snooze = card.locator("[data-ask-card-head] [data-inbox-snooze]");
      await expect(snooze, `with a ${pointer}: Snooze in the drawer's head`).toBeVisible();
      const priorityIcons = new Map<string, number>();
      for (const target of [null, TIGHT_ROOM + 4, TIGHT_ROOM - 4]) {
        const grow = target === null ? null : target - (await headSpace(card));
        await drawer(page).evaluate((aside, by) => {
          aside.style.maxWidth = by === null ? "" : `${aside.getBoundingClientRect().width + by}px`;
        }, grow);
        await frames(page, 4);
        const space = await headSpace(card);
        const at = `with a ${pointer}, a head of ${space} px`;
        if (target !== null)
          expect(Math.abs(space - target), `${at}: the head's width`).toBeLessThan(1);
        const arrow = space >= TIGHT_ROOM;
        const drawn = await card.evaluate((frame) => {
          const width = (selector: string) =>
            frame.querySelector(`[data-ask-card-head] ${selector}`)?.getBoundingClientRect()
              .width ?? 0;
          const icons = (selector: string) =>
            [...frame.querySelectorAll(`[data-ask-card-head] ${selector} svg`)].filter(
              (icon) => icon.getBoundingClientRect().width > 0
            ).length;
          const controls = frame.querySelector("[data-ask-head-controls]");
          return {
            gap: controls === null ? 0 : Number.parseFloat(getComputedStyle(controls).columnGap),
            more: width("[data-ask-more]"),
            priority: icons("[data-ask-head-priority]"),
            snooze: width("[data-inbox-snooze]"),
            snoozeIcons: icons("[data-inbox-snooze]"),
          };
        });
        priorityIcons.set(at, drawn.priority);
        expect.soft(drawn.snoozeIcons, `${at}: the icons Snooze draws`).toBe(arrow ? 2 : 1);
        expect.soft(drawn.gap, `${at}: the gap between the head's parts`).toBe(arrow ? 8 : 4);
        if (pointer === "mouse" && arrow) {
          expect
            .soft(drawn.snooze, `${at}: Snooze is wider than More`)
            .toBeGreaterThan(drawn.more + 8);
          expect.soft(drawn.more, `${at}: More's width`).toBe(32);
        } else if (pointer === "mouse") {
          expect
            .soft([drawn.snooze, drawn.more], `${at}: the widths of Snooze and More`)
            .toEqual([28, 28]);
        }
        await expect
          .soft(snooze, `${at}: Snooze's name`)
          .toHaveAccessibleName(/^Snooze INFRA-\d+/u);
        await expect
          .soft(snooze, `${at}: Snooze's menu`)
          .toHaveAttribute("aria-haspopup", "listbox");
        if (pointer === "mouse") {
          await expect
            .soft(
              card.locator("[data-ask-card-head] [title^='Snooze INFRA-']"),
              `${at}: Snooze's tooltip`
            )
            .toHaveCount(1);
        }
        const line = await readControlsLine(card);
        expect.soft({ clear: line.clear, lines: line.lines }, `${at}: the head's line`).toEqual({
          clear: [],
          lines: 1,
        });
        if (pointer === "finger") {
          for (const { bottom, name, top } of await pressAreas(card, HEAD_CONTROLS)) {
            expect.soft(bottom - top, `${at}: the height ${name} takes`).toBeGreaterThanOrEqual(44);
          }
        }
      }
      const [natural, wide, tight] = [...priorityIcons.values()];
      expect
        .soft([wide - tight, natural], `with a ${pointer}: the priority's arrow from 37 rem only`)
        .toEqual([1, tight]);
    } finally {
      await context.close();
    }
  }
});

function takenFaces(card: Locator): Promise<string[]> {
  return card.evaluate((frame, selector) => {
    const named = (node: Element | null) =>
      (
        node?.closest("a, button")?.getAttribute("aria-label") ??
        node?.textContent ??
        "nothing"
      ).slice(0, 32);
    return [...frame.querySelectorAll(selector)]
      .filter((control) => control.checkVisibility())
      .flatMap((control) => {
        const face = control.getBoundingClientRect();
        const x = (face.left + face.right) / 2;
        const y = (face.top + face.bottom) / 2;
        return [
          [face.left + 1, y],
          [face.right - 1, y],
          [x, face.top + 1],
          [x, face.bottom - 1],
        ].flatMap(([left = 0, top = 0]) => {
          const hit = document.elementFromPoint(left, top);
          return control.contains(hit)
            ? []
            : [`${named(control)} at ${Math.round(left)},${Math.round(top)} goes to ${named(hit)}`];
        });
      });
  }, HEAD_CONTROLS);
}

interface DrawerTouchItems {
  readonly asked: TitledItem;
  readonly items: readonly TitledItem[];
  readonly owned: TitledItem;
  readonly snoozed: readonly TitledItem[];
  readonly thread: TitledItem;
}

async function seedDrawerTouch(): Promise<DrawerTouchItems> {
  const items = (await seedLongTitles()).filter(
    ({ assigns, dismisses, snoozes }) => assigns || !dismisses || !snoozes
  );
  const [, , approval, replied] = await seedTitled(LONG_TITLE, {
    owned: false,
    priority: 1,
    urgency: "high",
  });
  const [, , , asked, thread, owned] = items;
  if (
    approval === undefined ||
    replied === undefined ||
    asked === undefined ||
    thread === undefined ||
    owned === undefined
  ) {
    throw new Error("an item was not seeded");
  }
  const snoozed = [approval, replied].map((item) => ({ ...item, at: `${item.at}, snoozed` }));
  for (const { thread: id } of snoozed) await snoozeAsk(id, "9999-12-31T00:00:00.000Z");
  return { asked, items, owned, snoozed, thread };
}

async function openDrawerAt(page: Page, width: number): Promise<string> {
  await page.addInitScript(() =>
    window.localStorage.setItem("dispatch.inbox.view:alice", "?assignee=everyone")
  );
  await page.setViewportSize({ height: 900, width });
  await page.goto("/agents");
  await openInboxDrawer(page);
  const fold = drawer(page).getByRole("button", { name: /^Snoozed \(\d+\)/u });
  if ((await fold.getAttribute("aria-expanded")) === "false") await fold.click();
  return page.url();
}

async function drawerCard(page: Page, item: TitledItem): Promise<Locator> {
  const card = drawer(page).locator(`[data-inbox-row="${item.row}"]`);
  await expect(card.locator("[data-ask-head-controls]"), item.at).toBeVisible();
  await card.evaluate((node) => node.scrollIntoView({ block: "center" }));
  await frames(page, 4);
  return card;
}

for (const width of [1440, 1024, 800]) {
  // SLOW(>=2s): sixteen items seeded, two of them snoozed, each card read in the drawer with a finger at one width and two of them marked and cleared by a tap, then at 1440 px a thread dismissed.
  test(`in the drawer at ${width} px with a finger the title keeps 25% of the head on its one line, and the mark takes a tap from the card's edge and opens nothing${width === 1440 ? ", and Dismiss a tap on its last letter" : ""}`, async ({
    browser,
  }, testInfo) => {
    const { asked, items, owned, snoozed, thread } = await seedDrawerTouch();
    const numbers: Record<string, number> = {};
    const context = await asUser(browser, "alice", { hasTouch: true });
    try {
      const page = await context.newPage();
      const address = await openDrawerAt(page, width);
      for (const item of [...items, ...snoozed]) {
        const at = `${width} px, ${item.at}`;
        const card = await drawerCard(page, item);
        const read = await readTitledHead(card);
        numbers[`percent ${at}`] = Math.round((100 * read.issue) / read.head);
        expect
          .soft(read.issue / read.head, `${at}: the issue's share of the head`)
          .toBeGreaterThanOrEqual(0.25);
        const line = await readControlsLine(card);
        expect.soft({ clear: line.clear, lines: line.lines }, `${at}: the head's line`).toEqual({
          clear: [],
          lines: 1,
        });
      }
      for (const item of [asked, owned]) {
        const at = `${width} px, ${item.at}`;
        const card = await drawerCard(page, item);
        const mark = card.locator("[data-ask-head-controls] [data-inbox-mark]");
        const drawnBox = await mark.boundingBox();
        const head = await card.locator("[data-ask-card-head]").boundingBox();
        if (drawnBox === null || head === null) throw new Error(`${at}: the head is not drawn`);
        expect.soft([drawnBox.width, drawnBox.height], `${at}: the box drawn`).toEqual([16, 16]);
        const middle = drawnBox.y + drawnBox.height / 2;
        await page.touchscreen.tap(head.x + 4, middle);
        await expect
          .soft(mark, `${at}: a tap beside the box marks the card`)
          .toHaveAttribute("aria-checked", "true");
        await page.touchscreen.tap(head.x + 4, middle);
        await expect
          .soft(mark, `${at}: a second tap there clears the mark`)
          .toHaveAttribute("aria-checked", "false");
        expect.soft(page.url(), `${at}: the taps opened nothing`).toBe(address);
        await expect.soft(drawer(page), `${at}: the drawer stays open`).toBeVisible();
      }
      if (width !== 1440) return;
      await page.goto("/agents");
      await openInboxDrawer(page);
      const card = await drawerCard(page, thread);
      const dismiss = card.locator("[data-ask-head-controls] [data-inbox-dismiss]");
      const letter = await dismiss.evaluate((control) => {
        const walker = document.createTreeWalker(control, NodeFilter.SHOW_TEXT);
        let last: Text | null = null;
        for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
          if ((node.textContent ?? "").trim() !== "" && node instanceof Text) last = node;
        }
        if (last === null) throw new Error("Dismiss draws no word");
        const range = document.createRange();
        const end = (last.textContent ?? "").trimEnd().length;
        range.setStart(last, end - 1);
        range.setEnd(last, end);
        return range.getBoundingClientRect().toJSON() as DOMRect;
      });
      await page.touchscreen.tap(letter.x + letter.width / 2, letter.y + letter.height / 2);
      await expect(card, "a tap on Dismiss's last letter dismisses the thread").toHaveCount(0);
      await expect(
        drawer(page).locator('[data-ask-more][aria-expanded="true"]'),
        "the tap on Dismiss opens no More"
      ).toHaveCount(0);
    } finally {
      await context.close();
      await recordNumbers(testInfo, numbers, "drawer touch");
    }
  });

  // SLOW(>=2s): sixteen items seeded, two of them snoozed, each card read in the drawer with a finger at one width and tapped in each corner of each control.
  test(`in the drawer at ${width} px a finger presses every control of a card's head over 44 by 44 px and no press area lies over another control`, async ({
    browser,
  }, testInfo) => {
    const { items, snoozed } = await seedDrawerTouch();
    const numbers: Record<string, number> = {};
    const context = await asUser(browser, "alice", { hasTouch: true });
    try {
      const page = await context.newPage();
      await openDrawerAt(page, width);
      await countTaps(page);
      for (const item of [...items, ...snoozed]) {
        const where = `${width} px, ${item.at}`;
        const tapped = await drawerCard(page, item);
        expect
          .soft(await takenFaces(tapped), `${where}: the faces another press area takes`)
          .toEqual([]);
        const controls = await pressAreas(tapped, HEAD_CONTROLS);
        for (const { bottom, left, name, right, top } of controls) {
          numbers[`${name} width ${where}`] = right - left;
          numbers[`${name} height ${where}`] = bottom - top;
          expect
            .soft(bottom - top, `${where}: the height ${name} takes`)
            .toBeGreaterThanOrEqual(44);
          expect.soft(right - left, `${where}: the width ${name} takes`).toBeGreaterThanOrEqual(44);
        }
        for (const { bottom, left, right, top } of controls) {
          for (const x of [left + CORNER_INSET, right - 1 - CORNER_INSET]) {
            for (const y of [top + CORNER_INSET, bottom - 1 - CORNER_INSET])
              await page.touchscreen.tap(x, y);
          }
        }
        await expect
          .soft(
            tapped.locator('[data-taps="4"]'),
            `${where}: the controls that took a tap in each corner`
          )
          .toHaveCount(controls.length);
      }
    } finally {
      await context.close();
      await recordNumbers(testInfo, numbers, "drawer touch");
    }
  });
}

async function seedStates(): Promise<TitledItem[]> {
  await createProject({ default_assignee: "alice", key: "INFRA", name: "Infra" });
  const high = await seedTitled(LONG_TITLE, { owned: false, priority: 1, urgency: "high" });
  const [later] = await seedTitled(LONG_TITLE, { owned: false, priority: 1, urgency: "high" });
  const [, , , blocking] = await seedTitled(LONG_TITLE, {
    owned: false,
    priority: 1,
    urgency: "blocking",
  });
  const [, , , blockingLater] = await seedTitled(LONG_TITLE, {
    owned: false,
    priority: 1,
    urgency: "blocking",
  });
  const [question, , approval, replied, thread] = high;
  if (
    question === undefined ||
    approval === undefined ||
    replied === undefined ||
    thread === undefined ||
    later === undefined ||
    blocking === undefined ||
    blockingLater === undefined
  ) {
    throw new Error("a state was not seeded");
  }
  const soon = new Date(Date.now() + 13 * 3_600_000 - 60_000).toISOString();
  for (const { thread: id } of [later, blockingLater]) await snoozeAsk(id, soon);
  const answered = await seedAskThread(question.issueKey, "Ship the mirror first?", "Shipped.");
  return [
    { ...question, at: "an open question, High" },
    { ...later, at: "an open question, High, snoozed until a time" },
    { ...replied, at: "a question the reader replied to, High" },
    { ...blocking, at: "a question the reader replied to, Blocking" },
    { ...blockingLater, at: "a question the reader replied to, Blocking, snoozed until a time" },
    {
      ...replied,
      at: "an answered question's thread with a new reply",
      row: replyRowId(answered),
      thread: answered,
    },
    { ...approval, at: "an approval, High" },
    { ...thread, at: "a comment thread" },
  ];
}

function partWidths(card: Locator): Promise<string> {
  return card.evaluate((frame) => {
    const drawnParts = (node: Element): Element[] =>
      [...node.children].flatMap((child) =>
        getComputedStyle(child).display === "contents" || child.matches(".ml-auto")
          ? drawnParts(child)
          : [child]
      );
    const named = (part: Element) =>
      part.getAttribute("aria-label") ??
      [...part.attributes].map(({ name }) => name).find((name) => name.startsWith("data-")) ??
      (part.textContent ?? "").slice(0, 16);
    const controls = frame.querySelector("[data-ask-head-controls]");
    const kind = frame.querySelector("[data-ask-kind]");
    return [...(controls === null ? [] : drawnParts(controls)), ...(kind === null ? [] : [kind])]
      .map((part) => [named(part).slice(0, 24), part.getBoundingClientRect().width] as const)
      .filter(([, width]) => width > 0)
      .map(([name, width]) => `${name} ${Math.round(width)}`)
      .join(", ");
  });
}

async function expectShare(
  card: Locator,
  at: string,
  share: number,
  numbers: Record<string, number>,
  finger: boolean,
  { dismisses, muteGivesWay }: TitledItem
): Promise<void> {
  if (finger) {
    expect.soft(await takenFaces(card), `${at}: the faces another press area takes`).toEqual([]);
    for (const { bottom, left, name, right, top } of await pressAreas(card, HEAD_CONTROLS)) {
      numbers[`${name} press ${at}`] = right - left;
      expect.soft(bottom - top, `${at}: the height ${name} takes`).toBeGreaterThanOrEqual(44);
      expect.soft(right - left, `${at}: the width ${name} takes`).toBeGreaterThanOrEqual(44);
    }
  }
  const read = await readTitledHead(card);
  const line = await readControlsLine(card);
  numbers[`head ${at}`] = Math.round(read.head);
  numbers[`issue ${at}`] = Math.round(read.issue);
  numbers[`percent ${at}`] = Math.round((100 * read.issue) / read.head);
  const parts = read.issue / read.head >= share ? "" : ` (${await partWidths(card)})`;
  expect
    .soft(read.issue / read.head, `${at}: the key and title's share of the head${parts}`)
    .toBeGreaterThanOrEqual(share);
  expect
    .soft({ clear: line.clear, lines: line.lines, mute: line.mute }, `${at}: the head's line`)
    .toEqual({
      clear: [],
      lines: 1,
      mute: dismisses ? [muteGivesWay && read.space >= MUTE_ROOM ? "head" : "More"] : [],
    });
}

for (const pointer of ["mouse", "finger"] as const) {
  const presses =
    pointer === "finger" ? ", and a finger presses every control of the head over 44 by 44 px" : "";
  for (const width of [1440, 1024, 800]) {
    // SLOW(>=2s): eight states seeded on unowned P1 issues, each read in the drawer at one width with one pointer.
    test(`in every state of an item on an unowned P1 issue the key and title keep at least 25% of the head in the drawer at ${width} px with a ${pointer}${presses}`, async ({
      browser,
    }, testInfo) => {
      const states = await seedStates();
      const numbers: Record<string, number> = {};
      const context = await asUser(browser, "alice", { hasTouch: pointer === "finger" });
      try {
        const page = await context.newPage();
        await openDrawerAt(page, width);
        for (const item of states) {
          const card = await drawerCard(page, item);
          const at = `the drawer at ${width} px with a ${pointer}, ${item.at}`;
          await expectShare(card, at, 0.25, numbers, pointer === "finger", item);
        }
      } finally {
        await context.close();
        await recordNumbers(testInfo, numbers, "states");
      }
    });
  }

  // SLOW(>=2s): eight states seeded on unowned P1 issues, each opened in the reading pane at 1024 px with one pointer.
  test(`in every state of an item on an unowned P1 issue the key and title keep at least 30% of the head in the reading pane at 1024 px with a ${pointer}${presses}`, async ({
    browser,
  }, testInfo) => {
    const states = await seedStates();
    const numbers: Record<string, number> = {};
    const context = await asUser(browser, "alice", { hasTouch: pointer === "finger" });
    try {
      const page = await context.newPage();
      await page.addInitScript(() =>
        window.localStorage.setItem("dispatch.inbox.view:alice", "?assignee=everyone")
      );
      await page.setViewportSize({ height: 900, width: 1024 });
      for (const item of states) {
        const card = await openItem(page, item, "/?assignee=everyone");
        await frames(page, 4);
        await expectShare(
          card,
          `the reading pane at 1024 px with a ${pointer}, ${item.at}`,
          0.3,
          numbers,
          pointer === "finger",
          item
        );
      }
    } finally {
      await context.close();
      await recordNumbers(testInfo, numbers, "states");
    }
  });

  for (const target of [MUTE_ROOM - 1, MUTE_ROOM + 1]) {
    const mute = target >= MUTE_ROOM ? "in words before Dismiss" : "as a row of More";
    // SLOW(>=2s): a Blocking question the reader replied to and a comment thread seeded on an unowned P1 issue, each opened in the reading pane narrowed to one head width with one pointer.
    test(`in the reading pane narrowed to a head of ${target} px Mute stands ${mute} on a comment thread and as a row of More on a Blocking question the reader replied to, and the key and title keep at least 30% of the head, with a ${pointer}${presses}`, async ({
      browser,
    }, testInfo) => {
      await createProject({ default_assignee: "alice", key: "INFRA", name: "Infra" });
      const [, , , replied, thread] = await seedTitled(LONG_TITLE, {
        owned: false,
        priority: 1,
        urgency: "blocking",
      });
      if (replied === undefined || thread === undefined) throw new Error("a state was not seeded");
      const numbers: Record<string, number> = {};
      const context = await asUser(browser, "alice", { hasTouch: pointer === "finger" });
      try {
        const page = await context.newPage();
        await page.setViewportSize({ height: 900, width: 1920 });
        const fullest = { ...replied, at: "a question the reader replied to, Blocking" };
        for (const item of [fullest, { ...thread, at: "a comment thread" }]) {
          const card = await openItem(page, item, "/?assignee=everyone");
          const grow = target - (await headSpace(card));
          await inboxPane(page).evaluate((pane, by) => {
            pane.style.maxWidth = `${pane.getBoundingClientRect().width + by}px`;
          }, grow);
          await frames(page, 4);
          const at = `the reading pane narrowed to a head of ${target} px with a ${pointer}, ${item.at}`;
          expect(
            Math.abs((await headSpace(card)) - target),
            `${at}: the head's width`
          ).toBeLessThan(1);
          await expectShare(card, at, 0.3, numbers, pointer === "finger", item);
        }
      } finally {
        await context.close();
        await recordNumbers(testInfo, numbers, "states");
      }
    });
  }
}

// SLOW(>=2s): one question seeded, then opened in its issue's Threads tab at three widths, with a mouse and with a finger.
test("in an issue's Threads tab the head of an unowned question is one line whose controls stand clear of each other, with Pin, Assign to me and the kind's word by the head's width alone", async ({
  browser,
}) => {
  await createProject({ default_assignee: "alice", key: "INFRA", name: "Infra" });
  const [question] = await seedTitled(LONG_TITLE, { owned: false, priority: 1, urgency: "high" });
  if (question === undefined) throw new Error("no question was seeded");
  for (const pointer of ["mouse", "finger"] as const) {
    const context = await asUser(browser, "alice", { hasTouch: pointer === "finger" });
    try {
      const page = await context.newPage();
      for (const width of [1024, 1440, 1728]) {
        const at = `${width} px with a ${pointer}`;
        await page.setViewportSize({ height: 900, width });
        const card = await openInThreadsTab(page, question);
        await expect(card.locator("[data-pane-head-second]"), `${at}: one line`).toHaveCount(0);
        await frames(page, 4);
        const space = await headSpace(card);
        await expect(
          card.locator("[data-card-pin]"),
          `${at}: Pin in a head of ${space} px`
        ).toBeVisible({ visible: space >= TIGHT_ROOM });
        const { assign: assigns, clear, lines, names } = await readControlsLine(card);
        expect
          .soft({ assigns, clear, lines }, `${at}: the head's line of ${names.join(", ")}`)
          .toEqual({ assigns: [space >= ASSIGN_ROOM ? "head" : "More"], clear: [], lines: 1 });
        const word = await card.locator("[data-ask-kind-word]").boundingBox();
        expect
          .soft((word?.width ?? 0) > 1.5, `${at}: the kind's word in a head of ${space} px`)
          .toBe(space >= KIND_WORD_ROOM);
      }
    } finally {
      await context.close();
    }
  }
});

async function readSnoozedHead(
  card: Locator
): Promise<{ lines: [number, number]; shown: string[] }> {
  return card.evaluate((frame) => {
    const height = (part: string) =>
      Math.round(frame.querySelector(part)?.getBoundingClientRect().height ?? 0);
    const words = [
      ...frame.querySelectorAll("[data-ask-card-head] [data-inbox-snoozed-until] > span"),
    ];
    return {
      lines: [height("[data-pane-head-line]"), height("[data-pane-head-second]")],
      shown: words
        .filter((word) => word.getBoundingClientRect().width > 1.5)
        .map((word) => word.textContent ?? ""),
    };
  });
}

for (const pointer of ["mouse", "finger"] as const) {
  // SLOW(>=2s): one approval seeded, read at three widths with one pointer, then snoozed twice and read again.
  test(`a snoozed approval with no priority keeps the one line and the height its head had, and draws the snooze's words only where the head has room for them, with a ${pointer}`, async ({
    browser,
  }) => {
    await createProject({ default_assignee: "alice", key: "INFRA", name: "Infra" });
    const [, , approval] = await seedTitled(LONG_TITLE, { owned: false, urgency: "blocking" });
    if (approval === undefined) throw new Error("no approval was seeded");
    const read = async (check: (at: string, card: Locator) => Promise<void>) => {
      const context = await asUser(browser, "alice", { hasTouch: pointer === "finger" });
      try {
        const page = await context.newPage();
        for (const width of [1024, 1440, 1920]) {
          await page.setViewportSize({ height: 900, width });
          const card = await openItem(page, approval, "/?assignee=everyone");
          await frames(page, 4);
          await check(`${width} px with a ${pointer}`, card);
        }
      } finally {
        await context.close();
      }
    };
    const before = new Map<string, number[]>();
    await read(async (at, card) => {
      before.set(at, (await readSnoozedHead(card)).lines);
    });
    const soon = new Date(Date.now() + 13 * 3_600_000 - 60_000).toISOString();
    for (const [until, whole] of [
      ["9999-12-31T00:00:00.000Z", /^Snoozed until you clear it$/u],
      [soon, /^Back in 1[23] hours$/u],
    ] as const) {
      await snoozeAsk(approval.row, until);
      await read(async (at, card) => {
        const place = `${at}, ${until === soon ? "until a time" : "until cleared"}`;
        const words = card.locator("[data-ask-card-head] [data-inbox-snoozed-until]");
        await expect(words, `${place}: the whole words`).toContainText(whole.source.slice(1, 8));
        const { lines, shown } = await readSnoozedHead(card);
        expect.soft(lines, `${place}: the one line's height`).toEqual(before.get(at));
        expect.soft(lines[1], `${place}: no second line`).toBe(0);
        const space = await headSpace(card);
        if (space >= SNOOZED_WORDS_ROOM) {
          expect.soft(shown.join(), `${place}: the words drawn`).toMatch(whole);
        } else {
          expect.soft(shown, `${place}: the words drawn in a head of ${space} px`).toEqual([]);
          await expect
            .soft(words.locator("span").first(), `${place}: the words read out`)
            .toHaveText(whole);
          if (pointer === "mouse") {
            await expect
              .soft(
                card
                  .locator("[data-ask-card-head]")
                  .getByRole("button", { name: /^Un-snooze INFRA-\d+/u }),
                `${place}: Un-snooze's tooltip`
              )
              .toHaveAttribute("title", /\. Snoozed until /u);
          }
        }
        const line = await readControlsLine(card);
        expect
          .soft({ clear: line.clear, lines: line.lines }, `${place}: the controls`)
          .toEqual({ clear: [], lines: 1 });
      });
    }
  });
}

// SLOW(>=2s): a question and a question the reader replied to seeded and snoozed, then each head read at two widths with a mouse and with a finger.
test("beside Dismiss in the narrowest pane, and beside Pin in an issue's Threads tab reached from the Inbox for everyone where the head has room for Pin, the snoozed head of a Blocking question with no priority is one line, with Un-snooze as its icon", async ({
  browser,
}) => {
  await createProject({ default_assignee: "alice", key: "INFRA", name: "Infra" });
  const items = await seedTitled(LONG_TITLE, { owned: false, urgency: "blocking" });
  const [question, , , asked] = items;
  if (question === undefined || asked === undefined) throw new Error("a question was not seeded");
  for (const { thread } of [question, asked]) await snoozeAsk(thread, "9999-12-31T00:00:00.000Z");
  for (const [pointer, height] of [
    ["mouse", 44],
    ["finger", 52],
  ] as const) {
    const context = await asUser(browser, "alice", { hasTouch: pointer === "finger" });
    try {
      const page = await context.newPage();
      for (const [width, beside, control] of [
        [1024, "Dismiss", "[data-inbox-dismiss]"],
        [1280, "Dismiss", "[data-inbox-dismiss]"],
        [1456, "Pin", "[data-card-pin]"],
      ] as const) {
        await page.setViewportSize({ height: 900, width });
        const at = `${width} px with a ${pointer}, beside ${beside}`;
        const card =
          beside === "Pin"
            ? await openInThreadsTabFromInbox(page, question)
            : await openItem(page, asked, "/?assignee=everyone");
        const head = card.locator("[data-ask-card-head]");
        await expect(head.locator(control), `${at}: ${beside} on the line`).toBeVisible();
        const back = head.getByRole("button", { name: /^Un-snooze INFRA-\d+/u });
        await expect(back, `${at}: Un-snooze`).toBeVisible();
        await frames(page, 4);
        const { lines, shown } = await readSnoozedHead(card);
        const row = await readControlsLine(card);
        const space = await headSpace(card);
        if (beside === "Pin") {
          expect(
            [space >= TIGHT_ROOM, space < UNSNOOZE_WORD_ROOM],
            `${at}: a head of ${space} px has room for Pin and none for Un-snooze's word`
          ).toEqual([true, true]);
        }
        expect
          .soft(
            { assign: row.assign, clear: row.clear, lines, rows: row.lines },
            `${at}: the head of ${row.names.join(", ")} in ${space} px`
          )
          .toEqual({
            assign: [space >= ASSIGN_ROOM ? "head" : "More"],
            clear: [],
            lines: [height, 0],
            rows: 1,
          });
        expect
          .soft(shown.length, `${at}: the snooze's words drawn in ${space} px`)
          .toBe(space >= SNOOZED_WORDS_ROOM ? 1 : 0);
        const box = await back.boundingBox();
        expect.soft(box?.width ?? 0, `${at}: Un-snooze's width`).toBeLessThanOrEqual(44);
        if (pointer === "mouse") {
          await expect
            .soft(back, `${at}: Un-snooze's tooltip`)
            .toHaveAttribute("title", /^Un-snooze INFRA-\d+/u);
        }
      }
    } finally {
      await context.close();
    }
  }
});

const HEAD_PLACES = {
  assign: "[data-head-assign]",
  dismiss: "[data-inbox-dismiss]",
  kind: "[data-ask-kind]",
  more: "[data-ask-more]",
  priority: "[data-ask-head-priority]",
  snooze: "[data-inbox-snooze]",
  status: "[data-ask-head-status]",
  title: "[data-card-issue-title]",
  urgency: "[data-ask-head-urgency]",
} as const;

// SLOW(>=2s): nine items seeded, the asks nobody owns each opened at two widths until nothing is redrawn for a second.
test("nothing in the head of an ask nobody owns moves between its first drawing and the settled one, with Assign to me beside Snooze and in More", async ({
  page,
}, testInfo) => {
  const items = (await seedLongTitles()).filter(({ assigns }) => assigns);
  const numbers: Record<string, number> = {};
  await watchParts(page, { ...CARD_PARTS, ...HEAD_PLACES });
  try {
    for (const width of [1440, 1024]) {
      await page.setViewportSize({ height: 900, width });
      for (const item of items) {
        const at = `${width} px, ${item.at}`;
        await openItem(page, item, "/?assignee=everyone");
        const drawn = await settledParts(page, at);
        expect.soft(Object.keys(drawn), `${at}: the parts drawn`).toContain("title");
        for (const [part, moved] of Object.entries(expectOnePlaceEach(drawn, at))) {
          numbers[`${at} ${part}`] = moved;
        }
      }
    }
  } finally {
    await recordNumbers(testInfo, numbers, "unowned");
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
    await watchParts(page, { ...CARD_PARTS, question: QUESTION_WORDS });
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
  const { askId, issueKey } = await seedSurface("decision block", {
    question: `Which of these moves first: ${named}, and does it wait for ${named}?`,
    title: "Lease order",
  });
  return {
    item: { card: `[data-ask-card="${askId}"]`, issueKey, row: askId, thread: askId },
    names: await holdRead(page, "the names' read", (url) => readsItem(url, `${PROJECT}-3`)),
  };
}

// SLOW(>=2s): five issues seeded, then a decision opened and reloaded at three widths, each held until nothing is redrawn for a second.
test("nothing a decision's card draws moves when the names in its question land after its text, at 1440, 1024 and 390 px", async ({
  page,
}, testInfo: TestInfo) => {
  await seedItems();
  const { item, names } = await seedDecisionNamingItems(page);
  await watchParts(page, { ...CARD_PARTS, question: QUESTION_WORDS });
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
  await watchParts(page, { ...CARD_PARTS, question: QUESTION_WORDS });
  const text = await holdDocumentText(page);
  await expectStill(page, items.decision, "decision", {}, text, phone);
  await expectStill(page, item, "decision", {}, names, phone);
});
