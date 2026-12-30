import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook } from "@testing-library/react";
import type { ReactNode } from "react";

import { settle } from "../../__tests__/fake-clock";
import { api } from "../../api/client";
import type { HandoffBodies } from "../../api/types";
import { type HandoffBodyReads, useHandoffBodies } from "./handoff-band";

const KEY = "ACME-1";

type Report = readonly (readonly [Element, boolean])[];

interface QueuedObserver {
  readonly queue: (report: Report) => () => void;
  readonly report: (entries: Report) => void;
}

interface ObserverControl {
  readonly current: (root: Element) => QueuedObserver;
  readonly restore: () => void;
}

function installQueuedObserver(): ObserverControl {
  const original = globalThis.IntersectionObserver;
  const observers: ObserverStub[] = [];

  class ObserverStub {
    readonly targets = new Set<Element>();
    readonly root: Element | null;

    constructor(
      readonly callback: IntersectionObserverCallback,
      options?: IntersectionObserverInit
    ) {
      this.root = options?.root instanceof Element ? options.root : null;
      observers.push(this);
    }

    disconnect(): void {
      this.targets.clear();
    }

    observe(target: Element): void {
      this.targets.add(target);
    }

    unobserve(target: Element): void {
      this.targets.delete(target);
    }

    takeRecords(): IntersectionObserverEntry[] {
      return [];
    }

    queue(report: Report): () => void {
      const entries: IntersectionObserverEntry[] = report
        .filter(([target]) => this.targets.has(target))
        .map(([target, isIntersecting]) => {
          const rect = target.getBoundingClientRect();
          return {
            boundingClientRect: rect,
            intersectionRatio: isIntersecting ? 1 : 0,
            intersectionRect: rect,
            isIntersecting,
            rootBounds: this.root?.getBoundingClientRect() ?? null,
            target,
            time: performance.now(),
          };
        });
      return () => this.callback(entries, this as unknown as IntersectionObserver);
    }

    report(entries: Report): void {
      this.queue(entries)();
    }
  }

  globalThis.IntersectionObserver = ObserverStub as unknown as typeof IntersectionObserver;
  return {
    current: (root: Element) => {
      const observer = observers.filter((held) => held.root === root).at(-1);
      if (observer === undefined) throw new Error("the handoff band has no observer for this root");
      return observer;
    },
    restore: () => {
      globalThis.IntersectionObserver = original;
    },
  };
}

interface BandCase {
  readonly band: {
    readonly landed: (first?: string) => void;
    readonly observeIn: (root: Element | null) => void;
    readonly stop: () => void;
    readonly watch: HandoffBodyReads["watch"];
  };
  readonly cards: Readonly<Record<"h0" | "h1" | "h2", HTMLElement>>;
  readonly observers: ObserverControl;
  readonly requests: { readonly key: string; readonly ids: readonly string[] }[];
  readonly root: HTMLElement;
  readonly setOpen: (open: boolean) => void;
}

async function withBand(
  body: (scene: BandCase) => Promise<void>,
  { open = true, watched = true }: { readonly open?: boolean; readonly watched?: boolean } = {}
): Promise<void> {
  const observers = installQueuedObserver();
  const requests: BandCase["requests"] = [];
  const read = spyOn(api, "getHandoffBodies").mockImplementation((key, ids) => {
    requests.push({ ids: [...ids], key });
    return new Promise<HandoffBodies>(() => {});
  });
  const client = new QueryClient();
  const root = document.body.appendChild(document.createElement("section"));
  const cards = {
    h0: document.createElement("article"),
    h1: document.createElement("article"),
    h2: document.createElement("article"),
  };
  root.append(cards.h0, cards.h1, cards.h2);
  const hook = renderHook(({ open }) => useHandoffBodies(KEY, open), {
    initialProps: { open },
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    ),
  });
  const band = hook.result.current.band;
  try {
    if (watched) {
      band.watch("h2", cards.h2);
      band.watch("h0", cards.h0);
      band.watch("h1", cards.h1);
    }
    band.observeIn(root);
    await body({
      band,
      cards,
      observers,
      requests,
      root,
      setOpen: (open) => hook.rerender({ open }),
    });
  } finally {
    band.stop();
    hook.unmount();
    await act(settle);
    root.remove();
    client.clear();
    read.mockRestore();
    observers.restore();
  }
}

test("a settled pre-landing report cannot start the first read", async () => {
  await withBand(async ({ band, cards, observers, requests, root }) => {
    observers.current(root).report([[cards.h0, true]]);
    await act(settle);
    expect(requests).toEqual([]);

    band.landed();
    expect(requests).toEqual([]);
    await act(settle);
    expect(requests).toEqual([]);

    observers.current(root).report([
      [cards.h2, true],
      [cards.h0, true],
      [cards.h1, true],
    ]);
    await act(settle);
    expect(requests).toEqual([{ ids: ["h0", "h1", "h2"], key: KEY }]);
  });
});

test("a queued callback from the pre-landing observer cannot start the first read", async () => {
  await withBand(async ({ band, cards, observers, requests, root }) => {
    const deliverOld = observers.current(root).queue([[cards.h0, true]]);
    band.landed();
    expect(requests).toEqual([]);

    deliverOld();
    await act(settle);
    expect(requests).toEqual([]);

    observers.current(root).report([
      [cards.h1, true],
      [cards.h2, true],
      [cards.h0, true],
    ]);
    await act(settle);
    expect(requests).toEqual([{ ids: ["h0", "h1", "h2"], key: KEY }]);
  });
});

for (const [cause, open] of [
  ["a pre-landing report's queued microtask", true],
  ["a loader attached while the fresh report is pending", false],
] as const) {
  test(`${cause} cannot send before the fresh band`, async () => {
    await withBand(
      async ({ band, cards, observers, requests, root, setOpen }) => {
        observers.current(root).report([[cards.h0, true]]);
        if (!open) await act(settle);
        band.landed("h2");
        if (!open) setOpen(true);
        expect(requests).toEqual([]);
        await act(settle);
        expect(requests).toEqual([]);

        observers.current(root).report([
          [cards.h1, true],
          [cards.h2, true],
          [cards.h0, true],
        ]);
        await act(settle);
        expect(requests).toEqual([{ ids: ["h2", "h0", "h1"], key: KEY }]);
      },
      { open }
    );
  });
}

test("repeated landing before a fresh report keeps the first addressed handoff", async () => {
  await withBand(async ({ band, cards, observers, requests, root }) => {
    band.landed("h2");
    const fresh = observers.current(root);
    band.landed("h1");
    await act(settle);
    expect(requests).toEqual([]);

    fresh.report([
      [cards.h1, true],
      [cards.h0, true],
      [cards.h2, true],
    ]);
    await act(settle);
    expect(requests).toEqual([{ ids: ["h2", "h0", "h1"], key: KEY }]);

    band.landed("h0");
    await act(settle);
    expect(requests).toEqual([{ ids: ["h2", "h0", "h1"], key: KEY }]);
  });
});

for (const [label, first, expected] of [
  ["without an addressed handoff", undefined, []],
  ["with an addressed handoff", "h2", [{ ids: ["h2"], key: KEY }]],
] as const) {
  test(`a fresh nonintersecting report sends no near IDs ${label}`, async () => {
    await withBand(async ({ band, cards, observers, requests, root }) => {
      observers.current(root).report([[cards.h0, true]]);
      band.landed(first);
      expect(requests).toEqual([]);

      observers.current(root).report([
        [cards.h2, false],
        [cards.h0, false],
        [cards.h1, false],
      ]);
      await act(settle);
      expect(requests).toEqual([...expected]);
    });
  });
}

test("landing with no watched targets still permits a later watched handoff", async () => {
  await withBand(
    async ({ band, cards, observers, requests, root }) => {
      band.landed();
      await act(settle);
      expect(requests).toEqual([]);

      band.watch("h0", cards.h0);
      observers.current(root).report([[cards.h0, true]]);
      await act(settle);
      expect(requests).toEqual([{ ids: ["h0"], key: KEY }]);
    },
    { watched: false }
  );
});

for (const open of [true, false]) {
  test(`landing with no watched targets reads its address without an observer report, loader ${open ? "attached" : "attached later"}`, async () => {
    await withBand(
      async ({ band, requests, setOpen }) => {
        band.landed("h9");
        await act(settle);
        if (!open) {
          expect(requests).toEqual([]);
          setOpen(true);
          await act(settle);
        }
        expect(requests).toEqual([{ ids: ["h9"], key: KEY }]);
      },
      { open, watched: false }
    );
  });
}

for (const cutover of ["stop", "root replacement"] as const) {
  for (const pending of ["callback", "microtask"] as const) {
    test(`a late ${pending} after ${cutover} cannot send or contaminate the replacement band`, async () => {
      await withBand(async ({ band, cards, observers, requests, root }) => {
        band.landed("h9");
        const previous = observers.current(root);
        const deliverOld = previous.queue([[cards.h0, true]]);
        if (pending === "microtask") previous.report([[cards.h0, true]]);

        const replacement = root.appendChild(document.createElement("section"));
        replacement.append(cards.h0, cards.h1, cards.h2);
        if (cutover === "stop") band.stop();
        else band.observeIn(replacement);
        await act(settle);
        expect(requests).toEqual([]);

        if (pending === "callback") deliverOld();
        await act(settle);
        expect(requests).toEqual([]);

        if (cutover === "stop") band.observeIn(replacement);
        observers.current(replacement).report([[cards.h2, true]]);
        await act(settle);
        expect(requests).toEqual([{ ids: ["h9", "h2"], key: KEY }]);
      });
    });
  }
}

test("a replacement loader keeps addressed priority and the band's current document order", async () => {
  await withBand(async ({ band, cards, observers, requests, root, setOpen }) => {
    band.landed("h1");
    observers.current(root).report([
      [cards.h2, true],
      [cards.h0, true],
      [cards.h1, true],
    ]);
    await act(settle);
    expect(requests).toEqual([{ ids: ["h1", "h0", "h2"], key: KEY }]);

    setOpen(false);
    root.prepend(cards.h2);
    setOpen(true);
    await act(settle);
    expect(requests).toEqual([
      { ids: ["h1", "h0", "h2"], key: KEY },
      { ids: ["h1", "h2", "h0"], key: KEY },
    ]);
  });
});
