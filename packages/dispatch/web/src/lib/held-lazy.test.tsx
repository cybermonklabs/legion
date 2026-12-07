import { expect, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import { lazy, type ReactNode, Suspense } from "react";

import { heldLazy, isHeldLazy } from "./held-lazy";

/** The component each row loads: a line naming what it was handed. */
function Line({ name }: { name: string }): ReactNode {
  return <p>{name}</p>;
}

/** `Line` as its module answers it. */
const LINE_MODULE = { default: Line };

/** `node` under a boundary whose fallback says it is loading. */
function suspended(node: ReactNode): ReactNode {
  return <Suspense fallback={<p>Loading</p>}>{node}</Suspense>;
}

// The entry starts the module of a page, and of the margin beside it, before the shell draws
// either (`app.tsx`, `preloadRouteChunk`). Once it has arrived, the mount draws it in the commit
// that mounts it: `lazy` would commit its fallback first, and a boundary that suspended draws on
// a retry of its own, apart from the page beside it.
test("a component whose module has arrived draws in the commit that mounts it", async () => {
  let loads = 0;
  const Loaded = heldLazy(async () => {
    loads += 1;
    return LINE_MODULE;
  });
  await Loaded.load();
  const view = render(suspended(<Loaded name="The page" />));
  try {
    expect(view.container.textContent).toBe("The page");
    expect(loads, "the mount asked for the module again").toBe(1);
  } finally {
    view.unmount();
  }
});

// A mount that finds the module still out suspends, as `lazy` does, and is the same mount once
// the module arrives: a later render that finds the module held keeps the component it began
// with, which a component of another type in its place would mount again.
test("a component whose module is still out suspends until it arrives, and stays the same mount after", async () => {
  const module = Promise.withResolvers<typeof LINE_MODULE>();
  let loads = 0;
  const Loaded = heldLazy(() => {
    loads += 1;
    return module.promise;
  });
  const view = render(suspended(<Loaded name="The page" />));
  try {
    expect(view.container.textContent).toBe("Loading");
    await act(async () => module.resolve(LINE_MODULE));
    const drawn = await screen.findByText("The page");
    view.rerender(suspended(<Loaded name="The page, renamed" />));
    expect(screen.getByText("The page, renamed"), "the module's arrival mounted it again").toBe(
      drawn
    );
    expect(loads, "the mount asked for the module more than once").toBe(1);
  } finally {
    view.unmount();
  }
});

// The route table tells a held lazy page from an eager one by `isHeldLazy` (row T5 of
// `route-table.test.ts`): a held lazy is a function component, which no tag of React's marks. So
// it answers yes for what `heldLazy` made and no for anything else, a function with a held lazy's
// `load` included.
test("isHeldLazy answers yes for a component heldLazy made, and no for any other", () => {
  const Loaded = heldLazy(async () => LINE_MODULE);
  expect(isHeldLazy(Loaded)).toBe(true);
  expect(isHeldLazy(lazy(async () => LINE_MODULE)), "a React lazy component").toBe(false);
  expect(isHeldLazy(Line), "a function component").toBe(false);
  expect(
    isHeldLazy(Object.assign((props: { name: string }) => Line(props), { load: Loaded.load })),
    "a function component with a held lazy's load"
  ).toBe(false);
});
