import { expect, mock, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { answerRequests } from "../../../__tests__/network";
import { issueCheckInQuery } from "../../../api/check-ins";
import { whoAmIQuery } from "../../../api/queries";
import { DispatchQueryClient } from "../../../api/query-client";
import { issue } from "../../margin/margin-fixture";
import { writesOf } from "../../writes/write-store";
import { CheckInMoreSection } from "./CheckInMoreSection";

const checkIn = {
  id: "check-in-1",
  interval_hours: 4,
  mark: { kind: "", since: null },
  next_due_at: "2027-01-01T16:00:00Z",
  now: "2027-01-01T12:00:00Z",
  owner: "alice",
  prompt: "What is ready to ship?",
  session_id: "planner",
  session_title: "Release bot",
  state: "active",
  thread_id: "comment-1",
} as const;

test("a pending check-in move marks More busy and sends only one PATCH", async () => {
  const user = userEvent.setup();
  const started = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  const closed = mock();
  const sent: unknown[] = [];
  const moved = { ...issue, check_in: { ...checkIn, thread_id: "comment-2" } };
  answerRequests(
    http.patch(`/api/v2/issues/${issue.key}`, async ({ request }) => {
      sent.push(await request.json());
      started.resolve();
      await release.promise;
      return Response.json(moved);
    }),
    http.get(`/api/v2/issues/${issue.key}`, () => Response.json(moved))
  );
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(issueCheckInQuery(issue.key).queryKey, { check_in: checkIn });
  const view = render(
    <QueryClientProvider client={client}>
      <CheckInMoreSection
        close={closed}
        issueKey={issue.key}
        onChooseAgent={() => undefined}
        threadId="comment-2"
      />
    </QueryClientProvider>
  );
  try {
    const move = await screen.findByRole("menuitem", { name: "Move it here" });
    await user.click(move);
    await started.promise;
    await user.click(move);
    expect({
      busy: move.getAttribute("aria-busy"),
      disabled: move.getAttribute("aria-disabled"),
      writes: writesOf(client).rows().length,
    }).toEqual({ busy: "true", disabled: "true", writes: 1 });
    release.resolve();
    await waitFor(() => expect(closed).toHaveBeenCalledTimes(1));
    expect(sent).toEqual([{ check_in: { thread_id: "comment-2" } }]);
  } finally {
    await act(async () => {
      release.resolve();
      view.unmount();
    });
    client.clear();
  }
});
