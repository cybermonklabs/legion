import { expect, test } from "bun:test";
import { render } from "@testing-library/react";
import { type ReactNode, useLayoutEffect } from "react";

import { type HoldsTreeRow, TreeRowWordsHeld, useHoldsTreeRow } from "./tree-row-words";

type Paint = (address: string, held: boolean, holds: HoldsTreeRow) => void;

function Painted({ address, onPaint }: { address: string; onPaint: Paint }): ReactNode {
  const holds = useHoldsTreeRow();
  useLayoutEffect(() => {
    if (holds !== undefined) onPaint(address, holds(address), holds);
  }, [address, holds, onPaint]);
  return null;
}

function painter(): { readonly onPaint: Paint; readonly paints: string[] } {
  const paints: string[] = [];
  const onPaint: Paint = (address, held) => {
    paints.push(`${address}:${held ? "held" : "not held"}`);
  };
  return { onPaint, paints };
}

const RULE = "requirement/0195f3a4-7b2c-7d10-9a3e-5c1d2e3f4a5b";
const OTHER = "requirement/5f0d2c1b-7a6e-4c39-9b84-1e2d3c4b5a69";

test("a text that asked about a row paints again when the row arrives and when it goes", () => {
  const { onPaint, paints } = painter();
  const drawn = (words: ReadonlyMap<string, string>) => (
    <TreeRowWordsHeld words={words}>
      <Painted address={RULE} onPaint={onPaint} />
    </TreeRowWordsHeld>
  );
  const view = render(drawn(new Map()));
  try {
    view.rerender(drawn(new Map([[RULE, "The rule"]])));
    view.rerender(drawn(new Map()));
    expect(paints).toEqual([`${RULE}:not held`, `${RULE}:held`, `${RULE}:not held`]);
  } finally {
    view.unmount();
  }
});

test("new words for rows the text never asked about, equal words and the same words paint the text no more", () => {
  const { onPaint, paints } = painter();
  const words = new Map([[RULE, "The rule"]]);
  const drawn = (held: ReadonlyMap<string, string>) => (
    <TreeRowWordsHeld words={held}>
      <Painted address={RULE} onPaint={onPaint} />
    </TreeRowWordsHeld>
  );
  const view = render(drawn(words));
  try {
    view.rerender(drawn(words));
    view.rerender(drawn(new Map([[RULE, "The rule"]])));
    view.rerender(
      drawn(
        new Map([
          [RULE, "The rule"],
          [OTHER, "The other rule"],
        ])
      )
    );
    view.rerender(drawn(new Map([[RULE, "The rule, reworded"]])));
    expect(paints).toEqual([`${RULE}:held`]);
  } finally {
    view.unmount();
  }
});

test("a text painted in the commit that brings new words reads the new words", () => {
  const { onPaint, paints } = painter();
  const view = render(<TreeRowWordsHeld words={new Map()}>{null}</TreeRowWordsHeld>);
  try {
    view.rerender(
      <TreeRowWordsHeld words={new Map([[RULE, "The rule"]])}>
        <Painted address={RULE} onPaint={onPaint} />
      </TreeRowWordsHeld>
    );
    view.rerender(
      <TreeRowWordsHeld
        words={
          new Map([
            [RULE, "The rule"],
            [OTHER, "The other rule"],
          ])
        }
      >
        <Painted address={RULE} onPaint={onPaint} />
        <Painted address={OTHER} onPaint={onPaint} />
      </TreeRowWordsHeld>
    );
    expect(paints).toEqual([`${RULE}:held`, `${OTHER}:held`]);
  } finally {
    view.unmount();
  }
});
