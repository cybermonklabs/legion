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

const HAS_FROM_THE_TOP = /(?<![^\s,>+~])(?:html|body|:root)(?![\w-])[^\s,{>+~]*:has\(/gm;

test("the rules on the whole document read the new page's document attribute, and none searches from html, :root or body with :has()", () => {
  expect(styles.match(HAS_FROM_THE_TOP) ?? []).toEqual([]);
  expect(styles).toContain(`html[${ISSUE_PAGE_DRAWN_ATTRIBUTE}]`);
});

function Page({ children }: { children?: ReactNode }): ReactNode {
  useIssuePageDrawn();
  return children;
}

function Measures({ seen }: { seen: boolean[] }): null {
  useLayoutEffect(() => {
    seen.push(document.documentElement.hasAttribute(ISSUE_PAGE_DRAWN_ATTRIBUTE));
  }, [seen]);
  return null;
}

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
