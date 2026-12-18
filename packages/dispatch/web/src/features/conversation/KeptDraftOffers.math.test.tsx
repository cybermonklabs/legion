import { beforeAll, expect, test } from "bun:test";
import {
  createDisplaySchema,
  documentFromJSON,
  quoteAnchor,
  type Schema,
} from "@legion/proof-editor/display";
import { render } from "@testing-library/react";

import {
  READING_MATH_CLOSED_QUOTE,
  READING_MATH_LINE,
  READING_MATH_LINE_TREE,
  READING_MATH_LINE_WORDS,
  READING_MATH_TEXT,
  READING_MATH_TEXT_TREE,
} from "../../__tests__/reading-math";
import type { ComposerAnchor } from "./composer-model";
import { KeptDraftOffers } from "./KeptDraftOffers";
import { keptForOtherWords, type OfferedDraft } from "./useKeptDrafts";

let schema: Schema;
beforeAll(async () => {
  schema = await createDisplaySchema();
});

function drawOffer(anchor: ComposerAnchor) {
  const offered: OfferedDraft = {
    anchor,
    draft: { body: READING_MATH_TEXT, replacement: READING_MATH_TEXT },
    drop: () => {},
    kind: "suggestion",
    note: undefined,
    owner: { issueKey: "CORE-1", kind: "issue" },
    replyTo: null,
    take: () => {},
  };
  const kept = keptForOtherWords(
    [offered],
    { artifact: "spec", mark_id: "other-selection", quote: "Other words." },
    null
  );
  if (kept === undefined) throw new Error("The earlier selection's draft was not offered.");
  return render(
    <KeptDraftOffers
      changed={undefined}
      gone={[]}
      goneTakes="here"
      kind="suggestion"
      offered={{ ...offered, ...kept }}
      onDiscardChanged={() => {}}
      onDropGone={() => {}}
      onDropOffered={() => {}}
      onTakeChanged={undefined}
      onTakeGone={() => {}}
      onTakeOffered={() => {}}
    />
  );
}

test("kept-draft: the draft and replacement keep all three formula forms as characters", () => {
  const view = drawOffer({ artifact: "spec", mark_id: "mark-1", quote: "A passage." });
  try {
    expect(
      [...view.container.querySelectorAll("blockquote")].map((quote) => quote.textContent)
    ).toEqual([READING_MATH_TEXT, READING_MATH_TEXT]);
    expect(view.container.querySelector("[data-math]")).toBeNull();
  } finally {
    view.unmount();
  }
});

for (const [nodeType, tree] of [
  ["native-math", READING_MATH_LINE_TREE],
  ["literal-text", READING_MATH_TEXT_TREE],
] as const) {
  for (const selection of ["editable", "closed"] as const) {
    test(`anchor-quote: a kept draft shows the ${nodeType} ${selection}-selection quote as characters`, () => {
      const doc = documentFromJSON(schema, tree);
      const expected =
        nodeType === "literal-text"
          ? READING_MATH_LINE
          : selection === "editable"
            ? READING_MATH_LINE_WORDS
            : READING_MATH_CLOSED_QUOTE;
      const selected =
        selection === "closed"
          ? quoteAnchor(doc, 1, 21)
          : { quote: doc.textBetween(1, 21, "\n", "\n") };
      expect(selected?.quote).toBe(expected);
      if (selected === undefined) throw new Error("The selection produced no quote.");
      const anchor: ComposerAnchor =
        "occurrence" in selected
          ? { artifact: "spec", ...selected }
          : { artifact: "spec", mark_id: "mark-1", quote: selected.quote };
      const view = drawOffer(anchor);
      try {
        const lead = view.container.querySelector('[role="status"] > p');
        expect(lead?.textContent?.match(/“(.*)”/s)?.[1]).toBe(expected);
        expect(lead?.querySelector("[data-math]")).toBeNull();
      } finally {
        view.unmount();
      }
    });
  }
}
