import { beforeAll, expect, test } from "bun:test";
import { waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";

import { details, pickIn, signedInHolding } from "../../__tests__/issue-picks";
import { answerAskSnoozes, answerIssuePatches } from "../../__tests__/send-answers";
import { ApiError } from "../../api/client";
import { inboxQuery, issueQuery } from "../../api/queries";
import type { Ask, AskAnswer } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { DISCARD_LABEL } from "../writes/write-words";
import { AskCard } from "./AskCard";
import type { AskCardHead } from "./AskFrameHead";
import { AskAssignWritesProvider } from "./AssignToMe";
import {
  answeredAsk,
  installAskCardApiMocks,
  openAsk,
  renderCard,
  thread,
} from "./ask-card-fixture";
import { AskSnoozeWritesProvider } from "./useAskSnooze";

installAskCardApiMocks();
beforeAll(warmMarkdownRenderer);

function headCard(
  ask: Ask,
  status = "todo",
  actions: AskCardHead["actions"] = { snoozes: true }
): ReactNode {
  return (
    <AskSnoozeWritesProvider>
      <AskAssignWritesProvider>
        <AskCard
          ask={ask}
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

function openHead(actions?: AskCardHead["actions"]) {
  const open = openAsk();
  const client = signedInHolding([inboxQuery().queryKey, []]);
  const drawn = renderCard(headCard(open, "todo", actions), client);
  const head = drawn.view.container.querySelector<HTMLElement>("[data-ask-card-head]");
  if (head === null) throw new Error("the card drew no head band");
  return { ...drawn, head, open };
}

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

for (const [selected, text, words] of [
  ["Approve", "", "Approved v7"],
  ["Request changes", "Name the rollback path.", "Changes requested"],
] as const) {
  test(`the head of an approval request answered with ${selected} says ${words}`, () => {
    const client = signedInHolding([inboxQuery().queryKey, []]);
    const { view } = renderCard(headCard(settledApproval(selected, text)), client);
    try {
      const head = view.container.querySelector<HTMLElement>("[data-ask-card-head]");
      if (head === null) throw new Error("the card drew no head band");
      const state = head.querySelector<HTMLElement>("[data-ask-head-status] [data-ask-state]");
      expect(state?.textContent).toBe(words);
      expect(state).toHaveAttribute("data-ask-state", "answered");
    } finally {
      view.unmount();
    }
  });
}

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
