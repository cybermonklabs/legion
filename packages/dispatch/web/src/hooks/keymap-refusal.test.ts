import { describe, expect, test } from "bun:test";

import { catalogueEntry, KEYMAP_ACTIONS, NO_PERSON_KEYS } from "./keymap-catalogue";
import type { CatalogueEntry, KeySurface } from "./keymap-entry";
import {
  BROWSER_KEYS,
  LIVE_TOGETHER,
  noticeLines,
  type RefusalCatalogue,
  refusalOf,
  SHARED_BY_FOCUS,
  sharedByFocus,
} from "./keymap-refusal";
import { PAGE_KEYS } from "./keymap-table-keys";

const PC = false;
const MAC = true;

function entry(
  scope: CatalogueEntry["scope"],
  id: string,
  label: string,
  keys: readonly string[],
  surface: CatalogueEntry["surface"],
  more: Partial<CatalogueEntry> = {}
): readonly [string, CatalogueEntry] {
  return [`${scope}.${id}`, { id, keys, label, palette: true, scope, surface, ...more }];
}

const PAGES: RefusalCatalogue = Object.fromEntries([
  entry("global", "search-only", "Search", ["/"], "global"),
  entry("global", "create", "Create issue", ["c"], "global"),
  entry("global", "go-inbox", "Go to Inbox", ["g i"], "global"),
  entry("global", "toggle-margin", "Toggle margin", ["Shift+M"], "margin"),
  entry("global", "toggle-details", "Open or close Details", ["Shift+M"], "details"),
  entry("agents", "filter", "Filter agents", ["Shift+F"], "agents"),
  entry("issue", "approve", "Approve", ["a"], "issue"),
  entry("document", "comment", "Comment", ["$mod+Alt+m"], "document"),
  entry("tree", "next", "Next turn", ["j"], "tree"),
  entry("tree", "quote", "Quote", ["Shift+Q"], "tree"),
  entry("issue", "queue", "Open the queue", ["Shift+K"], "issue"),
  entry("board", "move", "Move the card", ["Shift+L"], "board"),
  entry("project", "new-doc", "New document", ["Shift+D"], "project-page"),
  entry("inbox", "option", "Pick an option", [], "inbox", { fixedKeys: ["1", "2"] }),
]);

describe("the real catalogue", () => {
  test("a key another global action holds is refused, and the refusal names it", () => {
    expect(refusalOf("global.go-inbox", ["g i", "c"], NO_PERSON_KEYS)).toEqual({
      kind: "refused",
      message: "c is already the key of Create issue.",
      other: "global.create",
    });
  });

  test("the first press of another action's two presses is refused, and so is a key whose first press another action holds", () => {
    const first = refusalOf("global.go-inbox", ["g"], NO_PERSON_KEYS);
    expect(first.kind).toBe("refused");
    expect(first.kind === "refused" ? first.message : "").toMatch(
      /^g is the first press of g then /
    );
    expect(refusalOf("global.go-inbox", ["c x"], NO_PERSON_KEYS)).toEqual({
      kind: "refused",
      message: "c, Create issue, is the first press of c then x.",
      other: "global.create",
    });
  });

  test("a free key with a modifier is taken with no notice, and each action's default keys pass", () => {
    expect(refusalOf("global.go-inbox", ["g i", "Alt+Shift+9"], NO_PERSON_KEYS)).toEqual({
      kind: "accepted",
      notices: [],
    });
    const refusedDefaults = KEYMAP_ACTIONS.flatMap((action) => {
      const verdict = refusalOf(action, catalogueEntry(action).keys, NO_PERSON_KEYS);
      return verdict.kind === "refused" ? [`${action}: ${verdict.message}`] : [];
    });
    expect(KEYMAP_ACTIONS.length).toBeGreaterThan(0);
    expect(refusedDefaults).toEqual([]);
  });

  test("a key the person moved away from its action is free for another", () => {
    expect(refusalOf("global.go-inbox", ["c"], { "global.create": ["n"] })).toEqual({
      kind: "accepted",
      notices: [],
    });
  });

  test("two actions of one page that apply to different rows share their key, and a third action of the page does not take it", () => {
    for (const [action, key] of [
      ["inbox.reply", "r"],
      ["inbox.change-answer", "r"],
      ["threads.read-pane", "l"],
      ["issue.labels", "l"],
    ] as const) {
      expect(refusalOf(action, [key], NO_PERSON_KEYS)).toEqual({ kind: "accepted", notices: [] });
    }
    expect(refusalOf("inbox.dismiss", ["r"], NO_PERSON_KEYS)).toMatchObject({
      kind: "refused",
      other: "inbox.reply",
    });
    expect(refusalOf("threads.search", ["l"], NO_PERSON_KEYS)).toMatchObject({
      kind: "refused",
      other: "issue.labels",
    });
  });

  test("the ask card's keys and the Inbox's act at the same moment, so a key of the one is refused for the other", () => {
    expect(refusalOf("ask.rewrite", ["j"], NO_PERSON_KEYS)).toEqual({
      kind: "refused",
      message: `j is already the key of ${catalogueEntry("inbox.next").label}.`,
      other: "inbox.next",
    });
    expect(refusalOf("inbox.next", ["b"], NO_PERSON_KEYS)).toMatchObject({
      kind: "refused",
      other: "ask.ask-back",
    });
    expect(refusalOf("threads.next", ["w"], NO_PERSON_KEYS)).toMatchObject({
      kind: "refused",
      other: "ask.original",
    });
  });

  test("a key the List's table holds is refused for the project's own actions, with no action to change first", () => {
    expect(refusalOf("project.toggle-view", ["x"], NO_PERSON_KEYS)).toEqual({
      kind: "refused",
      message: "x is already the key of Select or deselect the focused issue.",
      other: undefined,
    });
    expect(refusalOf("global.create", ["x"], NO_PERSON_KEYS)).toMatchObject({
      kind: "accepted",
      notices: expect.arrayContaining([{ action: "global.create", place: "in a project's lists" }]),
    });
  });

  test("in each pair of places whose keys act at the same moment, a key of the one is refused for the other, and the named default pairs are the only exceptions", () => {
    const together = (one: KeySurface, two: KeySurface) =>
      one === two ||
      LIVE_TOGETHER.some(
        ([first, second]) => (first === one && second === two) || (first === two && second === one)
      );
    const holders = [
      ...KEYMAP_ACTIONS.map((action) => {
        const held = catalogueEntry(action);
        return {
          action: action as string,
          keys: [...held.keys, ...(held.fixedKeys ?? [])],
          surface: held.surface,
        };
      }),
      ...PAGE_KEYS.map(({ id, keys, surface }) => ({ action: id, keys, surface })),
    ];
    const accepted: string[] = [];
    let compared = 0;
    for (const action of KEYMAP_ACTIONS) {
      const entry = catalogueEntry(action);
      if (entry.keys.length === 0 && (entry.fixedKeys?.length ?? 0) > 0) continue;
      for (const holder of holders) {
        if (holder.action === action || !together(entry.surface, holder.surface)) continue;
        if (sharedByFocus(action, holder.action)) continue;
        for (const key of holder.keys) {
          const apart = entry.surface !== holder.surface && /^(Shift\+)?[a-z]$/i.test(key);
          if (apart && (entry.surface === "tree" || holder.surface === "tree")) continue;
          compared += 1;
          if (refusalOf(action, [key], NO_PERSON_KEYS).kind === "accepted") {
            accepted.push(`${action} takes ${key} from ${holder.action}`);
          }
        }
      }
    }
    expect(compared, "the test compared no key").toBeGreaterThan(0);
    expect(accepted).toEqual([]);
    for (const [one, two] of SHARED_BY_FOCUS) {
      const shared = catalogueEntry(one as never).keys.filter((key) =>
        catalogueEntry(two as never).keys.includes(key)
      );
      expect(shared, `${one} and ${two} share a default key`).not.toEqual([]);
    }
  });

  test("the digits, the arrows, Enter, Escape, Tab, Space, Alt+Enter and the browser's keys are refused", () => {
    for (const key of ["1", "Shift+ArrowDown", "Enter", "Escape", "Tab", "Space"]) {
      expect(refusalOf("global.create", [key], NO_PERSON_KEYS, undefined, PC)).toMatchObject({
        kind: "refused",
        message: expect.stringContaining("is not free"),
      });
    }
    expect(refusalOf("global.create", ["Alt+Enter"], NO_PERSON_KEYS)).toMatchObject({
      message: expect.stringContaining("opens the link at the caret"),
    });
    expect(refusalOf("global.create", ["$mod+w"], NO_PERSON_KEYS, undefined, PC)).toEqual({
      kind: "refused",
      message: "Ctrl+w is the browser's own key.",
      other: undefined,
    });
  });

  test("a browser's key with Alt held is free, and with Shift held it stays the browser's", () => {
    for (const isMac of [false, true]) {
      expect(
        refusalOf("global.create", ["$mod+Alt+q"], NO_PERSON_KEYS, undefined, isMac)
      ).toMatchObject({ kind: "accepted" });
    }
    expect(refusalOf("global.create", ["$mod+Shift+t"], NO_PERSON_KEYS, undefined, PC)).toEqual({
      kind: "refused",
      message: "Ctrl+Shift+t is the browser's own key.",
      other: undefined,
    });
  });

  test("an action that works while the reader types refuses the keys a text field takes, but gets its default back", () => {
    for (const key of ["u", "$mod+v", "Backspace"]) {
      expect(refusalOf("global.search", [key], NO_PERSON_KEYS, undefined, PC)).toMatchObject({
        kind: "refused",
        message: expect.stringContaining("would be taken from every text field"),
      });
    }
    expect(refusalOf("global.search", ["Control+e"], NO_PERSON_KEYS, undefined, MAC)).toMatchObject(
      { kind: "refused" }
    );
    expect(refusalOf("global.search", ["Control+e"], NO_PERSON_KEYS, undefined, PC)).toMatchObject({
      message: "Control+e is the browser's own key.",
    });
    expect(refusalOf("global.search", ["$mod+k"], NO_PERSON_KEYS).kind).toBe("accepted");
  });

  test("a key listed twice, one key that starts another of the same action, a key starting with y, and text that names no key are refused", () => {
    expect(refusalOf("global.create", ["Shift+X", "Shift+X"], NO_PERSON_KEYS)).toMatchObject({
      message: "Shift+X is listed twice.",
    });
    expect(refusalOf("global.create", ["x", "x z"], NO_PERSON_KEYS)).toMatchObject({
      message: "x is the first press of x then z, both keys of Create issue.",
    });
    expect(refusalOf("global.create", ["y x"], NO_PERSON_KEYS)).toMatchObject({
      message: "y, Copy the focused link's address, is the first press of y then x.",
    });
    expect(refusalOf("global.create", ["Hyper+x"], NO_PERSON_KEYS)).toMatchObject({
      message: "Hyper+x is not a key.",
    });
  });
});

describe("the pages that draw their keys together", () => {
  test("a page action may take a global action's key, and the section says the global one stops there", () => {
    expect(refusalOf("agents.filter", ["/"], NO_PERSON_KEYS, PAGES)).toEqual({
      kind: "accepted",
      notices: [{ action: "global.search-only", place: "on the Agents page" }],
    });
    expect(refusalOf("global.search-only", ["Shift+F"], NO_PERSON_KEYS, PAGES)).toEqual({
      kind: "accepted",
      notices: [{ action: "global.search-only", place: "on the Agents page" }],
    });
  });

  test("the issue page and its document, and a project with its Board, hold a key once", () => {
    expect(refusalOf("document.comment", ["a"], NO_PERSON_KEYS, PAGES)).toEqual({
      kind: "refused",
      message: "a is already the key of Approve.",
      other: "issue.approve",
    });
    expect(refusalOf("board.move", ["Shift+D"], NO_PERSON_KEYS, PAGES)).toMatchObject({
      other: "project.new-doc",
    });
    expect(refusalOf("agents.filter", ["a"], NO_PERSON_KEYS, PAGES).kind).toBe("accepted");
  });

  test("the margin and Details share a key, as no page draws both, but a global action takes neither", () => {
    expect(refusalOf("global.toggle-margin", ["Shift+M"], NO_PERSON_KEYS, PAGES).kind).toBe(
      "accepted"
    );
    expect(refusalOf("global.create", ["Shift+M"], NO_PERSON_KEYS, PAGES)).toMatchObject({
      kind: "refused",
      other: "global.toggle-margin",
    });
  });

  test("the tree keeps every letter, so a letter the issue page shares with it is free, and a key that is no letter is refused", () => {
    expect(refusalOf("tree.next", ["Shift+K"], NO_PERSON_KEYS, PAGES)).toEqual({
      kind: "accepted",
      notices: [],
    });
    expect(refusalOf("tree.quote", ["$mod+Alt+m"], NO_PERSON_KEYS, PAGES)).toEqual({
      kind: "accepted",
      notices: [],
    });
    expect(refusalOf("issue.queue", ["Alt+j"], { "tree.next": ["Alt+j"] }, PAGES)).toEqual({
      kind: "refused",
      message: "Alt+j is already the key of Next turn.",
      other: "tree.next",
    });
  });

  test("a notice under an action names only the places it stops in, and names another action in full", () => {
    const notices = [
      { action: "global.search-only", place: "in a document" },
      { action: "global.search-only", place: "on the ask card" },
      { action: "agents.filter", place: "on the Agents page" },
    ];
    expect(noticeLines("global.search-only", notices, PAGES)).toEqual([
      "Not in a document or on the ask card.",
      "Filter agents does not work on the Agents page.",
    ]);
  });

  test("an action whose keys are all fixed takes no key", () => {
    expect(refusalOf("inbox.option", ["Shift+O"], NO_PERSON_KEYS, PAGES)).toEqual({
      kind: "refused",
      message: "Pick an option keeps its own keys.",
      other: undefined,
    });
  });
});

describe("the browser's own keys", () => {
  const browsers = (verdict: ReturnType<typeof refusalOf>) =>
    verdict.kind === "refused" && verdict.message.endsWith("is the browser's own key.");
  const otherThan = (action: string) =>
    action === "global.create" ? "global.help" : "global.create";

  test("every key of the browser's table is refused for an action whose default it is not, on a PC and on a Mac", () => {
    for (const isMac of [PC, MAC]) {
      for (const { keys } of BROWSER_KEYS) {
        for (const key of keys) {
          expect(
            browsers(refusalOf("global.create", [key], NO_PERSON_KEYS, undefined, isMac)),
            `${key} on ${isMac ? "a Mac" : "a PC"}`
          ).toBe(true);
        }
      }
    }
    expect(
      browsers(refusalOf("global.create", ["Control+f"], NO_PERSON_KEYS, undefined, MAC))
    ).toBe(false);
    expect(
      browsers(refusalOf("global.create", ["$mod+Shift+f"], NO_PERSON_KEYS, undefined, PC))
    ).toBe(false);
  });

  test("a default of ours that the browser also uses stays with its own action and no other", () => {
    const inTheTable = KEYMAP_ACTIONS.flatMap((action) =>
      catalogueEntry(action)
        .keys.filter((key) =>
          browsers(refusalOf(otherThan(action), [key], NO_PERSON_KEYS, undefined, PC))
        )
        .map((key) => [action, key])
    );
    expect(inTheTable).toEqual([["global.search", "$mod+k"]]);
    for (const [action] of inTheTable) {
      const own = catalogueEntry(action as (typeof KEYMAP_ACTIONS)[number]).keys;
      expect(refusalOf(action as (typeof KEYMAP_ACTIONS)[number], own, NO_PERSON_KEYS).kind).toBe(
        "accepted"
      );
    }
  });
});
