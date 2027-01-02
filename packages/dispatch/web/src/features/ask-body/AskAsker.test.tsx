import { expect, spyOn, test } from "bun:test";
import type { Ask, AskRead } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { MemoryRouter } from "react-router-dom";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { statesOf } from "../../__tests__/registry-states";
import { api } from "../../api/client";
import { KeymapProvider } from "../../components/KeymapProvider";
import { subscriber } from "../inbox/ask-recipients-fixture";
import { AskAsker } from "./AskAsker";

const WATCHER = "b0b0b0b0b0b0b0b0";

const ask: Ask = {
  anchor: null,
  answer: null,
  artifact_id: null,
  asked_of: null,
  asked_of_at: null,
  asked_of_by: null,
  author: { id: "0123456789abcdef", kind: "session" },
  block_id: null,
  created_at: "2026-09-14T10:00:00Z",
  edited_at: null,
  id: "ask-1",
  issue_key: "CORE-1",
  kind: "question",
  multiple: false,
  opened_event_id: 1,
  options: [{ label: "Ship" }, { label: "Hold" }],
  question: "Ship it?",
  state: "open",
  urgency: "med",
};

const thread: AskRead = {
  answers: [],
  ask,
  claimant: null,
  edits: [],
  followers: [{ session_id: ask.author.id, since: ask.created_at }],
  replies: [],
  route: null,
  route_holder: null,
  route_status: null,
  route_status_reason: null,
};

function Card() {
  const [open, setOpen] = useState(false);
  return (
    <AskAsker ask={ask} onOpenChange={setOpen} open={open} thread={thread}>
      Asker
    </AskAsker>
  );
}

test.each(["Unfollow", "Unsubscribe"] as const)(
  "%s in the asker's panel asks over the open panel: Cancel and Escape give the focus back to it, and Confirm sends",
  async (action) => {
    const sent = {
      Unfollow: spyOn(api, "removeAskFollower").mockResolvedValue(undefined),
      Unsubscribe: spyOn(api, "unsubscribeIssueSession").mockResolvedValue(undefined),
    };
    const reads = [
      spyOn(api, "listAgentStates").mockImplementation(statesOf([])),
      spyOn(api, "getIssueSubscribers").mockResolvedValue({
        rows: [subscriber(WATCHER, "Watcher")],
      }),
    ];
    const client = new QueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
    });
    client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
    const view = render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <KeymapProvider>
            <Card />
          </KeymapProvider>
        </QueryClientProvider>
      </MemoryRouter>
    );
    const user = userEvent.setup();
    try {
      await user.click(screen.getByRole("button", { name: "Asker" }));
      const opener = await screen.findByRole("button", { name: action });
      for (const leave of ["Cancel", "Escape"]) {
        await user.click(opener);
        await act(afterFrameAndTasks);
        const question = screen.getByRole("dialog", { name: action });
        expect(opener, `the panel stays behind the question, before ${leave}`).toBeInTheDocument();
        if (leave === "Cancel")
          await user.click(within(question).getByRole("button", { name: "Cancel" }));
        else await user.keyboard("{Escape}");
        await act(afterFrameAndTasks);
        expect(screen.queryByRole("dialog", { name: action })).not.toBeInTheDocument();
        expect(opener, `the focus after ${leave}`).toHaveFocus();
      }
      expect(sent[action]).not.toHaveBeenCalled();
      await user.click(opener);
      await act(afterFrameAndTasks);
      await user.click(
        within(screen.getByRole("dialog", { name: action })).getByRole("button", {
          name: "Confirm",
        })
      );
      await waitFor(() => expect(sent[action]).toHaveBeenCalledTimes(1));
      expect(screen.queryByRole("dialog", { name: action })).not.toBeInTheDocument();
      expect(screen.getByRole("region", { name: "Recipients" })).toBeInTheDocument();
    } finally {
      view.unmount();
      for (const spy of [...Object.values(sent), ...reads]) spy.mockRestore();
    }
  }
);
