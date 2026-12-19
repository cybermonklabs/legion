import { afterEach, expect, mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, within } from "@testing-library/react";
import { StrictMode } from "react";
import { MemoryRouter } from "react-router-dom";

import { onFakeClock, settle, tick } from "../../__tests__/fake-clock";
import { ApiError, api } from "../../api/client";
import { issuePageQuery } from "../../api/queries";
import type { Definition, IssueDetails } from "../../api/types";
import * as rum from "../../lib/rum";
import { TIMING_MARK } from "../../lib/timing-contract";
import { type IssuePageRead, IssuePageReadContext } from "../issue/issue-page-read";
import { NoTooltips } from "../issue-page/NoTooltips";
import type { DefinitionPlace } from "./ask-rewrite";
import { DefinePopover } from "./DefinePopover";

const restores: { mockRestore: () => void }[] = [];

afterEach(() => {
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
  page,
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
  /** The issue page the popover opens inside (`IssuePageReadContext`); none outside the pages. */
  page?: IssuePageRead;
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
        <IssuePageReadContext.Provider value={page}>
          {strict ? <StrictMode>{contents}</StrictMode> : contents}
        </IssuePageReadContext.Provider>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

/** A spec's text with its blocks as Define's citation reads it: requirement R3 alone. */
const CITED_SPEC = {
  blocks: [{ from: 0, id: "r3", to: 19, type: "requirement" }],
  markdown: "**R3. Flip audit.**",
};

/** An issue as Define's citation reads it: the id of its spec, the one field it takes. */
function issueOf(key: string): IssueDetails {
  return { key, primary_artifact_id: `${key}-spec` } as unknown as IssueDetails;
}

/** A read of an issue: its key, and the count form it sends (`?referenced_by_count=<form>`), none
 *  for a bare read of the live count. */
interface IssueRead {
  readonly form: string | undefined;
  readonly key: string;
}

/** Stubs Define's answer, citing `links`, and the reads its citation of a spec makes; answers the
 *  reads of an issue the citation sends, in the order sent. */
function stubCitedDefinition(links: string[]): IssueRead[] {
  const reads: IssueRead[] = [];
  restores.push(
    spyOn(api, "defineWords").mockResolvedValue(
      definitionOf("lease", "A timed claim on a shard.", links)
    ),
    spyOn(api, "getIssue").mockImplementation(async (key, options) => {
      reads.push({ form: options?.referencedByCount, key });
      return issueOf(key);
    }),
    spyOn(api, "getArtifactTextWithBlocks").mockResolvedValue(CITED_SPEC as never)
  );
  return reads;
}

// Inside an issue page every read of the page's own issue shares the page's entry, in the count
// form the page sends, and none asks for the live count; a read of another issue, and every read
// outside the pages, is the bare read of the live count. Define's citation of a spec reads the
// spec's issue for the id of its spec.
test("inside an issue page, a citation of the page's own spec reads its issue in the page's form, and another issue's spec reads its issue bare", async () => {
  const reads = stubCitedDefinition(["dispatch://CORE-1/spec#b-r3", "dispatch://CORE-9/spec#b-r3"]);
  const cases: { readonly page?: IssuePageRead; readonly sent: IssueRead[] }[] = [
    {
      page: { form: "stored", key: "CORE-1" },
      sent: [
        { form: "stored", key: "CORE-1" },
        { form: undefined, key: "CORE-9" },
      ],
    },
    {
      page: { form: "stored_or_live", key: "CORE-1" },
      sent: [
        { form: "stored_or_live", key: "CORE-1" },
        { form: undefined, key: "CORE-9" },
      ],
    },
    {
      sent: [
        { form: undefined, key: "CORE-1" },
        { form: undefined, key: "CORE-9" },
      ],
    },
  ];
  for (const { page, sent } of cases) {
    reads.splice(0);
    const view = renderPopover({ page });
    const dialog = await screen.findByRole("dialog", { name: "What “lease” means" });
    expect(await within(dialog).findByRole("link", { name: "CORE-1 spec · R3 →" })).toBeTruthy();
    expect(await within(dialog).findByRole("link", { name: "CORE-9 spec · R3 →" })).toBeTruthy();
    const sorted = [...reads].sort((first, second) => first.key.localeCompare(second.key));
    expect({ page, sent: sorted }).toEqual({ page, sent });
    view.unmount();
  }
});

test("inside an issue page whose entry is cached, a citation of the page's own spec reads no issue", async () => {
  const reads = stubCitedDefinition(["dispatch://CORE-1/spec#b-r3"]);
  for (const form of ["stored", "stored_or_live"] as const) {
    reads.splice(0);
    const client = new QueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
    });
    client.setQueryData(issuePageQuery("CORE-1", form).queryKey, issueOf("CORE-1"));
    const view = renderPopover({ client, page: { form, key: "CORE-1" } });
    const dialog = await screen.findByRole("dialog", { name: "What “lease” means" });
    expect(await within(dialog).findByRole("link", { name: "CORE-1 spec · R3 →" })).toBeTruthy();
    expect({ form, sent: reads }).toEqual({ form, sent: [] });
    view.unmount();
    client.clear();
  }
});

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

/** The page's clock and RUM in the row's hands: `clock.now` is what `performance.now()` answers,
 *  and `marks()` the page's `dispatch.model-aid` actions so far. */
function watchModelAid() {
  const clock = { now: 1_000 };
  restores.push(spyOn(performance, "now").mockImplementation(() => clock.now));
  const mark = spyOn(rum, "rumMark").mockImplementation(() => {});
  restores.push(mark);
  return {
    clock,
    marks: () =>
      mark.mock.calls
        .filter(([name]) => name === TIMING_MARK.modelAid)
        .map(([, context]) => context),
  };
}

// Drawn as the app draws it, under StrictMode (`main.tsx`), whose second run of the mount's effects
// leaves the press its one action.
test("a press of Define sends one model-aid action, shown, timed from the press to the render that draws the meaning", async () => {
  const watch = watchModelAid();
  const held = Promise.withResolvers<Definition>();
  restores.push(spyOn(api, "defineWords").mockReturnValue(held.promise));
  const view = renderPopover({ strict: true });
  try {
    await act(async () => {});
    expect(watch.marks()).toEqual([]);
    watch.clock.now = 1_640;
    await act(async () => {
      held.resolve(definitionOf("lease", "A timed claim on a shard."));
    });
    expect(await screen.findByText("A timed claim on a shard.")).toBeTruthy();
    expect(watch.marks()).toEqual([
      { aid: "define", first_word_ms: 640, outcome: "shown", whole_ms: 640 },
    ]);
  } finally {
    view.unmount();
  }
  await act(async () => {});
  expect(watch.marks()).toHaveLength(1);
});

test("a Define that fails sends one model-aid action, failed, with no time", async () => {
  const watch = watchModelAid();
  restores.push(
    spyOn(api, "defineWords").mockRejectedValue(
      new ApiError(422, { code: "DEFINITION_INPUT", error: "Cannot define" })
    )
  );
  renderPopover();
  await screen.findByText("Dispatch could not define these words. Press d to try again.");
  expect(watch.marks()).toEqual([{ aid: "define", outcome: "failed" }]);
});

test("a Define whose popover closes before its meaning is drawn sends one model-aid action, abandoned", async () => {
  const watch = watchModelAid();
  const held = Promise.withResolvers<Definition>();
  restores.push(spyOn(api, "defineWords").mockReturnValue(held.promise));
  const view = renderPopover();
  screen.getByRole("status", { name: "Defining “lease”…" });
  view.unmount();
  await act(async () => {
    held.resolve(definitionOf("lease", "A timed claim on a shard."));
  });
  expect(watch.marks()).toEqual([{ aid: "define", outcome: "abandoned" }]);
});

test("a popover opened again on words still being defined sends nothing more for that press", async () => {
  const watch = watchModelAid();
  const held = Promise.withResolvers<Definition>();
  const define = spyOn(api, "defineWords").mockReturnValue(held.promise);
  restores.push(define);
  const client = newClient();
  const first = renderPopover({ client });
  screen.getByRole("status", { name: "Defining “lease”…" });
  first.unmount();
  await act(async () => {});
  renderPopover({ client });
  watch.clock.now = 1_640;
  await act(async () => {
    held.resolve(definitionOf("lease", "A timed claim on a shard."));
  });
  expect(await screen.findByText("A timed claim on a shard.")).toBeTruthy();
  // One press: the popover opened again shows its Define and measures none of its own.
  expect(define).toHaveBeenCalledTimes(1);
  expect(watch.marks()).toEqual([{ aid: "define", outcome: "abandoned" }]);
});
