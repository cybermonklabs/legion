import { expect, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { MemoryRouter } from "react-router-dom";
import { answerRequests } from "../../../__tests__/network";
import { issueCheckInQuery } from "../../../api/check-ins";
import { whoAmIQuery } from "../../../api/queries";
import { DispatchQueryClient } from "../../../api/query-client";
import { issue } from "../../margin/margin-fixture";
import { listed } from "../../refs/agent-name-fixture";
import { agentsQuery } from "../../refs/agent-registry";
import { writesOf } from "../../writes/useWrites";
import { HeadMenuSectionContext } from "../head-acts";
import { AskMoreMenu } from "../head-more";
import { CheckInDivider } from "./CheckInDivider";
import { CheckInFoot, CheckInSchedule } from "./CheckInFoot";
import { CheckInMoreSection, createAct } from "./CheckInMoreSection";
import { markTurnedOn } from "./turned-on";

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

const moved = { ...issue, check_in: { ...checkIn, thread_id: "comment-2" } };

function drawMore() {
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
          reference={{ id: "comment-2", key: issue.key, kind: "comment" }}
          sectionOf="comment-2"
          sessionAuthor={undefined}
        />
      </HeadMenuSectionContext>
      <textarea aria-label="Reply" />
    </QueryClientProvider>
  );
  return {
    client,
    more: screen.getByRole("button", { name: "More" }),
    user: userEvent.setup(),
    view,
  };
}

function holdMove() {
  const started = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  const sent: unknown[] = [];
  const keys = new Set<string>();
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
  const { client, more, user, view } = drawMore();
  return {
    client,
    finish: () => release.resolve(),
    keys,
    more,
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

test("a check-in move that fails says so in More, where the arrow keys and r reach Retry and Enter sends it again", async () => {
  let sent = 0;
  answerRequests(
    http.patch(`/api/v2/issues/${issue.key}`, () => {
      sent += 1;
      return sent === 1
        ? Response.json({ code: "ISSUE_CLOSED", error: "The issue is closed." }, { status: 409 })
        : Response.json(moved);
    }),
    http.get(`/api/v2/issues/${issue.key}`, () => Response.json(moved))
  );
  const { client, more, user, view } = drawMore();
  try {
    await user.click(more);
    await user.click(await screen.findByRole("menuitem", { name: "Move it here" }));
    const menu = screen.getByRole("menu", { name: "More" });
    expect(await within(menu).findByRole("alert")).toHaveTextContent("The issue is closed.");
    const retry = within(menu).getByRole("menuitem", { name: "Retry" });
    await user.keyboard("{ArrowDown}");
    expect(retry).toHaveFocus();
    await user.keyboard("{End}");
    expect(retry).not.toHaveFocus();
    await user.keyboard("r");
    expect(retry).toHaveFocus();
    await user.keyboard("{Enter}");
    await waitFor(() => expect(more).toHaveAttribute("aria-expanded", "false"));
    expect(more).toHaveFocus();
    expect(sent).toBe(2);
  } finally {
    view.unmount();
    client.clear();
  }
});

test("turning a check-in on names no prompt, and its question opens once with the words Dispatch stored, for the reader to change", async () => {
  expect(createAct("comment-1", "planner", 2).change).toEqual({
    interval_hours: 2,
    session_id: "planner",
    thread_id: "comment-1",
  });

  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const schedule = () => (
    <QueryClientProvider client={client}>
      <CheckInSchedule checkIn={checkIn as never} issueKey={issue.key} />
    </QueryClientProvider>
  );
  markTurnedOn("comment-1");
  const first = render(schedule());
  const question = await screen.findByRole("textbox", { name: "Question" });
  expect((question as HTMLTextAreaElement).value).toBe("What is ready to ship?");
  first.unmount();

  render(schedule());
  await act(async () => {});
  expect(screen.queryByRole("textbox", { name: "Question" })).toBeNull();
});

test.each([
  ["keeps the hidden daemon assigned on an untouched Save", false],
  ["saves the selected replacement for a hidden daemon", true],
] as const)("the check-in editor %s", async (_scenario, replace) => {
  const sent: unknown[] = [];
  answerRequests(
    http.patch(`/api/v2/issues/${issue.key}`, async ({ request }) => {
      sent.push(await request.json());
      return Response.json({ ...issue, check_in: checkIn });
    })
  );
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(agentsQuery().queryKey, [listed(checkIn.session_id, checkIn.session_title)]);
  const view = render(
    <QueryClientProvider client={client}>
      <CheckInFoot
        checkIn={{ ...checkIn, session_id: "", session_title: "" }}
        issueKey={issue.key}
      />
    </QueryClientProvider>
  );
  try {
    const user = userEvent.setup();
    await user.click(view.getByRole("button"));
    await user.click(await screen.findByRole("menuitem", { name: "Agent: dispatch…" }));
    const dialog = await screen.findByRole("dialog", { name: "The agent for this check-in" });
    const picker = within(dialog).getByRole("button", { name: "Agent dispatch" });
    expect(picker).toBeVisible();
    if (replace) {
      await user.click(picker);
      const replacement = await screen.findByRole("option", { name: /^Release bot/ });
      expect(screen.queryByRole("option", { name: /dispatch/ })).toBeNull();
      await user.click(replacement);
    }
    await user.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(dialog).not.toBeInTheDocument());
    expect(sent).toEqual(replace ? [{ check_in: { session_id: checkIn.session_id } }] : []);
  } finally {
    view.unmount();
    client.clear();
  }
});

test("only the visible writer in the reminder history links to an agent", async () => {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const hidden = {
    due_at: checkIn.now,
    id: "1",
    recorded_at: checkIn.now,
    session_id: "",
    session_title: "",
    text: checkIn.prompt,
    thread_id: checkIn.thread_id,
  };
  const visible = {
    ...hidden,
    id: "2",
    session_id: checkIn.session_id,
    session_title: checkIn.session_title,
  };
  const view = render(
    <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
      <QueryClientProvider client={client}>
        <CheckInDivider reminders={[hidden, visible]} unanswered={false} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await userEvent.setup().click(view.getByRole("button", { name: /^2 check-ins/ }));
    const history = within(view.getByRole("list"));
    expect(history.getAllByRole("link").map((link) => link.textContent)).toEqual(["Release bot"]);
    expect(history.getByText(/^dispatch\s+·/)).toBeVisible();
  } finally {
    view.unmount();
    client.clear();
  }
});
