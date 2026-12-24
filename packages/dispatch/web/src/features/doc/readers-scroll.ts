import { appKeymap, isEditableTarget, type ShortcutEffect } from "../shell/keymap";

export type WhatItDoes = ShortcutEffect | "unknown until it moves";

type ReadersEvent = "keydown" | "pointerdown" | "scroll" | "touchmove" | "touchstart" | "wheel";

interface ReadersInput {
  readonly input: string;
  readonly heard: ReadersEvent;
  readonly is: (event: Event) => boolean;
  readonly does: WhatItDoes;
}

const always = (): boolean => true;

function keyOf(event: Event): string | undefined {
  return event instanceof KeyboardEvent ? event.key : undefined;
}

let thePagesOwnScroll: (box: HTMLElement | null, mark: number) => boolean = () => false;

let pageScrollsRecorded: () => number = () => 0;

export function knowThePagesOwnScroll(
  test: (box: HTMLElement | null, mark: number) => boolean,
  count: () => number
): void {
  thePagesOwnScroll = test;
  pageScrollsRecorded = count;
}

let aPressIsHeld = false;
let pressBeganAt = 0;
let pageScrollsAtTheLastScroll = 0;
let watchesFollowingThePress = 0;

function heardAScroll(): void {
  pageScrollsAtTheLastScroll = pageScrollsRecorded();
}

if (typeof window !== "undefined") {
  window.addEventListener("scroll", heardAScroll, { capture: true, passive: true });
}

function pressed(): void {
  aPressIsHeld = true;
  pressBeganAt = pageScrollsAtTheLastScroll;
}

function letGo(): void {
  aPressIsHeld = false;
}

export function thePageMovedIt(box: HTMLElement | null): boolean {
  return thePagesOwnScroll(box, aPressIsHeld ? pressBeganAt : 0);
}

export function aPressIsHeldNow(): boolean {
  return aPressIsHeld;
}

export function followThePress(): () => void {
  watchesFollowingThePress += 1;
  if (watchesFollowingThePress === 1) {
    window.addEventListener("pointerdown", pressed, { capture: true, passive: true });
    window.addEventListener("pointerup", letGo, { capture: true, passive: true });
    window.addEventListener("pointercancel", letGo, { capture: true, passive: true });
  }
  let following = true;
  return () => {
    if (!following) {
      return;
    }
    following = false;
    watchesFollowingThePress -= 1;
    if (watchesFollowingThePress > 0) {
      return;
    }
    window.removeEventListener("pointerdown", pressed, true);
    window.removeEventListener("pointerup", letGo, true);
    window.removeEventListener("pointercancel", letGo, true);
    aPressIsHeld = false;
  };
}

const KEYS_THAT_SCROLL: Record<string, true> = {
  " ": true,
  ArrowDown: true,
  ArrowLeft: true,
  ArrowRight: true,
  ArrowUp: true,
  End: true,
  Home: true,
};

const INPUTS_SPACE_PRESSES: Record<string, true> = {
  button: true,
  checkbox: true,
  image: true,
  radio: true,
  reset: true,
  submit: true,
};

const THE_READERS_INPUTS: readonly ReadersInput[] = [
  {
    does: "unknown until it moves",
    heard: "pointerdown",
    input: "a press of a mouse, a pen or a finger, which may scroll nothing at all",
    is: always,
  },
  {
    does: "moves the reader",
    heard: "scroll",
    input: "a scroll while a press is held: a drag on the scroll bar, a selection dragged on",
    is: (event) =>
      aPressIsHeld && !thePageMovedIt(event.target instanceof HTMLElement ? event.target : null),
  },
  {
    does: "unknown until it moves",
    heard: "touchstart",
    input: "a finger going down, which is a tap or the start of a drag",
    is: always,
  },
  {
    does: "moves the reader",
    heard: "touchmove",
    input: "a finger moving: a drag, a swipe, a pinch",
    is: always,
  },
  {
    does: "moves the reader",
    heard: "wheel",
    input: "a wheel turned or a trackpad stroked, with Control held to zoom or not",
    is: always,
  },
  {
    does: "moves nothing",
    heard: "keydown",
    input: "a keydown no keyboard made, which a script dispatched with no key to name",
    is: (event) => keyOf(event) === undefined,
  },
  {
    does: "moves the reader",
    heard: "keydown",
    input: "a key the page binds to move the reader: a focus, a tab, a dialog, another page",
    is: (event) =>
      event instanceof KeyboardEvent && appKeymap.effectOf(event) === "moves the reader",
  },
  {
    does: "moves nothing",
    heard: "keydown",
    input: "a key the page binds to move nothing, and the first key of a chord",
    is: (event) => event instanceof KeyboardEvent && appKeymap.effectOf(event) === "moves nothing",
  },
  {
    does: "moves the reader",
    heard: "keydown",
    input: "Tab, which takes the focus to the next thing that holds one",
    is: (event) => keyOf(event) === "Tab",
  },
  {
    does: "moves the reader",
    heard: "keydown",
    input: "PageUp or PageDown, which page whatever box they are pressed in",
    is: (event) => keyOf(event) === "PageUp" || keyOf(event) === "PageDown",
  },
  {
    does: "moves the reader",
    heard: "keydown",
    input: "Enter on a link, which follows it",
    is: (event) =>
      keyOf(event) === "Enter" &&
      event.target instanceof HTMLAnchorElement &&
      event.target.href !== "",
  },
  {
    does: "moves nothing",
    heard: "keydown",
    input: "Space, an arrow, Home or End in a field or an open panel, which takes it for itself",
    is: (event) => KEYS_THAT_SCROLL[keyOf(event) ?? ""] === true && isEditableTarget(event.target),
  },
  {
    does: "moves nothing",
    heard: "keydown",
    input: "Space on a button, a checkbox or a radio, which presses or ticks it",
    is: (event) =>
      keyOf(event) === " " &&
      (event.target instanceof HTMLButtonElement ||
        (event.target instanceof HTMLInputElement &&
          INPUTS_SPACE_PRESSES[event.target.type] === true)),
  },
  {
    does: "moves the reader",
    heard: "keydown",
    input: "Space, an arrow, Home or End anywhere else: the page, a link, a checkbox, a radio",
    is: (event) => KEYS_THAT_SCROLL[keyOf(event) ?? ""] === true,
  },
  {
    does: "moves nothing",
    heard: "keydown",
    input: "every other key: a modifier, a letter, a digit, a copy, Enter, Escape",
    is: always,
  },
];

export const THE_READERS_EVENTS: readonly ReadersEvent[] = [
  ...new Set(THE_READERS_INPUTS.map((entry) => entry.heard)),
];

export function whatItDoes(event: Event): WhatItDoes {
  for (const entry of THE_READERS_INPUTS) {
    if (entry.heard === event.type && entry.is(event)) {
      return entry.does;
    }
  }
  return "moves nothing";
}

export function movesTheReader(event: Event): boolean {
  return whatItDoes(event) === "moves the reader";
}

const STILL_FRAMES = 2;

let readersScroll: { frame: number; moved: boolean; scrolled: boolean; still: number } | undefined;

const keepers = new Set<(scrolled: boolean) => void>();
let releaseThePress: (() => void) | undefined;
let followedLink: number | undefined;

export function aLinkMadeTheScroll(): boolean {
  return followedLink !== undefined;
}

function followsALink(event: Event): void {
  if (!(event.target instanceof Element) || event.target.closest("a[href]") === null) return;
  if (followedLink !== undefined) window.cancelAnimationFrame(followedLink);
  // A link's scroll lands in the next frame, before that frame's callbacks, whether a click or
  // Enter followed it.
  followedLink = window.requestAnimationFrame(() => {
    followedLink = undefined;
  });
}

export function theReaderIsScrolling(): boolean {
  return readersScroll !== undefined;
}

function theReaderActs(event: Event): void {
  const scrolled = event.type === "scroll";
  if (readersScroll !== undefined) {
    if (scrolled || movesTheReader(event)) {
      readersScroll.moved = true;
      readersScroll.scrolled ||= scrolled;
    }
    return;
  }
  if (!movesTheReader(event)) {
    return;
  }
  readersScroll = {
    frame: window.requestAnimationFrame(aFrameOfTheirScroll),
    moved: true,
    scrolled,
    still: 0,
  };
}

function aFrameOfTheirScroll(): void {
  const scroll = readersScroll;
  if (scroll === undefined) {
    return;
  }
  scroll.still = scroll.moved ? 0 : scroll.still + 1;
  scroll.moved = false;
  if (scroll.still < STILL_FRAMES) {
    scroll.frame = window.requestAnimationFrame(aFrameOfTheirScroll);
    return;
  }
  readersScroll = undefined;
  for (const keeper of [...keepers]) {
    keeper(scroll.scrolled);
  }
}

export function watchTheReadersScroll(over: (scrolled: boolean) => void): () => void {
  const keeper = (scrolled: boolean) => over(scrolled);
  keepers.add(keeper);
  if (keepers.size === 1) {
    for (const type of THE_READERS_EVENTS) {
      window.addEventListener(type, theReaderActs, { capture: true, passive: true });
    }
    releaseThePress = followThePress();
    window.addEventListener("click", followsALink, { capture: true, passive: true });
  }
  return () => {
    if (!keepers.delete(keeper) || keepers.size > 0) {
      return;
    }
    for (const type of THE_READERS_EVENTS) {
      window.removeEventListener(type, theReaderActs, true);
    }
    window.removeEventListener("click", followsALink, true);
    if (followedLink !== undefined) window.cancelAnimationFrame(followedLink);
    followedLink = undefined;
    releaseThePress?.();
    releaseThePress = undefined;
    if (readersScroll !== undefined) {
      window.cancelAnimationFrame(readersScroll.frame);
    }
    readersScroll = undefined;
  };
}
