import { afterEach, expect, test } from "bun:test";

import { installResizeObserver } from "../../__tests__/scroll-box";
import {
  ACTIONS_ROOM,
  BUSY_SIZER,
  KEPT_ROOM,
  type KeptRooms,
  keepActionsRoom,
  keptRoomOf,
} from "./tree-actions-room";

const drawn: Element[] = [];

afterEach(() => {
  for (const element of drawn.splice(0)) element.remove();
});

function questionRow(column: "1" | "4", buttons: readonly (readonly [string, string])[] = []) {
  const choices = document.createElement("div");
  choices.getBoundingClientRect = () => new DOMRect(100, 0, 500, 24);
  const slot = document.createElement("span");
  slot.style.gridColumnStart = column;
  const actions = document.createElement("div");
  actions.getBoundingClientRect = () => new DOMRect(546, 0, 154, 24);
  for (const [mark, words] of buttons) {
    const button = document.createElement("button");
    button.setAttribute(mark, "");
    button.textContent = words;
    actions.append(button);
  }
  slot.append(actions);
  document.body.append(choices, slot);
  drawn.push(choices, slot);
  return { actions, choices, slot };
}

function heldRoom(choices: HTMLElement): string {
  return choices.style.getPropertyValue(ACTIONS_ROOM);
}

function keptRoom(rooms: KeptRooms, askId: string): readonly (readonly [string, unknown])[] {
  return Object.entries(keptRoomOf(rooms, askId)?.style ?? {});
}

const LETTER_PX = 7;

function sizedWords(): () => void {
  const original = HTMLSpanElement.prototype.getBoundingClientRect;
  HTMLSpanElement.prototype.getBoundingClientRect = function (this: HTMLSpanElement) {
    if (!this.hasAttribute(BUSY_SIZER)) return original.call(this);
    return new DOMRect(0, 0, (this.textContent ?? "").length * LETTER_PX, 16);
  };
  return () => {
    HTMLSpanElement.prototype.getBoundingClientRect = original;
  };
}

test("the answer of a question answered in a wide tree keeps the room its field kept, after Reply and Answer leave the row and the row lets the field go", async () => {
  const sizes = installResizeObserver();
  try {
    const rooms: KeptRooms = new Map();
    const row = questionRow("4");
    const stop = keepActionsRoom(rooms, "ask-wide", row.slot, row.choices);
    expect(heldRoom(row.choices), "the field keeps the buttons' reach and 8 px").toBe("62px");
    const heard = Promise.withResolvers<void>();
    const after = new MutationObserver(() => heard.resolve());
    after.observe(row.slot, { childList: true });
    row.actions.remove();
    await heard.promise;
    after.disconnect();
    expect(heldRoom(row.choices), "the row heard the buttons leave").toBe("0px");
    stop();
    const kept = keptRoomOf(rooms, "ask-wide");
    expect(kept?.[KEPT_ROOM], "the answer's words carry the mark").toBe("");
    expect(keptRoom(rooms, "ask-wide")).toEqual([[ACTIONS_ROOM, "62px"]]);
    expect(keptRoomOf(rooms, "ask-never-drawn"), "a question whose field was never drawn").toBe(
      undefined
    );
  } finally {
    sizes.restore();
  }
});

test("the answer of a question whose tree turned narrow before it was answered keeps no room", () => {
  const sizes = installResizeObserver();
  try {
    const rooms: KeptRooms = new Map();
    const row = questionRow("4");
    const stop = keepActionsRoom(rooms, "ask-narrowed", row.slot, row.choices);
    expect(keptRoom(rooms, "ask-narrowed")).toEqual([[ACTIONS_ROOM, "62px"]]);
    row.slot.style.gridColumnStart = "1";
    sizes.resize(row.choices);
    expect(heldRoom(row.choices), "a narrow tree draws the buttons above the field").toBe("0px");
    stop();
    expect(keptRoomOf(rooms, "ask-narrowed")).toBe(undefined);
  } finally {
    sizes.restore();
  }
});

test("two views of one ask each keep the room of their own field, and a view drawn after one has gone keeps none of its room", () => {
  const sizes = installResizeObserver();
  try {
    const wide: KeptRooms = new Map();
    const narrow: KeptRooms = new Map();
    const wideRow = questionRow("4");
    const narrowRow = questionRow("1");
    const stopWide = keepActionsRoom(wide, "ask-shared", wideRow.slot, wideRow.choices);
    const stopNarrow = keepActionsRoom(narrow, "ask-shared", narrowRow.slot, narrowRow.choices);
    expect(keptRoom(wide, "ask-shared"), "the wide view's room").toEqual([[ACTIONS_ROOM, "62px"]]);
    expect(keptRoomOf(narrow, "ask-shared"), "the narrow view's room").toBe(undefined);
    sizes.resize(wideRow.choices);
    sizes.resize(narrowRow.choices);
    expect(
      keptRoom(wide, "ask-shared"),
      "the narrow view's measure leaves the wide view's room"
    ).toEqual([[ACTIONS_ROOM, "62px"]]);
    stopWide();
    stopNarrow();

    const fresh: KeptRooms = new Map();
    expect(keptRoomOf(fresh, "ask-shared"), "a view drawn after the wide one went").toBe(undefined);
    expect(keptRoomOf(null, "ask-shared"), "a row drawn outside any tree view").toBe(undefined);
  } finally {
    sizes.restore();
  }
});

test("the field keeps room for the widest busy word of Reply and Answer, and keeps it while a send shows that word", () => {
  const sizes = installResizeObserver();
  const words = sizedWords();
  try {
    const rooms: KeptRooms = new Map();
    const row = questionRow("4", [
      ["data-ask-reply", "Reply"],
      ["data-ask-action", "Answer"],
    ]);
    const stop = keepActionsRoom(rooms, "ask-busy", row.slot, row.choices);
    const answeringGrowth = ("Answering…".length - "Answer".length) * LETTER_PX;
    const sendingGrowth = ("Sending…".length - "Reply".length) * LETTER_PX;
    expect(answeringGrowth, "Answering… outgrows Sending…").toBeGreaterThan(sendingGrowth);
    const room = `${62 + answeringGrowth}px`;
    expect(heldRoom(row.choices), "the buttons' reach, 8 px and the widest busy word").toBe(room);
    expect(row.actions.querySelector(`[${BUSY_SIZER}]`), "the measure leaves no words").toBe(null);

    const answer = row.actions.querySelector<HTMLElement>("[data-ask-action]");
    if (answer === null) throw new Error("the row draws no Answer");
    answer.setAttribute("data-busy", "");
    answer.textContent = "Answering…";
    row.actions.getBoundingClientRect = () => new DOMRect(546 - answeringGrowth, 0, 182, 24);
    sizes.resize(row.choices);
    expect(heldRoom(row.choices), "the room a send runs in").toBe(room);
    stop();
    expect(keptRoom(rooms, "ask-busy")).toEqual([[ACTIONS_ROOM, room]]);
  } finally {
    words();
    sizes.restore();
  }
});
