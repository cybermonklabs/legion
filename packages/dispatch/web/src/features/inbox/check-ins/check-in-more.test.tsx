import { expect, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import type { ReactNode } from "react";
import { expectWords, pressHeld } from "../../../__tests__/held-press";
import { answerRequests } from "../../../__tests__/network";
import { issueCheckInQuery } from "../../../api/check-ins";
import { whoAmIQuery } from "../../../api/queries";
import { DispatchQueryClient } from "../../../api/query-client";
import { comment, issue } from "../../margin/margin-fixture";
import { commentQuery } from "../../refs/reference-target";

import { writesOf } from "../../writes/useWrites";
import { HeadMenuSectionContext } from "../head-acts";
import { AskMoreMenu } from "../head-more";
import { CheckInFoot } from "./CheckInFoot";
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
    expectWords(move, { words: "Moving it here…" });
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
    const move = await screen.findByRole("menuitem", { name: "Moving it here…" });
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

function holdRefusal(part: ReactNode, live: typeof checkIn | null) {
  const answer = Promise.withResolvers<void>();
  const sent: unknown[] = [];
  answerRequests(
    http.patch(`/api/v2/issues/${issue.key}`, async ({ request }) => {
      sent.push(await request.json());
      await answer.promise;
      return Response.json({ code: "CHECK_IN_REFUSED", error: "Not now." }, { status: 409 });
    })
  );
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(issueCheckInQuery(issue.key).queryKey, { check_in: live });
  client.setQueryData(commentQuery("comment-2").queryKey, {
    comment: {
      ...comment("comment-2", "Shipped.", "2027-01-01T09:00:00Z"),
      author: { id: "planner", kind: "session" },
    },
    replies: [],
  } as never);
  const view = render(<QueryClientProvider client={client}>{part}</QueryClientProvider>);
  return {
    refuse: () => act(async () => answer.resolve()),
    sent,
    async unmount() {
      await act(async () => {
        answer.resolve();
        view.unmount();
      });
      client.clear();
    },
    user: userEvent.setup(),
  };
}

test.each([
  ["a new schedule", "menuitemradio", "Every 2 hours"],
  ["Pause", "menuitem", "Pause"],
  ["Turn off", "menuitem", "Turn off"],
] as const)(
  "a check-in's line says Saving… while %s is out, and no more once it is refused",
  async (_what, role, name) => {
    const held = holdRefusal(<CheckInFoot checkIn={checkIn} issueKey={issue.key} />, checkIn);
    try {
      const trigger = screen.getByRole("button", { name: /^(Next check-in|Check-in due)/ });
      await held.user.click(trigger);
      await held.user.click(await screen.findByRole(role, { name }));
      await waitFor(() => expect(held.sent).toHaveLength(1));
      expect(screen.getByRole("status").textContent).toBe("Saving…");
      expect(trigger).toHaveAttribute("aria-disabled", "true");

      await held.refuse();
      expect(await screen.findByText("Not now.")).toBeInTheDocument();
      expect(screen.queryByRole("status")).not.toBeInTheDocument();
    } finally {
      await held.unmount();
    }
  }
);

test("Save of a check-in's question says Saving… while it is out, and Save again once it is refused", async () => {
  const held = holdRefusal(<CheckInFoot checkIn={checkIn} issueKey={issue.key} />, checkIn);
  try {
    await held.user.click(screen.getByRole("button", { name: /^(Next check-in|Check-in due)/ }));
    await held.user.click(await screen.findByRole("menuitem", { name: "Edit the question…" }));
    await held.user.type(await screen.findByRole("textbox", { name: "Question" }), " By when?");
    const save = screen.getByRole("button", { name: "Save" });
    await pressHeld(held.user, save, {
      busy: { words: "Saving…" },
      name: "Save",
      sent: () => held.sent.length,
    });
    expect(screen.queryByRole("status")).not.toBeInTheDocument();

    await held.refuse();
    expect(await screen.findByText("Not now.")).toBeInTheDocument();
    expectWords(save, { words: "Save" });
  } finally {
    await held.unmount();
  }
});

test("the schedule pressed for a new check-in says that it saves, and the others keep their words", async () => {
  const held = holdRefusal(
    <CheckInMoreSection
      close={() => undefined}
      issueKey={issue.key}
      onChooseAgent={() => undefined}
      threadId="comment-2"
    />,
    null
  );
  try {
    const pressed = screen.getByRole("menuitem", { name: "Every 2 hours" });
    await pressHeld(held.user, pressed, {
      busy: { words: "Every 2 hours: saving…" },
      name: "Every 2 hours",
      sent: () => held.sent.length,
    });
    expectWords(screen.getByRole("menuitem", { name: "Every hour" }), { words: "Every hour" });

    await held.refuse();
    expect(await screen.findByText("Not now.")).toBeInTheDocument();
    expectWords(pressed, { words: "Every 2 hours" });
  } finally {
    await held.unmount();
  }
});

test("the pressed row of the More menu stays with the focus while its write is out, also once the live event says that the check-in is here", async () => {
  const moveWrite = holdMove();
  const { client, more, user } = moveWrite;
  try {
    await user.click(more);
    const move = await moveWrite.start();
    act(() => move.focus());
    act(() => {
      client.setQueryData(issueCheckInQuery(issue.key).queryKey, {
        check_in: { ...checkIn, thread_id: "comment-2" },
      });
    });
    expect(move).toHaveFocus();
    expectWords(move, { words: "Moving it here…" });
    moveWrite.finish();
    await waitFor(() => expect(more).toHaveAttribute("aria-expanded", "false"));
    expect(more).toHaveFocus();
  } finally {
    await moveWrite.unmount();
  }
});
