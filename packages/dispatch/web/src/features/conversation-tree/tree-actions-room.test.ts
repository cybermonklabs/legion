import { afterEach, expect, test } from "bun:test";

import { installResizeObserver } from "../../__tests__/scroll-box";
import { ACTIONS_ROOM, KEPT_ROOM, keepActionsRoom, keptRoomOf } from "./tree-actions-room";

const drawn: Element[] = [];

afterEach(() => {
  for (const element of drawn.splice(0)) element.remove();
});

function questionRow(column: "1" | "4") {
  const choices = document.createElement("div");
  choices.getBoundingClientRect = () => new DOMRect(100, 0, 500, 24);
  const slot = document.createElement("span");
  slot.style.gridColumnStart = column;
  const actions = document.createElement("div");
  actions.getBoundingClientRect = () => new DOMRect(546, 0, 154, 24);
  slot.append(actions);
  document.body.append(choices, slot);
  drawn.push(choices, slot);
  return { actions, choices, slot };
}

function heldRoom(choices: HTMLElement): string {
  return choices.style.getPropertyValue(ACTIONS_ROOM);
}

test("the answer of a question answered in a wide tree keeps the room its field kept, after Reply and Answer leave the row and the row lets the field go", async () => {
  const sizes = installResizeObserver();
  try {
    const row = questionRow("4");
    const stop = keepActionsRoom("ask-wide", row.slot, row.choices);
    expect(heldRoom(row.choices), "the field keeps the buttons' reach and 8 px").toBe("62px");
    const heard = Promise.withResolvers<void>();
    const after = new MutationObserver(() => heard.resolve());
    after.observe(row.slot, { childList: true });
    row.actions.remove();
    await heard.promise;
    after.disconnect();
    expect(heldRoom(row.choices), "the row heard the buttons leave").toBe("0px");
    stop();
    const kept = keptRoomOf("ask-wide");
    expect(kept?.[KEPT_ROOM], "the answer's words carry the mark").toBe("");
    expect(Object.entries(kept?.style ?? {})).toEqual([[ACTIONS_ROOM, "62px"]]);
    expect(keptRoomOf("ask-never-drawn"), "a question whose field was never drawn").toBe(undefined);
  } finally {
    sizes.restore();
  }
});

test("the answer of a question whose tree turned narrow before it was answered keeps no room", () => {
  const sizes = installResizeObserver();
  try {
    const row = questionRow("4");
    const stop = keepActionsRoom("ask-narrowed", row.slot, row.choices);
    expect(Object.entries(keptRoomOf("ask-narrowed")?.style ?? {})).toEqual([
      [ACTIONS_ROOM, "62px"],
    ]);
    row.slot.style.gridColumnStart = "1";
    sizes.resize(row.choices);
    expect(heldRoom(row.choices), "a narrow tree draws the buttons above the field").toBe("0px");
    stop();
    expect(keptRoomOf("ask-narrowed")).toBe(undefined);
  } finally {
    sizes.restore();
  }
});
