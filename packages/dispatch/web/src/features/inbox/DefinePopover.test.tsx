import { afterEach, expect, mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { StrictMode, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { onFakeClock, settle, tick } from "../../__tests__/fake-clock";
import { pressAsInputMethod } from "../../__tests__/input-method-keys";
import { ApiError, api } from "../../api/client";
import type { Definition } from "../../api/types";
import { SplitButton } from "../../components/SplitButton";
import { NoTooltips } from "../issue-page/NoTooltips";
import type { DefinitionPlace } from "./ask-rewrite";
import { DefinePopover } from "./DefinePopover";

const restores: { mockRestore: () => void }[] = [];

afterEach(() => {
  window.getSelection()?.removeAllRanges();
  for (const mock of restores.splice(0)) mock.mockRestore();
  cleanup();
});

function definitionOf(words: string, meaning: string, links: string[] | null = null): Definition {
  return {
    agent: { state: "none" },
    artifact_id: null,
    ask_id: "ask-1",
    calls: null,
    created_at: "2026-10-08T00:00:00Z",
    definitions: [{ links, meaning, words }],
    id: "def-1",
    inputs: null,
    person: "alice",
    version: null,
    words: [words],
  };
}

function newClient(): QueryClient {
  return new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
}

function renderPopover({
  client = newClient(),
  onClose = () => {},
  place = { ask_id: "ask-1" },
  range = document.createRange(),
  rect = new DOMRect(40, 40, 80, 20),
  retryKey = "d",
  strict = false,
  tooltips = true,
  words = "lease",
}: {
  client?: QueryClient;
  onClose?: () => void;
  place?: DefinitionPlace;
  range?: Range;
  rect?: DOMRect;
  retryKey?: string;
  strict?: boolean;
  tooltips?: boolean;
  words?: string;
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
      words={words}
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

test("opening keeps focus and selection, then Tab walks the links and either edge returns to the source", async () => {
  const user = userEvent.setup();
  restores.push(
    spyOn(api, "defineWords").mockResolvedValue(
      definitionOf("lease", "A timed claim on a shard.", [
        "dispatch://CORE-1/spec",
        "https://example.com/lease",
      ])
    )
  );
  render(
    <div>
      <button type="button">Source</button>
      <p>lease</p>
      <button type="button">Next page control</button>
    </div>
  );
  const source = screen.getByRole("button", { name: "Source" });
  const range = document.createRange();
  act(() => {
    source.focus();
    range.selectNodeContents(screen.getByText("lease"));
    window.getSelection()?.addRange(range);
  });
  const onClose = mock(() => {});
  const view = renderPopover({ onClose, range });
  const dialog = await screen.findByRole("dialog", { name: "What “lease” means" });
  const links = await within(dialog).findAllByRole("link");
  expect(links).toHaveLength(2);
  expect(source).toHaveFocus();
  expect(window.getSelection()?.toString()).toBe("lease");
  expect(dialog).not.toHaveAttribute("aria-modal");

  await user.tab();
  expect(links[0]).toHaveFocus();
  await user.tab();
  expect(links[1]).toHaveFocus();
  await user.tab({ shift: true });
  expect(links[0]).toHaveFocus();
  await user.tab({ shift: true });
  expect(onClose).toHaveBeenCalledTimes(1);
  expect(source).toHaveFocus();
  view.unmount();
  await user.tab();
  expect(screen.getByRole("button", { name: "Next page control" })).toHaveFocus();
});

test("Shift+Tab enters the last link, and Tab past it dismisses rather than trapping focus", async () => {
  const user = userEvent.setup();
  restores.push(
    spyOn(api, "defineWords").mockResolvedValue(
      definitionOf("lease", "A timed claim on a shard.", [
        "dispatch://CORE-1/spec",
        "https://example.com/lease",
      ])
    )
  );
  render(<button type="button">Source</button>);
  const source = screen.getByRole("button", { name: "Source" });
  act(() => source.focus());
  const onClose = mock(() => {});
  renderPopover({ onClose });
  const dialog = await screen.findByRole("dialog", { name: "What “lease” means" });
  const links = await within(dialog).findAllByRole("link");

  await user.tab({ shift: true });
  expect(links[1]).toHaveFocus();
  await user.tab();
  expect(onClose).toHaveBeenCalledTimes(1);
  expect(source).toHaveFocus();
});

test("Enter follows a definition link reached by Tab", async () => {
  const user = userEvent.setup();
  restores.push(
    spyOn(api, "defineWords").mockResolvedValue(
      definitionOf("lease", "A timed claim on a shard.", ["dispatch://CORE-1/spec"])
    )
  );
  render(<button type="button">Source</button>);
  act(() => screen.getByRole("button", { name: "Source" }).focus());
  const onClose = mock(() => {});
  renderPopover({ onClose });
  const dialog = await screen.findByRole("dialog", { name: "What “lease” means" });
  const link = await within(dialog).findByRole("link");
  expect(link).toHaveAttribute("href", "/issues/CORE-1/spec");

  await user.tab();
  expect(link).toHaveFocus();
  await user.keyboard("{Enter}");
  expect(onClose).toHaveBeenCalledTimes(1);
});

test("a definition with no links gives Tab a focusable frame, and Escape returns from it", async () => {
  const user = userEvent.setup();
  restores.push(
    spyOn(api, "defineWords").mockResolvedValue(definitionOf("lease", "A timed claim on a shard."))
  );
  render(<button type="button">Source</button>);
  const source = screen.getByRole("button", { name: "Source" });
  act(() => source.focus());
  const onClose = mock(() => {});
  renderPopover({ onClose });
  const dialog = await screen.findByRole("dialog", { name: "What “lease” means" });
  expect(await within(dialog).findByText("A timed claim on a shard.")).toBeTruthy();
  expect(within(dialog).queryByRole("link")).toBeNull();

  await user.tab();
  expect(dialog).toHaveFocus();
  await user.keyboard("{Escape}");
  expect(onClose).toHaveBeenCalledTimes(1);
  expect(source).toHaveFocus();
});

test("Escape and Shift+Tab close another panel's real menu without closing Define", async () => {
  const user = userEvent.setup();
  restores.push(
    spyOn(api, "defineWords").mockResolvedValue(
      definitionOf("lease", "A timed claim on a shard.", ["https://example.com/lease"])
    )
  );
  function Actions() {
    const [open, setOpen] = useState(false);
    return (
      <SplitButton
        action="Answer"
        groups={[[{ hotkey: "r", id: "rewrite", label: "Rewrite", run: () => {} }]]}
        menuOpen={open}
        onMenuOpenChange={setOpen}
      />
    );
  }
  render(<Actions />);
  const chevron = screen.getByRole("button", { name: "More actions" });
  act(() => chevron.focus());
  const onClose = mock(() => {});
  renderPopover({ onClose });
  const dialog = await screen.findByRole("dialog", { name: "What “lease” means" });
  expect(await within(dialog).findByRole("link")).toBeTruthy();
  expect(chevron).toHaveFocus();

  for (const key of ["{Escape}", "{Shift>}{Tab}{/Shift}"]) {
    await user.keyboard("{ArrowDown}");
    const menu = screen.getByRole("menu", { name: "More actions" });
    expect(within(menu).getByRole("menuitem", { name: "Rewrite r" })).toHaveFocus();
    await user.keyboard(key);
    expect(screen.queryByRole("menu", { name: "More actions" })).toBeNull();
    expect(chevron).toHaveFocus();
    expect(screen.getByRole("dialog", { name: "What “lease” means" })).toBe(dialog);
    expect(onClose).not.toHaveBeenCalled();
  }
});

// A reader composing in a page field while the popover is open: the input method's Escape drops a
// candidate and its Tab moves between segments. Neither closes the popover nor moves the focus into
// it; the plain keys after them do.
test("an input method's Escape or Tab in a page field leaves the popover and the field's focus alone", async () => {
  restores.push(
    spyOn(api, "defineWords").mockResolvedValue(
      definitionOf("lease", "A timed claim on a shard.", ["dispatch://CORE-1/spec"])
    )
  );
  render(<textarea aria-label="Your answer" />);
  const field = screen.getByRole("textbox", { name: "Your answer" });
  act(() => field.focus());
  const onClose = mock(() => {});
  renderPopover({ onClose });
  const dialog = await screen.findByRole("dialog", { name: "What “lease” means" });
  const link = await within(dialog).findByRole("link");

  expect(
    pressAsInputMethod(field, "Escape", {
      beforePlain: () => {
        expect(onClose).not.toHaveBeenCalled();
        expect(field).toHaveFocus();
      },
    })
  ).toEqual({ composing: true, plain: false, safari: true });
  expect(onClose).toHaveBeenCalledTimes(1);
  expect(field).toHaveFocus();

  // The plain Tab after the input method's enters the popover's link.
  expect(
    pressAsInputMethod(field, "Tab", { beforePlain: () => expect(field).toHaveFocus() })
  ).toEqual({ composing: true, plain: false, safari: true });
  expect(link).toHaveFocus();
});

// The field stands in for an editor's list indent and outdent.
test("a page field that takes Tab and Shift+Tab itself keeps each key and the focus, and the popover stays open", async () => {
  const user = userEvent.setup();
  restores.push(
    spyOn(api, "defineWords").mockResolvedValue(
      definitionOf("lease", "A timed claim on a shard.", ["dispatch://CORE-1/spec"])
    )
  );
  const taken: string[] = [];
  render(
    <textarea
      aria-label="Your answer"
      onKeyDown={(event) => {
        if (event.key !== "Tab") return;
        event.preventDefault();
        taken.push(event.shiftKey ? "Shift+Tab" : "Tab");
      }}
    />
  );
  const field = screen.getByRole("textbox", { name: "Your answer" });
  act(() => field.focus());
  const onClose = mock(() => {});
  renderPopover({ onClose });
  const dialog = await screen.findByRole("dialog", { name: "What “lease” means" });
  expect(await within(dialog).findByRole("link")).toBeTruthy();

  await user.tab();
  expect(taken).toEqual(["Tab"]);
  expect(field).toHaveFocus();
  await user.tab({ shift: true });
  expect(taken).toEqual(["Tab", "Shift+Tab"]);
  expect(field).toHaveFocus();
  expect(screen.getByRole("dialog", { name: "What “lease” means" })).toBe(dialog);
  expect(onClose).not.toHaveBeenCalled();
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
    const client = newClient();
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

test("a press at another document version, document or ask sends and shows its own Define, while one at the same version joins the Define still out", async () => {
  await onFakeClock(async () => {
    const answerA1 = Promise.withResolvers<Definition>();
    const answerA2 = Promise.withResolvers<Definition>();
    const answerB1 = Promise.withResolvers<Definition>();
    const answerAsk = Promise.withResolvers<Definition>();
    const send = spyOn(api, "defineWords")
      .mockReturnValueOnce(answerA1.promise)
      .mockReturnValueOnce(answerA2.promise)
      .mockReturnValueOnce(answerB1.promise)
      .mockReturnValueOnce(answerAsk.promise);
    restores.push(send);
    const client = newClient();
    const sent = () => send.mock.calls.map(([input]) => input);
    const asked = (...places: DefinitionPlace[]) =>
      places.map((place) => ({ ...place, words: ["gate"] }));
    const defining = (dialog: HTMLElement) =>
      within(dialog).getByRole("status", { name: "Defining “gate”…" });
    // Each press opens a popover of its own at its own box; its portal lands last on the page.
    const press = (place: DefinitionPlace, top: number): HTMLElement => {
      const open = screen.queryAllByRole("dialog").length;
      renderPopover({ client, place, rect: new DOMRect(40, top, 80, 20), words: "gate" });
      const dialogs = screen.getAllByRole("dialog", { name: "What “gate” means" });
      expect(dialogs).toHaveLength(open + 1);
      return dialogs[open];
    };
    const answer = async (
      resolve: (definition: Definition) => void,
      id: string,
      meaning: string
    ) => {
      await act(async () => {
        resolve({ ...definitionOf("gate", meaning), id });
        await settle();
      });
    };
    const a1 = { document: "doc-a", version: 1 };
    const a2 = { document: "doc-a", version: 2 };
    const b1 = { document: "doc-b", version: 1 };
    const ask = { ask_id: "ask-2", version: 1 };
    const meaningA1 = "The review a change waits on before it merges.";
    const meaningA2 = "The check every release passes before it ships.";
    const meaningB1 = "A step that holds a rollout until its tests pass.";
    const meaningAsk = "The approval this decision waits on.";
    try {
      const atA1 = press(a1, 40);
      expect(sent()).toEqual(asked(a1));
      // The same words in the same document at the same version: that Define, nothing sent.
      const againAtA1 = press(a1, 100);
      expect(sent()).toEqual(asked(a1));
      // Another version of the document, another document, an ask at the same version: each its
      // own Define, sent with its own place and version while the first is still out.
      const atA2 = press(a2, 160);
      expect(sent()).toEqual(asked(a1, a2));
      const atB1 = press(b1, 220);
      expect(sent()).toEqual(asked(a1, a2, b1));
      const atAsk = press(ask, 280);
      expect(sent()).toEqual(asked(a1, a2, b1, ask));
      for (const dialog of [atA1, againAtA1, atA2, atB1, atAsk]) {
        expect(defining(dialog)).toBeTruthy();
      }

      // Each answer reaches its own popover alone, while the Define at the first version is out.
      await answer(answerA2.resolve, "def-a-2", meaningA2);
      expect(within(atA2).getByText(meaningA2)).toBeTruthy();
      expect(within(atA2).queryByRole("status")).toBeNull();
      for (const dialog of [atA1, againAtA1, atB1, atAsk]) expect(defining(dialog)).toBeTruthy();
      await answer(answerB1.resolve, "def-b-1", meaningB1);
      expect(within(atB1).getByText(meaningB1)).toBeTruthy();
      expect(within(atB1).queryByRole("status")).toBeNull();
      for (const dialog of [atA1, againAtA1, atAsk]) expect(defining(dialog)).toBeTruthy();
      await answer(answerAsk.resolve, "def-ask-2", meaningAsk);
      expect(within(atAsk).getByText(meaningAsk)).toBeTruthy();
      expect(within(atAsk).queryByRole("status")).toBeNull();
      for (const dialog of [atA1, againAtA1]) expect(defining(dialog)).toBeTruthy();

      // The first version's answer reaches both of its popovers, and no other.
      await answer(answerA1.resolve, "def-a-1", meaningA1);
      const shown = [
        [atA1, meaningA1],
        [againAtA1, meaningA1],
        [atA2, meaningA2],
        [atB1, meaningB1],
        [atAsk, meaningAsk],
      ] as const;
      const meanings = [meaningA1, meaningA2, meaningB1, meaningAsk];
      for (const [dialog, meaning] of shown) {
        expect(within(dialog).getByText(meaning)).toBeTruthy();
        expect(within(dialog).queryByRole("status")).toBeNull();
        for (const other of meanings.filter((each) => each !== meaning)) {
          expect(within(dialog).queryByText(other)).toBeNull();
        }
      }
      expect(send).toHaveBeenCalledTimes(4);
    } finally {
      cleanup();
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
