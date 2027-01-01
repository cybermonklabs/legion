import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { keptWriteOf, reloadWith } from "../../__tests__/reloaded-write";
import { answerRoute } from "../../__tests__/send-answers";
import { api, type WriteBounds } from "../../api/client";
import type { Ask } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import {
  agentWording,
  card,
  installAskCardApiMocks,
  keyedCard,
  openAsk,
  renderCard,
  rewrittenAt,
  thread,
} from "./ask-card-fixture";

installAskCardApiMocks();
beforeAll(warmMarkdownRenderer);

function startedRun(ask: Ask) {
  return {
    ask_id: ask.id,
    rewrite: {
      at: "2026-10-08T00:06:00Z",
      by: "person" as const,
      original: agentWording,
      state: "rewriting" as const,
    },
    started: true,
  };
}

function instructionsBox(id = "ask-1") {
  return card(id).queryByRole("textbox", { name: "Rewrite with instructions" });
}

test("Shift+R opens the instructions box above the question, and Enter sends them and closes it", async () => {
  const user = userEvent.setup();
  const ask = openAsk();
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(thread(ask));
  const rewriteAsk = spyOn(api, "rewriteAsk").mockResolvedValue(startedRun(ask));
  const { view } = renderCard(keyedCard(ask));
  try {
    act(() => card().getByRole("radio", { name: /^Ship/ }).focus());
    expect(instructionsBox()).toBeNull();
    await user.keyboard("{Shift>}R{/Shift}");
    const field = await card().findByRole("textbox", { name: "Rewrite with instructions" });
    expect(field).toHaveFocus();
    const box = view.container.querySelector("[data-rewrite-instructions]");
    const question = view.container.querySelector("[data-ask-question]");
    if (box === null || question === null) throw new Error("no box or no question drawn");
    expect(box.compareDocumentPosition(question) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(rewriteAsk).not.toHaveBeenCalled();

    await user.keyboard("shorter, keep the term lease mirror{Enter}");
    await waitFor(() =>
      expect(rewriteAsk.mock.calls).toEqual([
        [ask.id, keyedAttempt, "shorter, keep the term lease mirror"],
      ])
    );
    expect(instructionsBox()).toBeNull();
    expect(card().getByRole("button", { name: "More actions" })).toHaveFocus();
    expect((await card().findByRole("status")).textContent).toBe("Rewriting…");
  } finally {
    view.unmount();
    rewriteAsk.mockRestore();
    getAsk.mockRestore();
  }
});

test("a ready choice pressed as Safari presses it sends its instructions", async () => {
  const user = userEvent.setup();
  const ask = openAsk();
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(thread(ask));
  const rewriteAsk = spyOn(api, "rewriteAsk").mockResolvedValue(startedRun(ask));
  const safariPress = (event: MouseEvent) => {
    if (event.defaultPrevented) return;
    event.preventDefault();
    (document.activeElement as HTMLElement | null)?.blur();
  };
  const { view } = renderCard(keyedCard(ask));
  document.addEventListener("mousedown", safariPress);
  try {
    act(() => card().getByRole("radio", { name: /^Ship/ }).focus());
    await user.keyboard("{Shift>}R{/Shift}");
    expect(await card().findByRole("textbox", { name: "Rewrite with instructions" })).toHaveFocus();
    await user.click(card().getByRole("button", { name: "Shorter" }));
    await waitFor(() =>
      expect(rewriteAsk.mock.calls).toEqual([[ask.id, keyedAttempt, "Make it shorter."]])
    );
    expect(instructionsBox()).toBeNull();
  } finally {
    document.removeEventListener("mousedown", safariPress);
    view.unmount();
    rewriteAsk.mockRestore();
    getAsk.mockRestore();
  }
});

test("the menu's Rewrite with instructions… opens the box, Escape closes it with its text kept, and r sends none", async () => {
  const user = userEvent.setup();
  const ask = openAsk();
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(thread(ask));
  const rewriteAsk = spyOn(api, "rewriteAsk").mockResolvedValue(startedRun(ask));
  const { view } = renderCard(keyedCard(ask));
  try {
    await card().findByRole("radio", { name: /^Ship/ });
    await user.click(screen.getByRole("button", { name: "More actions" }));
    await user.click(await screen.findByRole("menuitem", { name: "Rewrite with instructions…" }));
    const field = await card().findByRole("textbox", { name: "Rewrite with instructions" });
    expect(field).toHaveFocus();
    await user.keyboard("plainer");
    await user.keyboard("{Escape}");
    expect(instructionsBox()).toBeNull();
    expect(rewriteAsk).not.toHaveBeenCalled();

    act(() => card().getByRole("radio", { name: /^Ship/ }).focus());
    await user.keyboard("{Shift>}R{/Shift}");
    expect(await card().findByRole("textbox", { name: "Rewrite with instructions" })).toHaveValue(
      "plainer"
    );
    await user.keyboard("{Escape}");

    act(() => card().getByRole("radio", { name: /^Ship/ }).focus());
    await user.keyboard("r");
    await waitFor(() => expect(rewriteAsk.mock.calls).toEqual([[ask.id, keyedAttempt, undefined]]));
    expect((await card().findByRole("status")).textContent).toBe("Rewriting…");
  } finally {
    view.unmount();
    rewriteAsk.mockRestore();
    getAsk.mockRestore();
  }
});

test("a failed run of instructions offers them back, selected, from its badge and from Shift+R", async () => {
  const user = userEvent.setup();
  const reason =
    'A rewrite keeps each option\'s label. Option 1 has the label "Go" in the rewrite, and "Ship" in the ask.';
  const instructions = "Rename Ship to Go.";
  const ask = openAsk({
    rewrite: {
      at: rewrittenAt,
      by: "person",
      instructions,
      original: agentWording,
      reason,
      state: "failed",
    },
  });
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(thread(ask));
  const rewriteAsk = spyOn(api, "rewriteAsk").mockResolvedValue(startedRun(ask));
  const { view } = renderCard(keyedCard(ask));
  const selected = (field: HTMLElement) => {
    const text = field as HTMLTextAreaElement;
    return text.value.slice(text.selectionStart, text.selectionEnd);
  };
  try {
    const badge = await card().findByRole("button", { name: "Rewrite failed" });
    expect(within(badge).getByTitle(`${reason} Change the instructions (Shift+R)`)).toBeTruthy();
    await user.click(badge);
    const field = await card().findByRole("textbox", { name: "Rewrite with instructions" });
    expect(field).toHaveFocus();
    expect(field).toHaveValue(instructions);
    expect(selected(field)).toBe(instructions);
    expect(rewriteAsk).not.toHaveBeenCalled();
    await user.keyboard("{Escape}");

    act(() => card().getByRole("radio", { name: /^Ship/ }).focus());
    await user.keyboard("{Shift>}R{/Shift}");
    const again = await card().findByRole("textbox", { name: "Rewrite with instructions" });
    expect(selected(again)).toBe(instructions);
    await user.keyboard("{Escape}");

    act(() => card().getByRole("radio", { name: /^Ship/ }).focus());
    await user.keyboard("r");
    await waitFor(() => expect(rewriteAsk.mock.calls).toEqual([[ask.id, keyedAttempt, undefined]]));
  } finally {
    view.unmount();
    rewriteAsk.mockRestore();
    getAsk.mockRestore();
  }
});

test("while a rewrite runs, Rewrite with instructions… is refused and Shift+R opens no box", async () => {
  const user = userEvent.setup();
  const ask = openAsk({
    rewrite: { at: rewrittenAt, by: "person", original: agentWording, state: "rewriting" },
  });
  const rewriteAsk = spyOn(api, "rewriteAsk");
  const { view } = renderCard(keyedCard(ask));
  try {
    expect((await card().findByRole("status")).textContent).toBe("Rewriting…");
    await user.click(screen.getByRole("button", { name: "More actions" }));
    const item = await screen.findByRole("menuitem", { name: "Rewrite with instructions…" });
    expect(item).toHaveAttribute("aria-disabled", "true");
    expect(item).toHaveAttribute("title", "A rewrite is running");
    await user.click(item);
    await user.keyboard("{Escape}");
    act(() => card().getByRole("radio", { name: /^Ship/ }).focus());
    await user.keyboard("{Shift>}R{/Shift}");
    expect(instructionsBox()).toBeNull();
    expect(rewriteAsk).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    rewriteAsk.mockRestore();
  }
});

test("a press that finds another run going keeps the box and its words, and says a rewrite is running", async () => {
  const user = userEvent.setup();
  const ask = openAsk();
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(thread(ask));
  const rewriteAsk = spyOn(api, "rewriteAsk").mockResolvedValue({
    ...startedRun(ask),
    started: false,
  });
  const { view } = renderCard(keyedCard(ask));
  try {
    act(() => card().getByRole("radio", { name: /^Ship/ }).focus());
    await user.keyboard("{Shift>}R{/Shift}");
    await card().findByRole("textbox", { name: "Rewrite with instructions" });
    await user.keyboard("Use plainer words.{Enter}");
    await waitFor(() =>
      expect(rewriteAsk.mock.calls).toEqual([[ask.id, keyedAttempt, "Use plainer words."]])
    );
    const field = await card().findByRole("textbox", { name: "Rewrite with instructions" });
    expect(field).toHaveValue("Use plainer words.");
    const box = view.container.querySelector<HTMLElement>("[data-rewrite-instructions]");
    if (box === null) throw new Error("no box drawn");
    expect(within(box).getByRole("status").textContent).toBe("A rewrite is running");
    await user.keyboard("{Enter}");
    expect(rewriteAsk).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    rewriteAsk.mockRestore();
    getAsk.mockRestore();
  }
});

test("instructions whose answer a reload cut off are in Pending changes after it", async () => {
  const user = userEvent.setup();
  const ask = openAsk();
  const instructions = "shorter, keep the term lease mirror";
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(thread(ask));
  const sent = answerRoute<(id: string, body: unknown, bounds: WriteBounds) => Promise<never>>(
    "POST",
    "/api/v2/asks/*/instructed-rewrites"
  ).mockImplementation(() => new Promise<never>(() => {}));
  const { view } = renderCard(keyedCard(ask));
  let key = "";
  let kept: Record<string, unknown> = {};
  try {
    act(() => card().getByRole("radio", { name: /^Ship/ }).focus());
    await user.keyboard("{Shift>}R{/Shift}");
    await card().findByRole("textbox", { name: "Rewrite with instructions" });
    await user.keyboard(`${instructions}{Enter}`);
    await waitFor(() => expect(sent).toHaveBeenCalledTimes(1));
    key = sent.mock.calls[0]?.[2].key ?? "";
    kept = keptWriteOf(key);
  } finally {
    view.unmount();
    getAsk.mockRestore();
  }

  const { client, writes } = reloadWith(key, kept);
  const pending = render(
    <QueryClientProvider client={client}>
      <PendingWritesIndicator />
    </QueryClientProvider>
  );
  try {
    expect(await pending.findByRole("note", { name: "Your text:" })).toHaveTextContent(
      instructions
    );
  } finally {
    pending.unmount();
    writes.clear();
  }
});
