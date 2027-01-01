import { expect, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";

import { signedInClient } from "../../__tests__/reloaded-write";
import { askFollowerRequest } from "../../api/client";
import { unfollowWrite } from "../inbox/unfollow-write";
import { useListedWrite } from "./useListedWrite";
import { writesOf } from "./write-store";

function renderUnfollow<P extends { readonly list: string }>(
  options: (props: P) => {
    readonly hold?: (read: Promise<unknown>) => Promise<unknown>;
    readonly write: () => Promise<void>;
  },
  initialProps: P
) {
  const client = signedInClient();
  const hook = renderHook(
    (props: P) => {
      const { hold, write } = options(props);
      return useListedWrite<string>({
        ...unfollowWrite,
        ...(hold === undefined ? {} : { holdThrough: hold }),
        label: ({ sessionId }) => `${sessionId} taken off this ask`,
        list: props.list,
        readOf: (ask) => ["ask-thread", ask],
        request: (press) => askFollowerRequest(press.list, press.sessionId),
        subjectOf: (ask) => `followers:${ask}`,
        write,
      });
    },
    {
      initialProps,
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    }
  );
  return { hook, writes: writesOf(client) };
}

test("a press reads pending on the list it was made in, and not on another list drawn while it is out", async () => {
  const answer = Promise.withResolvers<void>();
  const { hook, writes } = renderUnfollow(() => ({ write: () => answer.promise }), {
    list: "ask-1",
  });
  try {
    act(() => hook.result.current.mutate("agent-1"));
    await waitFor(() => expect(hook.result.current.isPending).toBe(true));
    hook.rerender({ list: "ask-2" });
    expect(hook.result.current.isPending).toBe(false);
    hook.rerender({ list: "ask-1" });
    expect(hook.result.current.isPending).toBe(true);
  } finally {
    await act(async () => answer.resolve());
    hook.unmount();
    writes.clear();
  }
});

test("a landed press reads its list back through the holdThrough of the newest render", async () => {
  const answer = Promise.withResolvers<void>();
  const held: string[] = [];
  const { hook, writes } = renderUnfollow(
    ({ page }: { readonly list: string; readonly page: string }) => ({
      hold: (read) => {
        held.push(page);
        return read;
      },
      write: () => answer.promise,
    }),
    { list: "ask-1", page: "first" }
  );
  try {
    act(() => hook.result.current.mutate("agent-1"));
    await waitFor(() => expect(hook.result.current.isPending).toBe(true));
    hook.rerender({ list: "ask-1", page: "newest" });
    await act(async () => answer.resolve());
    await waitFor(() => expect(hook.result.current.isPending).toBe(false));
    expect(held).toEqual(["newest"]);
  } finally {
    hook.unmount();
    writes.clear();
  }
});
