import { beforeAll, expect, spyOn, test } from "bun:test";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { api } from "../../api/client";
import type { Ask } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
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

// Rewrite with instructions on the ask card (dispatch://INFRA-8756): `Shift+R` and the menu's
// Rewrite with instructions… open a box above the question, Enter sends what it holds as the
// Rewrite's instructions, a failed run of instructions offers them back, and `r` stays a Rewrite
// with none.

installAskCardApiMocks();
// An option's name is empty until the Markdown engine has loaded (`markdown-engine.ts`), and the
// rows read options by their names, so the engine is loaded before the rows begin.
beforeAll(warmMarkdownRenderer);

/** Dispatch's answer to a press of Rewrite on `ask`: the run started. */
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

/** The box a Rewrite's instructions are typed in, on the card drawn for `id`, where it is open. */
function instructionsBox(id = "ask-1") {
  return card(id).queryByRole("textbox", { name: "Rewrite with instructions" });
}

// Shift+R opens the box between the card's header and the question, the focus in its field; Enter
// sends what it holds as the Rewrite's instructions and closes it, and the run reads Rewriting….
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
    // The send gives the focus back to the card's Rewrite control, the menu that holds Rewrite.
    expect(card().getByRole("button", { name: "More actions" })).toHaveFocus();
    expect((await card().findByRole("status")).textContent).toBe("Rewriting…");
  } finally {
    view.unmount();
    rewriteAsk.mockRestore();
    getAsk.mockRestore();
  }
});

// Safari focuses no button a pointer press lands on: unless the page prevents the press's default,
// it moves the focus to the first element above the button that takes one, or to the body. The
// press here is a click whose `mousedown` does that where the page left its default, as WebKit's
// walk does; the box then loses the focus before the choice's click. A ready choice pressed so
// still sends its words.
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

// The menu's item opens the same box. Escape closes it and sends nothing, and the box opens again
// with what it held; `r` stays today's Rewrite, which sends no instructions at all.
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

// A run whose instructions a rule of what a rewrite keeps stopped offers them back: its tooltip
// ends with the words that say so, and a press on the badge, or Shift+R, opens the box with them
// all selected. `r` still sends a Rewrite with none.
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
    expect(badge).toHaveAttribute("title", `${reason} Change the instructions (Shift+R)`);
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

// While a rewrite runs the item is refused with Rewrite's words, and Shift+R opens nothing.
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

// A press that finds another run holding the ask starts none, and Dispatch answers with that run,
// which follows other instructions or none: the box opens again with the person's own words and
// says a rewrite is running, so the words are neither lost nor taken as sent.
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
