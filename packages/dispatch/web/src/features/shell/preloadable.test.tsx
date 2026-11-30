import { expect, test } from "bun:test";
import { act, cleanup, render, screen } from "@testing-library/react";
import { lazy, type ReactNode, Suspense } from "react";

import { type Preloadable, preloadable, useCodeSettled } from "./preloadable";

// Code the page starts loading before anything draws it (dispatch://INFRA-2918): once it has
// loaded, `lazy()` draws its component in the render that first asks for it, with no boundary's
// fallback, which React would otherwise show and then hold the retry of.

/** A boundary's fallback that counts each time it renders. */
function counted(): { Fallback: () => ReactNode; renders: () => number } {
  let renders = 0;
  return {
    Fallback: () => {
      renders += 1;
      return <p>loading</p>;
    },
    renders: () => renders,
  };
}

function Page(): ReactNode {
  return <p>the page</p>;
}

test("code that has loaded draws in the render that first asks for it, with no fallback", async () => {
  const code = preloadable(() => Promise.resolve({ default: Page }));
  expect(code.loaded()).toBe(false);
  code.preload();
  await code.load();
  expect(code.loaded()).toBe(true);

  const Lazy = lazy(code.load);
  const { Fallback, renders } = counted();
  try {
    render(
      <Suspense fallback={<Fallback />}>
        <Lazy />
      </Suspense>
    );
    expect(screen.getByText("the page")).toBeInTheDocument();
    expect(renders()).toBe(0);
  } finally {
    cleanup();
  }
});

test("code that has not loaded shows the fallback until it has, through one load", async () => {
  const module = Promise.withResolvers<{ default: () => ReactNode }>();
  let reads = 0;
  const code = preloadable(() => {
    reads += 1;
    return module.promise;
  });
  code.preload();
  code.preload();
  const Lazy = lazy(code.load);
  const { Fallback, renders } = counted();
  try {
    render(
      <Suspense fallback={<Fallback />}>
        <Lazy />
      </Suspense>
    );
    expect(screen.getByText("loading")).toBeInTheDocument();
    expect(renders()).toBeGreaterThan(0);
    await act(async () => {
      module.resolve({ default: Page });
      await module.promise;
    });
    expect(await screen.findByText("the page")).toBeInTheDocument();
    expect(reads).toBe(1);
  } finally {
    cleanup();
  }
});

test("a load that fails is told to what asked, said by no preload, and tried again by the next ask", async () => {
  let reads = 0;
  const code = preloadable(() => {
    reads += 1;
    return reads === 1
      ? Promise.reject(new Error("the chunk did not load"))
      : Promise.resolve({ default: Page });
  });
  // A preload's failure is no unhandled rejection: the row would fail on one.
  code.preload();
  await Promise.resolve();
  await Promise.resolve();
  expect(code.loaded()).toBe(false);
  expect((await code.load()).default).toBe(Page);
  expect(reads).toBe(2);
  expect(code.loaded()).toBe(true);
});

/** A component that says, in each of its renders, whether `code` has settled (`seen`). */
function Settled({ code, seen }: { code: Preloadable<unknown>; seen: boolean[] }): ReactNode {
  const settled = useCodeSettled(code);
  seen.push(settled);
  return <p>{settled ? "settled" : "not settled"}</p>;
}

test("code that loaded before the first render has settled in that render", async () => {
  const code = preloadable(() => Promise.resolve({ default: Page }));
  await code.load();
  const seen: boolean[] = [];
  try {
    render(<Settled code={code} seen={seen} />);
    expect(seen.every((settled) => settled)).toBe(true);
    expect(screen.getByText("settled")).toBeInTheDocument();
  } finally {
    cleanup();
  }
});

test("code still loading settles in the render after it arrives, and code that fails settles too", async () => {
  for (const outcome of ["arrives", "fails"] as const) {
    const module = Promise.withResolvers<{ default: () => ReactNode }>();
    const code = preloadable(() => module.promise);
    const seen: boolean[] = [];
    try {
      render(<Settled code={code} seen={seen} />);
      expect(screen.getByText("not settled")).toBeInTheDocument();
      await act(async () => {
        if (outcome === "arrives") module.resolve({ default: Page });
        else module.reject(new Error("the chunk did not load"));
        await module.promise.catch(() => undefined);
      });
      expect(screen.getByText("settled")).toBeInTheDocument();
      expect(seen[0]).toBe(false);
    } finally {
      cleanup();
    }
  }
});
