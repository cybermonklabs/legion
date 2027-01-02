import { expect, jest, spyOn, test } from "bun:test";
import { turn } from "@legion/test-fixtures/fake-clock";
import { onlineManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: an armed press is live only until a frame and a task after it, and user-event waits a task after every press it makes, so the click the armed cases make and the commit after it must come in the same task, which user-event has no form for; nor has it one for a key marked as an input method's, at keyCode 229.
import { act, fireEvent, render, renderHook } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { Component, createElement, Fragment, type ReactNode, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { disarm } from "../__tests__/armed-press";
import { realClock, tick } from "../__tests__/fake-clock";
import { frameAndTasks, nextFrame } from "../__tests__/frames";
import { COMPOSING, KEY_CODE_229, pressAsInputMethod } from "../__tests__/input-method-keys";
import { type WatchedScroll, watchScrolls } from "../__tests__/scroll-box";
import { NETWORK_ERROR_MESSAGE, REQUEST_DEADLINE_MS } from "../api/client";
import { useReadBound } from "../api/read-bound";
import { EDITOR_BOX_ATTRIBUTE, holdEditorAtBlock } from "../features/issue-page/node-caret";
import { SEND_DEADLINE_MS } from "../features/writes/keyed-write";
import { useKeymap } from "../hooks/keymap";
import { useDialog } from "../hooks/useDialog";
import { moveTheBox } from "../lib/readers-place";
import { CONTROL } from "./control-names";
import {
  ACTION_BOUND_MS,
  ARM_ON_PRESS,
  actionWriteBegins,
  armHandOff,
  armHeldControl,
  armOnPress,
  causedByReader,
  controlBehind,
  endSavesOfPage,
  FOCUS_ENDS_WITH_PRESS,
  focusableIn,
  focusGoesWithPlace,
  focusOnHeldControlLanding,
  holdHandOff,
  keepFocusThroughRedraw,
  landNearest,
  pressArmed,
  pressLive,
  pressMadeIn,
  pressOfWrite,
  pressSaveOut,
  pressWriteOut,
  registerDialogOpener,
  resolveHeldControlLoss,
  returnFromPlaceOf,
  scrollToNearest,
  stopFollowing,
  takeFocusOfReplaced,
  useFocusLossOwner,
  useFocusPlace,
  type WritePress,
} from "./focus-place";
import { useHeldThroughAnswer } from "./held-press";
import { KeymapProvider } from "./KeymapProvider";
import { PANEL_ATTRIBUTE } from "./panel-attribute";

function mainOf(...labels: string[]): HTMLElement {
  const main = document.createElement("main");
  main.id = "main-content";
  for (const label of labels) buttonIn(main, label);
  document.body.append(main);
  return main;
}

function lose(element: HTMLElement, leave: () => void): void {
  element.dispatchEvent(new FocusEvent("focusout", { bubbles: true }));
  leave();
}

interface Scroll {
  readonly how: WatchedScroll["how"];
  readonly of: string | null;
  readonly with: readonly unknown[];
}

function nameScroll({ element, how, with: args }: WatchedScroll): Scroll {
  return { how, of: element === null ? "the page" : nameOf(element), with: args };
}

async function scrollingNothing(body: () => Promise<void>): Promise<void> {
  const scrolls: Scroll[] = [];
  const stopWatching = watchScrolls((scroll) => scrolls.push(nameScroll(scroll)));
  try {
    await body();
    expect(scrolls).toEqual([]);
  } finally {
    stopWatching();
  }
}

function enterPress(element: Element): void {
  element.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, key: "Enter" }));
}

function buttonIn(parent: Element, label: string): HTMLButtonElement {
  const button = document.createElement("button");
  button.type = "button";
  button.textContent = label;
  parent.append(button);
  return button;
}

function placeAt(element: Element, top: number): void {
  element.getBoundingClientRect = () => new DOMRect(0, top, 200, 40);
}

test("an uncaused loss whose place now holds a form scrolls nothing, and the page's keys answer after it", async () => {
  for (const withFocusout of [true, false]) {
    await scrollingNothing(async () => {
      const walked: string[] = [];
      const next = {
        effect: "moves nothing" as const,
        id: "next",
        keys: "j",
        label: "Next row",
        run: () => walked.push("j"),
      };
      const keys = renderHook(() => useKeymap("global", [next]), { wrapper: KeymapProvider });
      const main = mainOf("Pin");
      try {
        const asked = document.createElement("article");
        const answer = document.createElement("form");
        const choice = document.createElement("input");
        choice.type = "radio";
        choice.name = "choice";
        answer.append(choice);
        buttonIn(answer, "Send answer");
        asked.append(answer);
        main.append(asked);
        const withdrawn = document.createElement("article");
        const reply = document.createElement("form");
        const box = document.createElement("textarea");
        box.setAttribute("aria-label", "Reply");
        reply.append(box);
        buttonIn(reply, "Send");
        withdrawn.append(reply);
        choice.focus();
        const replace = () => {
          asked.remove();
          main.append(withdrawn);
        };
        if (withFocusout) lose(choice, replace);
        else replace();
        await frameAndTasks();
        const landed = document.activeElement as HTMLElement;
        landed.dispatchEvent(
          new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key: "j" })
        );
        expect(walked).toEqual(["j"]);
      } finally {
        keys.unmount();
        main.remove();
      }
    });
  }
});

function controlOf(kind: string): HTMLElement {
  if (kind === "select") return document.createElement(kind);
  const input = document.createElement("input");
  input.type = kind;
  return input;
}

function focusedName(): string | null {
  const focused = document.activeElement;
  return focused === null ? null : nameOf(focused);
}

function HandOffLine(props: {
  fallback: () => HTMLElement | null;
  labels: readonly string[];
}): ReactNode {
  const line = useRef<HTMLDivElement>(null);
  const noteFocus = useFocusPlace(
    (element) => (line.current?.contains(element) ? line.current : null),
    props.fallback
  );
  return createElement(
    "div",
    { ...ARM_ON_PRESS, onFocus: noteFocus, ref: line },
    props.labels.map((label) => createElement("button", { key: label, type: "button" }, label))
  );
}

type Move =
  | { readonly move: "focus"; readonly of: string | null; readonly options: unknown }
  | ({ readonly move: "scroll" } & Scroll);

function nameOf(element: Element): string | null {
  return element.getAttribute("aria-label") ?? element.textContent;
}

function recordMoves(): { moves: Move[]; restore: () => void } {
  const moves: Move[] = [];
  const realFocus = HTMLElement.prototype.focus;
  const focus = spyOn(HTMLElement.prototype, "focus").mockImplementation(function (
    this: HTMLElement,
    options?: FocusOptions
  ) {
    moves.push({ move: "focus", of: nameOf(this), options });
    realFocus.call(this, options);
  });
  const stopWatching = watchScrolls((scroll) =>
    moves.push({ move: "scroll", ...nameScroll(scroll) })
  );
  return {
    moves,
    restore: () => {
      focus.mockRestore();
      stopWatching();
    },
  };
}

interface HandOffCase {
  readonly fallback: HTMLElement | null;
  readonly labels: readonly string[];
  readonly laidOut: Readonly<Record<string, number>>;
  readonly parent: Element;
  readonly pressed: string;
}

function handOff(handed: HandOffCase): { landed: string | null; moves: Move[] } {
  const host = document.createElement("div");
  handed.parent.append(host);
  const fallback = () => handed.fallback;
  const view = render(createElement(HandOffLine, { fallback, labels: handed.labels }), {
    container: host,
  });
  try {
    for (const button of host.querySelectorAll("button")) {
      const top = handed.laidOut[button.textContent ?? ""];
      if (top !== undefined) placeAt(button, top);
    }
    const pressed = [...host.querySelectorAll("button")].find(
      (button) => button.textContent === handed.pressed
    );
    pressed?.focus();
    // waits a task after every press.
    if (pressed !== undefined) fireEvent.click(pressed);
    const recorded = recordMoves();
    try {
      const left = handed.labels.filter((label) => label !== handed.pressed);
      view.rerender(createElement(HandOffLine, { fallback, labels: left }));
    } finally {
      recorded.restore();
    }
    return { landed: landing(), moves: recorded.moves };
  } finally {
    disarm();
    view.unmount();
    host.remove();
  }
}

function windowSelectIn(parent: Element, top: number): HTMLElement {
  const select = controlOf("select");
  select.setAttribute("aria-label", "Window");
  parent.append(select);
  placeAt(select, top);
  return select;
}

function withMain<T>(body: (main: HTMLElement) => T): T {
  const main = mainOf();
  main.setAttribute("aria-label", "Main content");
  try {
    return body(main);
  } finally {
    main.remove();
  }
}

test("a disabled control takes no focus, also with a tabindex, and a held one does", () => {
  const line = document.createElement("div");
  line.innerHTML =
    '<button disabled tabindex="0">Disabled</button><button aria-disabled="true" tabindex="0">Held</button><span tabindex="0">Stop</span><button tabindex="-1">Out</button>';
  expect(focusableIn(line).map((control) => control.textContent)).toEqual(["Held", "Stop"]);
});

test("a component's hand-off passes over its controls out of sight to the nearest in sight, else to its fallback", () => {
  const landed: Record<string, string | null> = {};
  const belongs: Record<string, string> = {};
  for (const oneShown of [true, false]) {
    const named = oneShown ? "One in sight" : "none of the line in sight";
    landed[named] = withMain(
      (main) =>
        handOff({
          fallback: windowSelectIn(main, 100),
          labels: ["One", "Two", "Three", "Four"],
          laidOut: { Four: 2_000, One: oneShown ? 300 : -500, Two: -100 },
          parent: main,
          pressed: "Three",
        }).landed
    );
    belongs[named] = oneShown ? "One" : "Window";
  }
  expect(landed).toEqual(belongs);
});

test("a component's hand-off with nothing in sight lands on its region's own stop, scrolling nothing", () => {
  const landed: Record<string, object> = {};
  const belongs: Record<string, object> = {};
  const ownStop = (name: string) => ({
    landed: name,
    moves: [{ move: "focus", of: name, options: { preventScroll: true } }],
  });
  const lineIn = (parent: Element, page: Element) =>
    handOff({
      fallback: windowSelectIn(page, -100),
      labels: ["Before", "Clear"],
      laidOut: { Before: -200 },
      parent,
      pressed: "Clear",
    });
  landed["in a panel"] = withMain((main) => {
    const panel = document.createElement("div");
    panel.setAttribute("role", "dialog");
    panel.setAttribute("aria-label", "Filter");
    document.body.append(panel);
    try {
      return lineIn(panel, main);
    } finally {
      panel.remove();
    }
  });
  belongs["in a panel"] = ownStop("Filter");
  landed["in the main content"] = withMain((main) => lineIn(main, main));
  belongs["in the main content"] = ownStop("Main content");
  landed["outside the main content"] = withMain((main) => {
    const portal = document.createElement("div");
    document.body.append(portal);
    try {
      return lineIn(portal, main);
    } finally {
      portal.remove();
    }
  });
  belongs["outside the main content"] = ownStop("Main content");
  const page = document.createElement("div");
  document.body.append(page);
  try {
    landed["in a page with no main content"] = lineIn(page, page);
  } finally {
    page.remove();
  }
  belongs["in a page with no main content"] = { landed: "the page", moves: [] };
  expect(landed).toEqual(belongs);
});

test("a dialog whose opener left in a landmark outside main hands the focus on there", () => {
  const main = mainOf("Main control");
  const aside = document.createElement("aside");
  const dialog = document.createElement("div");
  dialog.setAttribute("role", "dialog");
  document.body.append(aside, dialog);
  try {
    const opener = buttonIn(aside, "Open dialog");
    opener.focus();
    const returnFromPlace = returnFromPlaceOf(opener);
    const close = buttonIn(dialog, "Close dialog");
    close.focus();
    expect(document.activeElement).toBe(close);

    opener.remove();
    dialog.remove();
    returnFromPlace();
    expect(document.activeElement).toBe(aside);
  } finally {
    dialog.remove();
    aside.remove();
    main.remove();
  }
});

test("a dialog opening during its owner's update finds the owner and calls its newest reader", () => {
  const reads: string[] = [];
  function Dialog({ open }: { open: boolean }) {
    const dialog = useDialog<HTMLDivElement>({ onClose: () => {}, open });
    return open ? createElement("div", { ref: dialog.containerRef, role: "dialog" }) : null;
  }
  function Owner({ stage }: { stage: "before" | "open" | "closed" }) {
    const root = useRef<HTMLElement>(null);
    const landing = useRef<HTMLButtonElement>(null);
    useFocusLossOwner(root, () => {
      reads.push(stage);
      landing.current?.focus();
      return document.activeElement === landing.current;
    });
    return createElement(
      "main",
      { ref: root },
      createElement("button", { ref: landing, type: "button" }, "Owner's landing"),
      stage !== "closed" && createElement("button", { type: "button" }, "Opener"),
      createElement(Dialog, { open: stage === "open" })
    );
  }

  const page = render(createElement(Owner, { stage: "before" }));
  try {
    page.getByRole("button", { name: "Opener" }).focus();
    page.rerender(createElement(Owner, { stage: "open" }));
    expect(document.activeElement).toBe(page.getByRole("dialog"));
    page.rerender(createElement(Owner, { stage: "closed" }));
    expect(reads).toEqual(["closed"]);
    expect(document.activeElement).toBe(page.getByRole("button", { name: "Owner's landing" }));
  } finally {
    page.unmount();
  }
});

test("a dialog returns focus to the outer owner when the inner owner declines the loss", () => {
  const reads: string[] = [];
  function Inner({ stage }: { stage: "before" | "open" | "closed" }) {
    const root = useRef<HTMLDivElement>(null);
    useFocusLossOwner(root, () => {
      reads.push("inner");
      return false;
    });
    const dialog = useDialog<HTMLDivElement>({ onClose: () => {}, open: stage === "open" });
    return createElement(
      "div",
      { ref: root },
      createElement("button", { type: "button" }, "Walk landing"),
      stage !== "closed" && createElement("button", { type: "button" }, "Opener"),
      stage === "open" && createElement("div", { ref: dialog.containerRef, role: "dialog" })
    );
  }
  function Outer({ stage }: { stage: "before" | "open" | "closed" }) {
    const root = useRef<HTMLElement>(null);
    const landing = useRef<HTMLButtonElement>(null);
    useFocusLossOwner(root, () => {
      reads.push("outer");
      landing.current?.focus();
      return document.activeElement === landing.current;
    });
    return createElement(
      "main",
      { ref: root },
      createElement(Inner, { stage }),
      createElement("button", { ref: landing, type: "button" }, "Outer landing")
    );
  }

  const page = render(createElement(Outer, { stage: "before" }));
  try {
    page.getByRole("button", { name: "Opener" }).focus();
    page.rerender(createElement(Outer, { stage: "open" }));
    expect(document.activeElement).toBe(page.getByRole("dialog"));
    page.rerender(createElement(Outer, { stage: "closed" }));
    expect(reads).toEqual(["inner", "outer"]);
    expect(document.activeElement).toBe(page.getByRole("button", { name: "Outer landing" }));
  } finally {
    page.unmount();
  }
});

test("a held-control landing is recognized during focusin but cannot be reclaimed after the reader leaves it", async () => {
  const main = mainOf();
  const aside = document.createElement("aside");
  document.body.append(aside);
  try {
    const outside = buttonIn(main, "Outside");
    const back = buttonIn(aside, "Back");
    const pressed = buttonIn(aside, "Answer");
    pressed.focus();
    armHeldControl(pressed);
    const press = pressOfWrite();
    let permittedDuringFocus = false;
    back.addEventListener("focusin", () => {
      permittedDuringFocus = focusOnHeldControlLanding(press, aside);
    });
    pressed.remove();
    await frameAndTasks();

    expect(document.activeElement).toBe(back);
    expect(permittedDuringFocus).toBe(true);
    expect(focusOnHeldControlLanding(press, aside)).toBe(true);
    expect(focusOnHeldControlLanding(press, main)).toBe(false);
    outside.focus();
    back.focus();
    expect(focusOnHeldControlLanding(press, aside)).toBe(false);
  } finally {
    disarm();
    aside.remove();
    main.remove();
  }
});

test.each(["before", "after"] as const)(
  "held-loss arbitration follows the watched successor when called %s its observer",
  async (order) => {
    await inMain([], async (main) => {
      const next = buttonIn(main, "Next target");
      const back = buttonIn(main, "Back target");
      const answer = buttonIn(main, "Answer target");
      answer.focus();
      armHeldControl(answer);
      const release = holdHandOff();
      try {
        answer.remove();
        if (order === "before") expect(resolveHeldControlLoss(answer)).toBe("handled");
        await frameAndTasks();
        expect(document.activeElement).toBe(back);
        expect(resolveHeldControlLoss(answer)).toBe("unhandled");
        back.remove();
        expect(resolveHeldControlLoss(back)).toBe("handled");
        expect(document.activeElement).toBe(next);
        await frameAndTasks();
        expect(document.activeElement).toBe(next);
      } finally {
        release();
      }
    });
  }
);

test("a held control taken away inside a marked place hands the focus to the control at its place, to the place's own stop when the next control stands in another part, and walks back when no control follows", async () => {
  const landed: Record<string, string | null> = {};
  for (const way of [
    "a control put at its place",
    "the next control in the same part",
    "the next control in another part",
    "no next control",
  ] as const) {
    landed[way] = await inMain([], async (main) => {
      const place = document.createElement("div");
      place.setAttribute("aria-label", "Turn");
      place.setAttribute("data-focus-place", "");
      main.append(place);
      buttonIn(place, "Pin");
      const pressed = buttonIn(place, "Reject");
      if (way === "the next control in the same part") buttonIn(place, "Reply");
      if (way !== "no next control") buttonIn(main, "Line");
      pressed.focus();
      armHeldControl(pressed);
      const release = holdHandOff();
      try {
        if (way === "a control put at its place") {
          const reopen = document.createElement("button");
          reopen.type = "button";
          reopen.textContent = "Reopen";
          pressed.replaceWith(reopen);
        } else {
          pressed.remove();
        }
        await frameAndTasks();
        return landing();
      } finally {
        release();
      }
    });
  }
  expect(landed).toEqual({
    "a control put at its place": "Reopen",
    "no next control": "Pin",
    "the next control in another part": "Turn",
    "the next control in the same part": "Reply",
  });
});

test("a held control taken away with the part that follows a marked place hands the focus to the place's own stop when the next control stands in another part, and walks back into the place when no control follows", async () => {
  const landed: Record<string, string | null> = {};
  for (const way of [
    "the next control in another part",
    "the next control in a part between",
    "a part taken away inside a later part",
    "no next control",
  ] as const) {
    landed[way] = await inMain([], async (main) => {
      const place = document.createElement("div");
      place.setAttribute("aria-label", "Turn");
      place.setAttribute("data-focus-place", "");
      const turn = document.createElement("div");
      turn.append(place);
      main.append(turn);
      buttonIn(place, "Pin");
      if (way === "the next control in a part between") buttonIn(main, "Between");
      const note = document.createElement("div");
      if (way === "a part taken away inside a later part") {
        const later = document.createElement("div");
        main.append(later);
        later.append(note);
      } else {
        main.append(note);
      }
      const pressed = buttonIn(note, "Retry");
      if (way !== "no next control") buttonIn(main, "Line");
      pressed.focus();
      armHeldControl(pressed);
      const release = holdHandOff();
      try {
        note.remove();
        await frameAndTasks();
        return landing();
      } finally {
        release();
      }
    });
  }
  expect(landed).toEqual({
    "a part taken away inside a later part": "Line",
    "no next control": "Pin",
    "the next control in a part between": "Line",
    "the next control in another part": "Turn",
  });
});

test("a press on a control a portal drew into a place stays made in that place once React takes the place down", () => {
  function Place() {
    const [slot, setSlot] = useState<HTMLElement | null>(null);
    return createElement(
      "section",
      { "aria-label": "Place" },
      createElement("div", { ref: setSlot }),
      slot === null ? null : createPortal(createElement("button", { type: "button" }, "Held"), slot)
    );
  }
  const page = render(createElement(Place));
  const place = page.getByRole("region", { name: "Place" });
  const held = page.getByRole("button", { name: "Held" });
  try {
    held.focus();
    armHandOff(held);
    page.unmount();
    expect(place.contains(held)).toBe(false);
    expect(pressMadeIn(place)).toBe(true);
  } finally {
    disarm();
  }
});

test("held-loss arbitration leaves a plain armed control's removal unowned", async () => {
  await inMain([], async (main) => {
    const plain = buttonIn(main, "Plain target");
    plain.focus();
    armHandOff(plain, main);
    plain.remove();
    expect(resolveHeldControlLoss(plain)).toBe("unhandled");
    expect(document.activeElement).toBe(document.body);
  });
});

test.each<
  readonly [
    string,
    {
      readonly act: (send: HTMLElement, other: HTMLElement) => void;
      readonly landed: string;
      readonly live: boolean;
    },
  ]
>([
  [
    "a key on the held control that it focused",
    { act: (send) => enterPress(send), landed: "Next", live: true },
  ],
  [
    "a pointer on the held control that it focused",
    { act: (send) => pointerPress(send), landed: "Next", live: true },
  ],
  [
    "a key on the control that it focused, which is no longer held",
    {
      act: (send) => {
        send.removeAttribute("aria-disabled");
        enterPress(send);
      },
      landed: "the page",
      live: false,
    },
  ],
  [
    "a key on another control, held before it",
    {
      act: (_send, other) => {
        other.focus();
        enterPress(other);
      },
      landed: "Other",
      live: false,
    },
  ],
])("after a press whose control went, %s", async (_second, { act: press, landed, live }) => {
  await inMain([], async (main) => {
    const other = buttonIn(main, "Other");
    other.setAttribute("aria-disabled", "true");
    const send = buttonIn(main, "Send");
    const retry = buttonIn(main, "Retry");
    retry.focus();
    armHeldControl(retry);
    const write = pressOfWrite();
    const written = pressWriteOut(write);
    send.setAttribute("aria-disabled", "true");
    retry.remove();
    await frameAndTasks();
    expect(document.activeElement).toBe(send);
    press(send, other);
    expect(pressLive(write)).toBe(live);
    buttonIn(main, "Next");
    send.remove();
    written();
    await frameAndTasks();
    expect(landing()).toBe(landed);
  });
});

test("held-loss arbitration cannot reclaim focus after the reader leaves the watched control", async () => {
  await inMain([], async (main) => {
    const elsewhere = buttonIn(main, "Reader's place");
    const answer = buttonIn(main, "Answer");
    answer.focus();
    armHeldControl(answer);
    const release = holdHandOff();
    try {
      elsewhere.focus();
      answer.remove();
      expect(resolveHeldControlLoss(answer)).toBe("unhandled");
      await frameAndTasks();
      expect(document.activeElement).toBe(elsewhere);
    } finally {
      release();
    }
  });
});

test.each([false, true])(
  "held-loss arbitration consumes a pending owner's loss once without claiming a landing (scrolled away: %j)",
  async (scrolledAway) => {
    let reads = 0;
    function Owner() {
      const root = useRef<HTMLElement>(null);
      useFocusLossOwner(root, () => {
        reads += 1;
        return true;
      });
      return createElement(
        "main",
        { ref: root },
        createElement("button", { type: "button" }, "Walk landing"),
        createElement("button", { type: "button" }, "Owned answer")
      );
    }
    const page = render(createElement(Owner));
    const scrollY = Object.getOwnPropertyDescriptor(window, "scrollY");
    try {
      const answer = page.getByRole("button", { name: "Owned answer" });
      placeAt(answer, 100);
      answer.focus();
      armHeldControl(answer);
      const release = holdHandOff();
      try {
        if (scrolledAway) {
          Object.defineProperty(window, "scrollY", {
            configurable: true,
            value: 900,
            writable: true,
          });
          placeAt(answer, -800);
          await frameAndTasks();
          expect(answer).toHaveFocus();
        }
        answer.remove();
        expect(resolveHeldControlLoss(answer)).toBe("pending");
        await frameAndTasks();
        expect(resolveHeldControlLoss(answer)).toBe("pending");
        expect(document.activeElement).toBe(document.body);
        expect(reads).toBe(1);
      } finally {
        release();
      }
    } finally {
      disarm();
      if (scrollY === undefined) Reflect.deleteProperty(window, "scrollY");
      else Object.defineProperty(window, "scrollY", scrollY);
      page.unmount();
    }
  }
);

test("a component's hand-off lands on a control partly in sight and scrolls it to its nearest edge", () => {
  const moved: Record<string, Move[]> = {};
  const belongs: Record<string, Move[]> = {};
  for (const [edge, top] of [
    ["top", -20],
    ["bottom", window.innerHeight - 20],
  ] as const) {
    const named = `cut by the window's ${edge} edge`;
    moved[named] = withMain(
      (main) =>
        handOff({
          fallback: windowSelectIn(main, 100),
          labels: ["One", "Two"],
          laidOut: { One: top },
          parent: main,
          pressed: "Two",
        }).moves
    );
    belongs[named] = [
      { move: "focus", of: "One", options: { preventScroll: true } },
      { how: "scrollBy", move: "scroll", of: "the page", with: [0, edge === "top" ? -20 : 20] },
    ];
  }
  expect(moved).toEqual(belongs);
});

test("a component's hand-off lands on a control wholly in sight where it always did, and scrolls nothing", () => {
  const landed: Record<string, object> = {};
  const belongs: Record<string, object> = {};
  for (const [named, labels, target] of [
    ["the control before", ["One", "Two"], "One"],
    ["the fallback", ["Clear"], "Window"],
  ] as const) {
    landed[named] = withMain((main) =>
      handOff({
        fallback: windowSelectIn(main, 100),
        labels,
        laidOut: { One: 300 },
        parent: main,
        pressed: labels[labels.length - 1] ?? "",
      })
    );
    belongs[named] = {
      landed: target,
      moves: [{ move: "focus", of: target, options: { preventScroll: true } }],
    };
  }
  expect(landed).toEqual(belongs);
});

class KeepsPlace extends Component<{ readonly page: { y: number } }, object, number> {
  getSnapshotBeforeUpdate(): number {
    return this.props.page.y;
  }

  componentDidUpdate(
    _props: Readonly<{ readonly page: { y: number } }>,
    _state: Readonly<object>,
    snapshot?: number
  ): void {
    if (snapshot !== undefined) this.props.page.y = snapshot;
  }

  render(): ReactNode {
    return null;
  }
}

test("a landing a later layout effect of its commit scrolls back partly out of sight is scrolled to its nearest edge once the commit is done, and one wholly in sight scrolls nothing", async () => {
  const landed: Record<string, object> = {};
  for (const [named, top] of [
    ["partly in sight", -40],
    ["wholly in sight", 100],
  ] as const) {
    const page = { y: 1_000 };
    let scrolled = false;
    const stopWatching = watchScrolls(({ element, how, with: args }) => {
      scrolled = true;
      if (element === null && how === "scrollBy") page.y += Number(args[1] ?? 0);
    });
    try {
      landed[named] = await inMain([], async (main) => {
        const host = document.createElement("div");
        main.append(host);
        const draw = (labels: readonly string[]) =>
          createElement(
            Fragment,
            null,
            createElement(HandOffLine, { fallback: () => null, labels }),
            createElement(KeepsPlace, { page })
          );
        const view = render(draw(["One", "Two"]), { container: host });
        try {
          const [one, two] = [...host.querySelectorAll("button")];
          if (one === undefined || two === undefined) throw new Error("the line drew no buttons");
          one.getBoundingClientRect = () => new DOMRect(0, 1_000 + top - page.y, 200, 44);
          clickPress(two);
          view.rerender(draw(["One"]));
          await Promise.resolve();
          return {
            landed: landing(),
            scrolled,
            top: one.getBoundingClientRect().top,
          };
        } finally {
          view.unmount();
          host.remove();
        }
      });
    } finally {
      stopWatching();
    }
  }
  expect(landed).toEqual({
    "partly in sight": { landed: "One", scrolled: true, top: 0 },
    "wholly in sight": { landed: "One", scrolled: false, top: 100 },
  });
});

test("a component's hand-off passes over a fallback that takes typed text, and walks back to the control before the line", async () => {
  const landed: Record<string, string | null> = {};
  const belongs: Record<string, string> = {};
  for (const withFocusout of [true, false]) {
    const named = withFocusout ? "with a focusout" : "without a focusout";
    const main = mainOf();
    const search = controlOf("search");
    search.setAttribute("aria-label", "Search agents");
    main.append(search);
    buttonIn(main, "Filter");
    const host = document.createElement("div");
    main.append(host);
    const fallback = () => search;
    const view = render(createElement(HandOffLine, { fallback, labels: ["Clear selection"] }), {
      container: host,
    });
    try {
      const clear = host.querySelector("button") as HTMLButtonElement;
      clear.focus();
      enterPress(clear);
      const goes = () => view.rerender(createElement(HandOffLine, { fallback, labels: [] }));
      if (withFocusout) lose(clear, goes);
      else goes();
      await frameAndTasks();
      landed[named] = focusedName();
    } finally {
      view.unmount();
      main.remove();
    }
    belongs[named] = "Filter";
  }
  expect(landed).toEqual(belongs);
});

function RecipientsList(props: { readonly subscribers: boolean }): ReactNode {
  const list = useRef<HTMLUListElement>(null);
  const noteFocus = useFocusPlace(
    (element) => (list.current?.contains(element) ? list.current : null),
    () => null
  );
  const chipList = (name: string, label: string) =>
    createElement(
      "ul",
      { key: name },
      createElement(
        "li",
        null,
        createElement("a", { href: `/agents/${name}` }, name),
        createElement("button", { type: "button" }, label)
      )
    );
  return createElement(
    "ul",
    { ...ARM_ON_PRESS, onFocus: noteFocus, ref: list },
    createElement(
      "li",
      null,
      createElement(
        "article",
        null,
        chipList("Replier", "Unfollow"),
        props.subscribers ? chipList("Watcher", "Unsubscribe") : null
      )
    ),
    createElement(
      "li",
      null,
      createElement("input", { "aria-label": "Select CORE-3", type: "checkbox" })
    )
  );
}

test("a component's hand-off for a control taken away with a control before it lands on the card's control before the place", async () => {
  const landed: Record<string, string | null> = {};
  for (const withFocusout of [true, false]) {
    const main = mainOf();
    const view = render(createElement(RecipientsList, { subscribers: true }), {
      container: main,
    });
    try {
      const unsubscribe = view.getByRole("button", { name: "Unsubscribe" });
      unsubscribe.focus();
      enterPress(unsubscribe);
      const answer = () => view.rerender(createElement(RecipientsList, { subscribers: false }));
      if (withFocusout) lose(unsubscribe, answer);
      else answer();
      await frameAndTasks();
      landed[withFocusout ? "with Chromium's focusout" : "without"] = focusedName();
    } finally {
      disarm();
      view.unmount();
      main.remove();
    }
  }
  expect(landed).toEqual({ "with Chromium's focusout": "Unfollow", without: "Unfollow" });
});

interface ArmedLineProps {
  readonly box?: boolean;
  readonly disabled?: readonly string[];
  readonly fallback?: () => HTMLElement | null;
  readonly held?: readonly string[];
  readonly labels: readonly string[];
  readonly list?: boolean;
  readonly shown?: boolean;
}

function ArmedLine(props: ArmedLineProps): ReactNode {
  const line = useRef<HTMLDivElement>(null);
  const noteFocus = useFocusPlace(
    (element) => (line.current?.contains(element) ? line.current : null),
    () => props.fallback?.() ?? null
  );
  const { box = false, disabled = [], held = [], labels, list = false, shown = true } = props;
  const buttons = labels.map((label) =>
    createElement(
      "button",
      {
        "aria-disabled": held.includes(label) || undefined,
        disabled: disabled.includes(label),
        key: label,
        type: "button",
      },
      label
    )
  );
  return createElement(
    "div",
    { ...ARM_ON_PRESS, onFocus: noteFocus },
    shown
      ? createElement(
          "div",
          { ref: line },
          box
            ? createElement("input", {
                "aria-label": "Select all",
                disabled: true,
                type: "checkbox",
              })
            : null,
          buttons
        )
      : null,
    list
      ? createPortal(
          createElement("input", { "aria-label": "Search", type: "text" }),
          document.body
        )
      : null
  );
}

function armedLineIn(
  parent: Element,
  props: ArmedLineProps
): {
  button: (label: string) => HTMLButtonElement;
  redraw: (next: ArmedLineProps) => void;
  remove: () => void;
} {
  const host = document.createElement("div");
  parent.append(host);
  const view = render(createElement(ArmedLine, props), { container: host });
  return {
    button: (label) => {
      const found = [...host.querySelectorAll("button")].find(
        (button) => button.textContent === label
      );
      if (found === undefined) throw new Error(`no button ${label} is drawn`);
      return found;
    },
    redraw: (next) => view.rerender(createElement(ArmedLine, next)),
    remove: () => {
      view.unmount();
      host.remove();
    },
  };
}

/** The reader's click on `control`, through the event path a hand-off's root arms at
 *  (`armOnPress`): the focus a pointer's press gives a button in Chromium and Firefox, then the
 *  click itself. */
function clickPress(control: HTMLElement): void {
  control.focus();
  fireEvent.click(control);
}

async function inMain<T>(
  labels: readonly string[],
  body: (main: HTMLElement) => Promise<T>
): Promise<T> {
  const main = mainOf(...labels);
  try {
    return await body(main);
  } finally {
    disarm();
    main.remove();
  }
}

function landing(): string | null {
  const focused = document.activeElement;
  return focused === null || focused === document.body ? "the page" : nameOf(focused);
}

function messagesByHand(): {
  readonly queue: (task: () => void) => void;
  readonly restore: () => void;
  readonly run: () => Promise<void>;
} {
  const own = globalThis.MessageChannel;
  const queued: (() => void)[] = [];
  globalThis.MessageChannel = class {
    port1: { close: () => void; onmessage: (() => void) | null } = {
      close: () => {
        this.port1.onmessage = null;
      },
      onmessage: null,
    };
    port2 = { postMessage: () => queued.push(() => this.port1.onmessage?.()) };
  } as unknown as typeof MessageChannel;
  return {
    queue: (task) => queued.push(task),
    restore: () => {
      globalThis.MessageChannel = own;
    },
    run: async () => {
      for (let task = queued.shift(); task !== undefined; task = queued.shift()) {
        task();
        await Promise.resolve();
      }
    },
  };
}

const LINE = ["One", "Two", "Three"] as const;

test("an armed press whose commit takes its control away hands the focus to the control now at its place, scrolling nothing", async () => {
  const moved = await inMain([], async (main) => {
    const line = armedLineIn(main, { labels: LINE });
    try {
      clickPress(line.button("Two"));
      const recorded = recordMoves();
      try {
        line.redraw({ labels: ["One", "Three"] });
      } finally {
        recorded.restore();
      }
      return { landed: landing(), moves: recorded.moves };
    } finally {
      line.remove();
    }
  });
  expect(moved).toEqual({
    landed: "Three",
    moves: [{ move: "focus", of: "Three", options: { preventScroll: true } }],
  });
});

test("an armed press whose commit leaves its container nothing walks back over the main content to the nearest control in sight", async () => {
  const landed: Record<string, string | null> = {};
  for (const way of ["the line goes", "the line keeps only a disabled box"] as const) {
    landed[way] = await inMain(["Filter"], async (main) => {
      const search = controlOf("search");
      search.setAttribute("aria-label", "Search agents");
      main.append(search);
      const kept = way !== "the line goes";
      const line = armedLineIn(main, { box: kept, labels: ["Clear selection"] });
      try {
        clickPress(line.button("Clear selection"));
        line.redraw(kept ? { box: true, labels: [] } : { labels: [], shown: false });
        return landing();
      } finally {
        line.remove();
      }
    });
  }
  expect(landed).toEqual({
    "the line goes": "Filter",
    "the line keeps only a disabled box": "Filter",
  });
});

test("an armed press outlives its frame's timer until the commits queued before its frame have run", async () => {
  const landed: Record<string, string | null> = {};
  for (const way of [
    "a commit queued before the frame",
    "a commit queued before the frame, once the reader has moved on",
    "a commit after the press",
  ] as const) {
    landed[way] = await inMain(["Filter"], async (main) => {
      const line = armedLineIn(main, { labels: LINE });
      const messages = messagesByHand();
      const commit = () => line.redraw({ labels: ["One", "Three"] });
      try {
        clickPress(line.button("Two"));
        if (way !== "a commit after the press") messages.queue(commit);
        await frameAndTasks();
        if (way.endsWith("moved on")) buttonNamed("Filter").focus();
        await messages.run();
        if (way === "a commit after the press") commit();
        return landing();
      } finally {
        messages.restore();
        line.remove();
      }
    });
  }
  expect(landed).toEqual({
    "a commit after the press": "the page",
    "a commit queued before the frame": "Three",
    "a commit queued before the frame, once the reader has moved on": "Filter",
  });
});

function keyOn(target: Element, key: string, init: KeyboardEventInit = {}): boolean {
  return target.dispatchEvent(
    new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key, ...init })
  );
}

test("a repeat of a key that went down on another control is cancelled where the focus lands, until the key is let go", async () => {
  const heard: Record<string, string[]> = {};
  for (const [onto, key] of [
    ["button", "Enter"],
    ["button", " "],
    ["button", "ArrowDown"],
    ["textarea", "Enter"],
    ["textarea", " "],
  ] as const) {
    await inMain([], async (main) => {
      const line = armedLineIn(main, { labels: LINE });
      const box = main.appendChild(document.createElement("textarea"));
      const steps: string[] = [];
      try {
        const pressed = line.button("Two");
        pressed.focus();
        keyOn(pressed, key);
        clickPress(pressed);
        line.redraw({ labels: ["One", "Three"] });
        if (onto === "textarea") box.focus();
        const landed = onto === "textarea" ? box : line.button("Three");
        expect(document.activeElement).toBe(landed);
        landed.addEventListener("keydown", () => steps.push("heard"));
        const down = (repeat: boolean) => {
          if (!keyOn(landed, key, { repeat })) steps.push("cancelled");
        };
        down(true);
        down(true);
        steps.push("let go");
        landed.dispatchEvent(new KeyboardEvent("keyup", { bubbles: true, key }));
        down(false);
        down(true);
      } finally {
        line.remove();
      }
      heard[`${key} on a ${onto}`] = steps;
    });
  }
  const cancelled = ["cancelled", "cancelled", "let go", "heard", "heard"];
  expect(heard).toEqual({
    "  on a button": cancelled,
    "  on a textarea": cancelled,
    "ArrowDown on a button": ["heard", "heard", "let go", "heard", "heard"],
    "Enter on a button": cancelled,
    "Enter on a textarea": cancelled,
  });
});

test("a repeat of a key that went down on another control stays cancelled after a fresh press of the other key", async () => {
  await inMain(["Filter"], async (main) => {
    const heard: string[] = [];
    const box = main.appendChild(document.createElement("textarea"));
    box.addEventListener("keydown", ({ key, repeat }) => heard.push(`${key}, repeat ${repeat}`));
    keyOn(buttonNamed("Filter"), "Enter");
    box.focus();
    for (const [key, repeat] of [
      ["Enter", true],
      [" ", false],
      ["Enter", true],
      [" ", true],
      ["Enter", false],
      ["Enter", true],
    ] as const) {
      keyOn(box, key, { repeat });
    }
    expect(heard).toEqual([
      " , repeat false",
      " , repeat true",
      "Enter, repeat false",
      "Enter, repeat true",
    ]);
  });
});

test("a repeated Enter or Space that an input method takes passes where the focus lands, and a plain repeat stays cancelled", async () => {
  for (const key of ["Enter", " "]) {
    await inMain(["Filter"], async (main) => {
      const box = main.appendChild(document.createElement("textarea"));
      keyOn(buttonNamed("Filter"), key);
      box.focus();
      expect({ key, ...pressAsInputMethod(box, key, { held: { repeat: true } }) }).toEqual({
        composing: true,
        key,
        plain: false,
        safari: true,
      });
    });
  }
});

test("a repeat of a key that the page never saw go down is cancelled where it arrives, unless an input method takes it, until a fresh press there", async () => {
  for (const key of ["Enter", " "]) {
    await inMain([], async (main) => {
      const box = main.appendChild(document.createElement("textarea"));
      box.focus();
      const heard = (init: KeyboardEventInit) => keyOn(box, key, init);
      box.dispatchEvent(new KeyboardEvent("keyup", { bubbles: true, key }));
      expect({
        "a repeat": heard({ repeat: true }),
        "a repeat while composing": heard({ isComposing: true, repeat: true }),
        "a repeat with the input method's code": heard({ keyCode: 229, repeat: true }),
        "a second repeat": heard({ repeat: true }),
        "a fresh press": heard({}),
        "its repeat": heard({ repeat: true }),
      }).toEqual({
        "a repeat": false,
        "a repeat while composing": true,
        "a repeat with the input method's code": true,
        "a second repeat": false,
        "a fresh press": true,
        "its repeat": true,
      });
    });
  }
});

test("a click that comes after its key's frame starts the end of the armed press again", async () => {
  const landed: Record<string, string | null> = {};
  for (const way of ["the key alone", "the key, then its click"] as const) {
    landed[way] = await inMain(["Filter"], async (main) => {
      const line = armedLineIn(main, { labels: LINE });
      const messages = messagesByHand();
      try {
        const pressed = line.button("Two");
        pressed.focus();
        fireEvent.keyDown(pressed, { key: " " });
        await frameAndTasks();
        if (way === "the key, then its click") fireEvent.click(pressed);
        await messages.run();
        line.redraw({ labels: ["One", "Three"] });
        return landing();
      } finally {
        messages.restore();
        line.remove();
      }
    });
  }
  expect(landed).toEqual({ "the key alone": "the page", "the key, then its click": "Three" });
});

test("an armed press whose write is held hands the focus on when the write lands and takes its control away", async () => {
  const landed: Record<string, string | null> = {};
  for (const way of ["its control held", "a hold on what answers it"] as const) {
    landed[way] = await inMain([], async (main) => {
      const line = armedLineIn(main, { labels: LINE });
      try {
        clickPress(line.button("Two"));
        let answered: () => void = () => undefined;
        if (way === "its control held") line.redraw({ held: ["Two"], labels: LINE });
        else answered = holdHandOff();
        for (const _ of [0, 1, 2]) await frameAndTasks();
        line.redraw({ labels: ["One", "Three"] });
        answered();
        return landing();
      } finally {
        line.remove();
      }
    });
  }
  expect(landed).toEqual({ "a hold on what answers it": "Three", "its control held": "Three" });
});

test("Back to another page ends an armed press before the page changes, and Back between two addresses of one page does not", async () => {
  const start = window.location.href;
  const live: Record<string, boolean> = {};
  const router = () => {
    live[window.location.pathname] = pressArmed();
  };
  window.addEventListener("popstate", router);
  try {
    for (const [from, to] of [
      ["/projects/CORE", "/inbox"],
      ["/?item=ask-a", "/"],
    ] as const) {
      window.history.replaceState(null, "", from);
      await inMain([], async (main) => {
        const line = armedLineIn(main, { labels: LINE });
        try {
          clickPress(line.button("Two"));
          const landed = pressWriteOut(pressOfWrite());
          for (const _ of [0, 1, 2]) await frameAndTasks();
          expect(pressArmed()).toBe(true);
          window.history.replaceState(null, "", to);
          window.dispatchEvent(new PopStateEvent("popstate"));
          landed();
          return landing();
        } finally {
          line.remove();
        }
      });
    }
    expect(live).toEqual({ "/": true, "/inbox": false });
  } finally {
    window.removeEventListener("popstate", router);
    window.history.replaceState(null, "", start);
  }
});

test("an armed press whose landing's redraw has settled leaves the focus on the page when another writer then takes the landing away", async () => {
  const landed = await inMain([], async (main) => {
    const line = armedLineIn(main, { labels: LINE });
    try {
      clickPress(line.button("Two"));
      const answered = holdHandOff();
      for (const _ of [0, 1, 2]) await frameAndTasks();
      line.redraw({ labels: ["One", "Three"] });
      answered();
      const handedTo = landing();
      for (const _ of [0, 1, 2]) await frameAndTasks();
      line.redraw({ labels: ["One"] });
      await frameAndTasks();
      return { after: landing(), handedTo };
    } finally {
      line.remove();
    }
  });
  expect(landed).toEqual({ after: "the page", handedTo: "Three" });
});

const tabTo = async (control: HTMLElement) => {
  fireEvent.keyDown(document.body, { key: "Tab" });
  control.focus();
  fireEvent.keyUp(control, { key: "Tab" });
  for (const _ of [0, 1, 2]) await frameAndTasks();
};

type Refocus = (edit: HTMLElement, share: HTMLElement) => Promise<HTMLElement> | HTMLElement;

test.each<[string, string, Refocus]>([
  [
    "the app puts there",
    "Retry",
    (edit) => {
      edit.focus();
      return edit;
    },
  ],
  [
    "the reader takes there with Tab",
    "the page",
    async (edit) => {
      await tabTo(edit);
      return edit;
    },
  ],
  [
    "the reader's click on a held control puts there",
    "the page",
    (edit) => {
      edit.setAttribute("aria-disabled", "true");
      fireEvent.pointerDown(edit);
      clickPress(edit);
      return edit;
    },
  ],
  [
    "the app moves on once the control that the reader reached with Tab is gone",
    "the page",
    async (edit, share) => {
      await tabTo(edit);
      lose(edit, () => edit.remove());
      share.focus();
      return share;
    },
  ],
])(
  "after the pressed control is gone, focus that %s is on %s once an error replaces that place",
  async (_how, expected, refocus) => {
    const landed = await inMain(["Save", "Edit", "Share"], async (main) => {
      const [save, edit, share] = main.querySelectorAll("button");
      if (save === undefined || edit === undefined || share === undefined) {
        throw new Error("the page draws three buttons");
      }
      save.focus();
      armHandOff(save, main);
      const answered = pressWriteOut(pressOfWrite());
      lose(save, () => save.remove());
      expect(landing()).toBe("the page");
      const focused = await refocus(edit, share);
      for (const _ of [0, 1, 2]) await frameAndTasks();
      const goes = focusGoesWithPlace();
      lose(focused, () => focused.remove());
      takeFocusOfReplaced(buttonIn(main, "Retry"), { goes });
      answered();
      return landing();
    });
    expect(landed).toBe(expected);
  }
);

function saveMade(press: WritePress): void {
  pressSaveOut(press)(true);
}

const ACTS_AFTER_A_SAVE: Record<string, readonly [string, (main: HTMLElement) => void]> = {
  "does nothing": ["Retry", () => undefined],
  "moves the focus and comes back": [
    "Retry",
    (main) => {
      const [edit, share] = main.querySelectorAll("button");
      share?.focus();
      edit?.focus();
    },
  ],
  "presses beside every control": [
    "the page",
    (main) => {
      fireEvent.pointerDown(main);
      main.querySelector("button")?.blur();
    },
  ],
  "looks at another window and comes back": [
    "Retry",
    (main) => {
      window.dispatchEvent(new Event("blur"));
      const [edit] = main.querySelectorAll("button");
      edit?.dispatchEvent(new FocusEvent("focusin", { bubbles: true }));
    },
  ],
  "waits longer than a press can last": [
    "the page",
    () => jest.advanceTimersByTime(ACTION_BOUND_MS),
  ],
  "goes to another page": ["the page", endSavesOfPage],
};

test.each(Object.keys(ACTS_AFTER_A_SAVE))(
  "once a press has ended with its write, a reader who %s and whose page an error then replaces",
  async (act) => {
    jest.useFakeTimers();
    const address = window.location.href;
    const [expected, does] = ACTS_AFTER_A_SAVE[act] ?? [];
    try {
      const landed = await inMain(["Edit", "Share"], async (main) => {
        const [edit] = main.querySelectorAll("button");
        if (edit === undefined) throw new Error("the page draws a button");
        edit.focus();
        armHandOff(edit);
        saveMade(pressOfWrite());
        await tick(1_000);
        expect(pressArmed()).toBe(false);
        does?.(main);
        const goes = focusGoesWithPlace();
        lose(edit, () => edit.remove());
        takeFocusOfReplaced(buttonIn(main, "Retry"), { goes });
        return landing();
      });
      expect(landed).toBe(expected as string);
    } finally {
      window.history.replaceState(null, "", address);
      realClock();
    }
  }
);

test("once a press has ended with its write, a control that somebody else takes away leaves the focus on the page, also when an error replaces the page later", async () => {
  jest.useFakeTimers();
  try {
    const landed = await inMain(["Edit", "Share"], async (main) => {
      const [edit] = main.querySelectorAll("button");
      if (edit === undefined) throw new Error("the page draws a button");
      edit.focus();
      armHandOff(edit);
      saveMade(pressOfWrite());
      await tick(1_000);
      lose(edit, () => edit.remove());
      await tick(1_000);
      const taken = landing();
      takeFocusOfReplaced(buttonIn(main, "Retry"), { goes: focusGoesWithPlace() });
      return { replaced: landing(), taken };
    });
    expect(landed).toEqual({ replaced: "the page", taken: "the page" });
  } finally {
    realClock();
  }
});

test("where a site keeps the focus to its own press, an error after the press leaves the focus on the page", async () => {
  jest.useFakeTimers();
  try {
    const landed = await inMain(["Edit"], async (main) => {
      const [edit] = main.querySelectorAll("button");
      if (edit === undefined) throw new Error("the page draws a button");
      const inbox = document.createElement("section");
      for (const [name, value] of Object.entries(FOCUS_ENDS_WITH_PRESS)) {
        inbox.setAttribute(name, value);
      }
      edit.replaceWith(inbox);
      inbox.append(edit);
      edit.focus();
      armHandOff(edit);
      saveMade(pressOfWrite());
      await tick(1_000);
      const goes = focusGoesWithPlace();
      lose(edit, () => edit.remove());
      takeFocusOfReplaced(buttonIn(main, "Retry"), { goes });
      return landing();
    });
    expect(landed).toBe("the page");
  } finally {
    realClock();
  }
});

test.each([
  ["no write", () => undefined],
  ["a write that Dispatch refused", () => pressSaveOut(pressOfWrite())(false)],
])(
  "a press that ends with %s leaves nothing for an error that replaces its page",
  async (_how, write) => {
    jest.useFakeTimers();
    try {
      const landed = await inMain(["Edit"], async (main) => {
        const [edit] = main.querySelectorAll("button");
        if (edit === undefined) throw new Error("the page draws a button");
        edit.focus();
        armHandOff(edit);
        write();
        await tick(1_000);
        expect(pressArmed()).toBe(false);
        const goes = focusGoesWithPlace();
        lose(edit, () => edit.remove());
        takeFocusOfReplaced(buttonIn(main, "Retry"), { goes });
        return landing();
      });
      expect(landed).toBe("the page");
    } finally {
      realClock();
    }
  }
);

test("a landing whose site says that somebody else took it away leaves the focus on the page, also when an error is drawn next while the press lasts", async () => {
  const landed = await inMain(["Dismiss", "Next"], async (main) => {
    const [dismiss, next] = main.querySelectorAll("button");
    if (dismiss === undefined || next === undefined) throw new Error("the page draws two buttons");
    dismiss.focus();
    armHandOff(dismiss);
    const press = pressOfWrite();
    const answered = pressWriteOut(press);
    lose(dismiss, () => dismiss.remove());
    next.focus();
    keepFocusThroughRedraw(press, next);
    lose(next, () => next.remove());
    stopFollowing(press);
    takeFocusOfReplaced(buttonIn(main, "Retry"), { goes: focusGoesWithPlace() });
    answered();
    return landing();
  });
  expect(landed).toBe("the page");
});

const HELD_READ = ["issues"] as const;

function underClient(): (props: { children: ReactNode }) => ReactNode {
  const client = new QueryClient();
  return ({ children }) => createElement(QueryClientProvider, { client }, children);
}

test("an armed press held offline hands the focus on in the render its hold's end at the request deadline takes its control away", async () => {
  jest.useFakeTimers();
  const online = onlineManager.isOnline();
  const bound = renderHook(() => useReadBound(HELD_READ), { wrapper: underClient() });
  try {
    act(() => onlineManager.setOnline(false));
    const landed = await inMain([], async (main) => {
      const line = armedLineIn(main, { labels: LINE });
      try {
        clickPress(line.button("Two"));
        const press = pressOfWrite();
        line.redraw({ held: ["Two"], labels: LINE });
        let held = Promise.resolve();
        act(() => {
          held = bound.result.current[1](new Promise<never>(() => undefined), press);
        });
        await act(async () => {
          jest.advanceTimersByTime(REQUEST_DEADLINE_MS);
          await held;
        });
        line.redraw({ labels: ["One", "Three"] });
        return { landed: landing(), reason: bound.result.current[0] };
      } finally {
        line.remove();
      }
    });
    expect(landed).toEqual({ landed: "Three", reason: NETWORK_ERROR_MESSAGE });
  } finally {
    act(() => onlineManager.setOnline(online));
    bound.unmount();
    realClock();
  }
});

test("a Tab inside the region of an armed press whose write is out keeps it armed, and the loss hands the focus on", async () => {
  const panel = document.createElement("div");
  panel.setAttribute("aria-label", "Session groups");
  panel.setAttribute("role", "dialog");
  document.body.append(panel);
  const labels = ["One", "Two", "Three", "Four"];
  const line = armedLineIn(panel, { labels });
  try {
    const two = line.button("Two");
    const three = line.button("Three");
    clickPress(two);
    line.redraw({ held: ["Two"], labels });
    two.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, key: "Tab" }));
    three.focus();
    three.dispatchEvent(new KeyboardEvent("keyup", { bubbles: true, key: "Tab" }));
    for (const _ of [0, 1, 2]) await frameAndTasks();
    line.redraw({ labels: ["One", "Two", "Four"] });
    expect(landing()).toBe("Four");
  } finally {
    line.remove();
    disarm();
    panel.remove();
  }
});

function ArmedRows(props: {
  readonly held: boolean;
  readonly names: readonly string[];
}): ReactNode {
  const list = useRef<HTMLUListElement>(null);
  const noteFocus = useFocusPlace(
    (element) => (list.current?.contains(element) ? list.current : null),
    () => null
  );
  return createElement(
    "ul",
    { ...ARM_ON_PRESS, onFocus: noteFocus, ref: list },
    props.names.map((name) =>
      createElement(
        "li",
        { key: name },
        createElement("button", { type: "button" }, `Answer ${name}`),
        createElement(
          "div",
          { "aria-label": `Snooze ${name}`, role: "dialog" },
          createElement(
            "button",
            { "aria-disabled": props.held || undefined, type: "button" },
            `Later ${name}`
          )
        )
      )
    )
  );
}

test("another key, a pointer press or a Tab out of the press's region disarms it, and the loss leaves the focus on the page", async () => {
  const acts: Readonly<Record<string, (later: HTMLElement, answer: HTMLElement) => void>> = {
    "a Tab out of the panel": (later, answer) => {
      later.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, key: "Tab" }));
      answer.focus();
      answer.dispatchEvent(new KeyboardEvent("keyup", { bubbles: true, key: "Tab" }));
    },
    "another key": (_later, answer) => {
      answer.focus();
      answer.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, key: "x" }));
      answer.dispatchEvent(new KeyboardEvent("keyup", { bubbles: true, key: "x" }));
    },
    "a pointer press on the page": (_later, answer) => {
      answer.focus();
      document.body.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
    },
    "nothing after the press": (_later, answer) => answer.focus(),
  };
  const landed: Record<string, string | null> = {};
  const scrolls: Scroll[] = [];
  const stopWatching = watchScrolls((scroll) => scrolls.push(nameScroll(scroll)));
  try {
    for (const [named, actAgain] of Object.entries(acts)) {
      landed[named] = await inMain(["Before"], async (main) => {
        const host = document.createElement("div");
        main.append(host);
        const names = ["One", "Two"];
        const view = render(createElement(ArmedRows, { held: false, names }), { container: host });
        try {
          const later = view.getByRole("button", { name: "Later One" });
          clickPress(later);
          view.rerender(createElement(ArmedRows, { held: true, names }));
          actAgain(later, view.getByRole("button", { name: "Answer One" }));
          await frameAndTasks();
          view.rerender(createElement(ArmedRows, { held: false, names: ["Two"] }));
          return landing();
        } finally {
          view.unmount();
          host.remove();
        }
      });
    }
    expect(scrolls).toEqual([]);
  } finally {
    stopWatching();
  }
  expect(landed).toEqual({
    "a Tab out of the panel": "the page",
    "a pointer press on the page": "the page",
    "another key": "the page",
    "nothing after the press": "Before",
  });
});

test.each([
  [
    "a pointer press on a held input keeps its original press",
    '<label><input id="held" type="checkbox" data-press>Include</label>',
    "held",
    true,
  ],
  [
    "a pointer press on an implicit label keeps its held input's original press",
    '<label data-press><input id="held" type="checkbox">Include</label>',
    "held",
    true,
  ],
  [
    "a pointer press on an explicit label keeps its held input's original press",
    '<input id="held" type="checkbox"><label for="held" data-press>Include</label>',
    "held",
    true,
  ],
  [
    "a pointer press on an implicit label's noninteractive child keeps its held input's original press",
    '<label><input id="held" type="checkbox"><span data-press>Include</span></label>',
    "held",
    true,
  ],
  [
    "a pointer press on an explicit label's noninteractive child keeps its held input's original press",
    '<input id="held" type="checkbox"><label for="held"><span data-press>Include</span></label>',
    "held",
    true,
  ],
  [
    "a pointer press on a wrapping label whose for names another control ends the held input's original press",
    '<input id="other" type="checkbox"><label for="other" data-press><input id="held" type="checkbox">Other</label>',
    "other",
    false,
  ],
  [
    "a pointer press on an unassociated label ends the held input's original press",
    '<input id="held" type="checkbox"><label data-press>Unassociated</label>',
    null,
    false,
  ],
  [
    "a pointer press on another control's label ends the held input's original press",
    '<input id="held" type="checkbox"><input id="other" type="checkbox"><label for="other" data-press>Other</label>',
    "other",
    false,
  ],
  [
    "a pointer press on a label's tabindex=-1 link ends the held input's original press",
    '<label><input id="held" type="checkbox"><a href="#elsewhere" tabindex="-1" data-press>Elsewhere</a></label>',
    "held",
    false,
  ],
  [
    "a pointer press on a label's tabindex=-1 link's child ends the held input's original press",
    '<label><input id="held" type="checkbox"><a href="#elsewhere" tabindex="-1"><span data-press>Elsewhere</span></a></label>',
    "held",
    false,
  ],
  [
    "a pointer press on a label's tabindex=-1 button ends the held input's original press",
    '<label><input id="held" type="checkbox"><button type="button" tabindex="-1" data-press>Other</button></label>',
    "held",
    false,
  ],
  [
    "a pointer press on a label's tabindex=-1 button's child ends the held input's original press",
    '<label><input id="held" type="checkbox"><button type="button" tabindex="-1"><span data-press>Other</span></button></label>',
    "held",
    false,
  ],
] as const)("%s", async (_name, markup, associated, kept) => {
  await inMain(["Back"], async (main) => {
    const host = document.createElement("div");
    host.innerHTML = markup;
    main.append(host);
    const control = host.querySelector<HTMLInputElement>("#held");
    const label = host.querySelector("label");
    const target = host.querySelector<HTMLElement>("[data-press]");
    if (control === null || label === null || target === null) {
      throw new Error("the label fixture needs its held input, label and pointer target");
    }
    expect(label.control?.id ?? null).toBe(associated);
    control.focus();
    armHeldControl(control);
    const press = pressOfWrite();
    const answered = pressWriteOut(press);
    try {
      control.setAttribute("aria-disabled", "true");
      await frameAndTasks();
      expect(press).not.toBeNull();
      expect(pressLive(press)).toBe(true);
      target.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
      expect(pressLive(press)).toBe(kept);
      expect(pressOfWrite()).toBe(kept ? press : null);
      expect(causedByReader(control)).toBe(kept);
      control.remove();
      await frameAndTasks();
      expect(landing()).toBe(kept ? "Back" : "the page");
    } finally {
      answered();
    }
  });
});

test("an armed press that holds nothing is disarmed a frame and a task on, and a later loss leaves the focus on the page", async () => {
  await scrollingNothing(async () => {
    await inMain([], async (main) => {
      const line = armedLineIn(main, { labels: LINE });
      try {
        clickPress(line.button("Two"));
        await frameAndTasks();
        line.redraw({ labels: ["One", "Three"] });
        expect(document.activeElement).toBe(document.body);
      } finally {
        line.remove();
      }
    });
  });
});

test("an armed press held through its write's re-read causes a loss inside that read, and none a frame and a task after the hold ends", async () => {
  const landed: Record<string, string | null> = {};
  const bound = renderHook(() => useReadBound(HELD_READ), { wrapper: underClient() });
  try {
    for (const when of ["inside the read", "after the read's hold ended"] as const) {
      landed[when] = await inMain([], async (main) => {
        const line = armedLineIn(main, { labels: LINE });
        const reread = Promise.withResolvers<void>();
        try {
          clickPress(line.button("Two"));
          const press = pressOfWrite();
          line.redraw({ held: ["Two"], labels: LINE });
          await frameAndTasks();
          let held = Promise.resolve();
          act(() => {
            held = bound.result.current[1](reread.promise, press);
          });
          for (const _ of [0, 1, 2]) await frameAndTasks();
          if (when === "after the read's hold ended") {
            reread.resolve();
            await act(() => held);
            line.redraw({ labels: LINE });
            await frameAndTasks();
          }
          line.redraw({ labels: ["One", "Three"] });
          reread.resolve();
          await act(() => held);
          return landing();
        } finally {
          line.remove();
        }
      });
    }
  } finally {
    bound.unmount();
  }
  expect(landed).toEqual({ "after the read's hold ended": "the page", "inside the read": "Three" });
});

test("an armed press whose write is refused is disarmed, and the focus is not pulled back to its control", async () => {
  await scrollingNothing(async () => {
    await inMain([], async (main) => {
      const line = armedLineIn(main, { labels: LINE });
      try {
        const two = line.button("Two");
        clickPress(two);
        two.blur();
        line.redraw({ disabled: ["Two"], labels: LINE });
        for (const _ of [0, 1]) await frameAndTasks();
        line.redraw({ labels: LINE });
        await frameAndTasks();
        expect(document.activeElement).toBe(document.body);
        two.focus();
        line.redraw({ labels: ["One", "Three"] });
        expect(document.activeElement).toBe(document.body);
      } finally {
        line.remove();
      }
    });
  });
});

test("an armed press whose hold never ends is disarmed at its bound, and a later refetch leaves the focus on the page", async () => {
  jest.useFakeTimers();
  const landed: Record<string, string | null> = {};
  try {
    const waits = {
      "a second short of the bound": SEND_DEADLINE_MS + REQUEST_DEADLINE_MS - 1_000,
      "once the bound has passed": SEND_DEADLINE_MS + REQUEST_DEADLINE_MS,
    };
    for (const [named, wait] of Object.entries(waits)) {
      landed[named] = await inMain([], async (main) => {
        const line = armedLineIn(main, { labels: LINE });
        try {
          clickPress(line.button("Two"));
          const answered = holdHandOff();
          jest.advanceTimersByTime(wait);
          await nextFrame();
          jest.advanceTimersByTime(0);
          await turn();
          line.redraw({ labels: ["One", "Three"] });
          answered();
          return landing();
        } finally {
          line.remove();
        }
      });
    }
  } finally {
    realClock();
  }
  expect(landed).toEqual({
    "a second short of the bound": "Three",
    "once the bound has passed": "the page",
  });
});

test("each write an armed press's action begins counts its bound from there, and one begun past the bound counts nothing", async () => {
  const bound = SEND_DEADLINE_MS + REQUEST_DEADLINE_MS;
  const writes: Readonly<Record<string, readonly [number, number]>> = {
    "a write begun 50 s on, a second short of the bound from it": [50_000, bound - 1_000],
    "a write begun 50 s on, once the bound from it has passed": [50_000, bound],
    "a write begun once the bound from the press has passed": [bound, 0],
  };
  jest.useFakeTimers();
  const landed: Record<string, string | null> = {};
  try {
    for (const [named, [begun, after]] of Object.entries(writes)) {
      landed[named] = await inMain([], async (main) => {
        const line = armedLineIn(main, { labels: LINE });
        try {
          clickPress(line.button("Two"));
          const press = pressOfWrite();
          const answered = holdHandOff(press);
          jest.advanceTimersByTime(begun);
          actionWriteBegins(press);
          jest.advanceTimersByTime(after);
          await nextFrame();
          jest.advanceTimersByTime(0);
          await turn();
          line.redraw({ labels: ["One", "Three"] });
          answered();
          return landing();
        } finally {
          line.remove();
        }
      });
    }
  } finally {
    realClock();
  }
  expect(landed).toEqual({
    "a write begun 50 s on, a second short of the bound from it": "Three",
    "a write begun 50 s on, once the bound from it has passed": "the page",
    "a write begun once the bound from the press has passed": "the page",
  });
});

test("a hold of a press that has ended keeps nothing live, neither that press nor a later one", async () => {
  await scrollingNothing(async () => {
    const seen = await inMain([], async (main) => {
      const line = armedLineIn(main, { labels: LINE });
      try {
        clickPress(line.button("One"));
        const ended = pressOfWrite();
        await frameAndTasks();
        const armedAfterOne = pressArmed();
        clickPress(line.button("Two"));
        const answered = holdHandOff(ended);
        await frameAndTasks();
        const armedAfterTwo = pressArmed();
        line.redraw({ labels: ["One", "Three"] });
        answered();
        return { armedAfterOne, armedAfterTwo, landed: landing() };
      } finally {
        line.remove();
      }
    });
    expect(seen).toEqual({ armedAfterOne: false, armedAfterTwo: false, landed: "the page" });
  });
});

interface TwoWritesAnswers {
  readonly readA: () => Promise<void>;
  readonly writeA: () => Promise<void>;
  readonly writeB: () => Promise<void>;
}

function TwoWrites({ writes }: { readonly writes: TwoWritesAnswers }): ReactNode {
  const [, holdThrough] = useReadBound(HELD_READ);
  const [pendingA, setPendingA] = useState(false);
  const [pendingB, setPendingB] = useState(false);
  const heldA = useHeldThroughAnswer(pendingA);
  const heldB = useHeldThroughAnswer(pendingB);
  const pressA = () => {
    const press = pressOfWrite();
    setPendingA(true);
    void writes
      .writeA()
      .then(() => holdThrough(writes.readA(), press))
      .then(() => setPendingA(false));
  };
  const pressB = () => {
    setPendingB(true);
    void writes.writeB().then(() => setPendingB(false));
  };
  return createElement(
    "div",
    ARM_ON_PRESS,
    createElement(
      "button",
      { "aria-disabled": heldA || undefined, onClick: pressA, type: "button" },
      "A"
    ),
    createElement(
      "button",
      { "aria-disabled": heldB || undefined, onClick: pressB, type: "button" },
      "B"
    )
  );
}

// If this test fails because it is brittle, delete it.
test("a later press is not kept live by an earlier write's re-read: it ends a frame and a task after its own write lands", async () => {
  const a = Promise.withResolvers<void>();
  const readA = Promise.withResolvers<void>();
  const b = Promise.withResolvers<void>();
  const view = render(
    createElement(TwoWrites, {
      writes: { readA: () => readA.promise, writeA: () => a.promise, writeB: () => b.promise },
    }),
    { wrapper: underClient() }
  );
  const seen: Record<string, boolean> = {};
  jest.useFakeTimers();
  try {
    const buttonB = view.getByRole("button", { name: "B" });
    act(() => view.getByRole("button", { name: "A" }).click());
    await tick(0);
    act(() => buttonB.click());
    await tick(0);
    seen["B pressed"] = causedByReader(buttonB);
    await act(async () => a.resolve());
    await tick(0);
    seen["A's write landed, B's out"] = causedByReader(buttonB);
    await act(async () => b.resolve());
    await tick(0);
    await tick(0);
    seen["a frame and a task after B's write landed"] = causedByReader(buttonB);
    await act(async () => readA.resolve());
    await tick(0);
  } finally {
    disarm();
    realClock();
    view.unmount();
  }
  expect(seen).toEqual({
    "a frame and a task after B's write landed": false,
    "A's write landed, B's out": true,
    "B pressed": true,
  });
});

test("with nothing armed, a control taken away by an update leaves the focus on the page, in no row, scrolling nothing", async () => {
  const landed: Record<string, string | null> = {};
  await scrollingNothing(async () => {
    landed["a control of a line"] = await inMain([], async (main) => {
      const line = armedLineIn(main, { labels: LINE });
      try {
        line.button("Two").focus();
        line.redraw({ labels: ["One", "Three"] });
        return landing();
      } finally {
        line.remove();
      }
    });
    landed["a row of a list"] = await inMain(["Before"], async (main) => {
      const host = document.createElement("div");
      main.append(host);
      const view = render(createElement(ArmedRows, { held: false, names: ["One", "Two"] }), {
        container: host,
      });
      try {
        view.getByRole("button", { name: "Answer One" }).focus();
        view.rerender(createElement(ArmedRows, { held: false, names: ["Two"] }));
        return landing();
      } finally {
        view.unmount();
        host.remove();
      }
    });
  });
  expect(landed).toEqual({ "a control of a line": "the page", "a row of a list": "the page" });
});

test("with nothing armed, a hold that ends offline at the request deadline keeps its own rule, and the later loss leaves the focus on the page", async () => {
  jest.useFakeTimers();
  const online = onlineManager.isOnline();
  const bound = renderHook(() => useReadBound(HELD_READ), { wrapper: underClient() });
  try {
    act(() => onlineManager.setOnline(false));
    await scrollingNothing(async () => {
      await inMain([], async (main) => {
        const line = armedLineIn(main, { labels: LINE });
        try {
          const two = line.button("Two");
          two.focus();
          line.redraw({ held: ["Two"], labels: LINE });
          let held = Promise.resolve();
          act(() => {
            held = bound.result.current[1](new Promise<never>(() => undefined), pressOfWrite());
          });
          await act(async () => {
            jest.advanceTimersByTime(REQUEST_DEADLINE_MS);
            await held;
          });
          line.redraw({ labels: LINE });
          expect(bound.result.current[0]).toBe(NETWORK_ERROR_MESSAGE);
          expect(two).toHaveFocus();
          line.redraw({ labels: ["One", "Three"] });
          expect(document.activeElement).toBe(document.body);
        } finally {
          line.remove();
        }
      });
    });
  } finally {
    act(() => onlineManager.setOnline(online));
    bound.unmount();
    realClock();
  }
});

test("Enter, and Space on a control that takes no typed text, arm a component's hand-off at its root, and no other key does", async () => {
  const armed: Record<string, boolean> = {};
  await inMain([], async (main) => {
    const host = document.createElement("div");
    main.append(host);
    const view = render(
      createElement(
        "div",
        { onKeyDownCapture: armOnPress },
        createElement("button", { type: "button" }, "Save"),
        createElement("input", { "aria-label": "Name", type: "text" })
      ),
      { container: host }
    );
    try {
      const save = view.getByRole("button", { name: "Save" });
      const name = view.getByRole("textbox", { name: "Name" });
      const keys = [
        ["Enter on a button", save, "Enter"],
        ["Space on a button", save, " "],
        ["Enter in a text box", name, "Enter"],
        ["Space in a text box", name, " "],
        ["Escape on a button", save, "Escape"],
        ["Tab on a button", save, "Tab"],
        ["x on a button", save, "x"],
      ] as const;
      for (const [named, target, key] of keys) {
        disarm();
        target.focus();
        // The arm is read in the task the key is pressed in, which user-event's keyboard waits past.
        fireEvent.keyDown(target, { key });
        armed[named] = causedByReader(target);
      }
    } finally {
      view.unmount();
      host.remove();
    }
  });
  expect(armed).toEqual({
    "Enter in a text box": true,
    "Enter on a button": true,
    "Escape on a button": false,
    "Space in a text box": false,
    "Space on a button": true,
    "Tab on a button": false,
    "x on a button": false,
  });
});

test("an armed press whose action is answered while its control stays held with nothing to do is disarmed, and a later loss leaves the focus on the page", async () => {
  await scrollingNothing(async () => {
    await inMain([], async (main) => {
      const line = armedLineIn(main, { labels: LINE });
      try {
        clickPress(line.button("Two"));
        const answered = holdHandOff();
        line.redraw({ held: ["Two"], labels: LINE });
        await frameAndTasks();
        answered();
        await frameAndTasks();
        line.redraw({ held: ["Two"], labels: ["One", "Three"] });
        expect(landing()).toBe("the page");
      } finally {
        line.remove();
      }
    });
  });
});

/** The reader's pointer press on `element` that moves no focus, as WebKit's press on a button
 *  leaves the focus where it was: its `pointerdown`, then its `click`. */
function pointerPress(element: HTMLElement): void {
  element.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
  fireEvent.click(element);
}

test("a second press on the control a pick's write holds leaves the pick the cause though its list's text box has gone, and a press on a control held before the pick arms anew", async () => {
  const labels = ["Before", "Snooze", "After", "Pinned"];
  const acts: Readonly<Record<string, (snooze: HTMLElement, pinned: HTMLElement) => void>> = {
    "a click on Pinned, held before the pick": (_snooze, pinned) => pointerPress(pinned),
    "a click on the held Snooze": (snooze) => pointerPress(snooze),
    "a second Enter on the held Snooze": (snooze) => enterPress(snooze),
    "nothing after the pick": () => undefined,
  };
  const landed: Record<string, string | null> = {};
  for (const [named, actAgain] of Object.entries(acts)) {
    const bar = document.createElement("div");
    bar.dataset.control = CONTROL.selectionBar;
    document.body.append(bar);
    const line = armedLineIn(bar, { held: ["Pinned"], labels, list: true });
    try {
      const search = document.querySelector<HTMLElement>('input[aria-label="Search"]');
      if (search === null) throw new Error("the list drew no text box");
      search.focus();
      enterPress(search);
      const snooze = line.button("Snooze");
      snooze.focus();
      line.redraw({ held: ["Pinned", "Snooze"], labels });
      const answered = holdHandOff();
      actAgain(snooze, line.button("Pinned"));
      for (const _ of [0, 1, 2]) await frameAndTasks();
      line.redraw({ held: ["Pinned"], labels: ["Before", "After", "Pinned"] });
      answered();
      landed[named] = landing();
    } finally {
      line.remove();
      disarm();
      bar.remove();
    }
  }
  expect(landed).toEqual({
    "a click on Pinned, held before the pick": "the page",
    "a click on the held Snooze": "After",
    "a second Enter on the held Snooze": "After",
    "nothing after the pick": "After",
  });
});

function LineWithList(props: {
  readonly labels: readonly string[];
  readonly list?: readonly string[];
}): ReactNode {
  const line = useRef<HTMLDivElement>(null);
  const noteFocus = useFocusPlace(
    () => line.current,
    () => null
  );
  const button = (label: string) => createElement("button", { key: label, type: "button" }, label);
  return createElement(
    "div",
    { ...ARM_ON_PRESS, onFocus: noteFocus },
    createElement("div", { ref: line }, props.labels.map(button)),
    props.list === undefined
      ? null
      : createPortal(
          createElement("div", { [PANEL_ATTRIBUTE]: "" }, props.list.map(button)),
          document.body
        )
  );
}

function buttonNamed(label: string): HTMLButtonElement {
  const found = [...document.querySelectorAll("button")].find(
    (button) => button.textContent === label
  );
  if (found === undefined) throw new Error(`no button ${label} is drawn`);
  return found;
}

test("a loss inside a list a control opened outside the component is the list's while the list stays, and the component's once the list goes with it", async () => {
  const landed: Record<string, string | null> = {};
  for (const way of ["the list stays", "the list goes with the option"] as const) {
    landed[way] = await inMain([], async (main) => {
      const host = document.createElement("div");
      main.append(host);
      const view = render(createElement(LineWithList, { labels: LINE, list: ["Alpha", "Beta"] }), {
        container: host,
      });
      try {
        buttonNamed("Two").focus();
        clickPress(buttonNamed("Alpha"));
        view.rerender(
          createElement(LineWithList, {
            labels: LINE,
            list: way === "the list stays" ? ["Beta"] : undefined,
          })
        );
        return landing();
      } finally {
        view.unmount();
        host.remove();
      }
    });
  }
  expect(landed).toEqual({
    "the list goes with the option": "Two",
    "the list stays": "the page",
  });
});

function ArmedSection(props: {
  readonly bar: readonly string[];
  readonly held: boolean;
}): ReactNode {
  return createElement(
    "section",
    ARM_ON_PRESS,
    createElement(ArmedLine, { labels: props.bar }),
    createElement(ArmedLine, { held: props.held ? ["Start next"] : [], labels: ["Start next"] })
  );
}

test("a double click on a control the press's write holds, in a root inside the press's own that first hears a press after the arm, leaves the press the cause", async () => {
  const bar = ["Before", "Take out of epic", "After"];
  const acts: Readonly<Record<string, (start: HTMLElement) => void>> = {
    "a double click on the held Start next": (start) => {
      pointerPress(start);
      pointerPress(start);
    },
    "nothing after the press": () => undefined,
  };
  const landed: Record<string, string | null> = {};
  for (const [named, actAgain] of Object.entries(acts)) {
    landed[named] = await inMain([], async (main) => {
      const host = document.createElement("div");
      main.append(host);
      const view = render(createElement(ArmedSection, { bar, held: false }), { container: host });
      try {
        clickPress(view.getByRole("button", { name: "Take out of epic" }));
        view.rerender(createElement(ArmedSection, { bar, held: true }));
        const answered = holdHandOff();
        actAgain(view.getByRole("button", { name: "Start next" }));
        for (const _ of [0, 1, 2]) await frameAndTasks();
        view.rerender(createElement(ArmedSection, { bar: ["Before", "After"], held: false }));
        answered();
        return landing();
      } finally {
        view.unmount();
        host.remove();
      }
    });
  }
  expect(landed).toEqual({
    "a double click on the held Start next": "After",
    "nothing after the press": "After",
  });
});

function takenAwayAfterMove(
  move: "the page's own draw" | "a scroll of the window" | "the page's own scroll of the window"
): Promise<string | null> {
  return inMain([], async (main) => {
    main.setAttribute("aria-label", "Main content");
    const line = armedLineIn(main, { labels: LINE });
    window.scrollTo(0, 900);
    try {
      placeAt(line.button("Two"), 100);
      placeAt(line.button("Three"), 140);
      clickPress(line.button("Two"));
      const answered = holdHandOff();
      await frameAndTasks();
      if (move === "a scroll of the window") window.scrollTo(0, 0);
      if (move === "the page's own scroll of the window") {
        expect(window.scrollY).toBe(900);
        moveTheBox(null, -900);
        expect(window.scrollY).toBe(0);
      }
      placeAt(line.button("Two"), 1_000);
      await frameAndTasks();
      const recorded = recordMoves();
      let landed: string | null;
      try {
        line.redraw({ labels: ["One", "Three"] });
        answered();
        landed = landing();
        if (move === "a scroll of the window") {
          expect(main).toHaveFocus();
          expect(recorded.moves).toEqual([
            { move: "focus", of: "Main content", options: { preventScroll: true } },
          ]);
          const activated: string[] = [];
          main.addEventListener("click", () => activated.push("clicked"));
          const user = userEvent.setup();
          await user.keyboard("{Enter} ");
          expect(activated).toEqual([]);
          expect(main).toHaveFocus();
          await user.tab();
          expect(line.button("One")).toHaveFocus();
        }
      } finally {
        recorded.restore();
      }
      return landed;
    } finally {
      window.scrollTo(0, 0);
      line.remove();
    }
  });
}

test("a control the page's own draw moved out of sight with no scroll is handed on to the control in sight at its place as its press's commit takes it away", async () => {
  expect(await takenAwayAfterMove("the page's own draw")).toBe("Three");
});

test("a control a scroll of the window moved out of sight hands the focus to its named region without scrolling or activating controls, and Tab continues there", async () => {
  expect(await takenAwayAfterMove("a scroll of the window")).toBe("Main content");
});

test("a control the page's own scroll of the window moved out of sight is handed on to the control in sight at its place as its press's commit takes it away", async () => {
  expect(await takenAwayAfterMove("the page's own scroll of the window")).toBe("Three");
});

type BoxTurn = (box: HTMLElement, two: HTMLElement) => void;

function takenAwayAfterBoxTurns(
  turns: readonly BoxTurn[],
  { before, removeBeforeFrame = false }: { before?: BoxTurn; removeBeforeFrame?: boolean } = {}
): Promise<string | null> {
  return inMain([], async (main) => {
    main.setAttribute("aria-label", "Main content");
    const box = document.createElement("div");
    box.style.overflowX = "auto";
    box.style.overflowY = "auto";
    box.getBoundingClientRect = () => new DOMRect(0, 0, 400, 600);
    const scrolled = { scrollLeft: 0, scrollTop: 0 };
    for (const side of ["scrollLeft", "scrollTop"] as const) {
      Object.defineProperty(box, side, {
        configurable: true,
        get: () => scrolled[side],
        set: (value: number) => {
          scrolled[side] = value;
        },
      });
    }
    main.append(box);
    const line = armedLineIn(box, { labels: LINE });
    const two = line.button("Two");
    try {
      placeAt(two, 100);
      placeAt(line.button("Three"), 140);
      before?.(box, two);
      clickPress(two);
      const answered = holdHandOff();
      await frameAndTasks();
      for (const turn of turns) {
        turn(box, two);
        if (!removeBeforeFrame) await frameAndTasks();
      }
      line.redraw({ labels: ["One", "Three"] });
      answered();
      return landing();
    } finally {
      line.remove();
      box.remove();
    }
  });
}

function drawDownTheBox(box: HTMLElement, control: HTMLElement, down: number): void {
  control.getBoundingClientRect = () => new DOMRect(0, down - box.scrollTop, 200, 40);
}

const keeperScrollsTwoAway: BoxTurn = (box, two) => {
  drawDownTheBox(box, two, 1_900);
  moveTheBox(box, 900);
};

const readerScrollsTwoAway: BoxTurn = (box, two) => {
  drawDownTheBox(box, two, 100);
  box.scrollTop = 900;
};

function twoOffTheLeftEdge(two: HTMLElement): void {
  two.getBoundingClientRect = () => new DOMRect(-300, 100, 200, 40);
}

test("a control the page's own place-keeping scrolled out of sight in its box is handed on to the control in sight at its place as its press's commit takes it away", async () => {
  expect(await takenAwayAfterBoxTurns([keeperScrollsTwoAway])).toBe("Three");
});

test("a control the reader scrolled out of sight in its box hands the focus to its named region as its press's commit takes it away", async () => {
  expect(await takenAwayAfterBoxTurns([readerScrollsTwoAway])).toBe("Main content");
});

test("a control that leaves its box's sight as a draw makes what is above it longer, and the browser moves the scroll the way a reader would, is handed on", async () => {
  const drawnLonger: BoxTurn = (box, two) => {
    Object.defineProperty(box, "scrollHeight", { configurable: true, value: 4_000 });
    drawDownTheBox(box, two, 1_800);
    box.scrollTop = 844;
  };
  const before: BoxTurn = (box, two) => {
    box.scrollTop = 900;
    drawDownTheBox(box, two, 1_000);
  };
  expect(await takenAwayAfterBoxTurns([drawnLonger], { before })).toBe("Three");
});

test("a control the reader scrolled back out of sight after the page's own place-keeping scrolled its box hands the focus to its named region as its press's commit takes it away", async () => {
  const readerScrollsBack: BoxTurn = (box, two) => {
    box.scrollTop = 0;
    placeAt(two, 1_900);
  };
  expect(await takenAwayAfterBoxTurns([keeperScrollsTwoAway, readerScrollsBack])).toBe(
    "Main content"
  );
});

test("a control the reader scrolled out of sight stays theirs when the page's own place-keeping then scrolls its box", async () => {
  const keeperCorrects: BoxTurn = (box) => {
    moveTheBox(box, 300);
  };
  expect(
    await takenAwayAfterBoxTurns([readerScrollsTwoAway, keeperCorrects, () => undefined])
  ).toBe("Main content");
});

test("a control the reader scrolls out of sight before a keeper corrects its box in the same frame hands the focus to its named region", async () => {
  const readerThenKeeper: BoxTurn = (box, two) => {
    readerScrollsTwoAway(box, two);
    moveTheBox(box, 300);
    placeAt(two, 700);
  };
  expect(await takenAwayAfterBoxTurns([readerThenKeeper])).toBe("Main content");
});

test("successive page corrections in one frame keep the hand-off for a control only the page moved out of sight", async () => {
  const twoCorrections: BoxTurn = (box, two) => {
    keeperScrollsTwoAway(box, two);
    moveTheBox(box, 300);
    placeAt(two, 700);
  };
  expect(await takenAwayAfterBoxTurns([twoCorrections])).toBe("Three");
});

test("a reader scroll between two page corrections in one frame hands the focus to the named region instead of another control", async () => {
  const readerBetweenCorrections: BoxTurn = (box, two) => {
    keeperScrollsTwoAway(box, two);
    box.scrollTop = 1_200;
    placeAt(two, 700);
    moveTheBox(box, 300);
    placeAt(two, 700);
  };
  expect(await takenAwayAfterBoxTurns([readerBetweenCorrections])).toBe("Main content");
});

test("a page correction that returns the control to sight permits its immediate removal hand-off before another frame", async () => {
  const readerThenRecovery: BoxTurn = (box, two) => {
    box.scrollTop = 900;
    two.getBoundingClientRect = () => new DOMRect(0, 1_600 - box.scrollTop, 200, 40);
    moveTheBox(box, 300);
  };
  expect(await takenAwayAfterBoxTurns([readerThenRecovery], { removeBeforeFrame: true })).toBe(
    "Three"
  );
});

test("an editor range clamp before a nested window correction preserves page-only hand-off", async () => {
  const originalTop = window.scrollY;
  const editorClampThenWindow: BoxTurn = (box, two) => {
    keeperScrollsTwoAway(box, two);
    box.setAttribute(EDITOR_BOX_ATTRIBUTE, "");
    box.style.lineHeight = "20px";
    const row = box.parentElement;
    if (row === null) throw new Error("the editor box has no row");
    row.getBoundingClientRect = () => new DOMRect(0, 2_000 - window.scrollY, 400, 400);
    const style = box.style;
    const clamping = new Proxy(style, {
      get: (target, property) => {
        const value = Reflect.get(target, property, target);
        return typeof value === "function" ? value.bind(target) : value;
      },
      set: (target, property, value) => {
        Reflect.set(target, property, value, target);
        if (property === "maxHeight") {
          box.scrollTop = 300;
          placeAt(two, 1_600);
        }
        return true;
      },
    });
    Object.defineProperty(box, "style", { configurable: true, get: () => clamping });
    const stop = holdEditorAtBlock(row, undefined);
    stop();
    expect(window.scrollY).toBeGreaterThan(originalTop);
  };
  try {
    expect(await takenAwayAfterBoxTurns([editorClampThenWindow])).toBe("Three");
  } finally {
    window.scrollTo(0, originalTop);
  }
});

test("a control the reader scrolled to where the page's own place-keeping left its box before they scrolled back hands the focus to its named region as its press's commit takes it away", async () => {
  const keeperCorrects: BoxTurn = (box, two) => {
    moveTheBox(box, 300);
    placeAt(two, 700);
  };
  const readerBackToTheSave: BoxTurn = (box, two) => {
    box.scrollTop = 0;
    placeAt(two, 1_900);
  };
  const readerToTheKeepersPlace: BoxTurn = (box, two) => {
    box.scrollTop = 1_200;
    placeAt(two, 700);
  };
  expect(
    await takenAwayAfterBoxTurns([
      readerScrollsTwoAway,
      keeperCorrects,
      readerBackToTheSave,
      readerToTheKeepersPlace,
    ])
  ).toBe("Main content");
});

test("a control the reader scrolled across out of sight after a keeper's correction down its box in the same frame hands the focus to its named region as its press's commit takes it away", async () => {
  const keeperDownReaderAcross: BoxTurn = (box, two) => {
    moveTheBox(box, 900);
    box.scrollLeft = 300;
    twoOffTheLeftEdge(two);
  };
  expect(await takenAwayAfterBoxTurns([keeperDownReaderAcross])).toBe("Main content");
});

test("a control the page's own scroll across its box took out of sight is handed on to the control in sight at its place as its press's commit takes it away", async () => {
  const keeperAcross: BoxTurn = (box, two) => {
    moveTheBox(box, 0, 300);
    twoOffTheLeftEdge(two);
  };
  expect(await takenAwayAfterBoxTurns([keeperAcross])).toBe("Three");
});

test("a control the reader scrolled out of sight back to where the page once left its box hands the focus to its named region as its press's commit takes it away", async () => {
  const pageThenReader: BoxTurn = (box, two) => {
    box.scrollTop = 300;
    moveTheBox(box, -300);
    box.scrollTop = 300;
    placeAt(two, 350);
  };
  const readerBackToTheStart: BoxTurn = (box, two) => {
    box.scrollTop = 0;
    placeAt(two, 650);
  };
  expect(await takenAwayAfterBoxTurns([readerBackToTheStart], { before: pageThenReader })).toBe(
    "Main content"
  );
});

test("an armed press whose commit takes away its container in a dialog, with the fallback out of sight, lands on the dialog's own stop, not the page's main content", async () => {
  withMain(() => {
    const dialog = document.createElement("div");
    dialog.setAttribute("role", "dialog");
    dialog.setAttribute("aria-label", "Search bar");
    document.body.append(dialog);
    try {
      const trigger = windowSelectIn(dialog, -500);
      const fallback = () => trigger;
      const line = armedLineIn(dialog, { fallback, labels: ["Mark all read"] });
      try {
        clickPress(line.button("Mark all read"));
        const recorded = recordMoves();
        try {
          line.redraw({ fallback, labels: [], shown: false });
        } finally {
          recorded.restore();
        }
        expect({ landed: landing(), moves: recorded.moves }).toEqual({
          landed: "Search bar",
          moves: [{ move: "focus", of: "Search bar", options: { preventScroll: true } }],
        });
      } finally {
        line.remove();
      }
    } finally {
      disarm();
      dialog.remove();
    }
  });
});

const ENTERS = {
  "a plain Enter": { key: "Enter" },
  "an input method's Enter at keyCode 229": { ...KEY_CODE_229, key: "Enter" },
  "an input method's Enter marked composing": { ...COMPOSING, key: "Enter" },
} as const;

test("an input method's Enter in a text field, marked composing or at keyCode 229, leaves an armed press live, where a plain Enter ends it", async () => {
  const landed: Record<string, string | null> = {};
  for (const [named, enter] of Object.entries(ENTERS)) {
    landed[named] = await inMain([], async (main) => {
      const field = controlOf("text");
      field.setAttribute("aria-label", "Title");
      main.append(field);
      const line = armedLineIn(main, { labels: LINE });
      try {
        clickPress(line.button("Two"));
        // user-event has no form for this key: it cannot mark a key as an input method's.
        fireEvent.keyDown(field, enter);
        line.redraw({ labels: ["One", "Three"] });
        return landing();
      } finally {
        line.remove();
      }
    });
  }
  expect(landed).toEqual({
    "a plain Enter": "the page",
    "an input method's Enter at keyCode 229": "Three",
    "an input method's Enter marked composing": "Three",
  });
});

test("an input method's Enter, marked composing or at keyCode 229, arms a component's hand-off at its root nowhere, where a plain Enter arms it", async () => {
  const armed: Record<string, boolean> = {};
  await inMain([], async (main) => {
    const host = document.createElement("div");
    main.append(host);
    const view = render(
      createElement(
        "div",
        { onKeyDownCapture: armOnPress },
        createElement("input", { "aria-label": "Name", type: "text" })
      ),
      { container: host }
    );
    try {
      const name = view.getByRole("textbox", { name: "Name" });
      for (const [named, enter] of Object.entries(ENTERS)) {
        disarm();
        name.focus();
        // user-event has no form for this key: it cannot mark a key as an input method's.
        fireEvent.keyDown(name, enter);
        armed[named] = causedByReader(name);
      }
    } finally {
      view.unmount();
      host.remove();
    }
  });
  expect(armed).toEqual({
    "a plain Enter": true,
    "an input method's Enter at keyCode 229": false,
    "an input method's Enter marked composing": false,
  });
});

const LIST_BOX = { bottom: 500, headBottom: 140, top: 100 } as const;

async function landedInBox(
  top: number,
  padding: Readonly<Record<string, string>>,
  left = 10
): Promise<{ above: number; below: number; box: ScrollToOptions[]; window: unknown[] }> {
  const box = document.createElement("div");
  box.style.overflowX = "auto";
  box.style.overflowY = "auto";
  for (const [property, value] of Object.entries(padding)) box.style.setProperty(property, value);
  box.getBoundingClientRect = () =>
    new DOMRect(0, LIST_BOX.top, 400, LIST_BOX.bottom - LIST_BOX.top);
  const head = document.createElement("div");
  head.getBoundingClientRect = () =>
    new DOMRect(0, LIST_BOX.top, 400, LIST_BOX.headBottom - LIST_BOX.top);
  const mark = document.createElement("input");
  mark.type = "checkbox";
  mark.setAttribute("aria-label", "Select CORE-7");
  let markTop = top;
  let markLeft = left;
  mark.getBoundingClientRect = () => new DOMRect(markLeft, markTop, 13, 13);
  box.append(head, mark);
  document.body.append(box);
  const boxMoves: ScrollToOptions[] = [];
  let boxTop = 0;
  let boxLeft = 0;
  Object.defineProperties(box, {
    scrollLeft: {
      configurable: true,
      get: () => boxLeft,
      set: (value: number) => {
        boxMoves.push({ left: value - boxLeft });
        markLeft -= value - boxLeft;
        boxLeft = value;
      },
    },
    scrollTop: {
      configurable: true,
      get: () => boxTop,
      set: (value: number) => {
        boxMoves.push({ top: value - boxTop });
        markTop -= value - boxTop;
        boxTop = value;
      },
    },
  });
  const windowScroll = spyOn(window, "scrollBy").mockImplementation(() => {});
  try {
    expect(landNearest(mark, head)).toBe(true);
    await Promise.resolve();
    const landed = mark.getBoundingClientRect();
    return {
      above: LIST_BOX.bottom - landed.bottom,
      below: landed.top - LIST_BOX.top,
      box: boxMoves,
      window: [...windowScroll.mock.calls],
    };
  } finally {
    windowScroll.mockRestore();
    box.remove();
  }
}

test("a landing that scrolls a box brings its control below the box's own scroll-padding-top, not only below the sticky head", async () => {
  expect(await landedInBox(120, { "scroll-padding-top": "64px" })).toEqual({
    above: 323,
    below: 64,
    box: [{ top: -44 }],
    window: [],
  });
});

test("a landing that scrolls a box brings its control above the box's own scroll-padding-bottom, as a length or a percentage", async () => {
  const landed: Record<string, object> = {};
  for (const padding of ["64px", "16%"]) {
    landed[padding] = await landedInBox(495, { "scroll-padding-bottom": padding });
  }
  const atPadding = { above: 64, below: 323, box: [{ top: 72 }], window: [] };
  expect(landed).toEqual({ "16%": atPadding, "64px": atPadding });
});

test("a landing in a box with no scroll padding brings its control flush below the sticky head or on the box's bottom edge", async () => {
  expect({
    "from above": await landedInBox(120, {}),
    "from below": await landedInBox(495, {}),
  }).toEqual({
    "from above": { above: 347, below: 40, box: [{ top: -20 }], window: [] },
    "from below": { above: 0, below: 387, box: [{ top: 8 }], window: [] },
  });
});

test("a landing on a control already whole in sight inside a box's scroll padding scrolls nothing", async () => {
  const padded = { "scroll-padding-bottom": "64px", "scroll-padding-top": "64px" };
  expect({
    "in the bottom strip": await landedInBox(450, padded),
    "in the top strip": await landedInBox(150, padded),
  }).toEqual({
    "in the bottom strip": { above: 37, below: 350, box: [], window: [] },
    "in the top strip": { above: 337, below: 50, box: [], window: [] },
  });
});

test("a landing on a control the box's right edge cuts scrolls the box across by the cut alone", async () => {
  expect(await landedInBox(200, {}, 395)).toEqual({
    above: 287,
    below: 100,
    box: [{ left: 8 }],
    window: [],
  });
});

function shownAboveFoot(
  top: number,
  { cover = new DOMRect(8, 600, 374, 60), inBox = false } = {}
): { bottom: number; box: ScrollToOptions[]; window: unknown[] } {
  const foot = document.createElement("div");
  foot.getBoundingClientRect = () => cover;
  const box = document.createElement("div");
  box.style.overflowX = "auto";
  box.style.overflowY = "auto";
  box.getBoundingClientRect = () => new DOMRect(0, 100, 400, 600);
  const mark = document.createElement("input");
  mark.type = "checkbox";
  let markTop = top;
  mark.getBoundingClientRect = () => new DOMRect(10, markTop, 13, 13);
  if (inBox) {
    box.append(mark);
    document.body.append(box, foot);
  } else {
    document.body.append(mark, foot);
  }
  const boxMoves: ScrollToOptions[] = [];
  let boxTop = 0;
  Object.defineProperty(box, "scrollTop", {
    configurable: true,
    get: () => boxTop,
    set: (value: number) => {
      boxMoves.push({ top: value - boxTop });
      markTop -= value - boxTop;
      boxTop = value;
    },
  });
  const windowScroll = spyOn(window, "scrollBy").mockImplementation(
    (across?: ScrollToOptions | number, down?: number) => {
      if (typeof across === "number") markTop -= down ?? 0;
    }
  );
  try {
    scrollToNearest(mark, null, undefined, null, foot);
    return {
      bottom: mark.getBoundingClientRect().bottom,
      box: boxMoves,
      window: [...windowScroll.mock.calls],
    };
  } finally {
    windowScroll.mockRestore();
    mark.remove();
    box.remove();
    foot.remove();
  }
}

test("a cover at the bottom edge scrolls the window, or a box it stands over, the least that stands the control's bottom on its top edge, and nothing for a control wholly above it or a cover beside it", () => {
  expect({
    "cut by the cover": shownAboveFoot(595),
    "cut by the cover in a box": shownAboveFoot(595, { inBox: true }),
    "cut by a cover beside it": shownAboveFoot(595, { cover: new DOMRect(200, 600, 100, 60) }),
    "cut by a cover with no box": shownAboveFoot(595, { cover: new DOMRect(0, 0, 0, 0) }),
    "wholly above it": shownAboveFoot(500),
  }).toEqual({
    "cut by the cover": { bottom: 600, box: [], window: [[0, 8]] },
    "cut by the cover in a box": { bottom: 600, box: [{ top: 8 }], window: [] },
    "cut by a cover beside it": { bottom: 608, box: [], window: [] },
    "cut by a cover with no box": { bottom: 608, box: [], window: [] },
    "wholly above it": { bottom: 513, box: [], window: [] },
  });
});

test("a control in a dialog counts as being where the dialog was opened, through a second dialog too", () => {
  document.body.innerHTML = `
    <main><button id="opener"></button></main>
    <div id="first"><button id="in-first"></button></div>
    <div id="second"><button id="in-second"></button></div>
    <div id="third"><button id="in-third"></button></div>`;
  const at = (id: string): Element => {
    const element = document.getElementById(id);
    if (element === null) throw new Error(`no #${id}`);
    return element;
  };
  const page = at("opener").parentElement;
  if (page === null) throw new Error("the opener stands in no page");
  registerDialogOpener(at("first"), () => at("opener"));
  registerDialogOpener(at("second"), () => at("in-first"));
  registerDialogOpener(at("third"), () => at("in-third"));

  expect(controlBehind(page, at("opener"))).toBe(at("opener"));
  expect(controlBehind(page, at("in-first"))).toBe(at("opener"));
  expect(controlBehind(page, at("in-second"))).toBe(at("opener"));
  expect(controlBehind(page, at("in-third"))).toBe(at("in-third"));
  document.body.innerHTML = "";
});
