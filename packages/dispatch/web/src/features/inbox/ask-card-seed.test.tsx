import { beforeAll, expect, mock, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { act, waitFor } from "@testing-library/react";

import type { AskRead } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { AskCard } from "./AskCard";
import { answeredAsk, installAskCardApiMocks, renderCard, thread } from "./ask-card-fixture";
import { SnoozeWrites } from "./ask-snooze-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});
installAskCardApiMocks();

test("a second card seeds a thread without updating the first card during render", async () => {
  const ask = answeredAsk({ answer: null, state: "open" });
  const pending = Promise.withResolvers<AskRead>();
  const getThread = () => pending.promise;
  const seed = thread(ask);
  const first = <AskCard ask={ask} getAskThread={getThread} key="first" />;
  const { queryClient, rerender, view } = renderCard(first);

  try {
    await waitFor(() =>
      expect(queryClient.getQueryState(["ask-thread", ask.id])?.fetchStatus).toBe("fetching")
    );
    const errors: string[] = [];
    const previous = console.error;
    console.error = (...args: unknown[]) => {
      if (String(args[0]).includes("Cannot update a component")) {
        errors.push(args.map(String).join(" "));
      }
      previous(...args);
    };
    try {
      rerender([
        first,
        <AskCard ask={ask} getAskThread={getThread} initialThread={seed} key="second" />,
      ]);
    } finally {
      console.error = previous;
    }
    expect(errors).toEqual([]);
    expect(view.getAllByTestId(`ask-${ask.id}`)).toHaveLength(2);
    expect(queryClient.getQueryData<AskRead>(["ask-thread", ask.id])).toEqual(seed);
  } finally {
    view.unmount();
  }
});

test("a seed fills an existing idle thread with the Inbox snapshot's timestamp", () => {
  const ask = answeredAsk({ answer: null, state: "open" });
  const seed = thread(ask);
  const queryClient = new QueryClient();
  queryClient.getQueryCache().build(queryClient, {
    queryFn: () => Promise.resolve(seed),
    queryKey: ["ask-thread", ask.id],
  });
  const { view } = renderCard(
    <AskCard
      ask={ask}
      getAskThread={() => Promise.resolve(seed)}
      initialThread={seed}
      initialThreadUpdatedAt={1234}
    />,
    queryClient
  );
  try {
    const state = queryClient.getQueryState(["ask-thread", ask.id]);
    expect(state?.data).toEqual(seed);
    expect(state?.dataUpdatedAt).toBe(1234);
    expect(state?.fetchStatus).toBe("idle");
  } finally {
    view.unmount();
  }
});

test("a seed does not replace a thread the cache already holds", () => {
  const ask = answeredAsk({ answer: null, state: "open" });
  const seed = thread(ask);
  const newer = thread({ ...ask, question: "A newer question?" });
  const queryClient = new QueryClient();
  queryClient.setQueryData(["ask-thread", ask.id], newer, { updatedAt: 2345 });
  const { view } = renderCard(
    <AskCard ask={ask} initialThread={seed} initialThreadUpdatedAt={1234} />,
    queryClient
  );
  try {
    const state = queryClient.getQueryState(["ask-thread", ask.id]);
    expect(state?.data).toEqual(newer);
    expect(state?.dataUpdatedAt).toBe(2345);
  } finally {
    view.unmount();
  }
});

const SNOOZED_UNTIL = "2099-01-01T00:00:00Z";

test.each([SNOOZED_UNTIL, null])(
  "an existing unmarked thread uses its host's snooze value %s without rewriting the thread",
  async (until) => {
    const ask = answeredAsk({ answer: null, state: "open" });
    const key = ["ask-thread", ask.id];
    const cached = thread(ask);
    const seed: AskRead = { ...cached, mark: { id: ask.id, kind: "ask", snoozed_until: until } };
    const readThread = mock(async () => cached);
    const client = new QueryClient();
    client.setQueryData(key, cached);
    const { view } = renderCard(
      <SnoozeWrites>
        <AskCard
          ask={ask}
          getAskThread={readThread}
          head={{ actions: { snoozes: true } }}
          initialThread={seed}
        />
      </SnoozeWrites>,
      client
    );
    try {
      expect(
        view.getByRole("button", { name: until === null ? /^Snooze / : /^Un-snooze / })
      ).toBeVisible();
      expect(client.getQueryData<AskRead>(key)).toBe(cached);

      const updated = until === null ? SNOOZED_UNTIL : null;
      act(() => {
        client.setQueryData<AskRead>(key, {
          ...cached,
          mark: { id: ask.id, kind: "ask", snoozed_until: updated },
        });
      });
      await waitFor(() =>
        expect(
          view.getByRole("button", { name: updated === null ? /^Snooze / : /^Un-snooze / })
        ).toBeVisible()
      );
      expect(readThread).not.toHaveBeenCalled();
    } finally {
      view.unmount();
      client.clear();
    }
  }
);
