import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { render } from "@testing-library/react";
import { type ReactNode, useLayoutEffect } from "react";

import { withoutComments } from "../../theme/css-source";
import { ISSUE_PAGE_DRAWN_ATTRIBUTE, useIssuePageDrawn } from "./issue-page-drawn";

const styles = withoutComments(
  readFileSync(join(import.meta.dir, "..", "..", "styles.css"), "utf8")
);

/** A compound selector for the document element or the body that holds a `:has()`. */
const HAS_FROM_THE_TOP = /(?<![^\s,>+~])(?:html|body|:root)(?![\w-])[^\s,{>+~]*:has\(/gm;

// A rule that reaches past the new page's own element to the document reads the attribute the page
// sets on the document element while it is drawn, and no rule searches the document for an
// element from the top of it: under `html:has()`, `:root:has()` or `body:has()`, each change under
// the document, a keystroke in a writing box among them, has the browser search the whole document
// again.
test("the rules on the whole document read the new page's document attribute, and none searches from html, :root or body with :has()", () => {
  expect(styles.match(HAS_FROM_THE_TOP) ?? []).toEqual([]);
  expect(styles).toContain(`html[${ISSUE_PAGE_DRAWN_ATTRIBUTE}]`);
});

function Page({ children }: { children?: ReactNode }): ReactNode {
  useIssuePageDrawn();
  return children;
}

/** A descendant that measures in its layout effect, as the page's writing box fits itself. */
function Measures({ seen }: { seen: boolean[] }): null {
  useLayoutEffect(() => {
    seen.push(document.documentElement.hasAttribute(ISSUE_PAGE_DRAWN_ATTRIBUTE));
  }, [seen]);
  return null;
}

// The page's own descendants measure in their layout effects, which run before their ancestors':
// the writing box's first fit among them, under the coarse floors the attribute turns on. So the
// attribute stands by then, on the page's first mount. One page that takes another's place in a
// commit leaves it on, and the last one taken away takes it off.
test("the document element carries the attribute in the page's descendants' layout effects as it first mounts, and loses it with the last page", () => {
  const root = document.documentElement;
  const seen: boolean[] = [];
  const view = render(
    <Page key="first">
      <Measures seen={seen} />
    </Page>
  );
  try {
    expect(seen).toEqual([true]);
    view.rerender(
      <Page key="second">
        <Measures seen={seen} />
      </Page>
    );
    expect(seen).toEqual([true, true]);
    expect(root.hasAttribute(ISSUE_PAGE_DRAWN_ATTRIBUTE)).toBe(true);
  } finally {
    view.unmount();
  }
  expect(root.hasAttribute(ISSUE_PAGE_DRAWN_ATTRIBUTE)).toBe(false);
});
