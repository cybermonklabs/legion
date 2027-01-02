import { expect, spyOn, test } from "bun:test";
import type { HandoffBodies } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook } from "@testing-library/react";
import type { ReactNode } from "react";
import { settle } from "../../__tests__/fake-clock";
import {
  type IntersectionControl,
  installIntersectionObserver,
} from "../../__tests__/intersection-observer";
import { api } from "../../api/client";
import { type HandoffBodyReads, useHandoffBodies } from "./handoff-band";

const KEY = "ACME-1";

type CardId = "h0" | "h1" | "h2";

interface BandCase {
  readonly band: {
    readonly landed: (first?: string) => void;
    readonly observeIn: (root: Element | null) => void;
    readonly stop: () => void;
    readonly watch: HandoffBodyReads["watch"];
  };
  readonly cards: Readonly<Record<CardId, HTMLElement>>;
  readonly observers: IntersectionControl;
  readonly report: (near: Partial<Record<CardId, boolean>>, root?: Element) => void;
  readonly requests: { readonly key: string; readonly ids: readonly string[] }[];
  readonly root: HTMLElement;
  readonly setOpen: (open: boolean) => void;
}

async function withBand(
  body: (scene: BandCase) => Promise<void>,
  { open = true, watched = true }: { readonly open?: boolean; readonly watched?: boolean } = {}
): Promise<void> {
  const observers = installIntersectionObserver();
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
      report: (near, scroller = root) => {
        for (const id of ["h2", "h0", "h1"] as const) {
          if (near[id] === true) observers.away(cards[id], 1, scroller);
          else if (near[id] === false) observers.hide(cards[id]);
        }
      },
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

const ALL_NEAR = { h0: true, h1: true, h2: true };

for (const { cause, first, ids, late = false, open = true, settled = false } of [
  { cause: "a report that has settled", ids: ["h0", "h1", "h2"], settled: true },
  { cause: "a report whose callback comes late", ids: ["h0", "h1", "h2"], late: true },
  { cause: "a report whose microtask is still queued", first: "h2", ids: ["h2", "h0", "h1"] },
  {
    cause: "a report before the loader is attached",
    first: "h2",
    ids: ["h2", "h0", "h1"],
    open: false,
    settled: true,
  },
]) {
  test(`${cause}, from before the landing, cannot start the first read`, async () => {
    await withBand(
      async ({ band, cards, observers, report, requests, setOpen }) => {
        const deliver = observers.late(cards.h0);
        if (!late) deliver();
        if (settled) await act(settle);
        expect(requests).toEqual([]);

        band.landed(first);
        if (late) deliver();
        if (!open) setOpen(true);
        expect(requests).toEqual([]);
        await act(settle);
        expect(requests).toEqual([]);

        report(ALL_NEAR);
        await act(settle);
        expect(requests).toEqual([{ ids, key: KEY }]);
      },
      { open }
    );
  });
}

test("repeated landing before a fresh report keeps the first addressed handoff", async () => {
  await withBand(async ({ band, cards, observers, requests }) => {
    band.landed("h2");
    const fresh = [cards.h1, cards.h0, cards.h2].map(observers.late);
    band.landed("h1");
    await act(settle);
    expect(requests).toEqual([]);

    for (const deliver of fresh) deliver();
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
    await withBand(async ({ band, report, requests }) => {
      report({ h0: true });
      band.landed(first);
      expect(requests).toEqual([]);

      report({ h0: false, h1: false, h2: false });
      await act(settle);
      expect(requests).toEqual([...expected]);
    });
  });
}

test("landing with no watched targets still permits a later watched handoff", async () => {
  await withBand(
    async ({ band, cards, report, requests }) => {
      band.landed();
      await act(settle);
      expect(requests).toEqual([]);

      band.watch("h0", cards.h0);
      report({ h0: true });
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
      await withBand(async ({ band, cards, observers, report, requests, root }) => {
        band.landed("h9");
        const deliverOld = observers.late(cards.h0);
        if (pending === "microtask") deliverOld();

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
        report({ h2: true }, replacement);
        await act(settle);
        expect(requests).toEqual([{ ids: ["h9", "h2"], key: KEY }]);
      });
    });
  }
}

test("a replacement loader keeps addressed priority and the band's current document order", async () => {
  await withBand(async ({ band, cards, report, requests, root, setOpen }) => {
    band.landed("h1");
    report(ALL_NEAR);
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
