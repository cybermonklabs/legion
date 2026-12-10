import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { api } from "../../api/client";
import type { Comment } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { userPreferenceStorageKey } from "../shell/userPreference";
import { OrderPicker } from "../threads/order-picker-fixture";
import { seedUnread } from "../threads/replies-fixture";
import { AskCard } from "./AskCard";
import { answeredAsk, installAskCardApiMocks, renderCard, thread } from "./ask-card-fixture";

beforeAll(warmMarkdownRenderer);
installAskCardApiMocks();
const KEY = userPreferenceStorageKey("alice", "inbox.thread-order");
const replies: Comment[] = [1, 2, 3, 4, 5].map((n) => ({
  anchor: null,
  ask_id: "ask-1",
  author: { id: "session-1", kind: "session" },
  body: `Retention reply ${n}`,
  created_at: `2026-10-08T0${n}:00:00Z`,
  edited_at: null,
  id: `retention-${n}`,
  issue_key: "CORE-1",
  reply_to: null,
  resolved: false,
  resolved_at: null,
  resolved_by: null,
  suggestion: null,
  turn: null,
  ...commentDeliveryFields(),
}));

for (const host of [
  "Conversation collapsed",
  "decision block collapsed",
  "inline control",
] as const) {
  for (const state of ["open", "answered"] as const) {
    test(`${host}, ${state}: switching order retains the thread node and open fold`, async () => {
      window.localStorage.setItem(KEY, "oldest");
      const ask = state === "open" ? answeredAsk({ answer: null, state: "open" }) : answeredAsk();
      const read = { ...thread(ask), replies };
      const getAsk = spyOn(api, "getAsk").mockResolvedValue(read);
      const queryClient = new QueryClient({
        defaultOptions: {
          queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
          mutations: { retry: false },
        },
      });
      seedUnread(queryClient, { issue: "CORE-1" }, []);
      const user = userEvent.setup();
      const { view } = renderCard(
        <>
          <OrderPicker />
          <AskCard
            ask={ask}
            initialThread={read}
            markRead
            variant="compact"
            frame={host === "decision block collapsed" ? "block" : undefined}
            thread={host === "inline control" ? "inline" : "collapsed"}
          />
        </>,
        queryClient
      );
      try {
        await waitFor(() => expect(queryClient.getQueryData(["whoami"])).toBeDefined());
        await user.click(await view.findByRole("button", { name: "Show 3 earlier replies" }));
        const before = view.getByTestId("thread-ask-1");
        expect(
          Array.from(
            before.querySelectorAll("li"),
            (li) => li.querySelector(".dispatch-markdown")?.textContent
          )
        ).toEqual(replies.map((r) => r.body));
        expect(within(before).getByRole("button", { name: "Show fewer replies" })).toHaveAttribute(
          "aria-expanded",
          "true"
        );
        await user.click(view.getByRole("button", { name: "Newest first" }));
        const after = view.getByTestId("thread-ask-1");
        const observed = {
          sameNode: before === after,
          beforeConnected: before.isConnected,
          foldOpen:
            within(after)
              .queryByRole("button", { name: "Show fewer replies" })
              ?.getAttribute("aria-expanded") === "true",
          replies: Array.from(
            after.querySelectorAll("li"),
            (li) => li.querySelector(".dispatch-markdown")?.textContent
          ),
        };
        console.log("RETENTION", JSON.stringify({ host, state, observed }));
        expect(observed).toEqual({
          sameNode: true,
          beforeConnected: true,
          foldOpen: true,
          replies: [...replies].reverse().map((r) => r.body),
        });
      } finally {
        view.unmount();
        getAsk.mockRestore();
        window.localStorage.removeItem(KEY);
      }
    });
  }
}
