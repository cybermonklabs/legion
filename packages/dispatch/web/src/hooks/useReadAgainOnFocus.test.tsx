import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider, type QueryState } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";

import { useReadAgainOnFocus } from "./useReadAgainOnFocus";

const queryKey = ["read-again-on-focus"];

interface Shown {
  readonly failed: boolean;
  readonly failedRead: (state: QueryState) => boolean;
}

const never = () => false;
const always = () => true;

async function watching(initialProps: Shown) {
  const answers: ReturnType<typeof Promise.withResolvers<string>>[] = [];
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const queryFn = () => {
    const answer = Promise.withResolvers<string>();
    answers.push(answer);
    return answer.promise;
  };
  const read = client.prefetchQuery({ queryFn, queryKey });
  answers[0]?.resolve("first");
  await read;
  const view = renderHook(
    ({ failed, failedRead }: Shown) =>
      useReadAgainOnFocus({ failed, failedRead, queryKey, watches: true }),
    {
      initialProps,
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    }
  );
  return {
    answers,
    readOut: () =>
      act(async () => {
        void client.refetchQueries({ exact: true, queryKey });
      }),
    reads: () => answers.length,
    rerender: view.rerender,
    unmount: () => {
      view.unmount();
      client.clear();
    },
  };
}

const focusWindow = () =>
  act(async () => {
    window.dispatchEvent(new Event("focus"));
  });

test("a focus reads the text again where the page was marked failed after the watch began", async () => {
  const watch = await watching({ failed: false, failedRead: never });
  try {
    await focusWindow();
    expect(watch.reads()).toBe(1);

    watch.rerender({ failed: true, failedRead: never });
    await focusWindow();

    await waitFor(() => expect(watch.reads()).toBe(2));
  } finally {
    watch.unmount();
  }
});

test("a focus reads nothing again where the page's failed mark was cleared after the watch began", async () => {
  const watch = await watching({ failed: true, failedRead: never });
  try {
    watch.rerender({ failed: false, failedRead: never });
    await focusWindow();
    await act(async () => undefined);

    expect(watch.reads()).toBe(1);
  } finally {
    watch.unmount();
  }
});

test("a read that was out at the focus is read again by the failed-read test the page gives when it settles", async () => {
  const watch = await watching({ failed: false, failedRead: never });
  try {
    await watch.readOut();
    expect(watch.reads()).toBe(2);
    await focusWindow();

    watch.rerender({ failed: false, failedRead: always });
    await act(async () => watch.answers[1]?.resolve("second"));

    await waitFor(() => expect(watch.reads()).toBe(3));
  } finally {
    watch.unmount();
  }
});

test("a read that was out at the focus is not read again where the page's failed-read test stopped failing before it settled", async () => {
  const watch = await watching({ failed: false, failedRead: always });
  try {
    await watch.readOut();
    await focusWindow();

    watch.rerender({ failed: false, failedRead: never });
    await act(async () => watch.answers[1]?.resolve("second"));
    await act(async () => undefined);

    expect(watch.reads()).toBe(2);
  } finally {
    watch.unmount();
  }
});
