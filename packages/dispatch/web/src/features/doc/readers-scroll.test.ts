import { afterAll, afterEach, beforeAll, expect, test } from "bun:test";

import {
  aLink,
  anEditor,
  anInput,
  bindTheIssuePagesKeys,
  hear,
  hearTheReader,
  holdThePagePortForEachRow,
  keydown,
  pageOf,
  pointerdown,
  restoreTheBrowser,
  THE_READERS_CASES,
} from "../../__tests__/readers-place-harness";
import { keepTheReadersPlace, moveTheBox } from "./readers-place";
import { followThePress, movesTheReader, type WhatItDoes, whatItDoes } from "./readers-scroll";

holdThePagePortForEachRow();
afterEach(restoreTheBrowser);

let unregister: (() => void) | undefined;
beforeAll(() => {
  unregister = bindTheIssuePagesKeys();
});
afterAll(() => unregister?.());

test("a growth above a reader whose own scroll is still moving leaves that scroll alone", () => {
  const page = pageOf(40, 0);
  page.scrollTo(1_250);
  const release = keepTheReadersPlace(page.drawn);
  try {
    page.wheel();
    page.scrollTo(1_200);
    page.frame();
    page.grow(3, 2);
    page.resized();

    expect(page.scrollY()).toBe(1_200);
  } finally {
    release();
  }
});

test("once the reader's own scroll has held still for two frames, a growth above them is answered", () => {
  const page = pageOf(40, 0);
  page.scrollTo(1_250);
  const release = keepTheReadersPlace(page.drawn);
  try {
    page.wheel();
    page.scrollTo(1_200);
    page.frame();
    page.scrollTo(1_000);
    page.frame();
    page.frame();
    page.grow(3, 2);
    page.resized();
    expect(page.scrollY()).toBe(1_000);

    page.frame();
    page.grow(3, 30);
    page.resized();

    expect(page.scrollY()).toBe(1_030);
  } finally {
    release();
  }
});

function key(): void {
  hearTheReader([{ type: "keydown" }]);
}

test("a growth above a reader who pressed a key that scrolled nothing is answered", () => {
  const page = pageOf(40, 0);
  page.scrollTo(1_250);
  const release = keepTheReadersPlace(page.drawn);
  try {
    key();
    page.grow(3, 332);
    page.resized();

    expect(page.scrollY()).toBe(1_582);
  } finally {
    release();
  }
});

for (const row of THE_READERS_CASES) {
  const outcome = row.moves ? "waits for the movement it begins" : "is answered";

  test(`${row.entry}: a panel landing above a reader after ${row.name} ${outcome}`, () => {
    const page = pageOf(40, 0);
    page.scrollTo(1_250);
    const release = keepTheReadersPlace(page.drawn);
    try {
      hearTheReader(row.input);
      page.grow(3, 332);
      page.resized();

      expect(page.scrollY()).toBe(row.moves ? 1_250 : 1_582);
    } finally {
      release();
    }
  });
}

test("a growth above a reader whose key-driven scroll is still moving leaves that scroll alone", () => {
  const page = pageOf(40, 0);
  page.scrollTo(1_250);
  const release = keepTheReadersPlace(page.drawn);
  try {
    hear(keydown("PageDown"));
    page.frame();
    page.scrollTo(1_342);
    page.frame();
    page.grow(3, 2);
    page.resized();
    expect(page.scrollY()).toBe(1_342);

    page.frame();
    page.frame();
    page.grow(3, 30);
    page.resized();

    expect(page.scrollY()).toBe(1_372);
  } finally {
    release();
  }
});

test("a growth above a reader whose finger is dragging the page leaves the drag alone", () => {
  const page = pageOf(40, 0);
  page.scrollTo(1_250);
  const release = keepTheReadersPlace(page.drawn);
  try {
    hear(new Event("touchstart"));
    hear(new Event("touchmove"));
    page.scrollTo(1_200);
    page.frame();
    page.grow(3, 2);
    page.resized();
    expect(page.scrollY()).toBe(1_200);

    page.scrollTo(1_100);
    page.frame();
    page.grow(3, 2);
    page.resized();

    expect(page.scrollY()).toBe(1_100);
  } finally {
    release();
  }
});

test("a growth above a reader dragging the scroll bar leaves the drag alone", () => {
  const page = pageOf(40, 0);
  page.scrollTo(1_250);
  const release = keepTheReadersPlace(page.drawn);
  try {
    hear(pointerdown("mouse"));
    page.scrollTo(1_200);
    page.frame();
    page.grow(3, 2);
    page.resized();
    expect(page.scrollY()).toBe(1_200);

    hear(new Event("pointerup"));
    page.frame();
    page.frame();
    page.grow(3, 30);
    page.resized();

    expect(page.scrollY()).toBe(1_230);
  } finally {
    release();
  }
});

// The page's own place-keeping scrolls while a press may be held - the reader holding the
// button on a word as a panel lands - and that scroll moved nobody: read as the press's
// movement it would stand the keepers down for a growth the page itself is answering. The record
// of where the page left the box says which scroll is its own (`thePageLeftItThereSince`).
test("a scroll the page itself made while a press is held is not the press's movement", () => {
  const scrollY = Object.getOwnPropertyDescriptor(window, "scrollY");
  const scrollBy = window.scrollBy;
  let top = 0;
  Object.defineProperty(window, "scrollY", { configurable: true, get: () => top });
  window.scrollBy = ((_x: number, y: number) => {
    top += y;
  }) as never;
  const releaseThePress = followThePress();
  try {
    window.dispatchEvent(pointerdown("mouse"));
    const scroll = new Event("scroll");
    top = 400;
    expect(whatItDoes(scroll)).toBe("moves the reader");

    moveTheBox(null, 88);
    expect(whatItDoes(scroll)).toBe("moves nothing");

    window.dispatchEvent(new Event("pointerup"));
    top = 900;
    expect(whatItDoes(scroll)).toBe("moves nothing");
  } finally {
    releaseThePress();
    window.scrollBy = scrollBy;
    if (scrollY !== undefined) Object.defineProperty(window, "scrollY", scrollY);
  }
});

/** A box on the page whose scroll events the table reads as each reaches it, in order. `follow`
 *  stands a watch that follows the reader's press (`followThePress`), and `release` lets the
 *  press go, stops that following and takes the box off the page. */
interface BoxOnThePage {
  box: HTMLElement;
  follow: () => void;
  read: WhatItDoes[];
  release: () => void;
  scrolled: () => void;
}

function aBoxOnThePage(): BoxOnThePage {
  const box = document.createElement("div");
  document.body.append(box);
  const read: WhatItDoes[] = [];
  box.addEventListener("scroll", (scroll) => read.push(whatItDoes(scroll)));
  let stopFollowing: (() => void) | undefined;
  return {
    box,
    follow: () => {
      stopFollowing = followThePress();
    },
    read,
    release: () => {
      window.dispatchEvent(new Event("pointerup"));
      stopFollowing?.();
      box.remove();
    },
    scrolled: () => {
      box.dispatchEvent(new Event("scroll"));
    },
  };
}

/** That box, with the watch standing from the start. */
function aBoxThePressFollows(): BoxOnThePage {
  const page = aBoxOnThePage();
  page.follow();
  return page;
}

// A keeper writes from an observer's callback and records its scroll at once, and the browser
// fires that scroll's event at its next rendering step: a press can come between the two.
test("a scroll the page recorded before a press, whose event comes after the press, is not the press's movement", () => {
  const { box, read, release, scrolled } = aBoxThePressFollows();
  try {
    moveTheBox(box, 60);
    window.dispatchEvent(pointerdown("mouse"));
    scrolled();

    expect(read).toEqual(["moves nothing"]);
  } finally {
    release();
  }
});

// A record says where the page once left a box, not who moved it there last: a press that drags
// the box away and back to where the page left it before the press began has moved the reader.
test("a press that drags a box back to where the page left it before the press began moves the reader", () => {
  const { box, read, release, scrolled } = aBoxThePressFollows();
  try {
    moveTheBox(box, 120);
    scrolled();
    window.dispatchEvent(pointerdown("mouse"));
    box.scrollTop = 300;
    scrolled();
    box.scrollTop = 120;
    scrolled();

    expect(read).toEqual(["moves nothing", "moves the reader", "moves the reader"]);
  } finally {
    release();
  }
});

// The page records where it left a box while no watch stands - a placement, a landing's sideways
// scroll - and that scroll's event still comes before the next watch's press. So the record is
// older than the press, and a press that drags the box back to it has moved the reader.
test("a press that drags a box back to where the page left it while no watch stood moves the reader", () => {
  const { box, follow, read, release, scrolled } = aBoxOnThePage();
  try {
    moveTheBox(box, 120);
    scrolled();
    box.scrollTop = 300;
    scrolled();
    follow();
    window.dispatchEvent(pointerdown("mouse"));
    box.scrollTop = 120;
    scrolled();

    expect(read).toEqual(["moves nothing", "moves nothing", "moves the reader"]);
  } finally {
    release();
  }
});

// The page's own scroll made while the press is held, then the press dragging the box across on
// the line the page left it on: the record holds where the page left the box on both axes.
test("a press that drags a box sideways on the line the page left it on moves the reader", () => {
  const { box, read, release, scrolled } = aBoxThePressFollows();
  try {
    window.dispatchEvent(pointerdown("mouse"));
    moveTheBox(box, 60);
    scrolled();
    box.scrollLeft = 40;
    scrolled();

    expect(read).toEqual(["moves nothing", "moves the reader"]);
  } finally {
    release();
  }
});

test("a panel landing above a reader whose key scrolled nothing is answered once the window closes", () => {
  const page = pageOf(40, 0);
  page.scrollTo(1_250);
  const release = keepTheReadersPlace(page.drawn);
  try {
    hear(keydown("PageDown"));
    page.grow(3, 332);
    page.resized();
    expect(page.scrollY()).toBe(1_250);

    page.frame();
    page.frame();
    expect(page.scrollY()).toBe(1_250);
    page.frame();

    expect(page.scrollY()).toBe(1_582);
  } finally {
    release();
  }
});

function whichMove(
  keys: readonly string[],
  into?: Element,
  held?: KeyboardEventInit
): Record<string, boolean> {
  return Object.fromEntries(keys.map((key) => [key, movesTheReader(keydown(key, held, into))]));
}

test("a key pressed on the page moves the reader where its own action scrolls or moves the focus", () => {
  expect(
    whichMove([
      " ",
      "ArrowDown",
      "ArrowLeft",
      "ArrowRight",
      "ArrowUp",
      "End",
      "Home",
      "PageDown",
      "PageUp",
      "Tab",
    ])
  ).toEqual({
    " ": true,
    ArrowDown: true,
    ArrowLeft: true,
    ArrowRight: true,
    ArrowUp: true,
    End: true,
    Home: true,
    PageDown: true,
    PageUp: true,
    Tab: true,
  });
  expect(whichMove(["Alt", "Control", "Enter", "Escape", "Meta", "Shift", "e"])).toEqual({
    Alt: false,
    Control: false,
    Enter: false,
    Escape: false,
    Meta: false,
    Shift: false,
    e: false,
  });
  expect(whichMove(["a", "c", "v"], document.body, { ctrlKey: true })).toEqual({
    a: false,
    c: false,
    v: false,
  });
  expect(whichMove(["a", "c", "v"], document.body, { metaKey: true })).toEqual({
    a: false,
    c: false,
    v: false,
  });
  expect(whichMove(["Enter"], aLink())).toEqual({ Enter: true });
});

test("a key typed into a field moves the reader only where it leaves the field or pages it", () => {
  const fields: Record<string, HTMLElement> = {
    "a comment box": document.createElement("textarea"),
    "a search box": anInput("search"),
    "a select": document.createElement("select"),
    "an answer box": document.createElement("input"),
    "the editor": anEditor(),
  };
  for (const [name, field] of Object.entries(fields)) {
    expect({
      [name]: whichMove(
        [" ", "ArrowDown", "ArrowUp", "End", "Home", "PageDown", "PageUp", "Tab", "e"],
        field
      ),
    }).toEqual({
      [name]: {
        " ": false,
        ArrowDown: false,
        ArrowUp: false,
        End: false,
        Home: false,
        PageDown: true,
        PageUp: true,
        Tab: true,
        e: false,
      },
    });
  }
});

test("from a checkbox, a radio or a button the keys that scroll the page move the reader, and Space does not", () => {
  const controls: Record<string, HTMLElement> = {
    "a button": document.createElement("button"),
    "a checkbox": anInput("checkbox"),
    "a radio": anInput("radio"),
    "an input button": anInput("button"),
  };
  for (const [name, control] of Object.entries(controls)) {
    expect({
      [name]: whichMove(
        [" ", "ArrowDown", "ArrowUp", "End", "Home", "PageDown", "Tab", "e"],
        control
      ),
    }).toEqual({
      [name]: {
        " ": false,
        ArrowDown: true,
        ArrowUp: true,
        End: true,
        Home: true,
        PageDown: true,
        Tab: true,
        e: false,
      },
    });
  }
});

test("a press or a finger going down cannot tell yet, and one that moves does", () => {
  expect({
    "a finger's pointerdown": whatItDoes(pointerdown("touch")),
    "a keydown no keyboard made": whatItDoes(new Event("keydown")),
    "a mouse's pointerdown": whatItDoes(pointerdown("mouse")),
    "a pen's pointerdown": whatItDoes(pointerdown("pen")),
    "a scroll with no press held": whatItDoes(new Event("scroll")),
    "a touchmove": whatItDoes(new Event("touchmove")),
    "a touchstart": whatItDoes(new Event("touchstart")),
    "a wheel": whatItDoes(new Event("wheel")),
  }).toEqual({
    "a finger's pointerdown": "unknown until it moves",
    "a keydown no keyboard made": "moves nothing",
    "a mouse's pointerdown": "unknown until it moves",
    "a pen's pointerdown": "unknown until it moves",
    "a scroll with no press held": "moves nothing",
    "a touchmove": "moves the reader",
    "a touchstart": "unknown until it moves",
    "a wheel": "moves the reader",
  });
});

test("a key the page binds reads as its binding declares, and the same letter unbound as a letter", () => {
  expect({
    "a digit the page binds": whatItDoes(keydown("1")),
    "a letter the page binds": whatItDoes(keydown("s")),
    "a letter the page leaves alone": whatItDoes(keydown("q")),
    "the letter it binds, typed into a field": whatItDoes(keydown("s", {}, anEditor())),
  }).toEqual({
    "a digit the page binds": "moves nothing",
    "a letter the page binds": "moves the reader",
    "a letter the page leaves alone": "moves nothing",
    "the letter it binds, typed into a field": "moves nothing",
  });
});
