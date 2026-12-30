import { expect, test } from "bun:test";
import { renderHook } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { MarginSlotProvider } from "../issue-page/margin-slot";
import { DESKTOP_WIDTH, stubViewport } from "../margin/margin-fixture";
import { useMarginLayout } from "../margin/useMarginLayout";

function draws(viewport: number, path: string): boolean {
  const restoreViewport = stubViewport(viewport);
  const wrapper = ({ children }: { children: ReactNode }) => (
    <MemoryRouter initialEntries={[path]}>
      <MarginSlotProvider drawer={undefined}>{children}</MarginSlotProvider>
    </MemoryRouter>
  );
  const hook = renderHook(() => useMarginLayout({}).draws, { wrapper });
  try {
    return hook.result.current;
  } finally {
    hook.unmount();
    restoreViewport();
  }
}

const ROUTES = [
  ["the Inbox", "/"],
  ["Settings", "/settings"],
  ["the agents", "/agents"],
  ["a project's issue list", "/projects/CORE/issues"],
  ["a person", "/people/alice"],
  ["an issue", "/issues/CORE-1"],
  ["an issue's dashboard", "/issues/CORE-1/dashboard"],
  ["an issue's conversation", "/issues/CORE-1/conversation"],
  ["a project document", "/projects/CORE/documents/design-language"],
  ["the conversation tree", "/issues/CORE-1/conversation?conversation=tree"],
] as const;

test("below the compact width the margin is drawn on every route but the conversation tree, as before on the rest", () => {
  for (const viewport of [390, 1024]) {
    expect(ROUTES.map(([name, path]) => [name, draws(viewport, path)])).toEqual(
      ROUTES.map(([name]) => [name, name !== "the conversation tree"])
    );
  }
});

test("at a desktop width the margin is drawn only on issue and document routes, and not on the conversation tree", () => {
  const drawn: readonly string[] = [
    "an issue",
    "an issue's dashboard",
    "an issue's conversation",
    "a project document",
  ];
  expect(ROUTES.map(([name, path]) => [name, draws(DESKTOP_WIDTH, path)])).toEqual(
    ROUTES.map(([name]) => [name, drawn.includes(name)])
  );
});
