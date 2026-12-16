import { beforeAll, expect, test } from "bun:test";
import { waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import type { Comment } from "../../api/types";
import { INBOX_OPEN_TEXT_BOX_ATTRIBUTE, inboxOpenPrefix } from "../../lib/inbox-open-end";
import { InboxOpenPaintScope } from "../../lib/inbox-open-paint";
import { WRAPPING_NAME_CLASS } from "../refs/byline-classes";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { AskCard } from "./AskCard";
import { answeredAsk, installAskCardApiMocks, renderCard, thread } from "./ask-card-fixture";

beforeAll(warmMarkdownRenderer);
installAskCardApiMocks();

for (const kind of ["question", "approval"] as const) {
  test(`an Inbox ${kind} marks authored content, not control labels or its heading`, async () => {
    const ask = answeredAsk({
      answer: null,
      kind,
      options: kind === "approval" ? [{ label: "Approve" }, { label: "Request changes" }] : [],
      state: "open",
    });
    const { view } = renderCard(
      <InboxOpenPaintScope threadId={ask.id}>
        <AskCard ask={ask} initialThread={thread(ask)} />
      </InboxOpenPaintScope>
    );
    try {
      const card = view.container.querySelector<HTMLElement>("[data-ask-card]");
      const question = view.container.querySelector<HTMLElement>("[data-ask-question]");
      const form = view.container.querySelector<HTMLElement>("[data-ask-answer-form]");
      expect(card).not.toHaveAttribute("elementtiming");
      expect(question).toHaveAttribute("data-inbox-open-body", "");
      expect(question).not.toHaveAttribute("elementtiming");
      expect(form).not.toHaveAttribute("data-inbox-open-body");
      const action = view.container.querySelector<HTMLElement>("[data-ask-action]");
      expect(action).not.toHaveAttribute("elementtiming");
      expect(action?.querySelector("[elementtiming]")).toBeNull();
      expect(action?.textContent).toBe(kind === "approval" ? "Ask back" : "Answer");
      await waitFor(() =>
        expect(
          question?.querySelector(`[elementtiming^="${inboxOpenPrefix("0", "ask-1")}"]`)
            ?.textContent
        ).toBe(ask.question)
      );
      // Authored words are timed inside a body; a React owner's own words, such as a byline's
      // name, in the inner box it builds for them.
      for (const target of card?.querySelectorAll("[elementtiming]") ?? []) {
        expect(
          target.closest("[data-inbox-open-body]") ??
            target.closest(`[${INBOX_OPEN_TEXT_BOX_ATTRIBUTE}]`)
        ).not.toBeNull();
      }
      const answer = view.container.querySelector("textarea") as HTMLTextAreaElement;
      await userEvent.setup().type(answer, "Kept draft");
      expect(answer).toHaveValue("Kept draft");
      expect(answer).toHaveFocus();
    } finally {
      view.unmount();
    }
  });
}

test("an answered Inbox ask tags its question and answer but not the Change answer control", async () => {
  const ask = answeredAsk();
  const { view } = renderCard(
    <InboxOpenPaintScope threadId={ask.id}>
      <AskCard ask={ask} initialThread={thread(ask)} />
    </InboxOpenPaintScope>
  );
  try {
    const record = view.container.querySelector("[data-ask-record]");
    expect(record).not.toHaveAttribute("elementtiming");
    const change = await view.findByRole("button", { name: "Change answer" });
    expect(change).not.toHaveAttribute("elementtiming");
    expect(change.querySelector("[elementtiming]")).toBeNull();
    expect(change.closest("[data-inbox-open-body]")).not.toBeNull();
    const witnesses = Array.from(
      view.container.querySelectorAll(`[elementtiming^="${inboxOpenPrefix("0", "ask-1")}"]`)
    );
    expect(witnesses.some((element) => element.textContent === ask.question)).toBe(true);
    expect(witnesses.some((element) => element.textContent === "First note")).toBe(true);
    await userEvent.setup().click(change);
    expect(await view.findByRole("textbox", { name: "Your answer" })).toHaveValue("First note");
  } finally {
    view.unmount();
  }
});

test("an ask outside the opt-in scope has no Inbox eligibility", () => {
  const ask = answeredAsk();
  const { view } = renderCard(<AskCard ask={ask} initialThread={thread(ask)} />);
  try {
    expect(view.container.querySelector("[data-inbox-open-body]")).toBeNull();
    expect(view.container.querySelector('[elementtiming^="inbox-open:"]')).toBeNull();
  } finally {
    view.unmount();
  }
});

test("an inline full answered result gives its question, record and unread reply their own scoped witnesses", async () => {
  const ask = answeredAsk();
  const reply: Comment = {
    anchor: null,
    ask_id: ask.id,
    author: { id: "bob", kind: "user" },
    body: "An unread inline reply.",
    created_at: "2026-10-08T03:00:00Z",
    edited_at: null,
    id: "reply-1",
    issue_key: "CORE-1",
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
    ...commentDeliveryFields(),
  };
  const { view } = renderCard(
    <InboxOpenPaintScope threadId={ask.id}>
      <div data-inbox-thread={ask.id}>
        <AskCard
          ask={ask}
          initialThread={{ ...thread(ask), replies: [reply] }}
          thread="inline"
          unread={new Set([reply.id])}
          variant="full"
        />
      </div>
    </InboxOpenPaintScope>
  );
  try {
    await view.findByRole("button", { name: "Change answer" });
    expect(view.container.textContent).toContain(ask.question);
    expect(view.container.textContent).toContain("First note");
    expect(view.container.textContent).toContain(reply.body);
    expect(view.queryByRole("button", { name: /Show.*repl/ })).toBeNull();
    const bodies = view.container.querySelectorAll("[data-inbox-open-body]");
    expect(bodies.length).toBeGreaterThan(3);
    for (const body of bodies) {
      expect(body).not.toHaveAttribute("elementtiming");
      expect(body.querySelector("[data-markdown-pending]")).toBeNull();
      expect(
        body
          .querySelector(`[elementtiming^="${inboxOpenPrefix("0", "ask-1")}"]`)
          ?.textContent?.trim()
      ).toBeTruthy();
    }
    const inlineWitnesses = Array.from(
      view.container.querySelectorAll<HTMLElement>(
        `[elementtiming^="${inboxOpenPrefix("0", "ask-1")}"]`
      )
    ).filter(
      (element) =>
        element.tagName === "SPAN" &&
        !element.matches(".block, .inline-block") &&
        element.className !== WRAPPING_NAME_CLASS &&
        !element.parentElement?.matches(".flex, .inline-flex, .grid, .inline-grid")
    );
    expect(
      inlineWitnesses.map((element) => ({
        tag: element.tagName,
        parent: element.parentElement?.tagName,
        text: element.textContent,
      }))
    ).toEqual([]);
    const replyText = Array.from(
      view.container.querySelectorAll(`[elementtiming^="${inboxOpenPrefix("0", "ask-1")}"]`)
    ).find((element) => element.textContent === reply.body);
    expect(replyText?.tagName).toBe("P");
    expect(replyText?.closest("[data-inbox-thread]")?.getAttribute("data-inbox-thread")).toBe(
      ask.id
    );
  } finally {
    view.unmount();
  }
});
