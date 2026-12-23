import { expect, test } from "bun:test";
import { render } from "@testing-library/react";
import { type ReactNode, useLayoutEffect } from "react";

import { ISSUE_PAGE_DRAWN_ATTRIBUTE, useIssuePageDrawn } from "./issue-page-drawn";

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
