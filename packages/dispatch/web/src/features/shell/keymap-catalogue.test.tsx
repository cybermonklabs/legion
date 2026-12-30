import { expect, test } from "bun:test";
import { renderHook } from "@testing-library/react";
import type { ReactNode } from "react";

import { appKeymap, createKeymap, KeymapPersonContext, useKeymap } from "./keymap";
import { catalogueEntry, KEYMAP_ACTIONS, keysOfAction } from "./keymap-catalogue";
import { readPersonKeys } from "./keymap-keys";
import { refusalOf } from "./keymap-refusal";

test("Settings refuses a key that another action of the same page holds, or begins with", () => {
  for (const [action, key, other] of [
    ["global.go-inbox", "n i", "inbox.compose"],
    ["global.go-inbox", "Shift+X i", "inbox.select-range"],
    ["global.go-inbox", "Shift+J i", "inbox.next-in-range"],
    ["global.go-inbox", "Shift+K i", "inbox.previous-in-range"],
    ["global.go-inbox", "d i", "global.define"],
    ["issue.title", "t t", "issue.tab-threads"],
  ] as const) {
    expect(refusalOf(action, [key], {}), key).toMatchObject({ kind: "refused", other });
  }
});

test("Settings refuses t v and t o for an action of the new issue page, which registers Activity and Collaborators too", () => {
  expect(refusalOf("issue.tree-cycle", ["t v"], {})).toMatchObject({
    kind: "refused",
    other: "issue.tab-activity",
  });
  expect(refusalOf("issue.tree-cycle", ["t o"], {})).toMatchObject({
    kind: "refused",
    other: "issue.tab-collaborators",
  });
});

test("only the digits, the arrows, Enter, Escape, Tab and Space are keys a person cannot change", () => {
  const fixedPress =
    /^(?:(?:\$mod|Shift|Alt|Control|Meta)\+)*(?:[0-9]|Enter|Escape|Tab|Space|Arrow(?:Down|Left|Right|Up))$/;
  expect(
    KEYMAP_ACTIONS.filter((action) =>
      (catalogueEntry(action).fixedKeys ?? []).some((key) =>
        key
          .trim()
          .split(/\s+/)
          .some((press) => !fixedPress.test(press))
      )
    )
  ).toEqual([]);
  for (const action of [
    "agent-live.close-pane",
    "global.quote",
    "document.define-in-editor",
    "inbox.rewrite-with-instructions",
    "inbox.agree",
  ] as const) {
    expect(refusalOf(action, ["Alt+F9"], {}), action).toMatchObject({ kind: "accepted" });
    expect(refusalOf(action, keysOfAction(action, {}), {}), action).toMatchObject({
      kind: "accepted",
    });
  }
});

test("only two fresh presses complete a two-press key", () => {
  const keymap = createKeymap({ strict: true });
  let runs = 0;
  keymap.register("global", [
    {
      effect: "moves the reader",
      id: "test-chord",
      keys: "x x",
      label: "Test chord",
      run: () => {
        runs += 1;
      },
      suppressRepeat: true,
    },
  ]);
  const press = (repeat = false) => {
    const event = new KeyboardEvent("keydown", {
      cancelable: true,
      code: "KeyX",
      key: "x",
      repeat,
    });
    keymap.handleKeyDown(event);
    return event.defaultPrevented;
  };
  expect(press()).toBe(true);
  expect(press(true)).toBe(true);
  expect(runs).toBe(0);
  expect(press()).toBe(true);
  expect(runs).toBe(1);
});

test("holding the second press of a two-press key runs no action of that press alone", () => {
  const ran: string[] = [];
  const wrapper = ({ children }: { children: ReactNode }) => (
    <KeymapPersonContext.Provider
      value={{ login: "alice", personKeys: { "board.next": ["u Shift+L"] }, update: () => {} }}
    >
      {children}
    </KeymapPersonContext.Provider>
  );
  const hook = renderHook(
    () =>
      useKeymap("global", [
        { action: "board.next", effect: "moves the reader", run: () => ran.push("next") },
        { action: "board.move-next", effect: "moves nothing", run: () => ran.push("move-next") },
      ]),
    { wrapper }
  );
  const press = (key: string, code: string, given: { repeat?: boolean; shiftKey?: boolean }) => {
    const event = new KeyboardEvent("keydown", { cancelable: true, code, key, ...given });
    appKeymap.handleKeyDown(event);
    return event.defaultPrevented;
  };
  try {
    expect(press("u", "KeyU", {})).toBe(true);
    expect(press("L", "KeyL", { shiftKey: true })).toBe(true);
    expect(ran).toEqual(["next"]);
    expect(press("L", "KeyL", { repeat: true, shiftKey: true })).toBe(true);
    expect(press("L", "KeyL", { repeat: true, shiftKey: true })).toBe(true);
    expect(ran).toEqual(["next"]);
    expect(press("L", "KeyL", { shiftKey: true })).toBe(true);
    expect(ran).toEqual(["next", "move-next"]);
  } finally {
    hook.unmount();
  }
});

test("rejecting an old shortcut cannot restore a conflicting default", () => {
  const stored = readPersonKeys('{"global.create":["Alt+Enter"],"global.go-inbox":["c"]}');
  expect(keysOfAction("global.create", stored)).toEqual(["c"]);
  expect(keysOfAction("global.go-inbox", stored)).toEqual(["g i"]);
});

test("a saved key of an action Settings offers no change for is dropped as it loads", () => {
  const waiting = KEYMAP_ACTIONS.find((action) => catalogueEntry(action).waiting === true);
  if (waiting === undefined) throw new Error("the catalogue holds no waiting action");
  const stored = readPersonKeys(
    JSON.stringify({
      [waiting]: ["Alt+F9"],
      "global.create": ["Alt+F8"],
      "issue.tree-edit": ["F6"],
    })
  );
  expect(stored).toEqual({ "global.create": ["Alt+F8"] });
});

test("a legitimate saved transfer between two global actions survives serialization order", () => {
  const stored = readPersonKeys('{"global.go-inbox":["c"],"global.create":["Alt+F7"]}');
  expect(keysOfAction("global.create", stored)).toEqual(["Alt+F7"]);
  expect(keysOfAction("global.go-inbox", stored)).toEqual(["c"]);
});

test("a second shortcut keeps an action in the command bar", () => {
  const wrapper = ({ children }: { children: ReactNode }) => (
    <KeymapPersonContext.Provider
      value={{
        login: "alice",
        personKeys: { "global.go-inbox": ["g i", "Alt+Shift+I"] },
        update: () => {},
      }}
    >
      {children}
    </KeymapPersonContext.Provider>
  );
  const hook = renderHook(
    () =>
      useKeymap("global", [
        {
          action: "global.go-inbox",
          effect: "moves the reader",
          run: () => {},
        },
      ]),
    { wrapper }
  );
  try {
    expect(appKeymap.actions().find(({ id }) => id === "go-inbox")?.keys).toEqual([
      "g i",
      "Alt+Shift+I",
    ]);
  } finally {
    hook.unmount();
  }
});

test("a held key runs each action of the Conversation tab's tree again, as each of the tree's keys did before the catalogue held them", () => {
  const tree = KEYMAP_ACTIONS.filter((action) => catalogueEntry(action).scope === "tree");
  expect(tree, "the tree's actions").toHaveLength(13);
  const ran: string[] = [];
  const hook = renderHook(() =>
    useKeymap(
      "tree",
      tree.map((action) => ({
        action,
        effect: "moves nothing" as const,
        run: () => ran.push(action),
      }))
    )
  );
  const leave = appKeymap.pushScope("tree");
  try {
    const held = tree.filter((action) => {
      const { fixedKeys = [], keys } = catalogueEntry(action);
      const key = [...keys, ...fixedKeys].find((each) => !each.includes("$mod"));
      if (key === undefined) throw new Error(`${action} has no key without $mod`);
      ran.length = 0;
      for (const repeat of [false, true, true]) {
        appKeymap.handleKeyDown(new KeyboardEvent("keydown", { cancelable: true, key, repeat }));
      }
      return ran.length === 3 && ran.every((each) => each === action);
    });
    expect(held).toEqual(tree);
  } finally {
    leave();
    hook.unmount();
  }
});

test("a key the Conversation tab's tree and the issue page both hold is accepted with the notice that the issue page's action does not work in the tree where the tree's action applies, but a letter both hold gives none", () => {
  const titleNotice =
    "Edit the title does not work on the Conversation tab's tree when Zoom into the row applies.";
  expect(refusalOf("tree.zoom-in", ["F8"], { "issue.title": ["F8"] })).toEqual({
    kind: "accepted",
    notices: [titleNotice],
  });
  expect(refusalOf("issue.title", ["F8"], { "tree.zoom-in": ["F8"] })).toEqual({
    kind: "accepted",
    notices: [titleNotice],
  });
  expect(refusalOf("tree.first", ["Alt+F9"], { "issue.tab-artifacts": ["Alt+F9"] })).toEqual({
    kind: "accepted",
    notices: ["Artifacts tab does not work on the Conversation tab's tree when First row applies."],
  });
  // In the tree its letters fallback keeps every letter, with or without Shift, so an issue
  // page's letter never works there, whichever key the tree's action has.
  for (const [action, key, personKeys] of [
    ["tree.edit", "e", {}],
    ["issue.title", "e", {}],
    ["tree.accept", "Shift+P", {}],
    ["issue.title", "x", { "tree.edit": ["x"] }],
  ] as const) {
    expect(refusalOf(action, [key], personKeys), `${action} on ${key}`).toEqual({
      kind: "accepted",
      notices: [],
    });
  }
});

test("no default key gets the notice that an action does not work in the Conversation tab's tree: Next open question leaves q to Quote while words are selected", () => {
  expect(refusalOf("global.quote", ["q"], {})).toEqual({ kind: "accepted", notices: [] });
  expect(refusalOf("tree.next-question", ["q"], {})).toEqual({ kind: "accepted", notices: [] });
  const withKeys = KEYMAP_ACTIONS.filter((action) => catalogueEntry(action).keys.length > 0);
  expect(
    withKeys.filter((action) => action.startsWith("tree.")),
    "the tree's actions"
  ).toHaveLength(13);
  const told = withKeys.flatMap((action) => {
    const verdict = refusalOf(action, catalogueEntry(action).keys, {});
    return verdict.kind === "accepted"
      ? verdict.notices
          .filter((notice) => notice.includes("the Conversation tab's tree"))
          .map((notice) => `${action}: ${notice}`)
      : [];
  });
  expect(told).toEqual([]);
});
