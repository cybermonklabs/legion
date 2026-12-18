import { beforeAll, expect, test } from "bun:test";
import {
  createDisplaySchema,
  documentFromJSON,
  quoteAnchor,
  type Schema,
} from "@legion/proof-editor/display";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import {
  READING_MATH_CLOSED_QUOTE,
  READING_MATH_LINE,
  READING_MATH_LINE_TREE,
  READING_MATH_LINE_WORDS,
  READING_MATH_TEXT_TREE,
} from "../../__tests__/reading-math";
import { MentionComposer } from "./MentionComposer";

let schema: Schema;
beforeAll(async () => {
  schema = await createDisplaySchema();
});

for (const [nodeType, tree, expected] of [
  ["native-math", READING_MATH_LINE_TREE, READING_MATH_LINE_WORDS],
  ["literal-text", READING_MATH_TEXT_TREE, READING_MATH_LINE],
] as const) {
  test(`anchor-quote: the composer shows the ${nodeType} selection quote as characters`, () => {
    const doc = documentFromJSON(schema, tree);
    const quote = doc.textBetween(1, 21, "\n", "\n");
    expect(quote).toBe(expected);
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
    const view = render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <MentionComposer
            agents={[]}
            anchor={{ artifact: "spec", mark_id: "mark-1", quote }}
            box="margin-composer"
            onClose={() => {}}
            onSent={() => {}}
            owner={{ issueKey: "CORE-1", kind: "issue" }}
          />
        </QueryClientProvider>
      </MemoryRouter>
    );
    try {
      const shown = view.container.querySelector("blockquote");
      expect(shown?.textContent).toBe(expected);
      expect(shown?.querySelector("[data-math]")).toBeNull();
    } finally {
      view.unmount();
    }
  });

  test(`anchor-quote: the closed composer shows the ${nodeType} selection quote as characters`, () => {
    const doc = documentFromJSON(schema, tree);
    const anchor = quoteAnchor(doc, 1, 21);
    const closedExpected =
      nodeType === "native-math" ? READING_MATH_CLOSED_QUOTE : READING_MATH_LINE;
    expect(anchor).toEqual({ occurrence: 0, quote: closedExpected });
    if (anchor === undefined) throw new Error("The selection produced no anchor quote.");
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
    const view = render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <MentionComposer
            agents={[]}
            anchor={{ artifact: "spec", ...anchor }}
            box="margin-composer"
            closed
            onClose={() => {}}
            onSent={() => {}}
            owner={{ issueKey: "CORE-1", kind: "issue" }}
          />
        </QueryClientProvider>
      </MemoryRouter>
    );
    try {
      const shown = view.container.querySelector("blockquote");
      expect(shown?.textContent).toBe(closedExpected);
      expect(shown?.querySelector("[data-math]")).toBeNull();
    } finally {
      view.unmount();
    }
  });
}
