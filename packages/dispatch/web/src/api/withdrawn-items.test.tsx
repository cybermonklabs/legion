import { expect, test } from "bun:test";
import {
  QueryClient,
  QueryClientProvider,
  QueryObserver,
  queryOptions,
  useQuery,
} from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { type ReactNode, useLayoutEffect } from "react";

import { ApiError } from "./client";
import { ASK_LOOKUP_KEY, ASK_THREAD_KEY, itemOfRead, keepItemRefusals } from "./item-refusals";
import { removeReaderReads } from "./query-client";
import { type ItemQuery, useWithdrawnItems } from "./withdrawn-items";

interface Row {
  readonly id: string;
  readonly key?: string;
}

interface Answer {
  readonly promise: Promise<string>;
  readonly reject: (reason: unknown) => void;
  readonly resolve: (words: string) => void;
}

interface Read {
  readonly answer: Answer;
  readonly id: string;
}

const ROW: Row = { id: "item-a" };

const NO_ROWS: readonly Row[] = [];

const LIST_KEY = ["list-of-items"] as const;

function keyOf(row: Row): readonly string[] {
  return [row.key === "second" ? ASK_LOOKUP_KEY : ASK_THREAD_KEY, row.id];
}

function drawn(rows: readonly Row[], options: { readonly staleTime?: number } = {}) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const reads: Read[] = [];
  const itemQuery = (row: Row): ItemQuery =>
    queryOptions({
      queryFn: () => {
        const answer = Promise.withResolvers<string>();
        reads.push({ answer, id: row.id });
        return answer.promise;
      },
      queryKey: keyOf(row),
      staleTime: options.staleTime ?? 0,
    });
  const view = renderHook(
    ({ rows: held }: { rows: readonly Row[] }) => {
      const items = useWithdrawnItems({
        idOf: (row: Row) => row.id,
        itemQuery,
        lists: [LIST_KEY],
      });
      useLayoutEffect(() => items.hold(held));
      return items.withdrawn;
    },
    {
      initialProps: { rows },
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    }
  );
  const latest = (): Read => {
    const read = reads.at(-1);
    if (read === undefined) throw new Error("no read started");
    return read;
  };
  return {
    client,
    reads,
    refuse: async (status: number) => {
      await act(async () => {
        latest().answer.reject(new ApiError(status, { error: `refused ${status}` }));
      });
    },
    succeed: async (words: string) => {
      await act(async () => {
        latest().answer.resolve(words);
      });
    },
    view,
    withdrawn: (id: string) => view.result.current(id),
  };
}

async function settle(): Promise<void> {
  await act(async () => {
    await Promise.resolve();
  });
}

test("a read that Dispatch answers 403 marks the item withdrawn", async () => {
  const page = drawn([ROW]);
  try {
    await waitFor(() => expect(page.reads.length).toBe(1));
    expect(page.withdrawn(ROW.id)).toBe(false);
    await page.refuse(403);
    await waitFor(() => expect(page.withdrawn(ROW.id)).toBe(true));
  } finally {
    page.view.unmount();
  }
});

test("a read that Dispatch answers 404 marks the item withdrawn", async () => {
  const page = drawn([ROW]);
  try {
    await waitFor(() => expect(page.reads.length).toBe(1));
    await page.refuse(404);
    await waitFor(() => expect(page.withdrawn(ROW.id)).toBe(true));
  } finally {
    page.view.unmount();
  }
});

test("a read that fails with 500 does not mark the item withdrawn", async () => {
  const page = drawn([ROW]);
  try {
    await waitFor(() => expect(page.reads.length).toBe(1));
    await page.refuse(500);
    await waitFor(() => expect(page.client.getQueryState(keyOf(ROW))?.status).toBe("error"));
    await settle();
    expect(page.withdrawn(ROW.id)).toBe(false);
  } finally {
    page.view.unmount();
  }
});

test("a read with no answer yet does not mark the item withdrawn", async () => {
  const page = drawn([ROW]);
  try {
    await waitFor(() => expect(page.reads.length).toBe(1));
    await settle();
    expect(page.client.getQueryState(keyOf(ROW))?.fetchStatus).toBe("fetching");
    expect(page.withdrawn(ROW.id)).toBe(false);
  } finally {
    page.view.unmount();
  }
});

test("the words of an older read that land after the refusal keep the item withdrawn", async () => {
  const page = drawn([ROW]);
  try {
    await waitFor(() => expect(page.reads.length).toBe(1));
    await page.refuse(403);
    await waitFor(() => expect(page.withdrawn(ROW.id)).toBe(true));
    const refusedAt = page.client.getQueryState(keyOf(ROW))?.errorUpdatedAt ?? 0;
    act(() => {
      page.client.setQueryData(keyOf(ROW), "Words read before the refusal", {
        updatedAt: refusedAt - 1,
      });
    });
    await settle();
    expect(page.client.getQueryState(keyOf(ROW))?.status).toBe("success");
    expect(page.withdrawn(ROW.id)).toBe(true);
  } finally {
    page.view.unmount();
  }
});

test("a read that starts after the refusal keeps no words while pending, and puts them back when it succeeds", async () => {
  const page = drawn([ROW]);
  try {
    await waitFor(() => expect(page.reads.length).toBe(1));
    await page.refuse(403);
    await waitFor(() => expect(page.withdrawn(ROW.id)).toBe(true));
    act(() => {
      void page.client.invalidateQueries({ queryKey: keyOf(ROW) });
    });
    await waitFor(() => expect(page.reads.length).toBe(2));
    await settle();
    expect(page.withdrawn(ROW.id)).toBe(true);
    await page.succeed("Words read after the refusal");
    await waitFor(() => expect(page.withdrawn(ROW.id)).toBe(false));
  } finally {
    page.view.unmount();
  }
});

test("a pending read of the item under another query keeps no words once one read was refused", async () => {
  const page = drawn([ROW]);
  try {
    await waitFor(() => expect(page.reads.length).toBe(1));
    await page.refuse(404);
    await waitFor(() => expect(page.withdrawn(ROW.id)).toBe(true));
    page.view.rerender({ rows: [{ ...ROW, key: "second" }] });
    await waitFor(() => expect(page.reads.length).toBe(2));
    await settle();
    expect(page.withdrawn(ROW.id)).toBe(true);
    await page.succeed("Words read after the refusal");
    await waitFor(() => expect(page.withdrawn(ROW.id)).toBe(false));
  } finally {
    page.view.unmount();
  }
});

test("a failed read after the refusal keeps the item withdrawn", async () => {
  const page = drawn([ROW]);
  try {
    await waitFor(() => expect(page.reads.length).toBe(1));
    await page.refuse(403);
    await waitFor(() => expect(page.withdrawn(ROW.id)).toBe(true));
    act(() => {
      void page.client.invalidateQueries({ queryKey: keyOf(ROW) });
    });
    await waitFor(() => expect(page.reads.length).toBe(2));
    await page.refuse(500);
    await waitFor(() =>
      expect(page.client.getQueryState(keyOf(ROW))?.fetchFailureReason).toBeInstanceOf(ApiError)
    );
    await settle();
    expect(page.withdrawn(ROW.id)).toBe(true);
  } finally {
    page.view.unmount();
  }
});

test("a row whose read the cache holds fresh is read again once it is held", async () => {
  const page = drawn([], { staleTime: Number.POSITIVE_INFINITY });
  try {
    act(() => {
      page.client.setQueryData(keyOf(ROW), "Words the list read");
    });
    page.view.rerender({ rows: [ROW] });
    await waitFor(() => expect(page.reads.length).toBe(1));
    await page.refuse(403);
    await waitFor(() => expect(page.withdrawn(ROW.id)).toBe(true));
  } finally {
    page.view.unmount();
  }
});

test("a withdrawn row that leaves the held rows because a list lists it again is not withdrawn, with no read of its own", async () => {
  const page = drawn([ROW]);
  try {
    await waitFor(() => expect(page.reads.length).toBe(1));
    await page.refuse(403);
    await waitFor(() => expect(page.withdrawn(ROW.id)).toBe(true));
    page.view.rerender({ rows: NO_ROWS });
    await settle();
    expect(keepItemRefusals(page.client).refused(itemOfRead(keyOf(ROW)) ?? "")).toBe(true);
    expect(page.withdrawn(ROW.id)).toBe(false);
    expect(page.reads.length).toBe(1);
  } finally {
    page.view.unmount();
  }
});

test("the words of an older read that land while a newer read is pending keep the item withdrawn", async () => {
  const page = drawn([ROW]);
  try {
    await waitFor(() => expect(page.reads.length).toBe(1));
    await page.refuse(403);
    await waitFor(() => expect(page.withdrawn(ROW.id)).toBe(true));
    const refusedAt = page.client.getQueryState(keyOf(ROW))?.errorUpdatedAt ?? 0;
    act(() => {
      void page.client.invalidateQueries({ queryKey: keyOf(ROW) });
    });
    await waitFor(() => expect(page.reads.length).toBe(2));
    act(() => {
      page.client.setQueryData(keyOf(ROW), "Words read before the refusal", {
        updatedAt: refusedAt - 1,
      });
    });
    await settle();
    expect(page.client.getQueryState(keyOf(ROW))?.status).toBe("success");
    expect(page.withdrawn(ROW.id)).toBe(true);
    await page.succeed("Words read after the refusal");
    await waitFor(() => expect(page.withdrawn(ROW.id)).toBe(false));
  } finally {
    page.view.unmount();
  }
});

test("a refusal the cache holds when the row is held withdraws the item before its own read answers", async () => {
  const page = drawn([]);
  try {
    await act(async () => {
      await page.client.prefetchQuery({
        queryFn: () => Promise.reject(new ApiError(403, { error: "refused 403" })),
        queryKey: keyOf(ROW),
      });
    });
    expect(page.client.getQueryState(keyOf(ROW))?.status).toBe("error");
    page.view.rerender({ rows: [ROW] });
    await waitFor(() => expect(page.reads.length).toBe(1));
    await settle();
    expect(page.withdrawn(ROW.id)).toBe(true);
    await page.succeed("Words read after the refusal");
    await waitFor(() => expect(page.withdrawn(ROW.id)).toBe(false));
  } finally {
    page.view.unmount();
  }
});

test("the item is withdrawn in the render that draws the refusal", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const reads: Answer[] = [];
  const query = queryOptions({
    queryFn: () => {
      const answer = Promise.withResolvers<string>();
      reads.push(answer);
      return answer.promise;
    },
    queryKey: keyOf(ROW),
  });
  const renders: { readonly refused: boolean; readonly withdrawn: boolean }[] = [];
  const view = renderHook(
    () => {
      const pane = useQuery({ ...query, enabled: false });
      const { hold, withdrawn } = useWithdrawnItems({
        idOf: (row: Row) => row.id,
        itemQuery: () => query,
        lists: [],
      });
      useLayoutEffect(() => hold([ROW]));
      renders.push({ refused: pane.status === "error", withdrawn: withdrawn(ROW.id) });
      return withdrawn;
    },
    {
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    }
  );
  try {
    await waitFor(() => expect(reads.length).toBe(1));
    await act(async () => {
      reads[0]?.reject(new ApiError(403, { error: "refused 403" }));
    });
    await waitFor(() => expect(view.result.current(ROW.id)).toBe(true));
    expect(renders.some((render) => render.refused && render.withdrawn)).toBe(true);
    expect(renders.filter((render) => render.refused && !render.withdrawn)).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("a read of the item that started before the refusal and succeeds after it keeps the item withdrawn", async () => {
  const page = drawn([ROW]);
  const second: Row = { ...ROW, key: "second" };
  const older = Promise.withResolvers<string>();
  try {
    await waitFor(() => expect(page.reads.length).toBe(1));
    act(() => {
      void page.client.prefetchQuery({ queryFn: () => older.promise, queryKey: keyOf(second) });
    });
    await page.refuse(403);
    await waitFor(() => expect(page.withdrawn(ROW.id)).toBe(true));
    page.view.rerender({ rows: [second] });
    await settle();
    expect(page.reads.length).toBe(1);
    await act(async () => {
      older.resolve("Words read before the refusal");
    });
    await waitFor(() => expect(page.client.getQueryState(keyOf(second))?.status).toBe("success"));
    await settle();
    expect(page.withdrawn(ROW.id)).toBe(true);
    act(() => {
      void page.client.invalidateQueries({ queryKey: keyOf(second) });
    });
    await waitFor(() => expect(page.reads.length).toBe(2));
    await page.succeed("Words read after the refusal");
    await waitFor(() => expect(page.withdrawn(ROW.id)).toBe(false));
  } finally {
    page.view.unmount();
  }
});

test("a refusal the cache holds over earlier words withdraws the item in the render that the hold's own commit starts", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const query = queryOptions({
    queryFn: () => new Promise<string>(() => undefined),
    queryKey: keyOf(ROW),
  });
  const renders: { readonly held: boolean; readonly withdrawn: boolean }[] = [];
  const view = renderHook(
    ({ rows }: { rows: readonly Row[] }) => {
      const { hold, withdrawn } = useWithdrawnItems({
        idOf: (row: Row) => row.id,
        itemQuery: () => query,
        lists: [],
      });
      useLayoutEffect(() => hold(rows));
      renders.push({ held: rows.length > 0, withdrawn: withdrawn(ROW.id) });
      return withdrawn;
    },
    {
      initialProps: { rows: [] as readonly Row[] },
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    }
  );
  try {
    client.setQueryData(keyOf(ROW), "Words read before the refusal");
    await act(async () => {
      await client.prefetchQuery({
        queryFn: () => Promise.reject(new ApiError(403, { error: "refused 403" })),
        queryKey: keyOf(ROW),
      });
    });
    expect(client.getQueryState(keyOf(ROW))?.status).toBe("error");
    const before = renders.length;
    view.rerender({ rows: [ROW] });
    expect(renders.slice(before)).toEqual([
      { held: true, withdrawn: false },
      { held: true, withdrawn: true },
    ]);
  } finally {
    view.unmount();
  }
});

function listOf(client: QueryClient) {
  const answers: Answer[] = [];
  const observer = new QueryObserver(client, {
    queryFn: () => {
      const answer = Promise.withResolvers<string>();
      answers.push(answer);
      return answer.promise;
    },
    queryKey: LIST_KEY,
    staleTime: Number.POSITIVE_INFINITY,
  });
  const stop = observer.subscribe(() => undefined);
  return {
    answers,
    data: () => client.getQueryData<string>(LIST_KEY),
    state: () => client.getQueryState(LIST_KEY),
    stop,
  };
}

test("a held row's refusal asks the page's list reads again once, and a list answer from before the refusal does not land", async () => {
  const page = drawn([ROW]);
  const list = listOf(page.client);
  try {
    await waitFor(() => expect(list.answers.length).toBe(1));
    await act(async () => list.answers[0]?.resolve("rows before"));
    act(() => {
      void page.client.refetchQueries({ queryKey: LIST_KEY });
    });
    await waitFor(() => expect(list.answers.length).toBe(2));
    await waitFor(() => expect(page.reads.length).toBe(1));
    await page.refuse(403);
    await waitFor(() => expect(page.withdrawn(ROW.id)).toBe(true));
    await waitFor(() => expect(list.answers.length).toBe(3));
    await act(async () => list.answers[1]?.resolve("rows from before the refusal"));
    await settle();
    expect(list.data(), "the answer from before the refusal").toBe("rows before");
    await act(async () => list.answers[2]?.resolve("rows after the refusal"));
    expect(list.data()).toBe("rows after the refusal");
    page.view.rerender({ rows: [ROW] });
    await settle();
    expect(list.answers.length, "asked once for one refusal").toBe(3);
  } finally {
    list.stop();
    page.view.unmount();
  }
});

test.each([{ status: 403 }, { status: 404 }])(
  "a held row's refusal ($status) while the list's first read is out cancels that read, and one fresh read answers the list with no error",
  async ({ status }) => {
    const page = drawn([ROW]);
    const list = listOf(page.client);
    try {
      await waitFor(() => expect(list.answers.length).toBe(1));
      expect(list.data(), "the list has no answer yet").toBeUndefined();
      await waitFor(() => expect(page.reads.length).toBe(1));
      await page.refuse(status);
      await waitFor(() => expect(page.withdrawn(ROW.id)).toBe(true));
      await waitFor(() => expect(list.answers.length, "a fresh list read").toBe(2));
      expect(list.state()?.status, "the cancelled first read").toBe("pending");
      await act(async () => list.answers[0]?.resolve("rows from before the refusal"));
      await settle();
      expect(list.data(), "the answer from before the refusal").toBeUndefined();
      await act(async () => list.answers[1]?.resolve("rows after the refusal"));
      expect(list.state()?.status).toBe("success");
      expect(list.data()).toBe("rows after the refusal");
      page.view.rerender({ rows: [ROW] });
      await settle();
      expect(list.answers.length, "one fresh read for one refusal").toBe(2);
    } finally {
      list.stop();
      page.view.unmount();
    }
  }
);

test("a held row's read that fails with 500 while the list's first read is out withdraws nothing, and that list read is neither cancelled nor asked again", async () => {
  const page = drawn([ROW]);
  const list = listOf(page.client);
  try {
    await waitFor(() => expect(list.answers.length).toBe(1));
    await waitFor(() => expect(page.reads.length).toBe(1));
    await page.refuse(500);
    await settle();
    expect(page.withdrawn(ROW.id), "the row after a 500").toBe(false);
    expect(list.state()?.fetchStatus, "the first list read").toBe("fetching");
    await act(async () => list.answers[0]?.resolve("rows of the first read"));
    expect(list.data()).toBe("rows of the first read");
    expect(list.answers.length, "no list read of its own").toBe(1);
  } finally {
    list.stop();
    page.view.unmount();
  }
});

test("a page that goes while a held row's read is out cancels its list reads and marks them old with no read", async () => {
  const page = drawn([ROW]);
  const list = listOf(page.client);
  await waitFor(() => expect(list.answers.length).toBe(1));
  await act(async () => list.answers[0]?.resolve("rows before"));
  list.stop();
  act(() => {
    void page.client.refetchQueries({ queryKey: LIST_KEY });
  });
  await waitFor(() => expect(list.answers.length).toBe(2));
  await waitFor(() => expect(page.reads.length).toBe(1));
  page.view.unmount();
  expect(list.state()?.fetchStatus, "the list read out is cancelled").toBe("idle");
  expect(list.state()?.isInvalidated, "the list is marked old").toBe(true);
  await act(async () => list.answers[1]?.resolve("rows from before the refusal"));
  await settle();
  expect(list.data()).toBe("rows before");
  expect(list.answers.length, "no read of its own").toBe(2);
});

test("a page that goes with no held row's read out leaves its list reads alone", async () => {
  const page = drawn([ROW]);
  const list = listOf(page.client);
  await waitFor(() => expect(list.answers.length).toBe(1));
  await act(async () => list.answers[0]?.resolve("rows before"));
  list.stop();
  await waitFor(() => expect(page.reads.length).toBe(1));
  await page.succeed("words");
  act(() => {
    void page.client.refetchQueries({ queryKey: LIST_KEY });
  });
  await waitFor(() => expect(list.answers.length).toBe(2));
  page.view.unmount();
  expect(list.state()?.fetchStatus).toBe("fetching");
  expect(list.state()?.isInvalidated).toBe(false);
  await act(async () => list.answers[1]?.resolve("rows read later"));
  expect(list.data()).toBe("rows read later");
});

test("a change of the reader forgets every refusal, and a row held for the next reader is not withdrawn", async () => {
  const page = drawn([ROW]);
  try {
    await waitFor(() => expect(page.reads.length).toBe(1));
    await page.refuse(403);
    await waitFor(() => expect(page.withdrawn(ROW.id)).toBe(true));
    act(() => removeReaderReads(page.client));
    expect(keepItemRefusals(page.client).refused(itemOfRead(keyOf(ROW)) ?? "")).toBe(false);
    expect(page.withdrawn(ROW.id)).toBe(false);
  } finally {
    page.view.unmount();
  }
});
