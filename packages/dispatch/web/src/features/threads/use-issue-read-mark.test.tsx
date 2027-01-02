import { expect, jest, spyOn, test } from "bun:test";
import type { DispatchEvent, UserIssueState, UserState } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";

import { realClock, settle } from "../../__tests__/fake-clock";
import { dwellOn, installIntersectionObserver } from "../../__tests__/intersection-observer";
import { answerIssueStates } from "../../__tests__/send-answers";
import { api } from "../../api/client";
import { useIssueReadMark } from "./use-issue-read-mark";

function headEvent(seq: number): DispatchEvent {
  return {
    actor: { id: "bob", kind: "user" },
    created_at: "2026-11-16T00:00:00Z",
    id: seq,
    issue_key: "CORE-1",
    notify: false,
    payload: {},
    seq,
    type: "issue.created",
  } as DispatchEvent;
}

function issueState(lastReadSeq: number): UserIssueState {
  return { dismissed: [], last_read_seq: lastReadSeq, pinned: false, seq: 0 };
}

function End(): ReactNode {
  return <p data-testid="end" ref={useIssueReadMark("CORE-1", true)} />;
}

function drawHook() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const view = render(
    <QueryClientProvider client={client}>
      <End />
    </QueryClientProvider>
  );
  return { client, mark: view.getByTestId("end"), view };
}

test("a read of the reader's state that runs while the mark is saved does not put the old number back", async () => {
  const viewport = installIntersectionObserver();
  const getMyState = spyOn(api, "getMyState").mockResolvedValue({ "CORE-1": issueState(1) });
  const getIssueEvents = spyOn(api, "getIssueEvents").mockResolvedValue([headEvent(7)]);
  const putIssueState = answerIssueStates().mockImplementation(async (_key, input) =>
    issueState(input.last_read_seq ?? 0)
  );
  try {
    const page = drawHook();
    const stored = () =>
      page.client.getQueryData<UserState>(["user-state"])?.["CORE-1"]?.last_read_seq;
    await waitFor(() => expect(stored()).toBe(1));
    await waitFor(() => expect(viewport.observed()).toContain(page.mark));
    const late = Promise.withResolvers<UserState>();
    getMyState.mockReturnValueOnce(late.promise).mockResolvedValue({ "CORE-1": issueState(7) });
    act(() => void page.client.invalidateQueries({ queryKey: ["user-state"] }));
    await waitFor(() => expect(getMyState).toHaveBeenCalledTimes(2));
    jest.useFakeTimers();
    try {
      await dwellOn(viewport, page.mark, { height: 1 });
    } finally {
      realClock();
    }
    await waitFor(() => expect(stored()).toBe(7));

    await act(async () => {
      late.resolve({ "CORE-1": issueState(1) });
      await settle();
    });
    expect(stored()).toBe(7);
    page.view.unmount();
  } finally {
    getMyState.mockRestore();
    getIssueEvents.mockRestore();
    putIssueState.mockRestore();
    viewport.restore();
  }
});
