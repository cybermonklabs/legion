/** @stack real
 *  These rows need the real server to index ask blocks and decision ties, determine whose turn
 *  it is, render the approval of a stored document version, and read back the answers, Keeps
 *  and anchored Changes the reader sends. The inventory reads the same records on both builds. */

import { readFile, writeFile } from "node:fs/promises";
import { DECISION_KIND_WORDS } from "../web/src/features/decision-card/decision-card-words";
import { presetPath } from "../web/src/features/issue-page/issue-address";
import {
  answerAsk,
  createAsk,
  createIssue,
  createProject,
  getAsk,
  getInbox,
  getIssueDecisions,
  listComments,
  listMyAnswers,
  mintAgentToken,
} from "./api";
import { pressMenuItem } from "./ask-card";
import {
  ASK_TODAY,
  type AskTodayDecision,
  type AskTodaySeed,
  awaitDecisions,
  READER,
  seedAskToday,
  writeDecision,
} from "./dashboard-seed";
import { countOf, literal, nextFive, waitingOf } from "./dashboard-support";
import { documentEditor, setSheet } from "./editor";
import { openFilterPanel } from "./filters";
import { focusLabel } from "./focus";
import { nextFrames } from "./frames";
import { drawer, peekTrigger } from "./inbox-drawer";
import {
  answerEntries,
  backToList,
  DONE,
  inboxPane,
  inboxRow,
  pressChangeAnswer,
  readingView,
  selectedRow,
  selectRow,
} from "./inbox-pane";
import { inboxAt } from "./inbox-pane-scroll";
import { holdReadMarks, replyRowId } from "./inbox-threads";
import { specBlockRef } from "./issue-layout-seed-text";
import { viewportAt } from "./issue-page";
import { openedRecord, threadsPath } from "./issue-page-threads";
import { isPhone, PHONE_LAYOUT_WIDTH } from "./reading-pane";
import { navigateInApp } from "./sends";
import { sql } from "./psql";
import { standingValue } from "./settled";
import { expect, type Locator, type Page, test } from "./test";
import { type ApiRequests, expectNothingLater, watchApiRequests, watchLoad } from "./traffic";

const BODY = "[data-ask-body]";
const CARD = "[data-decision-card]";
const ANSWER = "[data-ask-answer]";
const OPTION = "[data-ask-option]";
const DISCLOSURE = "Add a note or answer in your own words";
const CHANGE = "Measure the update rate before fixing the count.";
const SHAPED_ANSWER = "Can we try the smaller batch first?";
const inventoryFile = process.env.ASK_INVENTORY_FILE;
const recording = process.env.ASK_INVENTORY === "record";
const inventoryMode = recording || inventoryFile !== undefined;

test.use({ signedIn: READER });

async function seed(): Promise<AskTodaySeed> {
  return seedAskToday();
}

function button(scope: Locator, name: string): Locator {
  return scope.getByRole("button", { exact: true, name });
}

function ask(scope: Page | Locator, id: string): Locator {
  return scope.getByTestId(`ask-${id}`);
}

function turn(page: Page, id: string): Locator {
  return ask(page.locator(`[data-turn="ask:${id}"]`), id);
}

function spec(seed: AskTodaySeed): string {
  return `/issues/${seed.key}/spec`;
}

function conversation(seed: AskTodaySeed): string {
  return `/issues/${seed.key}/conversation`;
}

function margin(page: Page): Locator {
  return page.getByTestId("margin-sheet");
}

function block(page: Page | Locator): Locator {
  return page.locator(`[data-dispatch-ask-block="${ASK_TODAY.blockId}"]`);
}

async function openChangeAnswer(page: Page, id: string): Promise<Locator> {
  return ask(await pressChangeAnswer(page, id), id);
}

async function wide(page: Page): Promise<void> {
  await page.setViewportSize(viewportAt(1440));
}

async function narrow(page: Page): Promise<void> {
  await page.setViewportSize(viewportAt(1279));
}

interface Surface {
  readonly name: string;
  readonly id: (seed: AskTodaySeed) => string;
  readonly block?: boolean;
  readonly changing?: boolean;
  readonly framed?: boolean;
  readonly multiple?: boolean;
  readonly question: string;
  open(page: Page, seed: AskTodaySeed): Promise<Locator>;
}

const INBOX_PHONE_SURFACE = `Inbox reading view at ${PHONE_LAYOUT_WIDTH} px`;

const SURFACES: readonly Surface[] = [
  {
    framed: true,
    id: (seed) => seed.asks.byOption.id,
    name: "Inbox beside the reading pane at 1440 px",
    question: ASK_TODAY.optionQuestion,
    async open(page, seed) {
      await wide(page);
      await page.goto(inboxAt(seed.asks.byOption.id));
      return ask(inboxPane(page), seed.asks.byOption.id);
    },
  },
  {
    framed: true,
    id: (seed) => seed.asks.byOption.id,
    name: INBOX_PHONE_SURFACE,
    question: ASK_TODAY.optionQuestion,
    async open(page, seed) {
      await page.setViewportSize(viewportAt(PHONE_LAYOUT_WIDTH));
      await page.goto("/");
      const row = inboxRow(page, seed.asks.byOption.id);
      await expect(row).toBeVisible();
      await expect(ask(row, seed.asks.byOption.id)).toHaveCount(0);
      await expect(row.locator(BODY)).toHaveCount(0);
      await row.locator("time").first().click();
      await page.mouse.move(0, 0);
      return ask(readingView(page), seed.asks.byOption.id);
    },
  },
  {
    framed: true,
    id: (seed) => seed.asks.byOption.id,
    name: "Inbox drawer",
    question: ASK_TODAY.optionQuestion,
    async open(page, seed) {
      await wide(page);
      await page.goto("/agents");
      await peekTrigger(page).click();
      return ask(drawer(page), seed.asks.byOption.id);
    },
  },
  {
    framed: true,
    id: (seed) => seed.records.thread,
    multiple: true,
    name: "ThreadBody",
    question: "Which orders work for the next batch?",
    async open(page, seed) {
      await wide(page);
      await page.goto("/?type=question");
      await inboxRow(page, replyRowId(seed.records.thread)).locator("time").first().click();
      return ask(inboxPane(page).locator('[data-inbox-thread-body="ask"]'), seed.records.thread);
    },
  },
  {
    framed: true,
    id: (seed) => seed.records.anchored,
    name: "reading pane for an anchored ask",
    question: "How should the reader order these items?",
    async open(page, seed) {
      await wide(page);
      await page.goto(inboxAt(seed.records.anchored));
      return ask(inboxPane(page), seed.records.anchored);
    },
  },
  {
    id: (seed) => seed.asks.byOption.id,
    name: "Conversation tab",
    question: ASK_TODAY.optionQuestion,
    async open(page, seed) {
      await wide(page);
      await page.goto(conversation(seed));
      return turn(page, seed.asks.byOption.id);
    },
  },
  {
    changing: true,
    framed: true,
    id: (seed) => seed.records.changed,
    name: "Done in change mode",
    question: "Which batch should run first?",
    async open(page, seed) {
      await wide(page);
      await page.goto(DONE);
      return openChangeAnswer(page, seed.records.changed);
    },
  },
  {
    block: true,
    id: (seed) => seed.records.block,
    name: "document ask block",
    question: ASK_TODAY.blockQuestion,
    async open(page, seed) {
      await wide(page);
      await page.goto(seed.blockPath);
      return ask(block(documentEditor(page)), seed.records.block);
    },
  },
  {
    id: (seed) => seed.records.anchored,
    name: "comments margin",
    question: "How should the reader order these items?",
    async open(page, seed) {
      await wide(page);
      await page.goto(spec(seed));
      return ask(margin(page), seed.records.anchored);
    },
  },
];

const KIND = /^question$/i;

interface Box {
  readonly height: number;
  readonly width: number;
  readonly x: number;
  readonly y: number;
}

async function readFirstLine(
  words: Locator,
  parts: readonly Locator[]
): Promise<{
  first: { bottom: number; right: number; top: number };
  narrow: boolean;
  parts: Box[];
  words: Box;
}> {
  await nextFrames(words.page());
  const nodes = await Promise.all([words, ...parts].map((part) => part.elementHandle()));
  return words.evaluate((_, elements) => {
    const [wordsNode, ...partNodes] = elements;
    const range = document.createRange();
    range.selectNodeContents(wordsNode);
    const line = range.getClientRects()[0] ?? wordsNode.getBoundingClientRect();
    const body = wordsNode.closest("[data-ask-body]");
    if (body === null) throw new Error("the words stand in no ask body");
    const style = getComputedStyle(body);
    const content =
      body.clientWidth -
      Number.parseFloat(style.paddingLeft) -
      Number.parseFloat(style.paddingRight);
    const box = (node: Element): Box => {
      const rects =
        getComputedStyle(node).display === "contents"
          ? [...node.children]
              .map((line) => line.getBoundingClientRect())
              .filter((rect) => rect.width > 0 || rect.height > 0)
          : [node.getBoundingClientRect()];
      if (rects.length === 0) throw new Error("a part drawn as its lines draws no line");
      const left = Math.min(...rects.map((rect) => rect.left));
      const top = Math.min(...rects.map((rect) => rect.top));
      return {
        height: Math.max(...rects.map((rect) => rect.bottom)) - top,
        width: Math.max(...rects.map((rect) => rect.right)) - left,
        x: left,
        y: top,
      };
    };
    return {
      first: { bottom: line.bottom, right: line.right, top: line.top },
      narrow: content < 32 * Number.parseFloat(getComputedStyle(document.documentElement).fontSize),
      parts: partNodes.map(box),
      words: box(wordsNode),
    };
  }, nodes);
}

async function expectRow(body: Locator, question: string, author: string | Locator): Promise<void> {
  const words = body.getByText(question, { exact: true }).first();
  const kind = body.getByText(KIND).first();
  const asker =
    typeof author === "string" ? body.getByText(author, { exact: true }).first() : author;
  const time = body.locator("time").first();
  const provenance = body.locator("[data-ask-card-asked]").first();
  const named = provenance.locator(":scope > span:last-child > :first-child");
  const label = body.locator("[data-ask-card-end] [data-ask-state-label]").first();
  const copy = body.locator("[data-ask-card-end] [data-copy-ref] button").first();
  const column = body.locator("[data-ask-card-words]").first();
  const row = body.locator("[data-ask-card-row]").first();
  for (const part of [words, kind, asker, time, provenance, named, label, copy]) {
    await expect(part).toBeVisible();
  }
  const {
    first,
    narrow,
    parts,
    words: wordsBox,
  } = await readFirstLine(words, [kind, asker, time, column, row, provenance, named, label, copy]);
  const [kindBox, authorBox, timeBox, columnBox, rowBox, askedBox, namedBox, labelBox, copyBox] =
    parts;
  const boxes = [kindBox, authorBox, timeBox];
  expect(
    Math.abs(columnBox.width - rowBox.width),
    "the words under the first line take the whole row"
  ).toBeLessThanOrEqual(1);
  for (const box of [...boxes, askedBox, labelBox, copyBox]) {
    expect(
      box.y + box.height,
      "a part of the first line stands beside or under the words"
    ).toBeLessThanOrEqual(first.top + 1);
  }
  expect(
    Math.abs(kindBox.x - wordsBox.x),
    "the first line does not start at the words' left edge"
  ).toBeLessThanOrEqual(1);
  for (const [index, box] of boxes.entries()) {
    const previous = boxes[index - 1];
    if (previous === undefined) continue;
    const sameLine = box.y < previous.y + previous.height && previous.y < box.y + box.height;
    const inOrder = sameLine
      ? box.x >= previous.x + previous.width - 1
      : box.y >= previous.y + previous.height - 1;
    expect(inOrder, "the first line runs out of order").toBe(true);
  }
  const beside = (one: Box, other: Box) =>
    one.y < other.y + other.height && other.y < one.y + one.height;
  expect(
    beside(kindBox, copyBox) && beside(labelBox, copyBox),
    "kind, state and copy do not share the first line"
  ).toBe(true);
  expect(labelBox.x, "the state precedes the kind").toBeGreaterThanOrEqual(
    kindBox.x + kindBox.width - 1
  );
  expect(copyBox.x, "the copy control precedes the state").toBeGreaterThanOrEqual(
    labelBox.x + labelBox.width - 1
  );
  const onFirstLine = beside(namedBox, copyBox);
  expect(!narrow || !onFirstLine, "narrow provenance shares kind/state/copy's line").toBe(true);
  if (onFirstLine) {
    expect(namedBox.x, "provenance precedes the kind").toBeGreaterThanOrEqual(
      kindBox.x + kindBox.width - 1
    );
    expect(
      namedBox.x + namedBox.width,
      "the asker/session group follows the state"
    ).toBeLessThanOrEqual(labelBox.x + 1);
  } else {
    expect(namedBox.y, "provenance is not below kind/state/copy").toBeGreaterThanOrEqual(
      Math.max(
        kindBox.y + kindBox.height,
        labelBox.y + labelBox.height,
        copyBox.y + copyBox.height
      ) - 1
    );
    expect(
      Math.abs(namedBox.x - rowBox.x),
      "provenance does not start at the row's left edge"
    ).toBeLessThanOrEqual(1);
  }
  if (beside(namedBox, timeBox)) {
    expect(timeBox.x, "the time precedes the asker/session group").toBeGreaterThanOrEqual(
      namedBox.x + namedBox.width - 1
    );
    if (onFirstLine) {
      expect(timeBox.x + timeBox.width, "the time follows the state").toBeLessThanOrEqual(
        labelBox.x + 1
      );
    }
  } else {
    const afterName = timeBox.y - (namedBox.y + namedBox.height);
    expect(afterName, "the time overlaps the asker/session group").toBeGreaterThanOrEqual(-1);
    expect(afterName, "the time skips provenance's next line").toBeLessThanOrEqual(
      copyBox.height + 1
    );
    expect(
      Math.abs(timeBox.x - askedBox.x),
      "the time's next line does not start at provenance's left edge"
    ).toBeLessThanOrEqual(1);
  }
}

async function expectCardRow(
  card: Locator,
  question: string,
  author: string | Locator,
  head = card.locator("[data-ask-card-head]").first()
): Promise<void> {
  const body = card.locator(BODY);
  const kind = head.locator("[data-ask-kind]");
  const byline = body.locator("[data-ask-byline]").first();
  const asker =
    typeof author === "string" ? byline.getByText(author, { exact: true }).first() : author;
  const time = byline.locator("[data-byline-time] time");
  const words = body.getByText(question, { exact: true }).first();
  const column = body.locator("[data-ask-card-words]").first();
  for (const part of [head, kind, byline, asker, time, words, column]) {
    await expect(part).toBeVisible();
  }
  await expect(head.locator("[data-ask-more-menu] [data-copy-ref]")).toHaveCount(1);
  await expect(body.locator("[data-ask-card-row], [data-ask-card-asked]")).toHaveCount(0);
  const {
    first,
    parts: [headBox, kindBox, bylineBox, askerBox, timeBox, columnBox],
  } = await readFirstLine(words, [head, kind, byline, asker, time, column]);
  expect(headBox.y + headBox.height, "the head band stands above the byline").toBeLessThanOrEqual(
    bylineBox.y + 1
  );
  expect(kindBox.x, "the kind stands in the right half of the head band").toBeGreaterThanOrEqual(
    headBox.x + headBox.width / 2
  );
  expect(kindBox.x + kindBox.width, "the kind runs past the head band").toBeLessThanOrEqual(
    headBox.x + headBox.width + 1
  );
  expect(
    bylineBox.y + bylineBox.height,
    "the byline stands beside or under the question's first line"
  ).toBeLessThanOrEqual(first.top + 1);
  expect(
    askerBox.y < timeBox.y + timeBox.height && timeBox.y < askerBox.y + askerBox.height,
    "the asker and the time do not share the byline's line"
  ).toBe(true);
  expect(timeBox.x, "the time precedes the asker").toBeGreaterThanOrEqual(
    askerBox.x + askerBox.width - 1
  );
  expect(
    Math.abs(columnBox.width - bylineBox.width),
    "the question does not take the body's whole width"
  ).toBeLessThanOrEqual(1);
}

async function expectWholeColumn(body: Locator, question: string, framed = false): Promise<void> {
  const words = body.getByText(question, { exact: true }).first();
  await expect(words).toBeVisible();
  const place = await words.evaluate((node, framed) => {
    const root = node.closest("[data-ask-body]");
    const column = framed ? root : root?.querySelector("[data-ask-bullet]")?.nextElementSibling;
    const hasHandOn = root?.querySelector("[data-ask-hand-on]") != null;
    const own = node.getBoundingClientRect();
    const box = column?.getBoundingClientRect();
    return {
      column: box === undefined ? null : { left: box.left, right: box.right },
      hasHandOn,
      words: { left: own.left, right: own.right },
    };
  }, framed);
  if (place.column === null) {
    throw new Error(
      framed ? "the words stand in no ask body" : "the ask body draws no column beside its bullet"
    );
  }
  expect(
    Math.abs(place.words.left - place.column.left),
    "the words do not start at the column's left edge"
  ).toBeLessThanOrEqual(2);
  expect(
    Math.abs(place.words.right - place.column.right),
    "the words do not reach the column's right edge"
  ).toBeLessThanOrEqual(2);
  expect(place.hasHandOn, "the ask body draws an inline Asked of control").toBe(false);
}

async function expectOrdered(parts: readonly Locator[]): Promise<void> {
  for (const part of parts) await expect(part).toBeVisible();
  const nodes = await Promise.all(parts.map((part) => part.elementHandle()));
  const inOrder = await parts[0]?.evaluate(
    (_, elements) =>
      elements.every((node, index) => {
        const next = elements[index + 1];
        return (
          next === undefined ||
          Boolean(node.compareDocumentPosition(next) & Node.DOCUMENT_POSITION_FOLLOWING)
        );
      }),
    nodes
  );
  expect(inOrder, "the answer parts run in the same order in the body").toBe(true);
}

// SLOW(>=2s): seed the real records and open each of the nine surfaces in turn.
test("each surface draws the ask with the one ask body", async ({ page }) => {
  test.skip(inventoryMode, "The inventory run reads the legacy layout as well");
  test.setTimeout(120_000);
  const data = await seed();
  for (const surface of SURFACES) {
    await test.step(surface.name, async () => {
      const card = await surface.open(page, data);
      await expect(card).toBeVisible();
      if (surface === SURFACES[0]) {
        await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", surface.id(data));
        await expect(inboxRow(page, surface.id(data)).locator(BODY)).toHaveCount(0);
      }
      const body = card.locator(BODY);
      await expect(body, surface.name).toHaveCount(1);
      await expect(card).toHaveAttribute("data-ask-card", surface.id(data));
      if (surface.block) {
        await expect(body).not.toContainText(surface.question);
        await expect(
          block(documentEditor(page)).getByRole("img", { name: ASK_TODAY.picture })
        ).toBeVisible();
      } else if (surface.framed) {
        await expectCardRow(card, surface.question, data.plannerName);
      } else {
        await expectRow(body, surface.question, data.plannerName);
      }

      const role = surface.multiple ? "checkbox" : "radio";
      const options = ASK_TODAY.options.map(({ description, label }) =>
        body.getByRole(role, { exact: true, name: `${label} ${description}` })
      );
      for (const option of options) await expect(option).toHaveAttribute("data-ask-option", "");
      await expect(body.locator(OPTION)).toHaveCount(options.length);
      const other = body.getByRole(role, { exact: true, name: "Other" });
      await expect(other).not.toHaveAttribute("data-ask-option");
      const below = surface.framed ? card : body;
      await expectOrdered([
        ...(surface.block ? [] : [body.getByText(surface.question, { exact: true }).first()]),
        ...options,
        other,
        below.locator(ANSWER),
        button(below, surface.changing ? "Save answer" : "Ask back"),
        button(below, surface.changing ? "Cancel" : "More actions"),
      ]);

      if (surface.multiple) {
        const thread = below.getByTestId(`thread-${surface.id(data)}`);
        await expect(thread).toHaveCount(1);
        await expect(thread).toContainText(ASK_TODAY.reply);
        await expectOrdered([
          body.getByText(surface.question, { exact: true }).first(),
          ...options,
          other,
          thread,
          below.locator(ANSWER),
        ]);
      }
    });
  }
});

const LONG_QUESTION =
  "Which of the three orders should the next batch take, now that the list changes several times an hour and a reader on a phone sees the newest items first?";
const THREAD_QUESTION = "Which orders work for the next batch?";

async function askAsCarol(key: string): Promise<string> {
  const token = await mintAgentToken("rollout helper", "carol");
  return (
    await createAsk(
      key,
      { question: LONG_QUESTION },
      { actor: { id: "e2e-carol-helper", kind: "session" }, as: "agent", token }
    )
  ).id;
}

interface LineSurface {
  readonly framed?: boolean;
  readonly name: string;
  open(
    page: Page,
    seed: AskTodaySeed,
    long: string
  ): Promise<{ asker?: string; card: Locator; head?: Locator; question: string }>;
}

function askerBesideTheTime(body: Locator, framed = false): Locator {
  return framed
    ? body.locator("[data-ask-byline] [data-byline-name]").first()
    : body.locator("[data-ask-card-asked] [data-ask-asker-name]").first();
}

const LINE_SURFACES: readonly LineSurface[] = [
  {
    framed: true,
    name: "Inbox reading pane, or its reading view on a phone",
    async open(page, _seed, long) {
      if (isPhone(page)) {
        await page.goto("/");
        await selectRow(page, long);
      } else {
        await wide(page);
        await page.goto(inboxAt(long));
      }
      return { card: ask(inboxPane(page), long), question: LONG_QUESTION };
    },
  },
  {
    framed: true,
    name: "Inbox drawer",
    async open(page, _seed, long) {
      if (!isPhone(page)) await wide(page);
      await page.goto("/agents");
      await peekTrigger(page).click();
      return { card: ask(drawer(page), long), question: LONG_QUESTION };
    },
  },
  {
    name: "Dashboard's reply-thread item",
    async open(page, seed) {
      if (!isPhone(page)) await wide(page);
      await holdReadMarks(page);
      await page.goto(presetPath(seed.key, "dashboard"));
      const waiting = waitingOf(page.locator("#issue-dashboard-panel"));
      const count = countOf(waiting);
      await expect(count).toHaveText(/^\d+$/);
      const total = Number(await count.innerText());
      for (let drawn = 5; drawn < total; drawn += 5) await nextFive(waiting).click();
      return {
        asker: seed.plannerName,
        card: waiting.getByTestId(`dashboard-item-thread-${seed.records.thread}`),
        question: THREAD_QUESTION,
      };
    },
  },
  {
    framed: true,
    name: "the Inbox drawer's reply-thread card",
    async open(page, seed) {
      if (!isPhone(page)) await wide(page);
      await page.goto("/agents");
      await peekTrigger(page).click();
      const thread = drawer(page)
        .locator(inboxRow(page, replyRowId(seed.records.thread)))
        .locator("[data-inbox-thread-card]");
      return {
        asker: seed.plannerName,
        card: ask(thread, seed.records.thread),
        head: thread.locator("[data-ask-card-head]").first(),
        question: THREAD_QUESTION,
      };
    },
  },
  {
    framed: true,
    name: "the Inbox's reply-thread card",
    async open(page, seed) {
      if (!isPhone(page)) await wide(page);
      await page.goto("/?type=question");
      await selectRow(page, replyRowId(seed.records.thread));
      return {
        asker: seed.plannerName,
        card: ask(inboxPane(page).locator('[data-inbox-thread-body="ask"]'), seed.records.thread),
        question: THREAD_QUESTION,
      };
    },
  },
  {
    name: "today's Conversation",
    async open(page, seed, long) {
      if (!isPhone(page)) await wide(page);
      await page.goto(conversation(seed));
      return { card: turn(page, long), question: LONG_QUESTION };
    },
  },
  {
    name: "Dashboard",
    async open(page, seed, long) {
      if (!isPhone(page)) await wide(page);
      await page.goto(`/issues/${seed.key}/dashboard`);
      return {
        card: page.getByTestId(`dashboard-item-question-${long}`),
        question: LONG_QUESTION,
      };
    },
  },
  {
    name: "the new page's Dashboard",
    async open(page, seed, long) {
      if (!isPhone(page)) await wide(page);
      await page.goto(`${presetPath(seed.key, "dashboard")}?issue_page=new`);
      return {
        card: page.locator("[data-dashboard]").getByTestId(`dashboard-item-question-${long}`),
        question: LONG_QUESTION,
      };
    },
  },
  {
    name: "the new page's Threads",
    async open(page, seed, long) {
      if (!isPhone(page)) await wide(page);
      await page.goto(`${threadsPath(seed.key, long)}?issue_page=new`);
      return { card: openedRecord(page), question: LONG_QUESTION };
    },
  },
  {
    name: "comments margin",
    async open(page, seed) {
      if (!isPhone(page)) await wide(page);
      await page.goto(spec(seed));
      await setSheet(page, test.info().project.name, true);
      return {
        asker: seed.plannerName,
        card: ask(margin(page), seed.records.anchored),
        question: "How should the reader order these items?",
      };
    },
  },
];

// SLOW(>=2s): seed the real records and read the first line on each surface R1 names.
test("the first line stands above the question on every surface @phone", async ({ page }) => {
  test.skip(inventoryMode, "The inventory run reads the legacy layout as well");
  const data = await seed();
  const long = await askAsCarol(data.key);
  for (const surface of LINE_SURFACES) {
    await test.step(surface.name, async () => {
      const shown = await surface.open(page, data, long);
      await expect(shown.card).toBeVisible();
      const body = shown.card.locator(BODY);
      await expect(body).toHaveCount(1);
      if (shown.asker === undefined) {
        const asker = askerBesideTheTime(body, surface.framed);
        await expect(surface.framed ? asker : body.locator("[data-ask-card-asked]")).toContainText(
          "(for carol)"
        );
        if (surface.framed) await expectCardRow(shown.card, shown.question, asker, shown.head);
        else await expectRow(body, shown.question, asker);
      } else if (surface.framed) {
        await expectCardRow(shown.card, shown.question, shown.asker, shown.head);
      } else {
        await expectRow(body, shown.question, shown.asker);
      }
      await expectWholeColumn(body, shown.question, surface.framed);
    });
  }
});

// SLOW(>=2s): seed the real records and open Done's change form.
test("the first line of an answered ask stands above it in change mode @phone", async ({
  page,
}) => {
  test.skip(inventoryMode, "The inventory run reads the legacy layout as well");
  const data = await seed();
  if (!isPhone(page)) await wide(page);
  await page.goto(DONE);
  const card = await openChangeAnswer(page, data.records.changed);
  const body = card.locator(BODY);
  await expect(body).toHaveCount(1);
  await expectCardRow(card, "Which batch should run first?", data.plannerName);
  await expectWholeColumn(body, "Which batch should run first?", true);
});

// SLOW(>=2s): seed the real records and read the untouched answer field on each surface.
test("the answer box stands in place on every surface", async ({ page }) => {
  test.skip(inventoryMode, "The inventory run reads the legacy layout as well");
  const data = await seed();
  for (const surface of [...SURFACES.slice(5), ...SURFACES.slice(0, 5)]) {
    const card = await surface.open(page, data);
    await expect(card.locator(ANSWER), surface.name).toBeVisible();
    await expect(button(card, DISCLOSURE), surface.name).toHaveCount(0);
  }
});

async function wordFaults(words: Locator): Promise<{ broken: string[]; overrun: string[] }> {
  return words.evaluate((element) => {
    const box = element.getBoundingClientRect();
    const broken: string[] = [];
    const overrun: string[] = [];
    const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      for (const match of (node.textContent ?? "").matchAll(/\S+/g)) {
        const range = document.createRange();
        range.setStart(node, match.index);
        range.setEnd(node, match.index + match[0].length);
        const rects = [...range.getClientRects()];
        if (new Set(rects.map((rect) => Math.round(rect.top))).size > 1) broken.push(match[0]);
        if (rects.some((rect) => rect.left < box.left - 1 || rect.right > box.right + 1)) {
          overrun.push(match[0]);
        }
      }
    }
    return { broken, overrun };
  });
}

const WHOLE_WORDS_AGENT = {
  actor: { id: "whole-words-tester", kind: "session", origin: { session_title: "Tester" } },
  as: "agent",
} as const;

test("in today's comments margin an agent's ask keeps each word of its question whole", async ({
  page,
}) => {
  test.skip(inventoryMode, "The inventory run reads the legacy layout as well");
  const question = "Should the runbook keep its troubleshooting section?";
  await createProject({ key: "WHOLE", name: "Whole words" });
  const issue = await createIssue({
    project: "WHOLE",
    spec: "Restart, reseed, reopen the signed-in URL.",
    title: "Whole words",
  });
  const asked = await createAsk(
    issue.key,
    { anchor: { artifact: "spec", quote: "reseed" }, question },
    WHOLE_WORDS_AGENT
  );
  await wide(page);
  await page.goto(`/issues/${issue.key}/spec`);
  const body = ask(margin(page), asked.id).locator(BODY);
  const words = body.getByText(question, { exact: true }).first();
  await expect(words).toBeVisible();
  expect(
    (await wordFaults(words)).broken,
    "the margin breaks a word of the question over two lines"
  ).toEqual([]);
});

test("in today's comments margin an agent's decision keeps each word of its heading whole", async ({
  page,
}) => {
  test.skip(inventoryMode, "The inventory run reads the legacy layout as well");
  const heading = "Keep the internationalization troubleshooting section in the runbook";
  const why = "Chosen so a reader finds each fix where they look for it.";
  await createProject({ key: "WHOLE", name: "Whole words" });
  const issue = await createIssue({
    project: "WHOLE",
    spec: ":::requirement{#r1}\nThe runbook keeps its troubleshooting section.\n:::\n",
    title: "Whole words",
  });
  const shaped = specBlockRef(issue.key, "r1");
  await writeDecision(
    issue.key,
    { spec: issue.primary_artifact_id ?? "" },
    { heading, id: "d-whole", shaped, words: `${why} Shapes ${shaped}.` },
    WHOLE_WORDS_AGENT
  );
  await awaitDecisions(issue.key, "the seeded decision with its tie", (decisions) =>
    decisions.some((decision) => decision.id === "d-whole")
  );
  await wide(page);
  await page.goto(`/issues/${issue.key}/spec`);
  const card = margin(page).locator(CARD).filter({ hasText: heading }).first();
  const words = card.getByRole("heading", { exact: true, name: heading });
  await expect(words).toBeVisible();
  const faults = await wordFaults(words);
  expect(
    faults.broken,
    "the margin breaks a word of the decision's heading over two lines"
  ).toEqual([]);
  expect(
    faults.overrun,
    "a word of the decision's heading runs past its line, under the kind and the time beside it"
  ).toEqual([]);
});

// SLOW(>=2s): seed an approval and a pictured ask block, then open them in the reading pane.
test("the reading pane keeps its approval view, and a decision's block in its document draws the question and no button", async ({
  page,
}) => {
  test.skip(inventoryMode, "The inventory run reads the legacy layout as well");
  const data = await seed();
  await wide(page);
  await page.goto(inboxAt(data.asks.approval.id));
  const pane = inboxPane(page);
  const approvalCard = ask(pane, data.asks.approval.id);
  await expect(approvalCard.locator(`${BODY} [data-ask-question]`)).toBeVisible();
  await expect(
    approvalCard.getByRole("region", { name: `Document version ${data.asks.approval.version}` })
  ).toBeVisible();
  await expect(button(approvalCard.locator("[data-held-foot]"), "Approve")).toBeVisible();
  await expect(pane.locator("article[data-ask-card]")).toHaveCount(1);
  await expect(pane.locator(BODY)).toHaveCount(1);

  for (const id of [data.asks.byOption.id, data.records.anchored, data.records.questionShaped]) {
    await selectRow(page, id);
    await expect(ask(pane, id).locator(BODY)).toBeVisible();
  }
  await selectRow(page, data.records.block);
  const frame = block(pane);
  await expect(frame.getByText(ASK_TODAY.blockQuestion, { exact: true })).toBeVisible();
  await expect(
    frame.getByRole("button"),
    "the decision's block in its document draws no button"
  ).toHaveCount(0);
  const urgency = pane.locator("[data-ask-card-head] [data-ask-head-urgency]");
  await expect(urgency).toHaveAttribute("data-ask-urgency", "high");
  await expect(urgency).toHaveText("High");
  await expect(frame.getByText(ASK_TODAY.blockQuestion, { exact: true })).toHaveCount(1);
  await expect(frame.locator(BODY)).toHaveCount(0);
  const card = ask(pane, data.records.block);
  await expect(card).toHaveAttribute("data-ask-card", data.records.block);
  const words = card.locator("[data-ask-card-words]").first();
  await expect(words.getByText(ASK_TODAY.blockQuestion, { exact: true })).toHaveCount(1);
  await expect(words.getByText(KIND)).toHaveCount(0);
  const byline = card.locator(`${BODY} [data-ask-byline]`).first();
  await expect(byline.getByText(KIND)).toHaveCount(0);
  await expect(byline.getByText(data.plannerName, { exact: true }).first()).toBeVisible();
  await expect(byline.locator("time").first()).toHaveAttribute("datetime", /.+/);
  await page.goto("/agents");
  await peekTrigger(page).click();
  const approval = ask(drawer(page), data.asks.approval.id).locator(BODY);
  await expect(approval.getByText(/^Approved at version /)).toBeVisible();
  await expect(approval.getByText("Approval requested", { exact: true })).toHaveCount(0);
  await expect(button(approval, "Show diff")).toBeVisible();
});

async function expectOptionDigits(page: Page, row: Locator, card: Locator): Promise<void> {
  const options = card.locator(OPTION);
  const other = card.getByRole("radio", { exact: true, name: "Other" });
  await expect(options).toHaveCount(2);
  for (const [index, digit] of ["1", "2"].entries()) {
    await row.focus();
    await page.keyboard.press(digit);
    await expect(options.nth(index)).toBeChecked();
    await expect(other).not.toBeChecked();
  }
  await row.focus();
  await page.keyboard.press("3");
  await expect(other).toBeChecked();
  for (const digit of ["4", "5", "6", "7", "8", "9"]) {
    await row.focus();
    await page.keyboard.press(digit);
    await expect(other).toBeChecked();
    await expect(row).toBeFocused();
  }
  await page.keyboard.press("2");
  await expect(options.nth(1)).toBeChecked();
}

// SLOW(>=2s): load the block question in the split pane, phone view, and drawer.
test("in the Inbox digits pick the visible choices and the first Enter reaches the box", async ({
  page,
}) => {
  test.skip(inventoryMode, "The inventory run reads the legacy layout as well");
  const data = await seed();
  await wide(page);
  await page.goto(inboxAt(data.records.block));
  const row = selectedRow(page);
  await expect(row).toHaveAttribute("data-inbox-row", data.records.block);
  const card = ask(inboxPane(page), data.records.block);
  const field = card.locator(ANSWER);
  await expect(field, "Enter must reach an already visible field").toBeVisible();
  await expectOptionDigits(page, row, card);
  await row.focus();
  await page.keyboard.press("Enter");
  await expect(field).toBeFocused();

  await page.setViewportSize(viewportAt(PHONE_LAYOUT_WIDTH));
  await page.goto("/?assignee=everyone");
  const short = inboxRow(page, data.records.block);
  await expect(short).toBeVisible();
  await expect(short.locator(ANSWER)).toHaveCount(0);
  await short.focus();
  await expect(short).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(readingView(page)).toHaveAttribute("data-inbox-reading-row", data.records.block);
  const opened = ask(readingView(page), data.records.block).locator(ANSWER);
  await expect(opened, "the first Enter opens the question and focuses its answer").toBeFocused();

  await wide(page);
  await page.goto("/agents");
  await peekTrigger(page).click();
  const id = data.asks.byOption.id;
  const drawerRow = drawer(page).locator(`[data-inbox-row="${id}"]`);
  const drawerCard = ask(drawerRow, id);
  const drawerField = drawerCard.locator(ANSWER);
  await expect(drawerField, "Enter must reach an already visible field").toBeVisible();
  await expectOptionDigits(page, drawerRow, drawerCard);
  await drawerRow.focus();
  await expect(drawerRow).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(drawerField).toBeFocused();
});

async function showQuestionChoice(card: Locator): Promise<void> {
  await card.locator(ANSWER).fill(SHAPED_ANSWER);
  await button(card, "Answer").click();
}

// SLOW(>=2s): seed and read a question-shaped choice, a decline and two answer versions.
test("a question-shaped answer offers Ask back instead, and a settled ask draws its record", async ({
  page,
}) => {
  test.skip(inventoryMode, "The inventory run reads the legacy layout as well");
  const data = await seed();
  await wide(page);
  await page.goto(conversation(data));
  const open = turn(page, data.records.questionShaped).locator(BODY);
  await expect(open.locator(ANSWER)).toBeVisible();
  await expect(open.locator(`${OPTION}:checked`)).toHaveCount(0);
  await showQuestionChoice(open);
  await expect(open.getByRole("group", { name: "Your answer reads as a question" })).toBeVisible();
  await expect(button(open, "Ask back instead")).toBeVisible();
  await expect(button(open, "Answer with it anyway")).toBeVisible();
  await expect(turn(page, data.records.declined).getByTestId("ask-resolution-badge")).toHaveText(
    "Declined"
  );
  await expect(
    turn(page, data.records.changed).getByText("Show 1 earlier answer", { exact: true })
  ).toBeVisible();
});

// SLOW(>=2s): answer in Conversation, then open the document and Done on cold loads.
test("an answer from today's Conversation is drawn the same in the block and Change answer opens the body", async ({
  page,
}) => {
  test.skip(inventoryMode, "The inventory run reads the legacy layout as well");
  const data = await seed();
  const id = data.records.block;
  const answer = "Begin with one small batch.";
  const label = ASK_TODAY.options[0].label;
  await wide(page);
  await page.goto(conversation(data));
  const open = turn(page, id);
  await expect(open.locator(ANSWER)).toBeVisible();
  await open.getByRole("radio", { name: /^Newest first/ }).check();
  await open.locator(ANSWER).fill(answer);
  await button(open, "Answer").click();
  await expect
    .poll(async () => (await getAsk(id)).ask)
    .toMatchObject({
      answer: { selected: [label], text: answer, user: READER },
      state: "answered",
    });
  await expect(open).toContainText(`Answered by ${READER}`);
  await expect(open.getByText(answer, { exact: true })).toBeVisible();
  await expect(open.locator('[data-selected="true"]')).toContainText(label);

  await page.goto(data.blockPath);
  const settled = ask(block(documentEditor(page)), id);
  await expect(settled).toContainText(`Answered by ${READER}`);
  await expect(settled.getByText(answer, { exact: true })).toBeVisible();
  await expect(settled.locator('[data-selected="true"]')).toContainText(label);
  await expect(settled.locator(ANSWER)).toHaveCount(0);
  await expect(settled.locator(BODY)).toHaveCount(1);

  await page.goto(DONE);
  const changing = await openChangeAnswer(page, id);
  await expect(changing.locator(BODY)).toHaveCount(1);
  const edit = changing.locator("[data-held-foot]");
  await expect(edit.locator(ANSWER)).toHaveValue(answer);
  const save = button(edit, "Save answer");
  const cancel = button(edit, "Cancel");
  await expectOrdered([save, cancel]);
  const [a, b] = await Promise.all([save.boundingBox(), cancel.boundingBox()]);
  expect(
    a !== null && b !== null && a.x < b.x && a.y < b.y + b.height && b.y < a.y + a.height
  ).toBe(true);
});

// SLOW(>=2s): Write a real answer, then load its record in Conversation before opening the form.
test("Change answer on a recorded answer puts the focus on the answer form", async ({ page }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Recorded answer" });
  const record = await createAsk(
    issue.key,
    { question: "When should we ship?" },
    WHOLE_WORDS_AGENT
  );
  await answerAsk(record.id, { expected_edited_at: null, selected: [], text: "After review." });

  await page.goto(`/issues/${issue.key}/conversation`);
  const card = turn(page, record.id);
  await expect(card).toContainText(`Answered by ${READER}`);
  await expect(card).toContainText("After review.");
  const change = button(card, "Change answer");
  await change.focus();
  await expect(change).toBeFocused();
  await page.keyboard.press("Enter");

  const first = card.locator(ANSWER);
  await expect(first).toHaveValue("After review.");
  await expect.poll(() => focusLabel(first, "answer field")).toBe("answer field");
});

function decisionRoots(page: Page, entry: AskTodayDecision, inMargin: boolean): Locator {
  return inMargin
    ? margin(page).getByRole("article", { exact: true, name: `Decision: ${entry.heading}` })
    : page
        .getByRole("region", { exact: true, name: entry.section })
        .locator("li[data-decision]")
        .filter({
          has: page.getByRole("heading", { exact: true, name: entry.heading }),
        });
}

function markedCard(root: Locator): Locator {
  return root.and(root.page().locator(CARD)).or(root.locator(CARD));
}

async function expectUnclippedInCard(words: Locator): Promise<void> {
  const unclipped = await standingValue("the card's decision text", () =>
    words.evaluate((element, cardSelector) => {
      if (!element.isConnected) return null;
      const range = document.createRange();
      range.selectNodeContents(element);
      const last = [...range.getClientRects()].at(-1);
      if (last === undefined) return false;
      for (let parent: Element | null = element; parent !== null; parent = parent.parentElement) {
        const style = getComputedStyle(parent);
        if (style.webkitLineClamp !== "none" || style.textOverflow === "ellipsis") return false;
        if (
          /hidden|clip/.test(style.overflowY) &&
          last.bottom > parent.getBoundingClientRect().bottom + 1
        ) {
          return false;
        }
        if (parent.matches(cardSelector)) return true;
      }
      return false;
    }, CARD)
  );
  expect(unclipped, "the card clips its decision text").toBe(true);
}
async function expectDecision(
  card: Locator,
  entry: AskTodayDecision,
  data: AskTodaySeed
): Promise<void> {
  const person = entry.case === "person";
  const waiting = entry.case === "first" || entry.case === "second";
  const unsure = entry.case === "second";
  await expect(
    card.getByText(person ? "A person's decision" : "Agent's decision", { exact: true })
  ).toBeVisible();
  const text = card.getByText(new RegExp(literal(entry.text))).last();
  await expect(text).toBeVisible();
  await expectUnclippedInCard(text);
  await expect(card.locator("time").first()).toHaveAttribute("datetime", /.+/);
  await expect(card.getByText("Unsure", { exact: true })).toHaveCount(unsure ? 1 : 0);
  await expect(card.getByText("Waiting for review", { exact: true })).toHaveCount(waiting ? 1 : 0);
  await expect(card.getByText(/^Kept by /)).toHaveCount(entry.case === "kept" ? 1 : 0);
  await expect(card.getByText("Replaced", { exact: true })).toHaveCount(
    entry.case === "replaced" ? 1 : 0
  );
  await expect(card.getByText(/^(?:Author unknown|Changed by |Level:)/)).toHaveCount(0);
  await expect(card.getByText(data.plannerName, { exact: true })).toHaveCount(0);
  await expect(card.getByText("Shaped in the spec:", { exact: true })).toHaveCount(0);
  await expect(card.getByRole("link", { name: /^Block / })).toHaveCount(0);
  for (const line of entry.ties) {
    await expect(
      card
        .locator("[data-decision-statements]")
        .getByRole("link", { name: new RegExp(`^${literal(line)}`) })
    ).toHaveAttribute("href", /#b-/);
  }
  await expect(card.getByText(/^Changed since/)).toHaveCount(unsure ? 1 : 0);
  await expect(card.getByText("out of date", { exact: true })).toHaveCount(unsure ? 1 : 0);
  if (unsure) {
    const last = card.getByText(ASK_TODAY.unsure, { exact: true });
    await expect(last).toBeVisible();
    await expectUnclippedInCard(last);
  }
  await expect(card.getByRole("link", { name: "The ask it answers" })).toHaveCount(person ? 1 : 0);
  for (const action of ["Keep", "Change"])
    await expect(button(card, action)).toHaveCount(waiting ? 1 : 0);
}

// SLOW(>=2s): index five decisions and their ties, then open the tab and the comments margin.
test("today's Decisions tab and the margin draw every decision with the one card", async ({
  page,
}) => {
  test.skip(inventoryMode, "The inventory run reads the legacy layout as well");
  const data = await seed();
  await wide(page);
  await page.goto(`/issues/${data.key}/decisions`);
  const panel = page.locator("#issue-decisions-panel");
  await expect(panel.getByRole("heading", { level: 2 })).toHaveText([
    "Open questions",
    "Waiting for your review",
    "Your decisions",
    "Replaced",
  ]);
  await expect(
    panel
      .getByRole("region", { name: "Open questions" })
      .getByRole("link", { name: ASK_TODAY.blockQuestion, exact: false })
  ).toBeVisible();
  await expect(panel.locator(BODY)).toHaveCount(0);
  await expect(panel.locator(CARD)).toHaveCount(7);
  for (const entry of data.decisionCases)
    await expectDecision(markedCard(decisionRoots(page, entry, false)), entry, data);
  await page.goto(spec(data));
  for (const entry of data.decisionCases) {
    const roots = decisionRoots(page, entry, true);
    await expect(roots).toHaveCount(entry.case === "replaced" ? 0 : entry.ties.length);
    for (const root of await roots.all()) await expectDecision(markedCard(root), entry, data);
  }
});

function changePost(page: Page, key: string) {
  return page.waitForRequest(
    (request) =>
      request.method() === "POST" &&
      new URL(request.url()).pathname === `/api/v1/issues/${key}/comments`
  );
}

async function readKept(seed: AskTodaySeed): Promise<boolean> {
  const read = await getIssueDecisions(seed.key);
  return (read.entries ?? []).some(
    (entry) => entry.document?.block_id === seed.decisions.first.id && entry.kept_by === READER
  );
}

// SLOW(>=2s): two decision writes from the margin and server reads of both effects.
test("Keep and Change in the margin write as DecisionActions writes", async ({ page }) => {
  test.skip(inventoryMode, "The inventory run reads the legacy layout as well");
  const data = await seed();
  await wide(page);
  await page.goto(spec(data));
  const first = margin(page).getByRole("article", {
    name: `Decision: ${data.decisions.first.heading}`,
  });
  await expect(first).toHaveCount(2);
  const keep = button(first.first(), "Keep");
  await expect(keep).toBeVisible();
  await keep.click();
  await expect.poll(() => readKept(data)).toBe(true);
  await expect(button(first, "Keep")).toHaveCount(0);
  await expect(first.getByText(/^Kept by /)).toHaveCount(2);

  const second = margin(page).getByRole("article", {
    name: `Decision: ${data.decisions.second.heading}`,
  });
  await button(second, "Change").click();
  await second.getByRole("textbox", { name: "Your change" }).fill(CHANGE);
  const sent = changePost(page, data.key);
  await button(second, "Send change").click();
  expect((await sent).postDataJSON()).toMatchObject({
    anchor: {
      artifact: data.decisionsDocumentId,
      occurrence: 0,
      quote: expect.stringContaining(data.decisions.second.words),
    },
    body: CHANGE,
  });
  await expect
    .poll(async () =>
      (await listComments(data.key, data.decisionsDocumentId)).find((row) => row.body === CHANGE)
    )
    .toMatchObject({
      anchor: { orphaned: false, quote: expect.stringContaining(data.decisions.second.words) },
      author: { id: READER },
    });
});

function getPaths(traffic: ApiRequests): string[] {
  return [
    ...new Set(traffic.requests.filter(({ method }) => method === "GET").map(({ path }) => path)),
  ].sort();
}

function referenceTargetReads(traffic: ApiRequests): string[][] {
  return traffic.requests.flatMap(({ method, path }) => {
    const sent = new URL(path, "http://ask-body.test");
    return method === "GET" && sent.pathname === "/api/v1/reference-targets"
      ? [sent.searchParams.getAll("ref").sort()]
      : [];
  });
}

function shapedStatements(data: AskTodaySeed): string[] {
  return ["r1", "r2", "r3", "r4"].map((id) => `dispatch://${data.key}/spec#b-${id}`);
}

// SLOW(>=2s): cold loads of nine surfaces, plus the tab and margin's staged Change reads.
test("surfaces batch statement reads and defer Change reads until sending", async ({ context }, testInfo) => {
  test.skip(inventoryMode, "The inventory run reads the legacy layout as well");
  test.setTimeout(120_000);
  const profiling = process.env.DISPATCH_E2E_LEG_NAME === "full-shard-2012";
  const reset = `select pg_stat_statements_reset(0,
    (select oid from pg_database where datname = current_database()), 0)`;
  const record = async (phase: string) => {
    const observed = await sql(`
      with statements as materialized (
        select toplevel, calls, plans, rows, total_plan_time, total_exec_time,
               shared_blks_hit, shared_blks_read,
               regexp_replace(query, '[[:space:]]+', ' ', 'g') as statement
        from pg_stat_statements
        where dbid = (select oid from pg_database where datname = current_database()) and calls > 0
      ), ranked as (
        select *, row_number() over (
          partition by toplevel order by total_plan_time + total_exec_time desc
        ) as rank from statements
      )
      select json_build_object('count', (select count(*) from statements),
        'ranked', (select json_agg(ranked order by toplevel desc, rank) from ranked where rank <= 20))
    `);
    await testInfo.attach(`statement batching SQL ${phase}`, {
      body: observed,
      contentType: "application/json",
    });
    const counts = JSON.parse(observed) as { count: number };
    expect.soft(counts.count, `SQL fingerprints during ${phase}`).toBeGreaterThan(10);
    await sql(reset);
  };
  if (profiling) {
    await sql("create extension if not exists pg_stat_statements", reset);
  }
  const data = await seed();
  if (profiling) await record("setup");
  for (const surface of SURFACES) {
    const page = await context.newPage();
    try {
      const traffic = await watchLoad(page);
      const card = await surface.open(page, data);
      await expectNothingLater(page, traffic, () =>
        expect(card.locator(BODY), surface.name).toBeVisible()
      );
      expectReads(traffic, data, surface.name);
    } finally {
      await page.close();
    }
  }
  if (profiling) await record("cold surfaces");
  for (const where of ["decisions", "spec"] as const) {
    const page = await context.newPage();
    try {
      await wide(page);
      const traffic = await watchLoad(page);
      await page.goto(`/issues/${data.key}/${where}`);
      const scope = where === "spec" ? margin(page) : page.locator("#issue-decisions-panel");
      const card = scope.locator(CARD).filter({ hasText: data.decisions.second.heading });
      await expectNothingLater(page, traffic, () => expect(card).toBeVisible());
      expectReads(traffic, data, where);
      const allAsks = `/api/v1/issues/${data.key}/asks?state=all`;
      if (where === "spec") {
        const cold = new Set(getPaths(traffic));
        const before = traffic.requests.length;
        await scope.getByRole("tab", { exact: true, name: "Comments" }).click();
        await expectNothingLater(page, traffic, () => expect(card).toBeVisible());
        expect(
          traffic.requests
            .slice(before)
            .filter(({ method, path }) => method === "GET" && !cold.has(path))
            .map(({ path }) => path),
          "opening Comments keeps the existing scoped reads"
        ).toEqual([]);
      }
      const reads = getPaths(traffic);
      const text = `/api/v1/artifacts/${data.decisionsDocumentId}/text`;
      if (where !== "spec") expect(reads).not.toContain(text);
      const beforeChange = traffic.requests.length;
      await button(card, "Change").click();
      await page.mouse.move(0, 0);
      await card.getByRole("textbox", { name: "Your change" }).fill(CHANGE);
      await expectNothingLater(page, traffic, () =>
        expect(card.getByRole("textbox", { name: "Your change" })).toHaveValue(CHANGE)
      );
      expect(getPaths(traffic)).toEqual(reads);
      expect(
        traffic.requests
          .slice(beforeChange)
          .filter(({ method, path }) => method === "GET" && path === allAsks),
        `${where}: editing Change sends no all-asks GETs`
      ).toHaveLength(0);
      traffic.reset();
      const sent = changePost(page, data.key);
      await button(card, "Send change").click();
      await expectNothingLater(page, traffic, async () => {
        await sent;
        expect(getPaths(traffic)).toContain(text);
      });
      expect(
        traffic.requests.filter(({ method, path }) => method === "GET" && path === allAsks),
        `${where}: sending Change sends no all-asks GETs`
      ).toHaveLength(0);
      if (where === "spec") {
        const pinned = scope.getByRole("tab", { exact: true, name: "Pinned" });
        await pinned.click();
        await expectNothingLater(page, traffic, () =>
          expect(pinned).toHaveAttribute("aria-selected", "true")
        );
        expect(
          traffic.requests.filter(({ method, path }) => method === "GET" && path === allAsks),
          "opening Pinned reads the issue's asks once"
        ).toHaveLength(1);
      }
    } finally {
      await page.close();
    }
  }
  if (profiling) await record("staged Change");
});

// SLOW(>=2s): seed the real records, then load today's Decisions tab and its Spec tab, whose
test("today's Decisions tab and Spec margin draw every statement's first line from the Decisions read alone", async ({
  context,
}) => {
  test.skip(inventoryMode, "The inventory run reads the legacy layout as well");
  const data = await seed();
  const entries = (await getIssueDecisions(data.key)).entries ?? [];
  const unnamed = entries.flatMap((entry) => (entry.shaped ?? []).filter((link) => !link.to.text));
  expect(
    unnamed,
    "the Decisions read names a statement a decision shaped without its text"
  ).toEqual([]);
  for (const where of ["decisions", "spec"] as const) {
    const page = await context.newPage();
    try {
      await wide(page);
      const traffic = await watchLoad(page);
      await page.goto(`/issues/${data.key}/${where}`);
      await expectNothingLater(page, traffic, async () => {
        for (const entry of data.decisionCases) {
          if (where === "spec" && entry.case === "replaced") continue;
          const statements = decisionRoots(page, entry, where === "spec")
            .first()
            .locator("[data-decision-statements]");
          for (const line of entry.ties) {
            await expect(
              statements.getByRole("link", { name: new RegExp(`^${literal(line)}`) })
            ).toBeVisible();
          }
        }
      });
      expect(
        referenceTargetReads(traffic),
        `today's ${where} tab read its statements' lines, which the Decisions read names`
      ).toEqual([]);
    } finally {
      await page.close();
    }
  }
});

function expectReads(traffic: ApiRequests, data: AskTodaySeed, surface: string): void {
  const paths = getPaths(traffic);
  const issue = `/api/v1/issues/${data.key}`;
  const api = "/api/v1";
  const referenceReads = `${api}/reference-reads`;
  const specArtifact = `${api}/artifacts/${data.specArtifactId}`;
  const picture = `${issue}/artifacts/${data.pictureSlug}/versions/1`;
  const askRead = (id: string) => `${api}/asks/${id}`;
  const shell = new Set([
    `${api}/agents`,
    `${api}/agents/states`,
    `${api}/credential-requests`,
    `${api}/issues`,
    `${api}/me/agents/state`,
    `${api}/priorities`,
    `${api}/projects`,
    `${issue}/subscribers`,
    "/api/v2/me/inbox",
  ]);
  const project = data.key.split("-")[0];
  const issueRead = `${issue}?artifacts=documents&versions=latest&referenced_by_count=none`;
  const issuePage = new Set([
    issueRead,
    `${issue}/asks?state=all&document=${data.specArtifactId}&include_issue_open=1`,
    `${issue}/comments?artifact=${data.specArtifactId}&limit=100&order=activity`,
    `${api}/me/state`,
    `${api}/projects/${project}/architecture-sources`,
  ]);
  const document = new Set([
    picture,
    specArtifact,
    `${specArtifact}/text`,
    `${specArtifact}/blocks`,
    `${issue}/coverage`,
    `${api}/me/documents/${data.specArtifactId}/read`,
  ]);
  const askReads = new Set(
    [
      ...Object.values(data.records),
      ...Object.values(data.asks).filter((id): id is string => typeof id === "string"),
      data.asks.byOption.id,
      data.asks.approval.id,
    ].map(askRead)
  );
  const replyPaneReads = new Set([askRead(data.records.thread), issueRead, `${issue}/messages`]);
  const commentThreadRead = `${api}/comments/${data.threads.comment}`;
  const threadReads = new Set([
    commentThreadRead,
    `${issue}/messages/${data.threads.message}`,
    `${issue}/messages/${data.threads.daemon}`,
  ]);
  const inbox =
    surface.startsWith("Inbox") || surface.startsWith("reading pane") || surface === "ThreadBody";
  const done = surface.startsWith("Done");
  const conversationTab = surface === "Conversation tab";
  const specSurface =
    surface === "document ask block" || surface === "comments margin" || surface === "spec";
  const decisionsTab = surface === "decisions";
  const decisionsRead = specSurface
    ? `${issue}/decisions?view=spec-marks`
    : decisionsTab
      ? `${issue}/decisions`
      : undefined;
  const citedByPersonAnswer = (sent: URL, path: string) =>
    path === askRead(data.asks.answered) ||
    (sent.pathname === `${api}/references` &&
      sent.searchParams.get("to") === specBlockRef(data.key, "r2") &&
      !sent.searchParams.has("kind"));
  const allowed = (path: string): boolean => {
    const sent = new URL(path, "http://ask-body.test");
    if (shell.has(sent.pathname)) return true;
    if (sent.pathname === referenceReads) {
      const reads = sent.searchParams.getAll("read");
      return reads.length > 0 && reads.every((read) => allowed(read));
    }
    if (path === `${specArtifact}/text?blocks=true` || path === picture) return true;
    // An owner's unread set, which the issue's own surfaces read, and Done's first read of the
    // threads the reader dismissed (`dismissedThreadsQuery`).
    if (sent.pathname === `${api}/me/replies`) {
      return (
        sent.searchParams.get("issue") === data.key ||
        (done &&
          sent.searchParams.get("kind") === "reply,agent" &&
          sent.searchParams.get("state") === "dismissed")
      );
    }
    if (inbox) {
      if (surface === "ThreadBody") return replyPaneReads.has(path);
      if (surface === INBOX_PHONE_SURFACE) {
        return path === askRead(data.asks.byOption.id);
      }
      if (surface === "Inbox drawer") {
        if (path === `${api}/me/asks/by-session`) return true;
        if (threadReads.has(path) || path === specArtifact) return true;
        return replyPaneReads.has(path) || askReads.has(path) || path === picture;
      }
      return false;
    }
    if (done) {
      return (
        sent.pathname === `${api}/me/answers` ||
        sent.pathname === `${api}/me/agreements` ||
        askReads.has(path) ||
        path === issueRead ||
        citedByPersonAnswer(sent, path)
      );
    }
    if (issuePage.has(path)) return true;
    if (askReads.has(path)) return true;
    if (specSurface && document.has(path)) return true;
    if (specSurface && path === askRead(data.decisions.person)) return true;
    if (decisionsRead !== undefined) {
      if (path === decisionsRead) return true;
      if (sent.pathname === `${api}/reference-targets`) return true;
      const target = sent.searchParams.get("to");
      if (
        sent.pathname === `${api}/references` &&
        target !== null &&
        (target.startsWith(`dispatch://${data.key}/spec#b-`) ||
          (specSurface &&
            target === `dispatch://${data.key}/spec` &&
            sent.searchParams.get("kind") === "part_of"))
      ) {
        return true;
      }
    }
    if (conversationTab && citedByPersonAnswer(sent, path)) return true;
    return (
      conversationTab &&
      (path === `${issue}/asks?state=all&thread=1` ||
        path === `${issue}/comments?limit=100&order=activity` ||
        [`${issue}/messages`, `${issue}/handoffs`, picture].includes(path) ||
        (sent.pathname === `${issue}/events` && sent.searchParams.get("limit") === "1"))
    );
  };
  expect(
    paths.filter((path) => !allowed(path)),
    `${surface} sent reads absent on main`
  ).toEqual([]);
  if (surface === "Inbox drawer") {
    const issueReads = traffic.requests.flatMap(({ method, path }) => {
      if (method !== "GET") return [];
      if (path === issueRead) return [path];
      const sent = new URL(path, "http://ask-body.test");
      return sent.pathname === referenceReads
        ? sent.searchParams.getAll("read").filter((read) => read === issueRead)
        : [];
    });
    expect(issueReads, "the drawer reads the seeded issue exactly once").toHaveLength(1);
    const threadReads = traffic.requests.flatMap(({ method, path }) => {
      if (method !== "GET") return [];
      if (path === commentThreadRead) return [path];
      const sent = new URL(path, "http://ask-body.test");
      if (sent.pathname !== referenceReads) return [];
      return sent.searchParams
        .getAll("read")
        .flatMap((read) => (read === commentThreadRead ? [path] : []));
    });
    expect(threadReads, "the drawer reads the seeded comment thread exactly once").toHaveLength(1);
    expect(threadReads[0], "the drawer reads its comment thread directly").toBe(commentThreadRead);
  }
  const batches = referenceTargetReads(traffic);
  expect(
    batches.length,
    `${surface} read statements' first lines more often than one batch for its list of cards`
  ).toBeLessThanOrEqual(specSurface || decisionsTab ? 1 : 0);
  const statements = shapedStatements(data);
  for (const batch of batches) {
    expect(batch, `${surface} read some statements' lines apart from the rest`).toEqual(statements);
  }
  if (surface === "ThreadBody") expect(paths).toContain(askRead(data.records.thread));
  if (done) expect(paths).toContain(askRead(data.records.changed));
  if (decisionsRead !== undefined) expect(paths).toContain(decisionsRead);
}

interface Control {
  readonly role: string;
  readonly name: string;
}

interface Reading {
  readonly controls: readonly Control[];
  readonly sharedAskBody: boolean;
  readonly testIds: readonly string[];
  readonly words: readonly string[];
}

interface Inventory {
  readonly records: Readonly<Record<string, Reading>>;
  readonly reads: Readonly<Record<string, readonly string[]>>;
}

const ACTIONABLE =
  /^(?:article|button|checkbox|combobox|dialog|form|group|heading|img|link|listbox|menuitem|option|radio|region|searchbox|switch|textbox)$/;
const UUID = /\b[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}\b/gi;

function normalize(text: string, data: AskTodaySeed): string {
  return text
    .replaceAll(data.key, "<issue>")
    .replace(UUID, "<id>")
    .replace(/\b\d{4}-\d{2}-\d{2}\b/g, "<date>")
    .replace(/\s+/g, " ")
    .trim();
}

async function inspect(root: Locator, data: AskTodaySeed): Promise<Reading> {
  const snapshot = await root.ariaSnapshot();
  const controls = snapshot.split("\n").flatMap((line) => {
    const match = /^\s*- (\w+)(?: "((?:[^"\\]|\\.)*)")?(?:\s|:|$)/.exec(line);
    if (match === null || !ACTIONABLE.test(match[1] ?? "")) return [];
    return [{ name: normalize(match[2] ?? "", data), role: match[1] ?? "" }];
  });
  const drawn = await root.evaluate((element, bodySelector) => {
    const approval = [...element.querySelectorAll("p")].find((line) =>
      line.textContent?.startsWith("Approved at version ")
    );
    const text: string[] = [];
    const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      const owner = node.parentElement;
      if (
        !approval?.contains(owner) &&
        owner !== null &&
        owner.closest("time, [aria-hidden='true'], .sr-only") === null &&
        owner.checkVisibility({ visibilityProperty: true }) &&
        node.textContent?.trim()
      ) {
        text.push(node.textContent);
      }
    }
    if (approval?.textContent) text.push(approval.textContent);
    return {
      ids: [element, ...element.querySelectorAll("[data-testid]")]
        .map((node) => node.getAttribute("data-testid"))
        .filter((id): id is string => id !== null),
      sharedAskBody: element.matches(bodySelector) || element.querySelector(bodySelector) !== null,
      text,
    };
  }, BODY);
  return {
    controls,
    sharedAskBody: drawn.sharedAskBody,
    testIds: drawn.ids.map((id) => normalize(id, data)),
    words: drawn.text.map((line) => normalize(line, data)),
  };
}

async function inspectAsk(root: Locator, data: AskTodaySeed): Promise<Reading> {
  const first = await inspect(root, data);
  if (first.controls.some(({ name, role }) => role === "button" && name === DISCLOSURE)) {
    await button(root, DISCLOSURE).click();
    await root.locator(ANSWER).waitFor({ state: "visible" });
    const opened = await inspect(root, data);
    return {
      controls: [...first.controls, ...opened.controls],
      sharedAskBody: opened.sharedAskBody,
      testIds: [...new Set([...first.testIds, ...opened.testIds])],
      words: [...new Set([...first.words, ...opened.words])],
    };
  }
  return first;
}

async function collectInventory(page: Page, data: AskTodaySeed): Promise<Inventory> {
  const records: Record<string, Reading> = {};
  const reads: Record<string, string[]> = {};
  const traffic = watchApiRequests(page);
  const seeded = {
    ...data.records,
    agentsTurn: data.asks.agentsTurn,
    answered: data.asks.answered,
    approval: data.asks.approval.id,
    byOption: data.asks.byOption.id,
    handedOn: data.asks.handedOn,
    inWords: data.asks.inWords,
    replied: data.asks.replied,
  };
  const all = Object.entries(seeded);
  const inboxIds = new Set((await getInbox()).map((row) => row.id));
  const open = all.filter(([, id]) => inboxIds.has(id));
  const capture = async (part: string, root: Locator, composer = false) => {
    await root.waitFor({ state: "visible" });
    records[part] = composer ? await inspectAsk(root, data) : await inspect(root, data);
  };
  const measure = async (surface: string) => {
    await page.waitForFunction(() => document.readyState === "complete");
    reads[surface] = getPaths(traffic).map((path) => normalize(path, data));
    traffic.reset();
  };
  const captureOpened = async (surface: string, part: string, id: string) => {
    if (part !== "approval") {
      await capture(`${surface}/${part}`, ask(inboxPane(page), id), true);
      return;
    }
    await inboxPane(page)
      .getByRole("region", { name: `Document version ${data.asks.approval.version}` })
      .waitFor({ state: "visible" });
    await capture(`${surface}/approval`, inboxPane(page));
  };

  await wide(page);
  await page.goto(inboxAt(seeded.byOption));
  await selectedRow(page).waitFor({ state: "visible" });
  for (const [part, id] of open) {
    await capture(`Inbox list/${part}`, inboxRow(page, id));
    await inboxRow(page, id).locator("time").first().click();
    await selectedRow(page).and(inboxRow(page, id)).waitFor({ state: "visible" });
    await captureOpened("reading pane", part, id);
  }
  await measure("reading pane");

  await page.goto("/?type=question");
  await inboxRow(page, replyRowId(seeded.thread)).locator("time").first().click();
  const thread = ask(inboxPane(page).locator('[data-inbox-thread-body="ask"]'), seeded.thread);
  await thread.getByText(ASK_TODAY.reply, { exact: true }).waitFor({ state: "visible" });
  await capture("ThreadBody/thread", thread, true);
  await measure("ThreadBody");

  await narrow(page);
  await page.goto("/?assignee=everyone");
  for (const [part, id] of open) {
    await capture(`Inbox short rows/${part}`, inboxRow(page, id));
    await selectRow(page, id);
    await captureOpened("Inbox reading view", part, id);
    await backToList(page);
  }
  await measure("Inbox reading view");

  await wide(page);
  await page.goto("/agents");
  await peekTrigger(page).click();
  const filter = await openFilterPanel(page, drawer(page));
  await button(filter, "Filter by assignee").click();
  await page.getByRole("button", { name: "Clear assignee" }).click();
  for (const [part, id] of open) {
    await capture(
      `Inbox drawer/${part}`,
      ask(drawer(page).locator(`[data-inbox-row="${id}"]`), id),
      true
    );
  }
  await measure("Inbox drawer");

  await page.goto(conversation(data));
  for (const [part, id] of all) await capture(`Conversation/${part}`, turn(page, id), true);
  const shaped = turn(page, seeded.questionShaped);
  await showQuestionChoice(shaped);
  await button(shaped, "Ask back instead").waitFor({ state: "visible" });
  await capture("Conversation/questionShaped/choice", shaped);
  const decline = turn(page, seeded.byOption);
  const declineButton = button(decline, "Decline to answer");
  const legacyDecline = (await declineButton.count()) > 0;
  if (legacyDecline) await declineButton.click();
  else await pressMenuItem(decline, "decline");
  const dialog = page.getByRole("dialog", { name: "Decline to answer" });
  await capture("Conversation/byOption/decline", dialog);
  await button(dialog, "Cancel").click();
  await measure("Conversation");

  await page.goto(DONE);
  const answers = (await listMyAnswers()).rows ?? [];
  for (const [part, id] of all) {
    const count = answers.filter((answer) => answer.ask_id === id).length;
    if (count === 0) continue;
    await capture(`Done/${part}/row`, inboxRow(page, id));
    await selectRow(page, id);
    for (let index = 0; index < count; index += 1) {
      await capture(`Done/${part}/${index + 1}`, answerEntries(page, id).nth(index));
    }
  }
  await capture("Done/changed/edit", await openChangeAnswer(page, seeded.changed), true);
  await measure("Done");

  await page.goto(data.blockPath);
  const frame = block(documentEditor(page));
  await capture("document/block", frame, true);
  await measure("document");

  await page.goto(spec(data));
  for (const [part, id] of open) await capture(`margin/${part}`, ask(margin(page), id), true);
  for (const entry of data.decisionCases.filter(({ case: part }) => part !== "replaced")) {
    const roots = decisionRoots(page, entry, true);
    for (const [index] of entry.ties.entries()) {
      await capture(`margin/decision/${entry.case}/${index + 1}`, roots.nth(index));
    }
  }
  await measure("margin");

  await navigateInApp(page, `/issues/${data.key}/decisions`);
  for (const entry of data.decisionCases) {
    const root = decisionRoots(page, entry, false);
    await capture(`Decisions/${entry.case}`, root);
    if (entry.section === "Waiting for your review") {
      await button(root, "Change").click();
      const form = root.getByRole("form", { name: `Change ${entry.heading}` });
      await capture(`Decisions/${entry.case}/change`, form);
      await button(form, "Cancel").click();
    }
  }
  await measure("Decisions");
  return { reads, records };
}

const OLD_DECLINE =
  "The question closes with no answer. Dispatch tells the agent that asked to decide without one.";
const NEW_DECLINE =
  "The question closes with no answer, and the agent that asked decides without one";

const R7_DROPPED: Readonly<Record<string, true>> = {
  "Approval requested": true,
  "Ask back": true,
  "Asked of": true,
  "Decline to answer": true,
  "Hand this question to": true,
  Recipients: true,
  "Waiting on": true,
  you: true,
};

function compareInventory(before: Inventory, after: Inventory): void {
  const losses: string[] = [];
  for (const [part, old] of Object.entries(before.records)) {
    const now = after.records[part];
    if (now === undefined) {
      losses.push(`${part}: missing record`);
      continue;
    }
    const isDecisionTab = part.startsWith("Decisions/");
    const heading = part.startsWith("margin/decision/")
      ? old.controls.find(({ role }) => role === "heading")?.name
      : undefined;
    const kind = Object.values(DECISION_KIND_WORDS).find((word) => old.words.includes(word));
    const withKind = (words: string) =>
      heading !== undefined && kind !== undefined && words.startsWith(`${heading} `)
        ? `${heading} ${kind}${words.slice(heading.length)}`
        : words;
    const sharedAskBody =
      now.sharedAskBody ||
      (part === "Conversation/byOption/decline" &&
        after.records["Conversation/byOption"]?.sharedAskBody === true);
    const card = part !== "Conversation/byOption/decline";
    const dropped = (name: string) =>
      name === DISCLOSURE ||
      (card && (Object.hasOwn(R7_DROPPED, name) || /^Reaches \d/.test(name))) ||
      (isDecisionTab &&
        (name === "Shaped in the spec:" || /^Block [^ ]+$/.test(name) || name === "Send"));
    for (const { name, role } of old.controls) {
      if (dropped(name)) continue;
      const newName =
        sharedAskBody && name === "Question-shaped answer"
          ? "Your answer reads as a question"
          : name;
      if (!now.controls.some((control) => control.role === role && control.name === newName)) {
        losses.push(`${part}: ${role} ${JSON.stringify(newName)}`);
      }
    }
    for (const id of old.testIds) {
      if (!now.testIds.includes(id)) losses.push(`${part}: test id ${id}`);
    }
    const text = now.words.join(" ");
    for (const words of old.words) {
      if (dropped(words) || words === "·") continue;
      const revised = sharedAskBody
        ? words === OLD_DECLINE
          ? NEW_DECLINE
          : words
              .replace(/^Text changed\.$/, "Text changed")
              .replace(/^(Approved at version .*)\.$/, "$1")
        : words;
      if (
        revised !== words
          ? !now.words.includes(revised)
          : !text.includes(words) && !text.includes(withKind(words))
      ) {
        losses.push(`${part}: ${JSON.stringify(revised)}`);
      }
    }
  }
  expect(losses, "controls and words lost from today's surfaces").toEqual([]);
}

// SLOW(>=2s): record every surface and its disclosed controls on the real issue seed.
test("the inventory preserves each surface's words and controls", async ({ page }, testInfo) => {
  test.skip(!inventoryMode, "Set ASK_INVENTORY_FILE to record or compare the inventory");
  test.setTimeout(240_000);
  if (!inventoryFile) throw new Error("ASK_INVENTORY=record requires ASK_INVENTORY_FILE");
  const data = await seed();
  const inventory = await collectInventory(page, data);
  const json = `${JSON.stringify(inventory, null, 2)}\n`;
  await testInfo.attach("ask inventory", { body: json, contentType: "application/json" });
  if (recording) await writeFile(inventoryFile, json, "utf8");
  else compareInventory(JSON.parse(await readFile(inventoryFile, "utf8")), inventory);
});

// SLOW(>=2s): seed the real records and open today's Conversation once.
test("the first line's shape holds when the Conversation marks the issue read between its reads", async ({
  page,
}) => {
  test.skip(inventoryMode, "The inventory run reads the legacy layout as well");
  const data = await seed();
  const surface = SURFACES.find((one) => one.name === "Conversation tab");
  if (surface === undefined) throw new Error("SURFACES has no Conversation tab");
  await page.route("**/api/v1/me/issues/*/state", async (route) => {
    const { promise, resolve } = Promise.withResolvers<void>();
    setTimeout(resolve, 10_000);
    await promise;
    await route.continue().catch(() => undefined);
  });
  await page.addInitScript(() => {
    const create = Document.prototype.createRange;
    Document.prototype.createRange = function createRange(this: Document) {
      const root = this.documentElement;
      if (root.dataset.readMarkLands === "armed") {
        delete root.dataset.readMarkLands;
        const list = this.querySelector<HTMLElement>('[aria-label="Conversation turns"]');
        const probe = this.querySelector<HTMLElement>("[data-read-mark-probe]");
        const offset = () =>
          (probe?.getBoundingClientRect().top ?? 0) - (list?.getBoundingClientRect().top ?? 0);
        const before = offset();
        let hidden = 0;
        for (const label of list?.querySelectorAll<HTMLElement>("*") ?? []) {
          if (label.childElementCount > 0 || label.textContent?.trim() !== "New") continue;
          const wrapper = label.parentElement;
          const target = wrapper !== null && wrapper.childElementCount === 1 ? wrapper : label;
          target.style.display = "none";
          hidden += 1;
        }
        const spacer = this.createElement("li");
        spacer.setAttribute("aria-hidden", "true");
        spacer.style.height = "3rem";
        list?.prepend(spacer);
        root.dataset.readMarkHidden = String(hidden);
        root.dataset.readMarkMoved = String(Math.abs(before - offset()));
      }
      return create.call(this);
    };
  });
  const card = await surface.open(page, data);
  await expect(card).toBeVisible();
  const body = card.locator(BODY);
  await expect(body).toHaveCount(1);
  await expect(
    page
      .getByRole("list", { name: "Conversation turns" })
      .getByText("New", { exact: true })
      .first(),
    "the seed's turns are unread when the Conversation opens"
  ).toBeVisible();
  await body.evaluate((element) => element.setAttribute("data-read-mark-probe", ""));
  await page.evaluate(() => {
    document.documentElement.dataset.readMarkLands = "armed";
  });
  await expectRow(body, surface.question, data.plannerName);
  const trap = await page.evaluate(() => ({
    hidden: Number(document.documentElement.dataset.readMarkHidden ?? "0"),
    moved: Number(document.documentElement.dataset.readMarkMoved ?? "0"),
  }));
  const { first } = await readFirstLine(
    body.getByText(surface.question, { exact: true }).first(),
    []
  );
  const lineHeight = first.bottom - first.top;
  expect(trap.hidden, "the trap hid no New label").toBeGreaterThanOrEqual(1);
  expect(trap.moved, "the hidden labels moved the ask by less than its first line").toBeGreaterThan(
    lineHeight
  );
});
