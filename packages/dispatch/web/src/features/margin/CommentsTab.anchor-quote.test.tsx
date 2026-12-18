import { beforeAll, expect, test } from "bun:test";
import {
  createDisplaySchema,
  documentFromJSON,
  quoteAnchor,
  type Schema,
} from "@legion/proof-editor/display";
import { QueryClient } from "@tanstack/react-query";
import { render } from "@testing-library/react";

import {
  READING_MATH_CLOSED_QUOTE,
  READING_MATH_LINE,
  READING_MATH_LINE_TREE,
  READING_MATH_LINE_WORDS,
  READING_MATH_TEXT,
  READING_MATH_TEXT_TREE,
} from "../../__tests__/reading-math";
import type { ComposerAnchor } from "../conversation/composer-model";
import { unsentDraftsOf } from "../conversation/unsent-drafts";
import { MarginKeptDrafts } from "./CommentsTab";

let schema: Schema;
beforeAll(async () => {
  schema = await createDisplaySchema();
});

for (const [nodeType, tree] of [
  ["native-math", READING_MATH_LINE_TREE],
  ["literal-text", READING_MATH_TEXT_TREE],
] as const) {
  for (const selection of ["editable", "closed"] as const) {
    test(`anchor-quote: the margin kept draft shows the ${nodeType} ${selection}-selection quote as characters`, () => {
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
      const store = unsentDraftsOf(new QueryClient());
      const name = "margin-kept-quote";
      store.signedIn("alice");
      store.keepAway(name, {
        anchor,
        draft: { body: READING_MATH_TEXT, replacement: "" },
        owner: { issueKey: "CORE-1", kind: "issue" },
        replyTo: null,
      });
      function StoredOffers() {
        const drafts = store.useAway(name).filter((away) => away.anchor !== undefined);
        return <MarginKeptDrafts drafts={drafts} hidden={false} onDiscard={() => {}} />;
      }
      const view = render(<StoredOffers />);
      try {
        const lead = view.container.querySelector('[role="status"] > p');
        expect(lead?.textContent?.match(/“(.*)”/s)?.[1]).toBe(expected);
        expect(lead?.querySelector("[data-math]")).toBeNull();
      } finally {
        view.unmount();
        store.signedOut("alice");
      }
    });
  }
}
