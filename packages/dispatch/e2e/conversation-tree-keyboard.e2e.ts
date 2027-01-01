/** @stack real the Conversation outline on a phone 390 px wide, touched with a finger, when the
 *  keyboard comes up over the lower half of the window: a field opened by a tap on the blank line,
 *  a second tap on a row, the bullet's Write beside it and Write under it, a question's answer
 *  field, a proposal's Edit and a tap on an own post's words stands with its caret in the room
 *  above the keyboard before the first key, by the smallest scroll, whether the window itself
 *  grows shorter or, as on an iPhone, only the visual viewport does; a caret already in sight, a
 *  scroll of the reader's own finger and a keyboard that goes away move nothing */

import { setLiveSessions } from "./agents";
import { baseUrl, createIssue, createProject, e2eAgentToken, userHeaders } from "./api";
import { sessionIds } from "./session-ids";
import { expect, type Locator, type Page, test } from "./test";
import { pressFinger } from "./touch";

const PROJECT = "LIFT";

const WIDTH = 390;

const HEIGHT = 664;

const KEYBOARD_TOP = 345;

const LOW = 500;

const SESSION = { id: sessionIds.planner, kind: "session" as const };

const WORDS = [
  "Short note.",
  "The ledger moves to the mirror clock once every reader agrees, and nobody restarts anything.",
  "Thanks, done.",
] as const;

type Kind = "window" | "visual viewport";

interface Talk {
  readonly key: string;
  readonly middle: string;
  readonly own: string;
  readonly proposal: string;
  readonly question: string;
}

interface Way {
  readonly name: string;
  readonly opens: string;
  readonly target: (page: Page, talk: Talk) => Locator;
  readonly open: (page: Page, target: Locator, talk: Talk) => Promise<void>;
}

interface Caret {
  readonly bottom: number;
  readonly foot: number;
  readonly keyboard: number;
  readonly top: number;
  readonly value: string;
}

let made = false;

test.use({
  conversation: "rule",
  hasTouch: true,
  isMobile: true,
  viewport: { height: HEIGHT, width: WIDTH },
});

test.beforeEach(async () => {
  made = false;
  await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect" }]);
});

async function newIssue(title: string): Promise<string> {
  if (!made) {
    await createProject({ key: PROJECT, name: "The outline under a phone's keyboard" });
    made = true;
  }
  return (await createIssue({ project: PROJECT, title })).key;
}

async function send(path: string, body: object, as: "session" | string): Promise<Response> {
  const headers =
    as === "session" ? { Authorization: `Bearer ${e2eAgentToken}` } : await userHeaders(as);
  return fetch(new URL(path, baseUrl), {
    body: JSON.stringify(as === "session" ? { actor: SESSION, ...body } : body),
    headers: { ...headers, "Content-Type": "application/json" },
    method: "POST",
  });
}

async function comment(key: string, under: string, body: string, as = "alice"): Promise<string> {
  const response = await send(`/api/v2/issues/${key}/comments`, { body, under }, as);
  expect(response.ok, `a comment under ${under}: ${await response.clone().text()}`).toBe(true);
  return ((await response.json()) as { readonly id: string }).id;
}

async function ask(key: string, under: string): Promise<string> {
  const options = [
    { description: "In the morning.", label: "Before noon" },
    { description: "After lunch.", label: "After noon" },
  ];
  const response = await send(
    `/api/v2/issues/${key}/asks`,
    { options, question: "When do we meet?", under },
    "session"
  );
  expect(response.status, `a session's ask: ${await response.clone().text()}`).toBe(201);
  return ((await response.json()) as { readonly id: string }).id;
}

async function propose(key: string, under: string): Promise<string> {
  const op = { kind: "requirement", op: "create", text: "Every reader sees each write.", under };
  const response = await send(`/api/v2/issues/${key}/node-operations`, { ops: [op] }, "session");
  expect(response.status, `a node operation: ${await response.clone().text()}`).toBe(200);
  const [written] = ((await response.json()) as { readonly nodes: { address: string }[] }).nodes;
  if (written === undefined) throw new Error("the operation wrote no node");
  return written.address.replace(/^dispatch:\/\//, "");
}

async function posts(key: string, from: number, to: number): Promise<string[]> {
  const ids: string[] = [];
  for (let at = from; at < to; at += 1) {
    ids.push(await comment(key, `dispatch://${key}`, `${at}: ${WORDS[at % WORDS.length]}`, "bob"));
  }
  return ids;
}

async function talk(page: Page, title: string): Promise<Talk> {
  const key = await newIssue(title);
  const before = await posts(key, 0, 16);
  const own = await comment(key, `dispatch://${key}`, "A post of my own.");
  const question = await ask(key, `dispatch://${key}/comment/${own}`);
  const proposal = await propose(key, `dispatch://${key}/comment/${own}`);
  await posts(key, 16, 32);
  const middle = before[8];
  if (middle === undefined) throw new Error("no post in the middle");
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  await expect(rowOf(page, `comment/${own}`)).toBeVisible();
  return { key, middle, own, proposal, question };
}

function rowOf(page: Page, id: string): Locator {
  return page.locator(`[data-tree-row="${id}"]`);
}

async function place(target: Locator, y: number): Promise<void> {
  await target.evaluate((element, y) => {
    const box = element.getBoundingClientRect();
    window.scrollBy(0, (box.top + box.bottom) / 2 - y);
  }, y);
}

async function caret(page: Page): Promise<Caret> {
  return page.evaluate(() => {
    const field = document.activeElement;
    if (
      !(field instanceof HTMLTextAreaElement) ||
      field.closest("[data-conversation-tree]") === null
    ) {
      throw new Error("no field of the tree holds the focus");
    }
    const layout = getComputedStyle(field);
    const mirror = document.createElement("div");
    for (const property of [
      "fontFamily",
      "fontSize",
      "fontStyle",
      "fontWeight",
      "letterSpacing",
      "lineHeight",
      "overflowWrap",
      "paddingTop",
      "tabSize",
      "textIndent",
      "textTransform",
      "whiteSpace",
      "wordBreak",
      "wordSpacing",
    ] as const) {
      mirror.style[property] = layout[property];
    }
    const sides = Number.parseFloat(layout.paddingLeft) + Number.parseFloat(layout.paddingRight);
    Object.assign(mirror.style, {
      boxSizing: "content-box",
      left: "-10000px",
      position: "absolute",
      top: "0",
      visibility: "hidden",
      width: `${Math.max(0, field.clientWidth - sides)}px`,
    });
    mirror.textContent = field.value.slice(0, field.selectionEnd);
    const mark = document.createElement("span");
    Object.assign(mark.style, {
      display: "inline-block",
      height: "1lh",
      verticalAlign: "top",
      width: "0",
    });
    mirror.append(mark);
    document.body.append(mirror);
    const top =
      field.getBoundingClientRect().top + field.clientTop + mark.offsetTop - field.scrollTop;
    const bottom = top + mark.offsetHeight;
    mirror.remove();
    const viewport = window.visualViewport;
    if (viewport === null) throw new Error("no visualViewport");
    const page = document.documentElement;
    const kept = Number.parseFloat(getComputedStyle(page).scrollPaddingBottom) || 0;
    const keyboard = viewport.offsetTop + viewport.height;
    return {
      bottom,
      foot: Math.min(keyboard, page.clientHeight - kept),
      keyboard,
      top,
      value: field.value,
    };
  });
}

async function keyboard(page: Page, kind: Kind, height: number): Promise<void> {
  if (kind === "window") {
    await page.setViewportSize({ height, width: WIDTH });
    return;
  }
  await page.evaluate((height) => {
    const viewport = window.visualViewport;
    if (viewport === null) throw new Error("no visualViewport");
    Object.defineProperty(viewport, "height", { configurable: true, get: () => height });
    viewport.dispatchEvent(new Event("resize"));
  }, height);
}

async function keyboardGone(page: Page, kind: Kind): Promise<void> {
  if (kind === "window") {
    await page.setViewportSize({ height: HEIGHT, width: WIDTH });
    return;
  }
  await page.evaluate(() => {
    const viewport = window.visualViewport;
    if (viewport === null) throw new Error("no visualViewport");
    Reflect.deleteProperty(viewport, "height");
    viewport.dispatchEvent(new Event("resize"));
  });
}

async function scrollStays(page: Page, at: number, why: string): Promise<void> {
  await page.waitForTimeout(600);
  expect(await page.evaluate(() => window.scrollY), why).toBe(at);
}

function middleWords(page: Page, talk: Talk): Locator {
  return rowOf(page, `comment/${talk.middle}`).locator("[data-tree-words]");
}

function middleBullet(page: Page, talk: Talk): Locator {
  return rowOf(page, `comment/${talk.middle}`).locator("[data-tree-bullet]");
}

async function fromTheMenu(page: Page, bullet: Locator, item: string): Promise<void> {
  await bullet.tap();
  await page.getByRole("menuitem", { name: item }).tap();
}

const WAYS: readonly Way[] = [
  {
    name: "blank",
    open: (_page, target) => target.tap(),
    opens: "a tap on the blank line",
    target: (page) => page.locator("[data-tree-blank]"),
  },
  {
    name: "again",
    open: async (page, target, talk) => {
      await target.tap();
      await expect(rowOf(page, `comment/${talk.middle}`)).toHaveAttribute("aria-selected", "true");
      await target.tap();
    },
    opens: "a second tap on another person's row",
    target: middleWords,
  },
  {
    name: "beside",
    open: (page, target) => fromTheMenu(page, target, "Write beside it"),
    opens: "the bullet's Write beside it",
    target: middleBullet,
  },
  {
    name: "under",
    open: (page, target) => fromTheMenu(page, target, "Write under it"),
    opens: "the bullet's Write under it",
    target: middleBullet,
  },
  {
    name: "answer",
    open: (_page, target) => target.tap(),
    opens: "a tap on a question's answer field",
    target: (page, talk) => rowOf(page, `ask/${talk.question}`).locator("[data-ask-answer]"),
  },
  {
    name: "edit",
    open: (_page, target) => target.tap(),
    opens: "a proposal's Edit",
    target: (page, talk) =>
      rowOf(page, talk.proposal).getByRole("button", { exact: true, name: "Edit" }),
  },
  {
    name: "own",
    open: (_page, target) => target.tap(),
    opens: "a tap on the words of an own post",
    target: (page, talk) => rowOf(page, `comment/${talk.own}`).locator("[data-tree-words]"),
  },
];

async function openLow(page: Page, way: Way, talk: Talk): Promise<Caret> {
  const target = way.target(page, talk);
  await expect(target).toBeVisible();
  await place(target, LOW);
  await way.open(page, target, talk);
  await expect(page.locator("[data-conversation-tree] textarea:focus")).toHaveCount(1);
  const before = await caret(page);
  expect(before.bottom, "the keyboard would cover the caret").toBeGreaterThan(KEYBOARD_TOP);
  return before;
}

async function inSightAtTheFoot(page: Page, before: Caret): Promise<void> {
  await expect
    .poll(
      async () => {
        const now = await caret(page);
        return now.top >= 0 && now.bottom <= now.keyboard + 0.5;
      },
      { message: "the caret stands above the keyboard before the first key", timeout: 1000 }
    )
    .toBe(true);
  const after = await caret(page);
  expect(
    Math.abs(after.bottom - after.foot),
    "the page scrolls only as far as the caret and the page's own room at its foot need"
  ).toBeLessThanOrEqual(1);
  expect(after.value, "no key was typed").toBe(before.value);
}

for (const kind of ["window", "visual viewport"] as const) {
  test.describe(`with the keyboard shrinking the ${kind}`, () => {
    for (const way of WAYS) {
      if (kind === "visual viewport" && way.name === "blank") continue;
      // SLOW(>=2s): thirty-four rows seeded, one page load, one field opened by touch and the keyboard raised.
      test(`tree-keyboard-${way.name}: after ${way.opens} the keyboard shrinks the ${kind}, and the field stands with its caret above the keyboard before the first key, by the smallest scroll`, async ({
        page,
      }) => {
        const talked = await talk(page, `A field opened by ${way.opens}`);
        const before = await openLow(page, way, talked);
        await keyboard(page, kind, KEYBOARD_TOP);
        await inSightAtTheFoot(page, before);
      });
    }
  });
}

// SLOW(>=2s): thirty-four rows seeded, one page load, a field opened in sight, the keyboard raised and put away.
test("tree-keyboard-in-sight: a field whose caret stands above the keyboard already is not moved when the keyboard comes, nor when it goes", async ({
  page,
}) => {
  const talked = await talk(page, "A field in sight");
  const way = WAYS.find((each) => each.name === "own");
  if (way === undefined) throw new Error("no way by an own post");
  const target = way.target(page, talked);
  await place(target, 150);
  await way.open(page, target, talked);
  await expect.poll(async () => (await caret(page)).bottom).toBeLessThan(KEYBOARD_TOP);
  const at = await page.evaluate(() => window.scrollY);
  await keyboard(page, "window", KEYBOARD_TOP);
  await scrollStays(page, at, "a caret in sight is not moved");
  await keyboardGone(page, "window");
  await scrollStays(page, at, "a keyboard that goes away moves nothing");
});

// SLOW(>=2s): thirty-four rows seeded, one page load, a field opened low, the keyboard raised twice and a finger's scroll between.
test("tree-keyboard-finger: once the reader scrolls with a finger after the keyboard came, a keyboard that grows taller moves nothing, nor one that goes", async ({
  page,
}) => {
  const talked = await talk(page, "A field and the reader's own scroll");
  const way = WAYS.find((each) => each.name === "under");
  if (way === undefined) throw new Error("no way by the menu");
  await openLow(page, way, talked);
  await keyboard(page, "window", LOW);
  await expect.poll(async () => (await caret(page)).bottom).toBeLessThanOrEqual(LOW + 0.5);
  const finger = await pressFinger(page, { x: 300, y: 80 });
  await finger.moveTo({ x: 300, y: 280 });
  await finger.lift();
  await page.waitForTimeout(300);
  const at = await page.evaluate(() => window.scrollY);
  await keyboard(page, "window", KEYBOARD_TOP);
  await scrollStays(page, at, "the reader's own place stands when the keyboard grows");
  await keyboardGone(page, "window");
  await scrollStays(page, at, "the reader's own place stands when the keyboard goes");
});
