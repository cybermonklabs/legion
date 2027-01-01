import { expect, test } from "bun:test";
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
import { HeadMenuSectionContext } from "../head-acts";
import { AskMoreMenu } from "../head-more";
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

function holdMove() {
  const user = userEvent.setup();
  const started = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  const sent: unknown[] = [];
  const keys = new Set<string>();
  const moved = { ...issue, check_in: { ...checkIn, thread_id: "comment-2" } };
  answerRequests(
    http.patch(`/api/v2/issues/${issue.key}`, async ({ request }) => {
      const key = request.headers.get("Idempotency-Key");
      if (key !== null) keys.add(key);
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
      <HeadMenuSectionContext
        value={(threadId, close) => (
          <CheckInMoreSection
            close={close}
            issueKey={issue.key}
            onChooseAgent={() => undefined}
            threadId={threadId}
          />
        )}
      >
        <AskMoreMenu
          label={issue.key}
          namesQuestion={false}
          openPage={undefined}
          reference={undefined}
          sectionOf="comment-2"
          sessionAuthor={undefined}
        />
      </HeadMenuSectionContext>
      <textarea aria-label="Reply" />
    </QueryClientProvider>
  );
  return {
    client,
    finish: () => release.resolve(),
    keys,
    more: screen.getByRole("button", { name: "More" }),
    sent,
    user,
    async start() {
      const move = await screen.findByRole("menuitem", { name: "Move it here" });
      await user.click(move);
      await started.promise;
      return move;
    },
    async unmount() {
      await act(async () => {
        release.resolve();
        view.unmount();
      });
      client.clear();
    },
  };
}

test("a pending check-in move marks More busy and sends only one PATCH", async () => {
  const moveWrite = holdMove();
  const { client, more, user } = moveWrite;
  try {
    await user.click(more);
    const move = await moveWrite.start();
    await user.click(move);
    expect({
      busy: move.getAttribute("aria-busy"),
      disabled: move.getAttribute("aria-disabled"),
      writes: writesOf(client).rows().length,
    }).toEqual({ busy: "true", disabled: "true", writes: 1 });
    moveWrite.finish();
    await waitFor(() => expect(more).toHaveAttribute("aria-expanded", "false"));
    expect(more).toHaveFocus();
    expect(moveWrite.sent).toEqual([{ check_in: { thread_id: "comment-2" } }]);
  } finally {
    await moveWrite.unmount();
  }
});

test("reopening More keeps a check-in move busy while its PATCH is out", async () => {
  const moveWrite = holdMove();
  const { client, more, user } = moveWrite;
  try {
    await user.click(more);
    const first = await moveWrite.start();
    await user.click(more);
    expect(first).not.toBeInTheDocument();
    await user.click(more);
    const move = await screen.findByRole("menuitem", { name: "Move it here" });
    const busy = move.getAttribute("aria-busy");
    const disabled = move.getAttribute("aria-disabled");
    await user.click(move);
    moveWrite.finish();
    await waitFor(() => expect(client.isMutating()).toBe(0));

    expect({ busy, disabled, keys: moveWrite.keys.size, requests: moveWrite.sent.length }).toEqual({
      busy: "true",
      disabled: "true",
      keys: 1,
      requests: 1,
    });
  } finally {
    await moveWrite.unmount();
  }
});

test("a check-in move that lands after More closes leaves focus in the reply box", async () => {
  const moveWrite = holdMove();
  const { client, more, user } = moveWrite;
  try {
    await user.click(more);
    await moveWrite.start();
    await user.click(more);
    expect(more).toHaveAttribute("aria-expanded", "false");
    const reply = screen.getByRole("textbox", { name: "Reply" });
    await user.type(reply, "Draft in progress");
    expect(reply).toHaveFocus();

    moveWrite.finish();
    await waitFor(() => expect(client.isMutating()).toBe(0));
    expect(reply).toHaveFocus();
    expect(reply).toHaveValue("Draft in progress");
  } finally {
    await moveWrite.unmount();
  }
});
