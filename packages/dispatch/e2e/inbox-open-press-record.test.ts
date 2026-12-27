import { afterAll, afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { GlobalRegistrator } from "@happy-dom/global-registrator";

import { wholeOf } from "./acceptance/inbox-open-press-report";
import { MARK_HOLDERS_SCRIPT, type ResultSnapshot } from "./inbox-open-press-record";

beforeAll(() => {
  GlobalRegistrator.register({ height: 900, url: "http://dispatch.test/", width: 1440 });
});

afterAll(async () => {
  await GlobalRegistrator.unregister();
});

afterEach(() => {
  document.body.replaceChildren();
});

interface Span {
  readonly top: number;
  readonly bottom: number;
}

interface TurnPlace {
  readonly card: Span;
  readonly byline: Span;
  readonly body: Span | null;
  readonly picture?: { readonly at: Span; readonly loaded: boolean };
}

type HoldersAtMark = Pick<ResultSnapshot, "holders" | "posts">;

// The pane and the two turns of desktop/document-comment repeated-2 at its mark, as the
// diagnostic record of run 20261227T215049Z-35c193895565-5fe0 measured them.
const PANE: Span = { bottom: 876, top: 153 };
const REPLY: TurnPlace = {
  body: { bottom: 228.8, top: 212.8 },
  byline: { bottom: 194.2, top: 180.2 },
  card: { bottom: 254.2, top: 169.8 },
};
const ROOT_ABOVE_REPLY: TurnPlace = {
  body: { bottom: 136.4, top: 120.4 },
  byline: { bottom: -802.4, top: -816.4 },
  card: { bottom: 161.8, top: -830.4 },
};
const LEFT = 400;
const WIDTH = 600;
const TEXTS: Readonly<Record<"reply" | "root", readonly string[]>> = {
  reply: ["Runbook reply 119."],
  root: ["Each step ran twice."],
};

function rect({ bottom, top }: Span, left = LEFT, width = WIDTH): DOMRect {
  return new DOMRect(left, top, width, bottom - top);
}

function place(element: Element | null, box: DOMRect): void {
  if (element === null) throw new Error("the fixture turn lacks an element it places");
  element.getBoundingClientRect = () => box;
}

function turnMarkup(id: "reply" | "root", turn: TurnPlace): string {
  const body = turn.body === null ? "" : `<p>${TEXTS[id][0]}</p>`;
  const picture = turn.picture === undefined ? "" : "<img alt=''>";
  return (
    `<div data-inbox-reply="${id}"><div><div data-inbox-thread-turn="${id}" style="padding: 8px">` +
    "<p data-byline><span>" +
    '<span data-agent-name><span data-inbox-open-text style="display: inline-block">Release bot</span></span>' +
    " · 2 minutes ago</span></p>" +
    `<div><div class="dispatch-markdown" data-inbox-open-body>${body}${picture}</div></div>` +
    "</div></div></div>"
  );
}

function holdersAtMark(root: TurnPlace): HoldersAtMark {
  document.body.innerHTML =
    '<section data-inbox-pane-scroller style="overflow-y: auto">' +
    `<div data-inbox-thread="root">${turnMarkup("root", root)}${turnMarkup("reply", REPLY)}</div>` +
    "</section>";
  const scroller = document.querySelector("[data-inbox-pane-scroller]");
  place(scroller, rect(PANE, 0, 1440));
  for (const [name, value] of [
    ["clientTop", 0],
    ["clientLeft", 0],
    ["clientHeight", PANE.bottom - PANE.top],
    ["clientWidth", 1440],
  ] as const) {
    Object.defineProperty(scroller, name, { configurable: true, value });
  }
  const lines = new Map<Node, DOMRect>();
  for (const [id, turn] of [
    ["root", root],
    ["reply", REPLY],
  ] as const) {
    const card = document.querySelector(`[data-inbox-thread-turn="${id}"]`);
    place(card, rect(turn.card));
    const name = card?.querySelector("[data-inbox-open-text]") ?? null;
    const byline = card?.querySelector("[data-byline] > span") ?? null;
    for (const box of [card?.querySelector("[data-byline]") ?? null, byline, name]) {
      place(box, rect(turn.byline));
    }
    if (name?.firstChild) lines.set(name.firstChild, rect(turn.byline, LEFT, 80));
    if (byline?.lastChild) lines.set(byline.lastChild, rect(turn.byline, LEFT + 80, 120));
    const paragraph = card?.querySelector("[data-inbox-open-body] p") ?? null;
    if (paragraph?.firstChild && turn.body !== null) {
      place(paragraph, rect(turn.body));
      lines.set(paragraph.firstChild, rect(turn.body, LEFT, 160));
    }
    const picture = card?.querySelector("img") ?? null;
    if (picture !== null && turn.picture !== undefined) {
      const { at, loaded } = turn.picture;
      place(picture, rect(at, LEFT, 300));
      Object.defineProperty(picture, "complete", { configurable: true, value: loaded });
      Object.defineProperty(picture, "naturalWidth", {
        configurable: true,
        value: loaded ? 300 : 0,
      });
    }
  }
  const laidOut = spyOn(Range.prototype, "getClientRects").mockImplementation(function (
    this: Range
  ) {
    const line = lines.get(this.startContainer);
    // The page scripts only spread the list, which an array does as DOMRectList does.
    const list: unknown = line === undefined ? [] : [line];
    return list as DOMRectList;
  });
  try {
    new Function("window", MARK_HOLDERS_SCRIPT)(window);
    const read: unknown = Reflect.get(window, "__markHolders");
    if (typeof read !== "function") throw new Error("MARK_HOLDERS_SCRIPT set no __markHolders");
    return read("[data-inbox-thread]");
  } finally {
    laidOut.mockRestore();
  }
}

function wholeAt(snapshot: HoldersAtMark) {
  return wholeOf(
    {
      atMark: { at: 0, folded: 0, turns: ["root", "reply"], visible: true, ...snapshot },
      kind: "document-comment",
      row: { drawn: "", row: "reply:root" },
    },
    TEXTS
  );
}

test("a post whose card's padding alone stands in the pane, with none of its words, is not in view", () => {
  expect(
    ROOT_ABOVE_REPLY.card.bottom > PANE.top &&
      ROOT_ABOVE_REPLY.body !== null &&
      ROOT_ABOVE_REPLY.body.bottom < PANE.top,
    "cannot decide: the root's card must cross the pane's top while its words stand above it"
  ).toBe(true);
  const atMark = holdersAtMark(ROOT_ABOVE_REPLY);
  expect(atMark.posts).toEqual([{ body: 1, id: "reply" }]);
  expect(wholeAt(atMark)).toEqual({ verdict: "whole", why: [] });
});

test("a post whose last line crosses the pane's top by under 1 px is not in view, and by 1 px is", () => {
  const lastLineBelowTop = (bottom: number): TurnPlace => ({
    body: { bottom, top: bottom - 16 },
    byline: { bottom: -802.4, top: -816.4 },
    card: { bottom: bottom + 8.8, top: -830.4 },
  });
  expect(holdersAtMark(lastLineBelowTop(PANE.top + 0.5)).posts?.map(({ id }) => id)).toEqual([
    "reply",
  ]);
  expect(holdersAtMark(lastLineBelowTop(PANE.top + 1)).posts?.map(({ id }) => id)).toEqual([
    "root",
    "reply",
  ]);
});

test("a post whose one line in view is its byline, with no body drawn, is in view, and the press is not whole", () => {
  const atMark = holdersAtMark({
    body: null,
    byline: { bottom: 170, top: 156 },
    card: { bottom: 190, top: 140 },
  });
  expect(atMark.posts).toEqual([
    { body: 0, id: "root" },
    { body: 1, id: "reply" },
  ]);
  expect(wholeAt(atMark)).toEqual({
    verdict: "short",
    why: ["root in view held its byline alone"],
  });
});

test("a post whose byline alone stands in the pane, its body below the pane's foot, is in view", () => {
  const atMark = holdersAtMark({
    body: { bottom: 916, top: 900 },
    byline: { bottom: 874, top: 860 },
    card: { bottom: 930, top: 852 },
  });
  expect(atMark.posts?.map(({ id }) => id)).toEqual(["root", "reply"]);
});

test("a post whose only content in the pane is a loaded picture is in view, and one still loading is not", () => {
  const withPicture = (loaded: boolean): TurnPlace => ({
    body: null,
    byline: { bottom: -802.4, top: -816.4 },
    card: { bottom: 300, top: -830.4 },
    picture: { at: { bottom: 290, top: 100 }, loaded },
  });
  expect(holdersAtMark(withPicture(true)).posts?.map(({ id }) => id)).toEqual(["root", "reply"]);
  expect(holdersAtMark(withPicture(false)).posts?.map(({ id }) => id)).toEqual(["reply"]);
});
