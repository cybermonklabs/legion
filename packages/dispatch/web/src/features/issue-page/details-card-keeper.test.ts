import { afterEach, expect, test } from "bun:test";

import {
  hear,
  holdThePagePortForEachRow,
  pageOf,
  restoreTheBrowser,
} from "../../__tests__/readers-place-harness";
import { keepTheFocusedCard } from "./details-card-keeper";

holdThePagePortForEachRow();
afterEach(restoreTheBrowser);

/** Where Details' scroll box stands on the screen, under the drawer's head, and how tall it is
 *  and its content stand. */
const BOX_TOP = 52;
const BOX_HEIGHT = 848;
const CONTENT_HEIGHT = 40_000;

/** Where the card stack placed the card's wrapper down the box's content, and where the box
 *  stood, as the probe read them 240 ms after the press: the card's top 468 px down the screen. */
const CARD_PLACE = 18_139;
const BOX_SCROLL = 17_723;

/** How far the card's place grew as the picture above its mark loaded. */
const PICTURE_GROWTH = 1_177;

interface Details {
  readonly drawer: HTMLElement;
  /** The card's Reply box, which a press on the card focuses. */
  readonly reply: HTMLTextAreaElement;
  /** The drawer's Close, a control in Details that is in no card. */
  readonly close: HTMLButtonElement;
  /** The card stack places the card's wrapper `top` px down the box's content, by its
   *  `style.top`, as `useCardStack` does. */
  place(top: number): void;
  /** The reader scrolls the box to `top`: the box scrolls and tells whoever listens. */
  scrollTo(top: number): void;
  readonly scrollTop: () => number;
}

/** What a row put on the page, taken off it after the row. */
let mounted: HTMLElement | undefined;

afterEach(() => {
  mounted?.remove();
  mounted = undefined;
});

/** Details with one thread card in its scroll box. happy-dom lays nothing out, computes no
 *  overflow and scrolls nothing, so what `whatScrolls` reads to find the box - its overflow and
 *  its content standing taller than it does - is stated here, as are the rectangles, the way
 *  the reader's place's harness states its column (`readers-place-harness.ts`'s `columnOf`). */
function detailsOf(): Details {
  let scrolled = BOX_SCROLL;
  const drawer = document.createElement("aside");
  drawer.setAttribute("data-details", "");
  const close = document.createElement("button");
  close.type = "button";
  close.textContent = "Close";
  const box = document.createElement("div");
  box.style.overflowY = "auto";
  box.getBoundingClientRect = () =>
    ({ bottom: BOX_TOP + BOX_HEIGHT, height: BOX_HEIGHT, top: BOX_TOP }) as DOMRect;
  Object.defineProperty(box, "clientHeight", { configurable: true, get: () => BOX_HEIGHT });
  Object.defineProperty(box, "scrollHeight", { configurable: true, get: () => CONTENT_HEIGHT });
  // The box's own scroll, which is what the keeper writes (`moveTheBox`).
  Object.defineProperty(box, "scrollTop", {
    configurable: true,
    get: () => scrolled,
    set: (next: number) => {
      scrolled = next;
    },
  });
  const wrapper = document.createElement("div");
  wrapper.style.position = "absolute";
  wrapper.style.top = `${CARD_PLACE}px`;
  const card = document.createElement("article");
  card.setAttribute("data-margin-item", "comment-1");
  const reply = document.createElement("textarea");
  reply.setAttribute("aria-label", "Reply");
  card.append(reply);
  card.getBoundingClientRect = () => {
    const top = BOX_TOP + Number.parseFloat(wrapper.style.top) - scrolled;
    return { bottom: top + 240, height: 240, top } as DOMRect;
  };
  card.getClientRects = () => [card.getBoundingClientRect()] as unknown as DOMRectList;
  wrapper.append(card);
  box.append(wrapper);
  drawer.append(close, box);
  document.body.append(drawer);
  mounted = drawer;
  return {
    close,
    drawer,
    place(top) {
      wrapper.style.top = `${top}px`;
    },
    reply,
    scrollTo(top) {
      scrolled = top;
      box.dispatchEvent(new Event("scroll"));
    },
    scrollTop: () => scrolled,
  };
}

/** The microtask a mutation's observers are told in, after the task that made it. */
function theMutationIsTold(): Promise<void> {
  return Promise.resolve();
}

// A picture above the mark loads after the press, the document's own keeper holds the mark
// still, and the card's place, the mark's top in the page's layout, grows by what the picture
// added: the card stack moves the card's wrapper down by that much, and Details must scroll with
// it or the Reply box the reader is typing in leaves the screen (468 to 1,645 px down it).
test("a card that holds the focus and moves down 1,177 px moves Details' box with it", async () => {
  const details = detailsOf();
  details.reply.focus();
  const release = keepTheFocusedCard(details.drawer);
  try {
    details.place(CARD_PLACE + PICTURE_GROWTH);
    await theMutationIsTold();

    expect(details.scrollTop()).toBe(BOX_SCROLL + PICTURE_GROWTH);
  } finally {
    release();
  }
});

// The reader's scroll is theirs: where it left the box is where the card is held from, so the
// card's movement is answered from there and the reader is never pulled back.
test("a reader who scrolled Details after the focus landed is moved on from where they are", async () => {
  const details = detailsOf();
  details.reply.focus();
  const release = keepTheFocusedCard(details.drawer);
  try {
    details.scrollTo(BOX_SCROLL - 200);
    details.place(CARD_PLACE + PICTURE_GROWTH);
    await theMutationIsTold();

    expect(details.scrollTop()).toBe(BOX_SCROLL - 200 + PICTURE_GROWTH);
  } finally {
    release();
  }
});

// A write to the box while the reader's own scroll of it still moves ends that scroll in the
// engine that animates it (`readers-scroll.ts`), so the keeper waits for the scroll to end, and
// then makes the move it skipped. The harness's page stands in for the window the reader's
// inputs are heard on and for its animation frames.
test("a card that moves while the reader's own scroll of Details moves is moved once that scroll ends", async () => {
  const page = pageOf(1, 0);
  const details = detailsOf();
  details.reply.focus();
  const release = keepTheFocusedCard(details.drawer);
  try {
    page.wheel();
    details.scrollTo(BOX_SCROLL - 200);
    hear(new Event("scroll"));
    page.frame();
    details.place(CARD_PLACE + PICTURE_GROWTH);
    await theMutationIsTold();
    expect(details.scrollTop()).toBe(BOX_SCROLL - 200);

    // Two frames with no scroll in them end the reader's scroll.
    page.frame();
    page.frame();

    expect(details.scrollTop()).toBe(BOX_SCROLL - 200 + PICTURE_GROWTH);
  } finally {
    release();
  }
});

test("a focus in Details but in no card holds no card, and a card that moves moves nothing", async () => {
  const details = detailsOf();
  details.close.focus();
  const release = keepTheFocusedCard(details.drawer);
  try {
    details.place(CARD_PLACE + PICTURE_GROWTH);
    await theMutationIsTold();

    expect(details.scrollTop()).toBe(BOX_SCROLL);
  } finally {
    release();
  }
});
