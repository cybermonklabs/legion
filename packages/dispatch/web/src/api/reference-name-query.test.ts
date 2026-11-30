// INFRA-6706 R2 and R3 (N1–N8). The gathered names read (`referenceNameQuery`): batching under
// both request bounds (count and URL query length with `leading_blocks=true`), 150 ms quiet
// gathering capped at 1,000 ms, no cancellation on unmount, gone members, 503 retry gathering, and
// `EVENT_FRESH` on window focus.
import { afterEach, beforeAll, expect, jest, spyOn, test } from "bun:test";
import { focusManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, renderHook, waitFor } from "@testing-library/react";
import { HttpResponse, http } from "msw";
import { createElement, type ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { answerReferenceNames, askNameMember, issueNameMember } from "../__tests__/ask-names";
import { displayTree } from "../__tests__/display-trees";
import { onFakeClock, settle } from "../__tests__/fake-clock";
import { answerRequests } from "../__tests__/network";
import { warmMarkdownRenderer } from "../features/refs/markdown-engine";
import { RefLink } from "../features/refs/RefLink";
import { useReferenceTarget } from "../features/refs/reference-target";
import { buildDispatchReference, type DispatchReferenceRoute } from "../features/refs/routes";
import { ApiError, api, REFERENCE_TARGETS_MAX, REFERENCE_TARGETS_MAX_QUERY_CHARS } from "./client";
import { NAME_GATHER_CAP_MS, NAME_GATHER_QUIET_MS } from "./queries";
import { APP_QUERY_DEFAULTS, DispatchQueryClient, QUERY_RETRY_DELAY_MS } from "./query-client";
import type { ReferenceTarget } from "./types";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const restores: Array<() => void> = [];
afterEach(() => {
  while (restores.length > 0) {
    restores.pop()?.();
  }
  focusManager.setFocused(undefined);
});

function wrapperOf(client: QueryClient) {
  return ({ children }: { children: ReactNode }) =>
    createElement(QueryClientProvider, { client }, createElement(MemoryRouter, null, children));
}

// N1
test("three hundred targets drawn by two labels each are named by at most six names reads, each of at most 256 addresses and 12,000 characters of query with its option", async () => {
  const seen: Array<{ readonly query: string; readonly refs: readonly string[] }> = [];
  answerRequests(
    http.get("*/api/v1/reference-targets", ({ request }) => {
      const url = new URL(request.url);
      expect(url.searchParams.get("leading_blocks")).toBe("true");
      const refs = url.searchParams.getAll("ref");
      seen.push({ query: url.search.slice(1), refs });
      return HttpResponse.json({
        targets: refs.map(
          (ref, index): ReferenceTarget => ({
            gone: false,
            kind: "ask",
            name: `Target ${index}`,
            ref,
          })
        ),
      });
    })
  );

  const routes: DispatchReferenceRoute[] = Array.from({ length: 300 }, (_, index) => ({
    id: `ask-${String(index).padStart(3, "0")}`,
    key: "CORE-1",
    kind: "ask",
  }));
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const labels = renderHook(
    () => [
      ...routes.map((route) => useReferenceTarget(route, { read: "name", text: false }).title),
      ...routes.map((route) => useReferenceTarget(route, { read: "name", text: false }).title),
    ],
    { wrapper: wrapperOf(client) }
  );
  try {
    await waitFor(() =>
      expect(labels.result.current.every((title) => title !== undefined)).toBe(true)
    );
    expect(seen.length).toBeGreaterThanOrEqual(1);
    expect(seen.length).toBeLessThanOrEqual(6);
    for (const batch of seen) {
      expect(batch.refs.length).toBeLessThanOrEqual(REFERENCE_TARGETS_MAX);
      expect(batch.query.length).toBeLessThanOrEqual(REFERENCE_TARGETS_MAX_QUERY_CHARS);
    }
    expect(seen.flatMap((batch) => batch.refs).sort()).toEqual(
      routes.map((route) => buildDispatchReference(route)).sort()
    );
  } finally {
    labels.unmount();
  }

  // Control boundary: addresses that fill a batch to within 24 characters of 12,000 on their own
  // would exceed 12,000 once `leading_blocks=true&` (20 chars) is included; counting the option
  // splits them into two requests, each under 12,000 characters on the URL sent.
  seen.length = 0;
  const batchRoutes: DispatchReferenceRoute[] = [];
  let addressChars = 0;
  for (let index = 0; ; index += 1) {
    const id = `fill-${String(index).padStart(3, "0")}-${"a".repeat(90)}`;
    const candidate: DispatchReferenceRoute = { id, key: "CORE-1", kind: "ask" };
    const encoded = new URLSearchParams({ ref: buildDispatchReference(candidate) }).toString()
      .length;
    const next = addressChars + (batchRoutes.length > 0 ? 1 : 0) + encoded;
    if (next > REFERENCE_TARGETS_MAX_QUERY_CHARS - 120) break;
    batchRoutes.push(candidate);
    addressChars = next;
  }
  // Add one final address that brings addresses alone to within 10 characters of 12,000
  // (so addresses alone fit in 12,000, while addresses + `leading_blocks=true&` exceed 12,000).
  const tailPrefix = "dispatch://CORE-1/ask/zz-";
  const remaining = REFERENCE_TARGETS_MAX_QUERY_CHARS - 10 - (addressChars + 1);
  const tailPad = remaining - new URLSearchParams({ ref: tailPrefix }).toString().length;
  batchRoutes.push({ id: `zz-${"z".repeat(tailPad)}`, key: "CORE-1", kind: "ask" });
  const addressesOnlyLen = new URLSearchParams(
    batchRoutes.map((route) => ["ref", buildDispatchReference(route)])
  ).toString().length;
  expect(addressesOnlyLen).toBeLessThanOrEqual(REFERENCE_TARGETS_MAX_QUERY_CHARS);
  expect(addressesOnlyLen).toBeGreaterThan(REFERENCE_TARGETS_MAX_QUERY_CHARS - 20);

  const boundaryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const boundary = renderHook(
    () =>
      batchRoutes.map((route) => useReferenceTarget(route, { read: "name", text: false }).title),
    { wrapper: wrapperOf(boundaryClient) }
  );
  try {
    await waitFor(() =>
      expect(boundary.result.current.every((title) => title !== undefined)).toBe(true)
    );
    expect(seen.length).toBe(2);
    for (const batch of seen) {
      expect(batch.query.length).toBeLessThanOrEqual(REFERENCE_TARGETS_MAX_QUERY_CHARS);
    }
  } finally {
    boundary.unmount();
  }
});

// N2
test("120 blocks of project documents with the longest slug Dispatch takes are named by at most three names reads", async () => {
  const seen: Array<{ readonly query: string; readonly refs: readonly string[] }> = [];
  answerRequests(
    http.get("*/api/v1/reference-targets", ({ request }) => {
      const url = new URL(request.url);
      expect(url.searchParams.get("leading_blocks")).toBe("true");
      const refs = url.searchParams.getAll("ref");
      seen.push({ query: url.search.slice(1), refs });
      return HttpResponse.json({
        targets: refs.map(
          (ref): ReferenceTarget => ({
            gone: false,
            kind: "block",
            name: `Block ${ref.slice(-4)}`,
            ref,
          })
        ),
      });
    })
  );

  // A 200-character slug under the longest project key (10 characters) gives a ~255-character
  // encoded parameter, so 120 blocks pack cleanly into at most 3 requests under the 12,000 budget.
  const slug = "long-project-document-slug-".repeat(8).slice(0, 200).replace(/-$/u, "a");
  const routes: DispatchReferenceRoute[] = Array.from({ length: 120 }, (_, index) => ({
    block: { id: `b${String(index).padStart(3, "0")}` },
    kind: "document",
    project: "ABCDEFGHIJ",
    slug,
  }));
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const labels = renderHook(
    () => routes.map((route) => useReferenceTarget(route, { read: "name", text: false }).title),
    { wrapper: wrapperOf(client) }
  );
  try {
    await waitFor(() =>
      expect(labels.result.current.every((title) => title !== undefined)).toBe(true)
    );
    expect(seen.length).toBeGreaterThanOrEqual(1);
    expect(seen.length).toBeLessThanOrEqual(3);
    for (const batch of seen) {
      expect(batch.refs.length).toBeLessThanOrEqual(REFERENCE_TARGETS_MAX);
      expect(batch.query.length).toBeLessThanOrEqual(REFERENCE_TARGETS_MAX_QUERY_CHARS);
    }
    expect(seen.flatMap((batch) => batch.refs).sort()).toEqual(
      routes.map((route) => buildDispatchReference(route)).sort()
    );
  } finally {
    labels.unmount();
  }
});

// N3
test("labels that ask at 0, 45, 160 and 280 ms, as the Inbox's four groups do, are named by one read 150 ms after the last; a label that asks 1,100 ms after the first is named by a second read", async () => {
  const names = answerReferenceNames((ref) => askNameMember(ref, `Question ${ref.slice(-2)}`));
  restores.push(() => names.mockRestore());

  await onFakeClock(async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const askRoute = (id: string): DispatchReferenceRoute => ({ id, key: "CORE-1", kind: "ask" });
    const mounted: Array<{ unmount: () => void }> = [];
    const mount = (id: string) => {
      const hook = renderHook(
        () => useReferenceTarget(askRoute(id), { read: "name", text: false }),
        {
          wrapper: wrapperOf(client),
        }
      );
      mounted.push(hook);
      return hook;
    };

    try {
      // Four groups arriving at 0, 45, 160 and 280 ms.
      mount("a0");
      await act(async () => {
        jest.advanceTimersByTime(45);
      });
      mount("a1");
      await act(async () => {
        jest.advanceTimersByTime(115);
      });
      mount("a2");
      await act(async () => {
        jest.advanceTimersByTime(120);
      });
      mount("a3");

      // 149 ms after the last arrival: still waiting on the 150 ms quiet window.
      await act(async () => {
        jest.advanceTimersByTime(NAME_GATHER_QUIET_MS - 1);
      });
      expect(names).toHaveBeenCalledTimes(0);

      // 150 ms after the last arrival (430 ms): sent as one read with all four addresses.
      await act(async () => {
        jest.advanceTimersByTime(1);
        await settle();
      });
      expect(names).toHaveBeenCalledTimes(1);
      expect([...(names.mock.calls[0]?.[0] ?? [])].sort()).toEqual([
        "dispatch://CORE-1/ask/a0",
        "dispatch://CORE-1/ask/a1",
        "dispatch://CORE-1/ask/a2",
        "dispatch://CORE-1/ask/a3",
      ]);
      expect(names.mock.calls[0]?.[1]).toEqual({ leadingBlocks: true });

      // A label asking 1,100 ms after the first (670 ms later) is named by a second read.
      await act(async () => {
        jest.advanceTimersByTime(1_100 - (280 + NAME_GATHER_QUIET_MS));
      });
      mount("a4");
      await act(async () => {
        jest.advanceTimersByTime(NAME_GATHER_QUIET_MS);
        await settle();
      });
      expect(names).toHaveBeenCalledTimes(2);
      expect(names.mock.calls[1]?.[0]).toEqual(["dispatch://CORE-1/ask/a4"]);
    } finally {
      for (const hook of mounted) hook.unmount();
    }

    // Cap check: a continuous stream of arrivals every 100 ms (never 150 ms quiet) still flushes
    // at NAME_GATHER_CAP_MS (1,000 ms), and an arrival at 1,100 ms goes in a second read.
    names.mockClear();
    const capClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const capMounted: Array<{ unmount: () => void }> = [];
    const mountCap = (id: string) => {
      const hook = renderHook(
        () => useReferenceTarget(askRoute(id), { read: "name", text: false }),
        {
          wrapper: wrapperOf(capClient),
        }
      );
      capMounted.push(hook);
      return hook;
    };
    try {
      for (let step = 0; step < 10; step += 1) {
        mountCap(`c${step}`);
        if (step < 9) {
          await act(async () => {
            jest.advanceTimersByTime(100);
          });
        }
      }
      // At t = 999 ms, neither 150 ms quiet nor 1,000 ms cap has elapsed.
      await act(async () => {
        jest.advanceTimersByTime(99);
      });
      expect(names).toHaveBeenCalledTimes(0);

      // At t = 1,000 ms, the cap sends the first read with all 10 addresses.
      await act(async () => {
        jest.advanceTimersByTime(1);
        await settle();
      });
      expect(names).toHaveBeenCalledTimes(1);
      expect(names.mock.calls[0]?.[0]?.length).toBe(10);

      // An arrival at 1,100 ms starts a second read.
      await act(async () => {
        jest.advanceTimersByTime(100);
      });
      mountCap("c10");
      await act(async () => {
        jest.advanceTimersByTime(NAME_GATHER_QUIET_MS);
        await settle();
      });
      expect(names).toHaveBeenCalledTimes(2);
      expect(names.mock.calls[1]?.[0]).toEqual(["dispatch://CORE-1/ask/c10"]);
    } finally {
      for (const hook of capMounted) hook.unmount();
    }
  });
});

// N4
test("a label that unmounts after its names read is sent and mounts again, at once or 31 s later, draws from the answer, with no second read", async () => {
  const pending = Promise.withResolvers<{ targets: ReferenceTarget[] }>();
  const names = spyOn(api, "getReferenceTargets").mockImplementation(() => pending.promise);
  restores.push(() => names.mockRestore());

  await onFakeClock(async () => {
    const client = new DispatchQueryClient({ defaultOptions: { queries: APP_QUERY_DEFAULTS } });
    const route: DispatchReferenceRoute = { id: "ask-1", key: "CORE-1", kind: "ask" };
    const first = renderHook(() => useReferenceTarget(route, { read: "name", text: false }).title, {
      wrapper: wrapperOf(client),
    });
    await act(async () => {
      jest.advanceTimersByTime(NAME_GATHER_QUIET_MS);
      await settle();
    });
    expect(names).toHaveBeenCalledTimes(1);

    // Unmount while the read is still out: nothing is cancelled.
    first.unmount();
    await act(async () => {
      pending.resolve({
        targets: [
          askNameMember(
            "dispatch://CORE-1/ask/ask-1",
            "Keep the answer",
            displayTree("Keep the answer")
          ),
        ],
      });
      await settle();
    });

    // Mount again at once: draws from the cached answer, no second read.
    const second = renderHook(
      () => useReferenceTarget(route, { read: "name", text: false }).title,
      { wrapper: wrapperOf(client) }
    );
    try {
      expect(second.result.current).toBe("Keep the answer");
      await act(async () => {
        jest.advanceTimersByTime(NAME_GATHER_QUIET_MS);
        await settle();
      });
      expect(names).toHaveBeenCalledTimes(1);
    } finally {
      second.unmount();
    }

    // Mount again 31 s later (past APP_QUERY_DEFAULTS's 30 s staleTime): still no second read.
    await act(async () => {
      jest.advanceTimersByTime(31_000);
    });
    const third = renderHook(() => useReferenceTarget(route, { read: "name", text: false }).title, {
      wrapper: wrapperOf(client),
    });
    try {
      expect(third.result.current).toBe("Keep the answer");
      await act(async () => {
        jest.advanceTimersByTime(NAME_GATHER_QUIET_MS);
        await settle();
      });
      expect(names).toHaveBeenCalledTimes(1);
    } finally {
      third.unmount();
    }
  });
});

// N5
test("a label that unmounts before its names read is sent is still named by the one read", async () => {
  const names = answerReferenceNames((ref) =>
    ref === "dispatch://CORE-1/ask/ask-1"
      ? askNameMember(ref, "First question", displayTree("First question"))
      : ref === "dispatch://CORE-1/ask/ask-2"
        ? askNameMember(ref, "Second question", displayTree("Second question"))
        : undefined
  );
  restores.push(() => names.mockRestore());

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const firstRoute: DispatchReferenceRoute = { id: "ask-1", key: "CORE-1", kind: "ask" };
  const secondRoute: DispatchReferenceRoute = { id: "ask-2", key: "CORE-1", kind: "ask" };
  const gone = renderHook(
    () => useReferenceTarget(firstRoute, { read: "name", text: false }).title,
    { wrapper: wrapperOf(client) }
  );
  const kept = renderHook(
    () => useReferenceTarget(secondRoute, { read: "name", text: false }).title,
    { wrapper: wrapperOf(client) }
  );
  // Unmount the first label before the quiet timer fires.
  gone.unmount();
  try {
    await waitFor(() => expect(kept.result.current).toBe("Second question"));
    expect(names).toHaveBeenCalledTimes(1);
    expect([...(names.mock.calls[0]?.[0] ?? [])].sort()).toEqual([
      "dispatch://CORE-1/ask/ask-1",
      "dispatch://CORE-1/ask/ask-2",
    ]);
    expect(names.mock.calls[0]?.[1]).toEqual({ leadingBlocks: true });
  } finally {
    kept.unmount();
  }

  // Mounting the first label again draws from the cached answer with no second read.
  const returned = renderHook(
    () => useReferenceTarget(firstRoute, { read: "name", text: false }).title,
    { wrapper: wrapperOf(client) }
  );
  try {
    expect(returned.result.current).toBe("First question");
    expect(names).toHaveBeenCalledTimes(1);
  } finally {
    returned.unmount();
  }
});

// N6
test("an address the server cannot read is answered gone, and every other label of the same read is named", async () => {
  const badRef = "dispatch://CORE-1/artifact/unreadable-slug";
  const issueRef = "dispatch://CORE-1";
  const askRef = "dispatch://CORE-1/ask/ask-1";
  const names = answerReferenceNames((ref) => {
    if (ref === badRef) return { gone: true, kind: "", name: "", ref };
    if (ref === issueRef) return issueNameMember(ref, "Ship the redrawn header");
    if (ref === askRef) return askNameMember(ref, "Ready to ship?", displayTree("Ready to ship?"));
    return undefined;
  });
  restores.push(() => names.mockRestore());

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const badRoute: DispatchReferenceRoute = {
    key: "CORE-1",
    kind: "artifact",
    slug: "unreadable-slug",
  };
  const issueRoute: DispatchReferenceRoute = { key: "CORE-1", kind: "issue" };
  const askRoute: DispatchReferenceRoute = { id: "ask-1", key: "CORE-1", kind: "ask" };
  const view = render(
    createElement(
      "div",
      null,
      createElement(
        "span",
        { "data-testid": "bad" },
        createElement(RefLink, { reads: "name", route: badRoute, text: badRef })
      ),
      createElement(
        "span",
        { "data-testid": "issue" },
        createElement(RefLink, { reads: "name", route: issueRoute, text: issueRef })
      ),
      createElement(
        "span",
        { "data-testid": "ask" },
        createElement(RefLink, { reads: "name", route: askRoute, text: askRef })
      )
    ),
    { wrapper: wrapperOf(client) }
  );
  try {
    await waitFor(() => {
      expect(view.getByTestId("issue").textContent?.replace(/\s+/g, " ").trim()).toBe(
        "CORE-1 Ship the redrawn header"
      );
      expect(view.getByTestId("ask").textContent).toBe("Ready to ship?");
    });
    expect(names).toHaveBeenCalledTimes(1);
    expect(view.getByTestId("bad").textContent).toBe(badRef);
  } finally {
    view.unmount();
  }
});

// N7
test("a names read that answers 503 draws each label's written words, and its retry names them all in one read", async () => {
  let attempt = 0;
  const names = spyOn(api, "getReferenceTargets").mockImplementation(async (refs) => {
    attempt += 1;
    if (attempt === 1) {
      throw new ApiError(503, { code: "OVERLOADED", error: "server overloaded" });
    }
    return {
      targets: refs.map((ref) =>
        ref === "dispatch://CORE-1"
          ? issueNameMember(ref, "Recovered issue")
          : askNameMember(ref, `Recovered ${ref.split("/").pop()}`)
      ),
    };
  });
  restores.push(() => names.mockRestore());

  await onFakeClock(async () => {
    const client = new DispatchQueryClient({ defaultOptions: { queries: APP_QUERY_DEFAULTS } });
    const issueRoute: DispatchReferenceRoute = { key: "CORE-1", kind: "issue" };
    const ask1: DispatchReferenceRoute = { id: "ask-1", key: "CORE-1", kind: "ask" };
    const ask2: DispatchReferenceRoute = { id: "ask-2", key: "CORE-1", kind: "ask" };
    const view = render(
      createElement(
        "div",
        null,
        createElement(
          "span",
          { "data-testid": "issue" },
          createElement(RefLink, { reads: "name", route: issueRoute, text: "dispatch://CORE-1" })
        ),
        createElement(
          "span",
          { "data-testid": "ask1" },
          createElement(RefLink, {
            reads: "name",
            route: ask1,
            text: "dispatch://CORE-1/ask/ask-1",
          })
        ),
        createElement(
          "span",
          { "data-testid": "ask2" },
          createElement(RefLink, {
            reads: "name",
            route: ask2,
            text: "dispatch://CORE-1/ask/ask-2",
          })
        )
      ),
      { wrapper: wrapperOf(client) }
    );
    try {
      // First gathered read answers 503: every label keeps its written words.
      await act(async () => {
        jest.advanceTimersByTime(NAME_GATHER_QUIET_MS);
        await settle();
      });
      expect(names).toHaveBeenCalledTimes(1);
      expect(view.getByTestId("issue").textContent).toBe("dispatch://CORE-1");
      expect(view.getByTestId("ask1").textContent).toBe("dispatch://CORE-1/ask/ask-1");
      expect(view.getByTestId("ask2").textContent).toBe("dispatch://CORE-1/ask/ask-2");

      // Step 1: TanStack's retry delay fires and schedules every failed label's retry into one
      // fresh gathering; Step 2: the gathering's 150 ms quiet window sends them all in ONE read.
      await act(async () => {
        jest.advanceTimersByTime(QUERY_RETRY_DELAY_MS);
        await settle();
      });
      await act(async () => {
        jest.advanceTimersByTime(NAME_GATHER_QUIET_MS);
        await settle();
      });
      expect(names).toHaveBeenCalledTimes(2);
      expect([...(names.mock.calls[1]?.[0] ?? [])].sort()).toEqual([
        "dispatch://CORE-1",
        "dispatch://CORE-1/ask/ask-1",
        "dispatch://CORE-1/ask/ask-2",
      ]);
      expect(view.getByTestId("issue").textContent?.replace(/\s+/g, " ").trim()).toBe(
        "CORE-1 Recovered issue"
      );
      expect(view.getByTestId("ask1").textContent).toBe("Recovered ask-1");
      expect(view.getByTestId("ask2").textContent).toBe("Recovered ask-2");
    } finally {
      view.unmount();
    }
  });
});

// N8
test("a label's names read is not sent again when the tab comes back 31 s after it drew", async () => {
  const names = answerReferenceNames((ref) => issueNameMember(ref, "Steady title"));
  restores.push(() => names.mockRestore());

  await onFakeClock(async () => {
    // main.tsx's own QueryClient defaults (30 s staleTime, refetchOnWindowFocus true).
    const client = new DispatchQueryClient({ defaultOptions: { queries: APP_QUERY_DEFAULTS } });
    const route: DispatchReferenceRoute = { key: "CORE-1", kind: "issue" };
    const label = renderHook(() => useReferenceTarget(route, { read: "name", text: false }).title, {
      wrapper: wrapperOf(client),
    });
    try {
      await act(async () => {
        jest.advanceTimersByTime(NAME_GATHER_QUIET_MS);
        await settle();
      });
      expect(label.result.current).toBe("Steady title");
      expect(names).toHaveBeenCalledTimes(1);

      // Tab hidden and shown 31 s later (past the 30 s default staleTime). The client asks for
      // its stale reads a turn after the focus, which the act's last step lets run.
      await act(async () => {
        focusManager.setFocused(false);
        jest.advanceTimersByTime(31_000);
        focusManager.setFocused(true);
        await settle();
      });
      // A names read asked for at the focus is sent only once its gathering ends, so the clock
      // moves past the longest gathering after that turn, never before it: a read the focus
      // asked for has been sent by the count below.
      await act(async () => {
        jest.advanceTimersByTime(NAME_GATHER_CAP_MS);
        await settle();
      });
      expect(names).toHaveBeenCalledTimes(1);
    } finally {
      label.unmount();
    }
  });
});
