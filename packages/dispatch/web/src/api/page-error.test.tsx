import { expect, test } from "bun:test";
import { QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";

import { ApiError, NetworkError, RequestTimeoutError } from "./client";
import { useErrorReplaces } from "./page-error";
import { DispatchQueryClient } from "./query-client";

const KEY = ["page"];
const refused = new ApiError(403, { error: "You cannot read this page" });
const down = new ApiError(503, { error: "Dispatch is starting" });

function Page({ read }: { read: () => Promise<string> }): ReactNode {
  const page = useQuery({ queryFn: read, queryKey: KEY });
  const replaced = useErrorReplaces(KEY);
  if (page.isPending) return <p>Loading</p>;
  return <p data-testid="page">{replaced(page) ? "The page is gone" : page.data}</p>;
}

async function openPage(retry: number | false = false) {
  let answer: () => Promise<string> = () => Promise.resolve("Loaded");
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry, retryDelay: 0 } },
  });
  const draw = () =>
    render(
      <QueryClientProvider client={client}>
        <Page read={() => answer()} />
      </QueryClientProvider>
    );
  let view = draw();
  await screen.findByText("Loaded");
  const answersWith = (answers: readonly (Error | string)[]) => {
    const left = [...answers];
    answer = async () => {
      const next = left.shift();
      if (next === undefined) throw new Error("the page was read once too often");
      if (next instanceof Error) throw next;
      return next;
    };
  };
  return {
    client,
    close: () => {
      view.unmount();
      client.clear();
    },
    comeBack: async (...answers: readonly (Error | string)[]) => {
      view.unmount();
      answersWith(answers);
      view = draw();
      const first = shown();
      await act(async () => client.refetchQueries({ queryKey: KEY }));
      return [first, shown()];
    },
    readAgain: async (...answers: readonly (Error | string)[]) => {
      answersWith(answers);
      await act(() => client.refetchQueries({ queryKey: KEY }));
    },
  };
}

function shown(): string | null {
  return screen.getByTestId("page").textContent;
}

const coded = { code: "SOME_CODE", error: "Dispatch said so" };
const uncoded = { error: "a proxy said so" };

for (const [ending, error, keeps] of [
  ["the network fails", new NetworkError("/page", new TypeError("Failed to fetch")), true],
  ["it runs out of time", new RequestTimeoutError("/page", 30_000), true],
  ["a 429 with a code answers it", new ApiError(429, coded), true],
  ["a 429 with no code answers it", new ApiError(429, uncoded), true],
  ["a 500 with a code answers it", new ApiError(500, coded), true],
  ["a 503 with no code answers it", new ApiError(503, uncoded), true],
  ["a 403 with a code answers it", new ApiError(403, coded), false],
  ["a 403 with no code answers it", new ApiError(403, uncoded), false],
  ["a 404 with a code answers it", new ApiError(404, coded), false],
  ["a 404 with no code answers it", new ApiError(404, uncoded), false],
] as const) {
  test(`a later read ${keeps ? "keeps" : "takes away"} the page when ${ending}`, async () => {
    const page = await openPage();
    try {
      await page.readAgain(error);
      expect(shown()).toBe(keeps ? "Loaded" : "The page is gone");
    } finally {
      page.close();
    }
  });
}

test("a refused page stays away through a read with no answer, and comes back with a read that succeeds", async () => {
  const page = await openPage();
  try {
    await page.readAgain(refused);
    await page.readAgain(down);
    expect(shown()).toBe("The page is gone");
    await page.readAgain("Loaded again");
    expect(shown()).toBe("Loaded again");
    await page.readAgain(down);
    expect(shown()).toBe("Loaded again");
  } finally {
    page.close();
  }
});

test("a refusal stands when the same read's next attempt gets no answer", async () => {
  const page = await openPage(1);
  try {
    await page.readAgain(refused, down);
    expect(shown()).toBe("The page is gone");
  } finally {
    page.close();
  }
});

test("a refused page stays away for a reader who leaves it and comes back with no network", async () => {
  const page = await openPage();
  try {
    await page.readAgain(refused);
    const offline = new NetworkError("/page", new TypeError("Failed to fetch"));
    expect(await page.comeBack(offline, offline)).toEqual(["The page is gone", "The page is gone"]);
  } finally {
    page.close();
  }
});

test("a write's own answer does not bring a refused page back", async () => {
  const page = await openPage();
  try {
    await page.readAgain(refused);
    act(() => void page.client.setQueryData(KEY, "Written"));
    expect(shown()).toBe("The page is gone");
  } finally {
    page.close();
  }
});
