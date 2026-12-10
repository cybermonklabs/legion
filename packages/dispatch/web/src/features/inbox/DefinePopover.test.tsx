import { afterEach, expect, mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, within } from "@testing-library/react";
import { StrictMode } from "react";
import { MemoryRouter } from "react-router-dom";

import { onFakeClock, settle, tick } from "../../__tests__/fake-clock";
import { ApiError, api } from "../../api/client";
import type { Definition } from "../../api/types";
import { NoTooltips } from "../issue-page/NoTooltips";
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
  client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  }),
  onClose = () => {},
  place = { ask_id: "ask-1" },
  range = document.createRange(),
  rect = new DOMRect(40, 40, 80, 20),
  retryKey = "d",
  strict = false,
  tooltips = true,
}: {
  client?: QueryClient;
  onClose?: () => void;
  place?: { readonly ask_id: string } | { readonly document: string };
  range?: Range;
  rect?: DOMRect;
  retryKey?: string;
  strict?: boolean;
  tooltips?: boolean;
} = {}) {
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const popover = (
    <DefinePopover
      column={{ left: 0, right: 800 }}
      onClose={onClose}
      place={place}
      range={range}
      rect={rect}
      retryKey={retryKey}
      words="lease"
    />
  );
  const contents = tooltips ? popover : <NoTooltips>{popover}</NoTooltips>;
  return render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        {strict ? <StrictMode>{contents}</StrictMode> : contents}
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

test("the popover visibly says which words are being defined until Dispatch answers", async () => {
  const held = Promise.withResolvers<Definition>();
  restores.push(spyOn(api, "defineWords").mockReturnValue(held.promise));
  const view = renderPopover();
  try {
    const status = screen.getByRole("status", { name: "Defining “lease”…" });
    expect(status.textContent).toContain("Defining “lease”…");
    expect(status.querySelector(".sr-only")).toBeNull();
    await act(async () => {
      held.resolve(definitionOf("lease", "A timed claim on a shard."));
    });
    expect(await screen.findByText("A timed claim on a shard.")).toBeTruthy();
    expect(screen.queryByRole("status", { name: "Defining “lease”…" })).toBeNull();
  } finally {
    view.unmount();
  }
});

for (const tooltips of [true, false]) {
  test(`a record failure's reason is visible text with tooltips ${tooltips ? "on" : "off"}`, async () => {
    const reason =
      "the model gave no definition: the model's provider answered 429 Too Many Requests";
    restores.push(
      spyOn(api, "defineWords").mockResolvedValue({
        ...definitionOf("lease", ""),
        definitions: [],
        failure: reason,
      })
    );
    const view = renderPopover({ tooltips });
    try {
      const dialog = screen.getByRole("dialog", { name: "What “lease” means" });
      const shownReason = await within(dialog).findByText(reason);
      expect(shownReason).toBeVisible();
      expect(within(dialog).getByText("Dispatch could not define these words.")).toBeTruthy();
      expect(dialog.querySelector("[title]")).toBeNull();
    } finally {
      view.unmount();
    }
  });

  test(`a write failure's reason is visible text with tooltips ${tooltips ? "on" : "off"}`, async () => {
    const reason = "Dispatch could not save the definition.";
    restores.push(
      spyOn(api, "defineWords").mockRejectedValue(
        new ApiError(500, { code: "INTERNAL", error: reason })
      )
    );
    const view = renderPopover({ tooltips });
    try {
      const dialog = screen.getByRole("dialog", { name: "What “lease” means" });
      const shownReason = await within(dialog).findByText(reason);
      expect(shownReason).toBeVisible();
      expect(
        within(dialog).getByText("Dispatch could not define these words. Press d to try again.")
      ).toBeTruthy();
      expect(dialog.querySelector("[title]")).toBeNull();
    } finally {
      view.unmount();
    }
  });
}

test("a reopened popover joins the same running Define without sending another request", async () => {
  await onFakeClock(async () => {
    const held = Promise.withResolvers<Definition>();
    const send = spyOn(api, "defineWords").mockReturnValue(held.promise);
    restores.push(send);
    const client = new QueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
    });
    const first = renderPopover({ client, strict: true });
    expect(send).toHaveBeenCalledTimes(1);
    expect(screen.getByRole("status").textContent).toContain("Defining “lease”…");
    first.unmount();
    await tick(35_000);
    const reopened = renderPopover({ client, rect: new DOMRect(200, 300, 80, 20), strict: true });
    try {
      expect(screen.getByRole("status").textContent).toContain("Defining “lease”…");
      expect(send).toHaveBeenCalledTimes(1);
      await act(async () => {
        held.resolve(definitionOf("lease", "A timed claim on a shard."));
        await settle();
      });
      const dialog = screen.getByRole("dialog", { name: "What “lease” means" });
      expect(within(dialog).getByText("A timed claim on a shard.")).toBeTruthy();
      expect([dialog.style.left, dialog.style.top]).toEqual(["200px", "326px"]);
      expect(send).toHaveBeenCalledTimes(1);
    } finally {
      reopened.unmount();
    }
  });
});

test("an unanswered Define shows its timeout reason in the popover at 145 seconds", async () => {
  await onFakeClock(async () => {
    const held = Promise.withResolvers<Definition>();
    restores.push(spyOn(api, "defineWords").mockReturnValue(held.promise));
    const view = renderPopover();
    try {
      await tick(145_000);
      const dialog = screen.getByRole("dialog", { name: "What “lease” means" });
      expect(
        within(dialog).getByText("Dispatch could not define these words. Press d to try again.")
      ).toBeTruthy();
      expect(within(dialog).getByText("Dispatch did not answer within 145 seconds")).toBeTruthy();
      expect(within(dialog).queryByRole("status")).toBeNull();
      await act(async () => {
        held.resolve(definitionOf("lease", "A timed claim on a shard."));
        await settle();
      });
      expect(within(dialog).queryByText("A timed claim on a shard.")).toBeNull();
    } finally {
      view.unmount();
    }
  });
});
