import { beforeAll, expect, spyOn, test } from "bun:test";
import type { Ask, AskAnswer } from "@legion/contracts";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { disarm } from "../../__tests__/armed-press";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { details, pickIn, signedInHolding } from "../../__tests__/issue-picks";
import { answerAskSnoozes, answerIssuePatches } from "../../__tests__/send-answers";
import { ApiError, api, type MyInboxRead } from "../../api/client";
import { inboxQuery, issueQuery } from "../../api/queries";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { DISCARD_LABEL } from "../writes/write-words";
import { AskCard, type AskCardProps } from "./AskCard";
import { AskCardHeadFrame } from "./AskCardHeadFrame";
import type { AskCardHead } from "./AskFrameHead";
import { AskAssignWritesProvider } from "./AssignToMe";
import {
  agentWording,
  answeredAsk,
  installAskCardApiMocks,
  openAsk,
  renderCard,
  rewrittenAt,
  thread,
} from "./ask-card-fixture";
import { ReadingViewSlotsContext } from "./reading-view-slots";
import { SNOOZE_INDEFINITE } from "./snooze";
import { AskSnoozeWritesProvider } from "./useAskSnooze";

installAskCardApiMocks();
beforeAll(warmMarkdownRenderer);

function headCard(
  ask: AskCardProps["ask"],
  status = "todo",
  actions: AskCardHead["actions"] = { snoozes: true }
): ReactNode {
  return (
    <AskSnoozeWritesProvider>
      <AskAssignWritesProvider>
        <AskCard
          ask={ask}
          headFrame={AskCardHeadFrame}
          head={{
            actions,
            issue: { status, title: "Flag rollout" },
            priority: { priority: 1, priority_from: null, resolved_priority: null },
          }}
          initialThread={thread(ask)}
        />
      </AskAssignWritesProvider>
    </AskSnoozeWritesProvider>
  );
}

function drawnHeadParts(head: HTMLElement): number {
  return [...head.children].filter(
    (part) =>
      !part.hasAttribute("data-ask-head-refusal") &&
      ((part.textContent ?? "") !== "" || part.childElementCount > 0)
  ).length;
}

function expectNoteOverHead(head: HTMLElement, alert: HTMLElement): void {
  const note = head.querySelector<HTMLElement>(":scope > [data-ask-head-refusal]");
  if (note === null) throw new Error("the card head drew no note over its band");
  expect(note).toContainElement(alert);
  expect(note).toHaveClass("absolute");
  expect(within(note).getByRole("button", { name: DISCARD_LABEL })).toBeTruthy();
  expect(note.querySelector("[title]")).toBeNull();
}

function ownInboxHolding(ask: Ask): MyInboxRead {
  return {
    answer: {
      counts: { asks_waiting: 1, by_type: {}, needs_you: 1, threads_unread: 0 },
      items: [{ ask, at: ask.created_at, kind: "ask", type: "decision" }],
      total: 1,
    },
    asOf: ask.created_at,
  } as unknown as MyInboxRead;
}

function openHead(actions?: AskCardHead["actions"]) {
  const open = openAsk();
  const client = signedInHolding([inboxQuery().queryKey, [open]]);
  const drawn = renderCard(headCard(open, "todo", actions), client);
  const head = drawn.view.container.querySelector<HTMLElement>("[data-ask-card-head]");
  if (head === null) throw new Error("the card drew no head band");
  return { ...drawn, head, open };
}

test("Try again in the framed badge's panel hands the focus on inside the card when the badge goes", async () => {
  const user = userEvent.setup();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const rewriteAsk = spyOn(api, "rewriteAsk").mockImplementation(() => new Promise(() => {}));
  const ask = openAsk({
    rewrite: {
      at: rewrittenAt,
      by: "person",
      original: agentWording,
      reason: "The rewrite changed an option's label.",
      state: "failed",
    },
  });
  const { view } = renderCard(
    <main>{headCard(ask)}</main>,
    signedInHolding([inboxQuery().queryKey, []])
  );
  try {
    await user.click(await screen.findByRole("button", { name: "Rewrite failed" }));
    const panel = await screen.findByRole("dialog", { name: "Rewrite failed" });
    within(panel)
      .getByRole("button", { name: /^Try again/u })
      .focus();
    await user.keyboard("{Enter}");
    expect(rewriteAsk).toHaveBeenCalledTimes(1);
    await afterFrameAndTasks();
    expect(screen.queryByRole("button", { name: "Rewrite failed" })).toBeNull();
    expect(view.getByTestId("ask-ask-1").contains(document.activeElement)).toBe(true);
  } finally {
    disarm();
    view.unmount();
    stopFocusFixup();
    rewriteAsk.mockRestore();
  }
});

test("Change the instructions in the framed badge's panel puts the cursor in the instructions box", async () => {
  const user = userEvent.setup();
  const ask = openAsk({
    rewrite: {
      at: rewrittenAt,
      by: "person",
      instructions: "Shorter.",
      original: agentWording,
      reason: "The rewrite changed an option's label.",
      state: "failed",
    },
  });
  const { view } = renderCard(headCard(ask), signedInHolding([inboxQuery().queryKey, []]));
  try {
    await user.click(await screen.findByRole("button", { name: "Rewrite failed" }));
    const panel = await screen.findByRole("dialog", { name: "Rewrite failed" });
    await user.click(within(panel).getByRole("button", { name: /^Change the instructions/u }));
    await afterFrameAndTasks();
    expect(screen.getByRole("textbox", { name: "Rewrite with instructions" })).toHaveFocus();
  } finally {
    disarm();
    view.unmount();
  }
});

test("a Snooze Dispatch refuses says so with Retry and adds no row to the card head", async () => {
  const user = userEvent.setup();
  const snoozeAsk = answerAskSnoozes().mockRejectedValue(
    new ApiError(422, { error: "Dispatch refused this snooze." })
  );
  const { head, open, view } = openHead();
  const getMyInbox = spyOn(api, "getMyInbox").mockResolvedValue(ownInboxHolding(open));
  try {
    const parts = drawnHeadParts(head);
    await pickIn(user, () => within(head).getByLabelText(/^Snooze /u), "Tomorrow");
    const alert = await within(view.container).findByRole("alert");
    expect(alert).toHaveTextContent("Dispatch refused this snooze.");
    expect(within(alert).getByRole("button", { name: "Retry" })).toBeTruthy();
    expect(drawnHeadParts(head)).toBe(parts);
    expectNoteOverHead(head, alert);
  } finally {
    view.unmount();
    snoozeAsk.mockRestore();
    getMyInbox.mockRestore();
  }
});

test("a priority pick Dispatch refuses says Dispatch's reason with Retry and adds no row to the card head", async () => {
  const user = userEvent.setup();
  const patchIssue = answerIssuePatches().mockRejectedValue(
    new ApiError(409, { code: "ISSUE_CLOSED", error: "CORE-1 is closed" })
  );
  const { head, view } = openHead();
  try {
    const parts = drawnHeadParts(head);
    await pickIn(
      user,
      () => within(head).getByRole("button", { name: /^Priority of CORE-1/u }),
      "P0"
    );
    const alert = await within(view.container).findByRole("alert");
    expect(alert).toHaveTextContent("CORE-1 is closed");
    expect(within(alert).getByRole("button", { name: "Retry" })).toBeTruthy();
    expect(drawnHeadParts(head)).toBe(parts);
    expectNoteOverHead(head, alert);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
  }
});

test("in the list of the head's priority the key 0 picks P0 at once, and its repeats pick nothing more", async () => {
  const user = userEvent.setup();
  const sent = Promise.withResolvers<never>();
  const patchIssue = answerIssuePatches().mockImplementation(async () => sent.promise);
  const { head, view } = openHead();
  try {
    await user.click(within(head).getByRole("button", { name: /^Priority of CORE-1/u }));
    await screen.findByRole("listbox", { name: "Priority of CORE-1 options" });
    await user.keyboard("{0>3/}");
    expect(screen.queryByRole("listbox")).toBeNull();
    expect(patchIssue).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
  }
});

test("Discard on a refused priority pick takes the note away, keeps the priority the issue holds and sends nothing more", async () => {
  const user = userEvent.setup();
  const patchIssue = answerIssuePatches().mockRejectedValue(
    new ApiError(409, { code: "ISSUE_CLOSED", error: "CORE-1 is closed" })
  );
  const { head, view } = openHead();
  try {
    const priority = () => within(head).getByRole("button", { name: /^Priority of CORE-1/u });
    expect(priority()).toHaveTextContent("P1");
    await pickIn(user, priority, "P0");
    const alert = await within(view.container).findByRole("alert");
    expect(alert).toHaveTextContent("CORE-1 is closed");
    await user.click(within(alert).getByRole("button", { name: DISCARD_LABEL }));
    await waitFor(() => expect(within(view.container).queryByRole("alert")).toBeNull());
    expect(head.querySelector("[data-ask-head-refusal]")?.childElementCount ?? 0).toBe(0);
    expect(priority()).toHaveTextContent("P1");
    expect(patchIssue).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
  }
});

test("Discard on a refused Assign to me takes the note away, keeps Assign to me and sends nothing more", async () => {
  const user = userEvent.setup();
  const patchIssue = answerIssuePatches().mockRejectedValue(
    new ApiError(409, { code: "CONFLICT", error: "CORE-1 holds another assignee already" })
  );
  const { head, view } = openHead({ assigns: true, unassigned: true, viewer: "alice" });
  try {
    await user.click(within(head).getByRole("button", { name: "Assign CORE-1 to me" }));
    const alert = await within(view.container).findByRole("alert");
    expect(alert).toHaveTextContent("CORE-1 holds another assignee already");
    expectNoteOverHead(head, alert);
    await user.click(within(alert).getByRole("button", { name: DISCARD_LABEL }));
    await waitFor(() => expect(within(view.container).queryByRole("alert")).toBeNull());
    expect(head.querySelector("[data-ask-head-refusal]")?.childElementCount ?? 0).toBe(0);
    expect(within(head).getByRole("button", { name: "Assign CORE-1 to me" })).toBeTruthy();
    expect(patchIssue).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
  }
});

test("on a phone More stays open and says Assigning until the assign settles, then shuts and takes the focus back", async () => {
  const user = userEvent.setup();
  const { happyDOM, innerWidth } = window as unknown as {
    happyDOM: { setViewport: (size: { width: number }) => void };
    innerWidth: number;
  };
  happyDOM.setViewport({ width: 390 });
  const save = Promise.withResolvers<never>();
  const patchIssue = answerIssuePatches().mockImplementation(async () => save.promise);
  const { view } = renderCard(
    <ReadingViewSlotsContext value={true}>
      {headCard(openAsk(), "todo", { assigns: true, unassigned: true, viewer: "alice" })}
    </ReadingViewSlotsContext>,
    signedInHolding([inboxQuery().queryKey, []])
  );
  try {
    const head = view.container.querySelector<HTMLElement>("[data-ask-card-head]");
    if (head === null) throw new Error("the card drew no head band");
    const inHead = head.querySelector<HTMLElement>("[data-head-assign]");
    if (inHead === null) throw new Error("the head drew no place for Assign to me");
    spyOn(inHead, "getClientRects").mockReturnValue([] as unknown as DOMRectList);
    const more = within(head).getByRole("button", { name: /^More/u });
    await user.click(more);
    const assign = screen.getByRole("menuitem", { name: "Assign CORE-1 to me" });
    await user.click(assign);
    expect(await screen.findByRole("menuitem", { name: "Assigning CORE-1 to you…" })).toBe(assign);
    expect(assign).toHaveFocus();
    expect(more).toHaveAttribute("aria-expanded", "true");

    save.reject(new ApiError(409, { code: "CONFLICT", error: "CORE-1 holds another assignee" }));
    expect(await view.findByRole("alert")).toHaveTextContent("CORE-1 holds another assignee");
    await waitFor(() => expect(more).toHaveAttribute("aria-expanded", "false"));
    expect(more).toHaveFocus();
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    happyDOM.setViewport({ width: innerWidth });
  }
});

function settledApproval(selected: string, text: string): Ask {
  const answer: AskAnswer = {
    at: "2026-10-08T01:00:00Z",
    selected: [selected],
    text,
    user: "alice",
  };
  return answeredAsk({
    answer,
    approval: {
      artifact_id: "artifact-1",
      documents: null,
      name: "spec.md",
      requested_version: 7,
      version: 7,
    },
    approval_artifact: { name: "spec.md", primary: true, project: "CORE", slug: "spec-md" },
    kind: "approval",
    options: [{ label: "Approve" }, { label: "Request changes" }],
    question: "Approve spec.md (version 7)?",
  });
}

for (const [selected, text, headline] of [
  ["Approve", "", /approved$/],
  ["Request changes", "Name the rollback path.", /requested changes$/],
] as const) {
  test(`the head of an approval request answered with ${selected} leaves the decision to the card's band`, async () => {
    const client = signedInHolding([inboxQuery().queryKey, []]);
    const { view } = renderCard(headCard(settledApproval(selected, text)), client);
    try {
      const head = view.container.querySelector<HTMLElement>("[data-ask-card-head]");
      if (head === null) throw new Error("the card drew no head band");
      await waitFor(() =>
        expect(
          view.container.querySelector("[data-ask-result-headline]")?.textContent?.trim()
        ).toMatch(headline)
      );
      const status = head.querySelector<HTMLElement>("[data-ask-head-status]");
      expect(status?.querySelector("[data-status-glyph]")).toHaveAttribute(
        "data-status-glyph",
        "todo"
      );
      expect(status?.querySelector("[data-ask-state]") ?? null).toBeNull();
      expect(head.textContent).not.toMatch(/Approved|Changes requested|Answered|v7/);
    } finally {
      view.unmount();
    }
  });
}

test("the head of a retracted ask keeps its end word, since the card shows no answer", () => {
  const client = signedInHolding([inboxQuery().queryKey, []]);
  const retracted = answeredAsk({
    answer: null,
    resolution: {
      actor: { id: "session-1", kind: "session" },
      at: "2026-10-08T03:00:00Z",
      kind: "retracted",
      reason: "Asked in the wrong issue.",
    },
    state: "resolved",
  });
  const { view } = renderCard(headCard(retracted), client);
  try {
    const head = view.container.querySelector<HTMLElement>("[data-ask-card-head]");
    if (head === null) throw new Error("the card drew no head band");
    const state = head.querySelector<HTMLElement>("[data-ask-head-status] [data-ask-state]");
    expect(state?.textContent).toBe("Retracted");
    expect(state).toHaveAttribute("data-ask-state", "resolved");
  } finally {
    view.unmount();
  }
});

test("the card head's open More menu hangs over the card and takes no room in the head", async () => {
  const user = userEvent.setup();
  const { head, view } = openHead();
  try {
    await user.click(within(head).getByRole("button", { name: /^More/u }));
    expect(head).not.toContainElement(screen.getByRole("menu", { name: /^More/u }));
  } finally {
    view.unmount();
  }
});

test("pressed as Safari presses it, More's menu stays open for its row and a second press of More closes it", async () => {
  const user = userEvent.setup();
  const { head, view } = openHead();
  const safariPress = (event: MouseEvent) => {
    event.preventDefault();
    const target = event.target as Element;
    const takesFocus = target.closest<HTMLElement>("[tabindex]");
    if (takesFocus === null) (document.activeElement as HTMLElement | null)?.blur();
    else takesFocus.focus();
  };
  document.addEventListener("mousedown", safariPress);
  try {
    const more = within(head).getByRole("button", { name: /^More/u });
    await user.click(more);
    const menu = screen.getByRole("menu");
    const row = within(menu).getByRole("menuitem", { name: /^Copy session ID/u });
    const hiddenAtPress: boolean[] = [];
    row.addEventListener("click", () => hiddenAtPress.push(!menu.isConnected));
    await user.click(row);
    expect(hiddenAtPress).toEqual([false]);
    expect(more).toHaveAttribute("aria-expanded", "true");
    await user.click(more);
    expect(more).toHaveAttribute("aria-expanded", "false");
  } finally {
    document.removeEventListener("mousedown", safariPress);
    view.unmount();
  }
});

for (const { closed, held, name, status } of [
  { closed: false, held: null, name: "an open issue", status: "todo" },
  { closed: true, held: null, name: "a done issue", status: "done" },
  {
    closed: true,
    held: "2026-09-12T10:00:00Z",
    name: "an issue its own read holds closed",
    status: "todo",
  },
] as const) {
  test(`the card head's priority of ${name} ${closed ? "is a value to read: a press opens no list" : "opens its list"}`, async () => {
    const user = userEvent.setup();
    const open = openAsk();
    const client = signedInHolding(
      [inboxQuery().queryKey, []],
      ...(held === null
        ? []
        : [[issueQuery("CORE-1").queryKey, { ...details, closed_at: held }] as const])
    );
    const { view } = renderCard(headCard(open, status), client);
    try {
      const head = view.container.querySelector<HTMLElement>("[data-ask-card-head]");
      if (head === null) throw new Error("the card drew no head band");
      const priority = within(head).getByRole("button", { name: /^Priority of CORE-1/u });
      await user.click(priority);
      if (closed) {
        expect(priority).toHaveAttribute("aria-disabled", "true");
        expect(within(view.baseElement).queryByRole("listbox")).toBeNull();
      } else {
        expect(priority).not.toHaveAttribute("aria-disabled", "true");
        expect(await within(view.baseElement).findByRole("listbox")).toBeTruthy();
      }
    } finally {
      view.unmount();
    }
  });
}

const IN_13_HOURS = new Date(Date.now() + 13 * 3_600_000 + 60_000).toISOString();

for (const { name, until, words } of [
  { name: "not snoozed", until: null, words: "" },
  { name: "snoozed until a time", until: IN_13_HOURS, words: "Snoozed: Back in 13 hours" },
  { name: "snoozed until cleared", until: SNOOZE_INDEFINITE, words: "Snoozed: Until you clear it" },
] as const) {
  test(`below 768 px an open card ${name} holds the snooze words in the head's one snooze room, and its body holds no snooze line`, () => {
    const client = signedInHolding([inboxQuery().queryKey, []]);
    const { view } = renderCard(headCard({ ...openAsk(), snoozed_until: until }), client);
    try {
      const head = view.container.querySelector<HTMLElement>("[data-ask-card-head]");
      if (head === null) throw new Error("the card drew no head band");
      const rooms = head.querySelectorAll<HTMLElement>("[data-head-snooze-room]");
      expect(rooms).toHaveLength(1);
      const room = rooms[0] as HTMLElement;
      expect(room).toHaveClass("md:hidden");
      expect(room.querySelector("[data-head-snooze-sizes]")?.textContent).toBe(
        "Until you59 minutes"
      );
      expect(room.querySelector("[data-ask-snoozed]")?.textContent).toBe(words);
      expect(room.querySelector("[data-ask-snoozed]")).toHaveAttribute("role", "status");
      expect(view.container.querySelector("[data-ask-body] [data-ask-snoozed]")).toBeNull();
      expect(view.container.querySelector("[data-ask-snooze-room]")).toBeNull();
    } finally {
      view.unmount();
    }
  });
}

test("a list of snooze times that is open when the card is snoozed elsewhere stays shut once it is un-snoozed", async () => {
  const user = userEvent.setup();
  const client = signedInHolding([inboxQuery().queryKey, []]);
  const card = (snoozed_until: string | null) => headCard({ ...openAsk(), snoozed_until });
  const { rerender, view } = renderCard(card(null), client);
  const snooze = () => view.getByRole("button", { name: /^Snooze /u });
  try {
    await user.click(snooze());
    expect(await screen.findByRole("listbox", { name: /^Snooze .* options$/u })).toBeVisible();
    rerender(card(SNOOZE_INDEFINITE));
    expect(view.getByRole("button", { name: /^Un-snooze /u })).toBeVisible();
    rerender(card(null));
    expect(snooze()).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByRole("listbox")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a settled card's head, which offers no Snooze, holds no snooze room", () => {
  const client = signedInHolding([inboxQuery().queryKey, []]);
  const { view } = renderCard(headCard(answeredAsk()), client);
  try {
    const head = view.container.querySelector<HTMLElement>("[data-ask-card-head]");
    if (head === null) throw new Error("the card drew no head band");
    expect(head.querySelector("[data-head-snooze-room]")).toBeNull();
  } finally {
    view.unmount();
  }
});
