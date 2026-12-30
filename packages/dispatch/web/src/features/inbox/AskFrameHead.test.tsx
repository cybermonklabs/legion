import { beforeAll, expect, spyOn, test } from "bun:test";
import { screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";

import { disarm } from "../../__tests__/armed-press";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { details, pickIn, signedInHolding } from "../../__tests__/issue-picks";
import { answerAskSnoozes, answerIssuePatches } from "../../__tests__/send-answers";
import { ApiError, api } from "../../api/client";
import { inboxQuery, issueQuery } from "../../api/queries";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { DISCARD_LABEL } from "../writes/write-words";
import { AskCard, type AskCardProps } from "./AskCard";
import {
  agentWording,
  answeredAsk,
  installAskCardApiMocks,
  openAsk,
  renderCard,
  rewrittenAt,
  thread,
} from "./ask-card-fixture";
import { SNOOZE_INDEFINITE } from "./snooze";
import { AskSnoozeWritesProvider } from "./useAskSnooze";

installAskCardApiMocks();
beforeAll(warmMarkdownRenderer);

function headCard(ask: AskCardProps["ask"], status = "todo"): ReactNode {
  return (
    <AskSnoozeWritesProvider>
      <AskCard
        ask={ask}
        head={{
          actions: { snoozes: true },
          issue: { status, title: "Flag rollout" },
          priority: { priority: 1, priority_from: null, resolved_priority: null },
        }}
        initialThread={thread(ask)}
      />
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

function openHead() {
  const open = openAsk();
  const client = signedInHolding([inboxQuery().queryKey, []]);
  const drawn = renderCard(headCard(open), client);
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
  const { head, view } = openHead();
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

test("the card head's open More menu hangs over the card and takes no room in the head", async () => {
  const user = userEvent.setup();
  const { head, view } = openHead();
  try {
    await user.click(within(head).getByRole("button", { name: /^More/u }));
    const menu = within(head).getByRole("menu");
    expect(menu).toHaveAttribute("data-ask-more-menu");
    expect(menu).toHaveClass("absolute", "top-full", "right-0", "z-30");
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
    const menu = within(head).getByRole("menu");
    const row = within(menu).getByRole("menuitem", { name: /^Copy session ID/u });
    const hiddenAtPress: boolean[] = [];
    row.addEventListener("click", () => hiddenAtPress.push(menu.hasAttribute("hidden")));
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
  { name: "snoozed until a time", until: IN_13_HOURS, words: "Back in 13 hours" },
  { name: "snoozed until cleared", until: SNOOZE_INDEFINITE, words: "Snoozed until you clear it" },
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
        "Snoozed untilyou clear it"
      );
      expect(room.querySelector("[data-ask-snoozed]")?.textContent).toBe(words);
      expect(view.container.querySelector("[data-ask-body] [data-ask-snoozed]")).toBeNull();
      expect(view.container.querySelector("[data-ask-snooze-room]")).toBeNull();
    } finally {
      view.unmount();
    }
  });
}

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
