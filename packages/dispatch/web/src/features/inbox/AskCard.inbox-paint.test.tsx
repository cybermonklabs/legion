import { beforeAll, expect, test } from "bun:test";
import { waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { InboxOpenPaintScope } from "../../lib/inbox-open-paint";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { AskCard } from "./AskCard";
import { answeredAsk, installAskCardApiMocks, renderCard, thread } from "./ask-card-fixture";

beforeAll(warmMarkdownRenderer);
installAskCardApiMocks();

for (const kind of ["question", "approval"] as const) {
  test(`an Inbox ${kind} marks the question and real control text, never its heading`, async () => {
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
      expect(form).toHaveAttribute("data-inbox-open-body", "");
      const action = view.container.querySelector<HTMLElement>("[data-ask-action]");
      expect(action?.firstElementChild?.getAttribute("elementtiming")).toStartWith(
        "inbox-open:ask-1:"
      );
      expect(action?.textContent).toBe(kind === "approval" ? "Ask back" : "Answer");
      await waitFor(() =>
        expect(question?.querySelector('[elementtiming^="inbox-open:ask-1:"]')?.textContent).toBe(
          ask.question
        )
      );
      for (const target of card?.querySelectorAll("[elementtiming]") ?? []) {
        expect(target.closest("[data-inbox-open-body]")).not.toBeNull();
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

test("an answered Inbox ask tags its question, answer and Change answer without remounting the form", async () => {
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
    expect(change.firstElementChild?.getAttribute("elementtiming")).toStartWith(
      "inbox-open:ask-1:"
    );
    expect(change.closest("[data-inbox-open-body]")).not.toBeNull();
    const witnesses = Array.from(
      view.container.querySelectorAll('[elementtiming^="inbox-open:ask-1:"]')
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
