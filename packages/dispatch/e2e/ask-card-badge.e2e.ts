/** @stack real The stand-in holds its answer while the badge is read; the server refuses a
 *  rewrite that changes an option's label and applies one that keeps it. The page follows the
 *  rewrite's quiet events over the live socket; a decision block's card is drawn inside the
 *  live document, and the thread record is the new issue page's. */

import { mintAgentToken } from "./api";
import {
  askNow,
  badgeOf,
  type Hand,
  ISSUE_PAGE_SURFACES,
  keptRewrite,
  OPTIONS,
  openSurface,
  PICTURE_URL,
  pressMenuItem,
  QUESTION,
  REWRITTEN,
  releaseHeldRewrite,
  rewriteRule,
  SURFACES,
  type Surface,
  type SurfaceScreen,
  seedProject,
  seedSurface,
} from "./ask-card";
import { setDefaultFont } from "./default-font";
import { setModelRules } from "./fake-model-helpers";
import { ONE_PIXEL_PNG } from "./one-pixel-png";
import { isPhone, PHONE_WIDTH } from "./reading-pane";
import { expect, type Page, type TestInfo, test } from "./test";
import { asUser } from "./users";

const SLACK = 0.5;

const BODY_WORDS = "The run that found it:";

const PARTS = {
  "Answer button": "[data-ask-action]",
  "answer box": "textarea[data-ask-answer]",
  "relative time": "[data-ask-card-end] time",
  "top row": "[data-ask-card-end]",
  "who asked":
    "[data-ask-card-asked] [data-ask-asker-name], [data-ask-card-asked] > span:last-child > :first-child:not(:has([data-ask-asker-name]))",
} as const;

const OPTIONAL_PARTS = {
  "copy control": "[data-ask-card-end] [data-copy-ref] button",
  kind: "[data-ask-card-end] > span:first-child > span:not([aria-hidden]):not([data-ask-card-asked])",
  "state label": "[data-ask-card-end] [data-ask-state-label]",
} as const;

interface Box {
  readonly height: number;
  readonly width: number;
  readonly x: number;
  readonly y: number;
}

type Exempt = Readonly<Record<string, readonly (keyof Box)[]>>;

const ROOMLESS_BADGE_EXEMPT: Exempt = { "relative time": ["x"], "who asked": ["width"] };

interface Reading {
  readonly absent: readonly string[];
  readonly badge: {
    readonly box: Box;
    readonly need: number;
    readonly state: string | null;
  } | null;
  readonly body: { readonly narrow: boolean; readonly width: number };
  readonly faults: readonly string[];
  readonly parts: Readonly<Record<string, Box>>;
  readonly room: number;
}

function questionSelector(surface: Surface, original: boolean): string {
  return surface === "decision block" && !original
    ? ":scope > [data-proof-block-content]"
    : "[data-ask-question]";
}

function readCard(hand: Hand, question: string, pictureExpected: boolean): Promise<Reading> {
  return hand.frame.evaluate(
    (frame, { body, optional, options, parts, picture, pictureExpected, question, slack }) => {
      const origin = frame.getBoundingClientRect();
      const boxOf = (rect: DOMRect): Box => ({
        height: rect.height,
        width: rect.width,
        x: rect.left - origin.left,
        y: rect.top - origin.top,
      });
      const drawn = (element: Element) => {
        const rect = element.getBoundingClientRect();
        return (
          rect.width > 0 && rect.height > 0 && getComputedStyle(element).visibility !== "hidden"
        );
      };
      const found: Record<string, Box> = {};
      const faults: string[] = [];
      const one = (name: string, selector: string) => {
        const all = frame.querySelectorAll(selector);
        const element = all.item(0);
        if (all.length !== 1 || element === null) {
          faults.push(`${all.length} elements match the ${name}'s ${selector}`);
          return undefined;
        }
        if (!drawn(element)) {
          faults.push(`the ${name} (${selector}) is not visible`);
          return undefined;
        }
        found[name] = boxOf(element.getBoundingClientRect());
        return element;
      };
      const elements: Record<string, Element> = {};
      for (const [name, selector] of Object.entries(parts)) {
        const element = one(name, selector);
        if (element !== undefined) elements[name] = element;
      }
      const end = elements["top row"];
      const time = elements["relative time"];
      let room = Number.NaN;
      if (end !== undefined && time !== undefined) {
        const line = time.getBoundingClientRect();
        const after = line.right;
        const endStyle = getComputedStyle(end);
        let edge =
          end.getBoundingClientRect().right -
          Number.parseFloat(endStyle.paddingRight) -
          Number.parseFloat(endStyle.borderRightWidth);
        for (const element of end.querySelectorAll("*")) {
          const box = element.getBoundingClientRect();
          const beside =
            box.left >= after - slack &&
            box.top < line.bottom - slack &&
            line.top < box.bottom - slack;
          if (!beside) continue;
          const style = getComputedStyle(element);
          if (style.float !== "none") {
            edge = Math.min(edge, box.left - Number.parseFloat(style.marginLeft));
          } else if (
            element.parentElement === end &&
            style.position !== "absolute" &&
            style.position !== "fixed"
          ) {
            edge = Math.min(edge, box.left - (Number.parseFloat(endStyle.columnGap) || 0));
          }
        }
        room = edge - after;
      }
      const absent: string[] = [];
      for (const [name, selector] of Object.entries(optional)) {
        const all = frame.querySelectorAll(selector);
        const element = all.item(0);
        if (all.length > 1) {
          faults.push(`${all.length} elements match the ${name}'s ${selector}`);
        } else if (element === null || !drawn(element)) {
          absent.push(name);
        } else {
          found[name] = boxOf(element.getBoundingClientRect());
        }
      }
      const bodies = frame.matches("[data-ask-body]")
        ? [frame]
        : [...frame.querySelectorAll("[data-ask-body]")];
      const [askBody] = bodies;
      let width = Number.NaN;
      if (bodies.length !== 1 || askBody === undefined) {
        faults.push(`${bodies.length} ask bodies ([data-ask-body]) stand in the frame`);
      } else {
        const style = getComputedStyle(askBody);
        width =
          askBody.getBoundingClientRect().width -
          Number.parseFloat(style.paddingLeft) -
          Number.parseFloat(style.paddingRight) -
          Number.parseFloat(style.borderLeftWidth) -
          Number.parseFloat(style.borderRightWidth);
      }
      const rem = Number.parseFloat(getComputedStyle(document.documentElement).fontSize);
      const shown = one("question", question);
      if (shown !== undefined) {
        const images = [...shown.querySelectorAll<HTMLImageElement>("img[src], img[srcset]")];
        const pictures = images.filter((image) => image.getAttribute("src") === picture);
        if (pictures.length !== (pictureExpected ? 1 : 0)) {
          faults.push(
            `${pictures.length} fixture images are drawn, expected ${pictureExpected ? 1 : 0}`
          );
        }
        for (const image of images) {
          if (!image.complete || image.naturalWidth === 0) {
            faults.push(
              `the question's image ${image.currentSrc || image.src} has not loaded successfully`
            );
          }
        }
        const walker = document.createTreeWalker(shown, NodeFilter.SHOW_TEXT);
        let words: DOMRect | undefined;
        for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
          const at = node.textContent?.indexOf(body) ?? -1;
          if (at < 0) continue;
          const range = document.createRange();
          range.setStart(node, at);
          range.setEnd(node, at + body.length);
          words = range.getBoundingClientRect();
          break;
        }
        if (words === undefined || words.width === 0) {
          faults.push(`no text of the question draws "${body}"`);
        } else {
          found["question's body"] = boxOf(words);
        }
      }
      const choices = [...frame.querySelectorAll("[data-ask-option]")];
      if (choices.length !== options || !choices.every(drawn)) {
        faults.push(`${choices.filter(drawn).length} of the ${options} options are drawn`);
      }
      for (const [index, choice] of choices.entries()) {
        found[`option ${index + 1}`] = boxOf(choice.getBoundingClientRect());
      }
      const badges = [...frame.querySelectorAll("[data-ask-rewrite]")];
      if (badges.length > 1) faults.push(`${badges.length} badges are drawn`);
      const [badge] = badges;
      const holder = badge?.parentElement ?? badge;
      const holderStyle = holder === undefined ? undefined : getComputedStyle(holder);
      return {
        absent,
        badge:
          badge === undefined || holder === undefined || holderStyle === undefined || !drawn(badge)
            ? null
            : {
                box: boxOf(badge.getBoundingClientRect()),
                need:
                  holder.getBoundingClientRect().width +
                  Number.parseFloat(holderStyle.marginLeft) +
                  Number.parseFloat(holderStyle.marginRight),
                state: badge.getAttribute("data-ask-rewrite"),
              },
        body: { narrow: width < 32 * rem, width },
        faults,
        parts: found,
        room,
      };
    },
    {
      body: BODY_WORDS,
      optional: OPTIONAL_PARTS,
      options: OPTIONS.length,
      parts: PARTS,
      picture: PICTURE_URL,
      pictureExpected,
      question,
      slack: SLACK,
    }
  );
}

function offset(one: Box, other: Box, exempt: readonly (keyof Box)[] = []): number {
  const fields = (["x", "y", "width", "height"] as const).filter(
    (field) => !exempt.includes(field)
  );
  return Math.max(...fields.map((field) => Math.abs(one[field] - other[field])));
}

function shownBox(box: Box | undefined): string {
  if (box === undefined) return "not drawn";
  const px = (value: number) => value.toFixed(1);
  return `x ${px(box.x)}, y ${px(box.y)}, ${px(box.width)} × ${px(box.height)}`;
}

function sameReading(one: Reading, other: Reading): boolean {
  const names = Object.keys(one.parts);
  return (
    one.badge?.state === other.badge?.state &&
    (one.badge === null || other.badge === null
      ? one.badge === other.badge
      : offset(one.badge.box, other.badge.box) <= SLACK &&
        Math.abs(one.badge.need - other.badge.need) <= SLACK) &&
    Math.abs(one.room - other.room) <= SLACK &&
    names.length === Object.keys(other.parts).length &&
    names.every((name) => {
      const box = other.parts[name];
      const was = one.parts[name];
      return box !== undefined && was !== undefined && offset(was, box) <= SLACK;
    })
  );
}

async function settledReading(
  hand: Hand,
  question: string,
  state: string | null,
  what: string,
  pictureExpected = true
): Promise<Reading> {
  let last: Reading | undefined;
  let settled: Reading | undefined;
  await expect(async () => {
    const now = await readCard(hand, question, pictureExpected);
    const before = last;
    last = now;
    expect(now.faults, `${what}: every part is drawn, once`).toEqual([]);
    expect(now.badge?.state ?? null, `${what}: the badge's state`).toBe(state);
    expect(
      before !== undefined && sameReading(before, now),
      `${what}: two readings a quarter second apart agree`
    ).toBe(true);
    settled = now;
  }).toPass({ intervals: [250], timeout: 5_000 });
  if (settled === undefined) throw new Error(`${what}: no reading settled`);
  return settled;
}

function expectTopRowKept(
  what: string,
  before: Reading,
  now: Reading,
  { questionTop = true }: { questionTop?: boolean } = {}
): void {
  const row = now.parts["top row"];
  const rowBefore = before.parts["top row"];
  expect
    .soft(
      Math.abs((row?.height ?? Number.NaN) - (rowBefore?.height ?? Number.NaN)),
      `${what}: the top row keeps its height (before Rewrite ${shownBox(rowBefore)}, now ${shownBox(row)})`
    )
    .toBeLessThanOrEqual(SLACK);
  if (!questionTop) return;
  const question = now.parts.question;
  const questionBefore = before.parts.question;
  expect
    .soft(
      Math.abs((question?.y ?? Number.NaN) - (questionBefore?.y ?? Number.NaN)),
      `${what}: the question's top stays where it was (before Rewrite ${shownBox(questionBefore)}, now ${shownBox(question)})`
    )
    .toBeLessThanOrEqual(SLACK);
}

function expectBadgeInTopRow(
  what: string,
  before: Reading,
  now: Reading,
  { withoutBadge }: { withoutBadge?: Reading } = {}
): void {
  const badge = now.badge?.box;
  const row = now.parts["top row"];
  const time = now.parts["relative time"];
  const boxes = `badge ${shownBox(badge)}; top row ${shownBox(row)}; relative time ${shownBox(time)}`;
  expect
    .soft(
      badge !== undefined &&
        row !== undefined &&
        badge.y >= row.y - SLACK &&
        badge.y + badge.height <= row.y + row.height + SLACK,
      `${what}: the badge lies inside the top row's height (${boxes})`
    )
    .toBe(true);
  expect
    .soft(
      badge !== undefined && time !== undefined && badge.x >= time.x + time.width - SLACK,
      `${what}: the badge starts after the relative time ends (${boxes})`
    )
    .toBe(true);
  const middle = time === undefined ? Number.NaN : time.y + time.height / 2;
  expect
    .soft(
      badge !== undefined && middle >= badge.y - SLACK && middle <= badge.y + badge.height + SLACK,
      `${what}: the relative time's vertical middle lies inside the badge's height (${boxes})`
    )
    .toBe(true);
  expectTopRowKept(what, before, now, { questionTop: withoutBadge === undefined });
  if (withoutBadge === undefined) return;
  const question = now.parts.question;
  const unbadged = withoutBadge.parts.question;
  expect
    .soft(
      question !== undefined && row !== undefined && question.y >= row.y + row.height - SLACK,
      `${what}: the card's question stands under its top row (question ${shownBox(question)}, top row ${shownBox(row)})`
    )
    .toBe(true);
  expect
    .soft(
      Math.abs((question?.y ?? Number.NaN) - (unbadged?.y ?? Number.NaN)),
      `${what}: the card's question's top is the one it has with the badge hidden (badge drawn ${shownBox(question)}, badge hidden ${shownBox(unbadged)})`
    )
    .toBeLessThanOrEqual(SLACK);
}

function expectAskerUnderFirstLine(what: string, reading: Reading): void {
  if (!reading.body.narrow) return;
  const asker = reading.parts["who asked"];
  const [above, over] =
    reading.parts.kind === undefined
      ? (["state label", reading.parts["state label"]] as const)
      : (["kind", reading.parts.kind] as const);
  expect
    .soft(
      asker !== undefined && over !== undefined && asker.y >= over.y + over.height - SLACK,
      `${what}: on an ask body ${reading.body.width.toFixed(1)} px wide, narrower than 32rem, who asked stands under the ${above} (who asked ${shownBox(asker)}, ${above} ${shownBox(over)})`
    )
    .toBe(true);
}

function expectOneHeaderLine(what: string, reading: Reading): void {
  const parts: [string, Box | undefined][] = [
    ["kind", reading.parts.kind],
    ["who asked", reading.parts["who asked"]],
    ["relative time", reading.parts["relative time"]],
    ["state label", reading.parts["state label"]],
    ["copy control", reading.parts["copy control"]],
  ];
  if (reading.badge !== null) parts.push(["badge", reading.badge.box]);
  const boxes = parts.map(([, box]) => box);
  const top = Math.max(...boxes.map((box) => box?.y ?? Number.NaN));
  const bottom = Math.min(
    ...boxes.map((box) => (box === undefined ? Number.NaN : box.y + box.height))
  );
  const row = reading.parts["top row"];
  const copy = reading.parts["copy control"];
  const drawn = parts.map(([name, box]) => `${name} ${shownBox(box)}`).join("; ");
  expect
    .soft(bottom - top, `${what}: kind, provenance, state and copy share one line (${drawn})`)
    .toBeGreaterThan(SLACK);
  expect
    .soft(
      (row?.height ?? Number.NaN) - (copy?.height ?? Number.NaN),
      `${what}: the header is one copy-control line tall (top row ${shownBox(row)}; copy control ${shownBox(copy)})`
    )
    .toBeLessThanOrEqual(SLACK);
}

function expectEveryBoxKept(
  what: string,
  was: Reading,
  now: Reading,
  than: string,
  exempt: Exempt = {}
): void {
  for (const [name, box] of Object.entries(was.parts)) {
    const is = now.parts[name];
    const left = exempt[name] ?? [];
    const out =
      left.length === 0 ? "" : `; its ${left.join(" and ")} left out, the line lacking room`;
    expect
      .soft(
        is === undefined ? Number.POSITIVE_INFINITY : offset(box, is, left),
        `${what}: the ${name} stands where it stood ${than}, at its size (then ${shownBox(box)}, now ${shownBox(is)}${out})`
      )
      .toBeLessThanOrEqual(SLACK);
  }
  if (was.badge === null) return;
  expect
    .soft(
      now.badge === null ? Number.POSITIVE_INFINITY : offset(was.badge.box, now.badge.box),
      `${what}: the badge stands where it stood ${than}, at its size (then ${shownBox(was.badge.box)}, now ${shownBox(now.badge?.box)})`
    )
    .toBeLessThanOrEqual(SLACK);
}

async function pressRewrite(
  page: Page,
  hand: Hand,
  askId: string,
  screen: SurfaceScreen
): Promise<void> {
  const answered = page.waitForResponse(
    (response) =>
      response.request().method() === "POST" &&
      new URL(response.url()).pathname === `/api/v1/asks/${askId}/rewrites`
  );
  if (screen === "phone") {
    await pressMenuItem(hand.card, "rewrite");
  } else {
    await hand.grab();
    await page.keyboard.press("r");
  }
  const response = await answered;
  expect(response.status()).toBe(202);
  const answer: unknown = await response.json();
  expect(answer).toMatchObject({ rewrite: { state: "rewriting" } });
}

interface BadgeFixture {
  readonly actingFor?: { readonly login: string; readonly token: string };
  readonly askerTitle?: string;
  readonly bodyWidthRem?: number;
  readonly oneLine?: boolean;
  readonly touchScreen?: {
    readonly height: number;
    readonly rootFontPx: number;
    readonly width: number;
  };
}

async function badgeOn(
  page: Page,
  surface: Surface,
  testInfo: TestInfo,
  { actingFor, askerTitle, bodyWidthRem, oneLine = false, touchScreen }: BadgeFixture = {}
): Promise<void> {
  await page.route(PICTURE_URL, (route) =>
    route.fulfill({
      body: Buffer.from(ONE_PIXEL_PNG, "base64"),
      contentType: "image/png",
      status: 200,
    })
  );
  await seedProject();
  const seeded = await seedSurface(surface, { askerTitle, askerToken: actingFor?.token });
  const { created_at } = await askNow(seeded.askId);
  await page.clock.install({ time: new Date(Date.parse(created_at) + 42 * 60_000) });
  const screen: SurfaceScreen = isPhone(page) ? "phone" : "desktop";
  const hand = await openSurface(page, surface, seeded, screen);
  if (touchScreen !== undefined) {
    await page.setViewportSize({ height: touchScreen.height, width: touchScreen.width });
    await setDefaultFont(page, touchScreen.rootFontPx);
    expect(isPhone(page), `the viewport stays under ${PHONE_WIDTH} px`).toBe(true);
    expect(
      await page.evaluate(() => ({
        coarse: matchMedia("(any-pointer: coarse)").matches,
        copyBox: getComputedStyle(document.documentElement).getPropertyValue("--copy-box").trim(),
        touchFloor: matchMedia("(width < 80rem) and (any-pointer: coarse)").matches,
        width: window.innerWidth,
      })),
      "the page's touch regime"
    ).toEqual({ coarse: true, copyBox: "44px", touchFloor: true, width: touchScreen.width });
  }
  let expectedBodyWidth: number | undefined;
  if (bodyWidthRem !== undefined) {
    // This evaluate writes the width it returns, so its one answer is the width it set and
    // waits on no state of the page; the settled readings below assert the width drawn.
    expectedBodyWidth = await hand.card.evaluate((card, rem) => {
      const bodies = card.matches("[data-ask-body]")
        ? [card]
        : [...card.querySelectorAll("[data-ask-body]")];
      const [body] = bodies;
      if (bodies.length !== 1 || !(body instanceof HTMLElement)) {
        throw new Error(`${bodies.length} ask bodies ([data-ask-body]) stand in the card`);
      }
      const style = getComputedStyle(body);
      const content = rem * Number.parseFloat(getComputedStyle(document.documentElement).fontSize);
      const frame =
        style.boxSizing === "border-box"
          ? Number.parseFloat(style.paddingLeft) +
            Number.parseFloat(style.paddingRight) +
            Number.parseFloat(style.borderLeftWidth) +
            Number.parseFloat(style.borderRightWidth)
          : 0;
      body.style.width = `${content + frame}px`;
      body.style.maxWidth = "none";
      body.style.minWidth = "0px";
      body.style.flex = "none";
      return content;
    }, bodyWidthRem);
  }
  if (askerTitle !== undefined) {
    await expect(hand.frame.locator(PARTS["who asked"])).toContainText(askerTitle);
  }
  if (actingFor !== undefined) {
    await expect(hand.frame.locator("[data-ask-card-asked]")).toContainText(
      `(for ${actingFor.login})`
    );
  }
  if (touchScreen !== undefined) {
    for (const control of [
      hand.frame.locator("[data-ask-card-asked] button[aria-expanded]"),
      hand.frame.locator('[data-ask-card-asked] a[aria-label^="Open live conversation"]'),
    ]) {
      await expect(control).toHaveCSS("min-width", "44px");
      await expect(control).toHaveCSS("min-height", "44px");
    }
    const time = hand.frame.locator("[data-ask-card-end] time");
    await expect(time.locator('[data-time-form="long"]')).toBeVisible();
    await expect(time.locator('[data-time-form="long"]')).toHaveText("42 minutes ago");
    await expect(time.locator('[data-time-form="short"]')).toBeHidden();
  }
  const at = (state: string) => `the ${surface} in ${testInfo.project.name}, ${state}`;
  const badge = badgeOf(hand.frame);
  const question = questionSelector(surface, false);
  const toggleWording = async () => {
    if (screen === "phone") {
      await badge.click();
      return;
    }
    await hand.grab();
    await page.keyboard.press("w");
  };
  await expect(hand.question).toContainText(QUESTION);
  await hand.grab();
  await expect(badge, at("before Rewrite")).toHaveCount(0);
  const before = await settledReading(hand, question, null, at("before Rewrite"));
  if (expectedBodyWidth !== undefined) {
    expect(before.body.width, "the ask body's measured content width reaches the boundary").toBe(
      expectedBodyWidth
    );
  }
  expect(
    before.absent,
    `${at("before Rewrite")}: the surface's expected absent header parts`
  ).toEqual(surface === "decision block" ? ["kind"] : []);
  expectAskerUnderFirstLine(at("before Rewrite"), before);
  if (oneLine) expectOneHeaderLine(at("before Rewrite"), before);
  const read = async (state: string | null, what: string, shown = question) => {
    const reading = await settledReading(
      hand,
      shown,
      state,
      what,
      surface !== "decision block" || shown === question
    );
    if (expectedBodyWidth !== undefined) {
      expect(reading.body.width, `${what}: the ask body stays at the boundary`).toBe(
        expectedBodyWidth
      );
    }
    expectAskerUnderFirstLine(what, reading);
    if (oneLine) expectOneHeaderLine(what, reading);
    expect
      .soft(reading.absent, `${what}: the optional parts not drawn are those before Rewrite`)
      .toEqual(before.absent);
    return reading;
  };
  const expectKeptBesideBadge = (what: string, now: Reading) => {
    const need = now.badge?.need ?? 0;
    expectEveryBoxKept(
      `${what} (${before.room.toFixed(1)} px free after the time before Rewrite, the badge takes ${need.toFixed(1)} px)`,
      before,
      now,
      "before Rewrite",
      !ISSUE_PAGE_SURFACES.some((one) => one === surface) && before.room + SLACK < need
        ? ROOMLESS_BADGE_EXEMPT
        : {}
    );
  };

  const broken: { options: { label: string }[] } = JSON.parse(await keptRewrite(seeded.askId));
  broken.options[1].label = "Move it first";
  await setModelRules([rewriteRule(JSON.stringify(broken), { held: true })]);
  await pressRewrite(page, hand, seeded.askId, screen);
  await expect(badge).toHaveText("Rewriting…");
  const rewriting = await read("rewriting", at("Rewriting…"));
  await hand.frame.screenshot({ path: testInfo.outputPath(`${surface}-rewriting.png`) });
  expectBadgeInTopRow(at("Rewriting…"), before, rewriting);
  expectKeptBesideBadge(at("Rewriting…"), rewriting);
  await releaseHeldRewrite();
  await expect(badge).toHaveText("Rewrite failed", { timeout: 20_000 });
  const failed = await read("failed", at("Rewrite failed"));
  expectBadgeInTopRow(at("Rewrite failed"), before, failed);
  expectKeptBesideBadge(at("Rewrite failed"), failed);

  const hidden = at("Rewrite failed, the badge's wrapper hidden");
  const wrapperDisplay = await badge.evaluate((element) => {
    const wrapper = element.parentElement;
    if (wrapper === null) throw new Error("the badge has no parent element");
    const was = wrapper.style.display;
    wrapper.style.display = "none";
    return was;
  });
  try {
    const gone = await read(null, hidden);
    expectTopRowKept(hidden, before, gone);
    expectEveryBoxKept(hidden, before, gone, "before Rewrite");
  } finally {
    await badge.evaluate((element, was) => {
      if (element.parentElement !== null) element.parentElement.style.display = was;
    }, wrapperDisplay);
  }
  const restored = at("Rewrite failed, the badge's wrapper shown again");
  const failedAgain = await read("failed", restored);
  expectEveryBoxKept(
    restored,
    failed,
    failedAgain,
    "in Rewrite failed before its wrapper was hidden"
  );

  await setModelRules([rewriteRule(await keptRewrite(seeded.askId), { held: true })]);
  await pressRewrite(page, hand, seeded.askId, screen);
  await expect(badge).toHaveText("Rewriting…");
  const retrying = await read("rewriting", at("Rewriting… again"));
  expectBadgeInTopRow(at("Rewriting… again"), before, retrying);
  expectKeptBesideBadge(at("Rewriting… again"), retrying);
  await releaseHeldRewrite();
  await expect(badge).toHaveText("Rewritten", { timeout: 20_000 });
  await expect(hand.question).toContainText(REWRITTEN);
  const rewritten = await read("rewritten", at("Rewritten"));
  await hand.frame.screenshot({ path: testInfo.outputPath(`${surface}-rewritten.png`) });
  expectBadgeInTopRow(at("Rewritten"), before, rewritten);

  await toggleWording();
  await expect(badge).toHaveText("Original");
  const block = surface === "decision block";
  await expect(block ? hand.card.locator("[data-ask-question]") : hand.question).toContainText(
    QUESTION
  );
  const original = await read("original", at("Original"), questionSelector(surface, true));
  if (block) {
    const display = await badge.evaluate((element) => {
      const was = element.style.display;
      element.style.display = "none";
      return was;
    });
    try {
      const withoutBadge = await read(
        null,
        at("Original, the badge hidden"),
        questionSelector(surface, true)
      );
      expectBadgeInTopRow(at("Original"), before, original, { withoutBadge });
    } finally {
      await badge.evaluate((element, was) => {
        element.style.display = was;
      }, display);
    }
  } else {
    expectBadgeInTopRow(at("Original"), before, original);
  }

  await toggleWording();
  await expect(badge).toHaveText("Rewritten");
  await expect(hand.question).toContainText(REWRITTEN);
  const again = await read("rewritten", at("Rewritten again"));
  expectBadgeInTopRow(at("Rewritten again"), before, again);
  expectEveryBoxKept(at("Rewritten again"), rewritten, again, "before Original");
}

for (const surface of [...SURFACES, ...ISSUE_PAGE_SURFACES]) {
  // SLOW(>=2s): a seed, a page, and every state of the two rewrites, the first refused.
  test(`on the ${surface} the rewrite badge stands in the card's top row after who asked and when, and moves nothing in any of its states @phone`, async ({
    browser,
  }, testInfo) => {
    const alice = await asUser(browser, "alice");
    try {
      await badgeOn(await alice.newPage(), surface, testInfo);
    } finally {
      await alice.close();
    }
  });
}

// SLOW(>=2s): the reading-pane sequence reads every badge state through two rewrites.
test("at exactly 32rem of reading-pane ask body the rewrite badge moves nothing in any of its states", async ({
  browser,
}, testInfo) => {
  const alice = await asUser(browser, "alice");
  try {
    await badgeOn(await alice.newPage(), "reading pane", testInfo, {
      bodyWidthRem: 32,
      oneLine: true,
    });
  } finally {
    await alice.close();
  }
});

const LONG_ASKER_TITLE = "Audit coordinator for the shared verification run";

// SLOW(>=2s): the Dashboard sequence reads every badge state through two rewrites.
test("at exactly 32rem of Dashboard ask body a long stamped asker title and the rewrite badge move nothing in any of its states", async ({
  browser,
}, testInfo) => {
  const alice = await asUser(browser, "alice");
  try {
    await badgeOn(await alice.newPage(), "dashboard tab", testInfo, {
      askerTitle: LONG_ASKER_TITLE,
      bodyWidthRem: 32,
    });
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a token, a seed and the full reading-pane sequence with two held rewrites.
test("on a touch screen with a 12 px default font, at exactly 32rem of reading-pane ask body, an attributed session's provenance and the rewrite badge move nothing in any of its states @phone @phone-only", async ({
  browser,
}, testInfo) => {
  const alice = await asUser(browser, "alice");
  try {
    const token = await mintAgentToken("ask-card-badge touch boundary", "alice");
    await badgeOn(await alice.newPage(), "reading pane", testInfo, {
      actingFor: { login: "alice", token },
      askerTitle: LONG_ASKER_TITLE,
      bodyWidthRem: 32,
      touchScreen: { height: 900, rootFontPx: 12, width: 700 },
    });
  } finally {
    await alice.close();
  }
});

for (const rootFontPx of [16, 20]) {
  // SLOW(>=2s): a token, a seed and the full reading-pane sequence with two held rewrites.
  test(`on a touch screen with a ${rootFontPx} px default font, at exactly 32rem of reading-pane ask body, an attributed session's provenance and the rewrite badge move nothing in any of its states @phone @phone-only`, async ({
    browser,
  }, testInfo) => {
    const alice = await asUser(browser, "alice");
    try {
      const token = await mintAgentToken(`ask-card-badge touch boundary ${rootFontPx}px`, "alice");
      await badgeOn(await alice.newPage(), "reading pane", testInfo, {
        actingFor: { login: "alice", token },
        askerTitle: LONG_ASKER_TITLE,
        bodyWidthRem: 32,
        touchScreen: { height: 900, rootFontPx, width: 700 },
      });
    } finally {
      await alice.close();
    }
  });
}
