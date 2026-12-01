import { afterEach, expect, mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { ApiError, api } from "../../api/client";
import type { Definition } from "../../api/types";
import { DefinePopover } from "./DefinePopover";

const restores: { mockRestore: () => void }[] = [];

afterEach(() => {
  for (const mock of restores.splice(0)) mock.mockRestore();
  cleanup();
});

function definitionOf(words: string, meaning: string): Definition {
  return {
    agent: { state: "none" },
    artifact_id: null,
    ask_id: "ask-1",
    calls: null,
    created_at: "2026-10-08T00:00:00Z",
    definitions: [{ links: null, meaning, words }],
    id: "def-1",
    inputs: null,
    person: "alice",
    version: null,
    words: [words],
  };
}

function renderPopover({
  onClose = () => {},
  place = { ask_id: "ask-1" },
  range = document.createRange(),
  retryKey,
}: {
  onClose?: () => void;
  place?: { readonly ask_id: string } | { readonly document: string };
  range?: Range;
  retryKey?: string;
} = {}) {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  return render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <DefinePopover
          column={{ left: 0, right: 800 }}
          onClose={onClose}
          place={place}
          range={range}
          rect={new DOMRect(40, 40, 80, 20)}
          retryKey={retryKey}
          words="lease"
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

test("an ask or read-view error names d as the key to try again", async () => {
  restores.push(
    spyOn(api, "defineWords").mockRejectedValue(
      new ApiError(422, { code: "DEFINITION_INPUT", error: "Cannot define" })
    )
  );
  renderPopover({ place: { ask_id: "ask-1" }, retryKey: "d" });
  const dialog = await screen.findByRole("dialog", { name: "What “lease” means" });
  expect(
    await within(dialog).findByText("Dispatch could not define these words. Press d to try again.")
  ).toBeTruthy();
  expect(within(dialog).queryByRole("button", { name: "Try again" })).toBeNull();
});

test("a document edit-view error names Ctrl+Alt+Y instead of d", async () => {
  restores.push(
    spyOn(api, "defineWords").mockRejectedValue(
      new ApiError(422, { code: "DEFINITION_INPUT", error: "Cannot define" })
    )
  );
  renderPopover({ place: { document: "doc-1" }, retryKey: "Ctrl+Alt+Y" });
  const dialog = await screen.findByRole("dialog", { name: "What “lease” means" });
  expect(
    await within(dialog).findByText(
      "Dispatch could not define these words. Press Ctrl+Alt+Y to try again."
    )
  ).toBeTruthy();
  expect(dialog.textContent).not.toContain("Press d");
  expect(within(dialog).queryByRole("button", { name: "Try again" })).toBeNull();
});

test("without a retryKey, a failed definition offers a Try again button that retries", async () => {
  const user = userEvent.setup();
  const defineWords = spyOn(api, "defineWords")
    .mockRejectedValueOnce(new ApiError(422, { code: "DEFINITION_INPUT", error: "Cannot define" }))
    .mockResolvedValueOnce(definitionOf("lease", "A timed claim on a shard."));
  restores.push(defineWords);

  renderPopover({ place: { document: "doc-1" } });
  const dialog = await screen.findByRole("dialog", { name: "What “lease” means" });
  expect(await within(dialog).findByText("Dispatch could not define these words.")).toBeTruthy();
  expect(dialog.textContent).not.toContain("Press ");

  const retry = within(dialog).getByRole("button", { name: "Try again" });
  await user.click(retry);
  expect(await within(dialog).findByText("A timed claim on a shard.")).toBeTruthy();
  expect(defineWords).toHaveBeenCalledTimes(2);
});

test("a scroll of the page moves the popover with the words while they are in view, and closes it once they leave the window", async () => {
  restores.push(
    spyOn(api, "defineWords").mockResolvedValue(definitionOf("lease", "A timed claim on a shard."))
  );
  // happy-dom lays nothing out, so the words' range is a stub that stands where the page has
  // scrolled them, at first where Define was pressed.
  let words = new DOMRect(40, 40, 80, 20);
  const range = {
    commonAncestorContainer: document.body,
    getBoundingClientRect: () => words,
  } as unknown as Range;
  const onClose = mock(() => {});
  renderPopover({ onClose, range });
  const dialog = await screen.findByRole("dialog", { name: "What “lease” means" });
  expect(await within(dialog).findByText("A timed claim on a shard.")).toBeTruthy();
  const placed = () => [dialog.style.left, dialog.style.top];
  // On the column's left edge, 6 px under the words.
  expect(placed()).toEqual(["16px", "66px"]);

  // The page scrolls by itself, and the words stay in view: the popover follows them.
  words = new DOMRect(200, 300, 80, 20);
  act(() => {
    window.dispatchEvent(new Event("scroll"));
  });
  expect(screen.getByRole("dialog", { name: "What “lease” means" })).toBe(dialog);
  expect(placed()).toEqual(["200px", "326px"]);
  expect(onClose).not.toHaveBeenCalled();

  // A scroll that takes the words above the window closes it.
  words = new DOMRect(200, -60, 80, 20);
  act(() => {
    window.dispatchEvent(new Event("scroll"));
  });
  expect(onClose).toHaveBeenCalledTimes(1);
});
