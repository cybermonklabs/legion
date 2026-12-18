import { expect, test } from "bun:test";
import { render } from "@testing-library/react";

import { READING_MATH_LINE, READING_MATH_LINE_WORDS } from "../../__tests__/reading-math";
import { AskAnchorHeader } from "./AskAnchorLink";
import { openAsk } from "./ask-body-fixture";

for (const [nodeType, quote] of [
  ["native-math", READING_MATH_LINE_WORDS],
  ["literal-text", READING_MATH_LINE],
] as const) {
  test(`anchor-quote: the ask header shows the ${nodeType} quote as characters`, () => {
    const ask = openAsk({
      anchor: {
        artifact_id: "spec",
        block_id: "p1",
        mark_id: "mark-1",
        orphaned: false,
        quote,
        version: 1,
      },
    });
    const view = render(<AskAnchorHeader ask={ask} inBlock={false} tone="surface" />);
    try {
      const shown = view.container.querySelector("blockquote");
      expect(shown?.textContent).toBe(quote);
      expect(shown?.querySelector("[data-math]")).toBeNull();
    } finally {
      view.unmount();
    }
  });
}
