import { expect, test } from "bun:test";

import { asksForDocument, type RowsBesidePane, rowPaneKeys } from "./row-pane-keys";

const NOTHING = { run: () => {}, when: () => false };

function rows(documentAddress: string | undefined): {
  readonly keys: ReturnType<typeof rowPaneKeys>;
  readonly went: [string, unknown][];
} {
  const went: [string, unknown][] = [];
  const page: RowsBesidePane = {
    acts: {
      back: NOTHING,
      leaveReading: NOTHING,
      leaveSearch: NOTHING,
      readPane: NOTHING,
      search: NOTHING,
    },
    backFromText: false,
    copyControl: "[data-copy]",
    copyOpensRow: () => false,
    documentAddress: () => documentAddress,
    focusInList: () => true,
    focusedRow: () => null,
    hand: () => null,
    hasRows: () => true,
    navigate: (address, state) => {
      went.push([address, state]);
    },
    noteScroll: () => {},
    openRow: () => {},
    opensRow: () => false,
    reply: { box: "textarea", opensRow: false, takes: () => false },
    scroller: () => null,
    searchLabel: "Search",
    showsRow: true,
    step: () => {},
  };
  return { keys: rowPaneKeys(page), went };
}

test("o goes to the row's document address and tells the page there that the reader asked for the document, and a Back, a link or a pasted address asks for nothing", () => {
  const address = "/issues/CORE-1/ask/ask-1";
  const { keys, went } = rows(address);
  expect(keys.open.when?.()).toBe(true);
  keys.open.run(new KeyboardEvent("keydown", { key: "o" }));
  expect(went.map(([to]) => to)).toEqual([address]);
  expect(asksForDocument(went[0]?.[1])).toBe(true);
  for (const state of [null, undefined, {}, { inDocument: "yes" }, { documentQuote: true }]) {
    expect(asksForDocument(state), JSON.stringify(state) ?? "undefined").toBe(false);
  }
});

test("o on a row in no document and with no page of its own is not offered and goes nowhere", () => {
  const { keys, went } = rows(undefined);
  expect(keys.open.when?.()).toBe(false);
  expect(went).toEqual([]);
});
