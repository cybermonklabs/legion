import { afterEach, expect, mock, spyOn, test } from "bun:test";
import type { ArtifactText } from "@legion/contracts";
import type { Definition } from "@legion/contracts/dispatch-api-v2";
import { Dialog, DialogPopup } from "@legion/design/ui";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { StrictMode } from "react";
import { MemoryRouter } from "react-router-dom";
import { onFakeClock, settle, tick } from "../../__tests__/fake-clock";
import { answerRequests } from "../../__tests__/network";
import { ApiError, api } from "../../api/client";
import { AppDialog } from "../../components/AppDialog";
import { KeymapProvider } from "../../components/KeymapProvider";
import * as loader from "../../components/panel-parts-loader";
import { resetPanelParts } from "../../components/panel-parts-store";
import * as rum from "../../lib/rum";
import { TIMING_MARK } from "../../lib/timing-contract";
import { NoTooltips } from "../issue-page/NoTooltips";
import { issue } from "../margin/margin-fixture";
import type { DefinitionPlace } from "./ask-rewrite";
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
        <button type="button">Before the words</button>
        {strict ? <StrictMode>{contents}</StrictMode> : contents}
        <button type="button">After the words</button>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

function giveTheWindowASize(): void {
  const root = document.documentElement;
  const { innerHeight, innerWidth } = window;
  Object.defineProperties(root, {
    clientHeight: { configurable: true, get: () => innerHeight },
    clientWidth: { configurable: true, get: () => innerWidth },
  });
  restores.push({
    mockRestore: () => {
      Reflect.deleteProperty(root, "clientHeight");
      Reflect.deleteProperty(root, "clientWidth");
    },
  });
}

async function placed(dialog: HTMLElement): Promise<number[]> {
  await act(async () => undefined);
  const { left, top, transform } = dialog.parentElement?.style ?? {};
  const [, across = "", down = ""] = /^translate\((.+)px, (.+)px\)$/.exec(transform ?? "") ?? [];
  return [
    Number.parseFloat(left ?? "") + Number(across),
    Number.parseFloat(top ?? "") + Number(down),
  ];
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

test("a meaning that cites a part of an issue's spec names the part, and its issue read asks for no count of what references the issue", async () => {
  const definition = definitionOf("lease", "A timed claim on a shard.");
  restores.push(
    spyOn(api, "defineWords").mockResolvedValue({
      ...definition,
      definitions: [
        {
          links: ["dispatch://CORE-2/spec#b-intro"],
          meaning: "A timed claim on a shard.",
          words: "lease",
        },
      ],
    }),
    spyOn(api, "getArtifactTextWithBlocks").mockResolvedValue({
      blocks: [{ from: 0, id: "intro", to: 7, type: "heading" }],
      markdown: "# Intro",
    } as unknown as ArtifactText)
  );
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(issue);
  restores.push(getIssue);
  renderPopover();
  expect(await screen.findByRole("link", { name: /Intro/ })).toHaveAttribute(
    "href",
    "/issues/CORE-2/spec#b-intro"
  );
  expect(getIssue.mock.calls).toEqual([["CORE-2", { referenced_by_count: "none" }]]);
});

test("a meaning that cites a part of an issue's document names the part, from that document's row by its name and one read of its text", async () => {
  const asked: string[] = [];
  const noteRequest = ({ url }: Request) => {
    const { pathname, search } = new URL(url);
    asked.push(`${pathname}${search}`);
  };
  answerRequests(
    http.get("/api/v2/issues/CORE-2/artifacts", ({ request }) => {
      noteRequest(request);
      const document = { id: "artifact-9", kind: "doc", name: "Notes", slug: "notes-md" };
      return Response.json({ items: [document], limit: 50, offset: 0, total: 1 });
    }),
    http.get("/api/v2/artifacts/artifact-9", ({ request }) => {
      noteRequest(request);
      return Response.json({
        blocks: [
          {
            from: 0,
            id: "intro",
            references: { asks: 0, comments: 0 },
            to: 7,
            token: "sha256:intro",
            type: "heading",
          },
        ],
        markdown: "# Intro",
        token: "sha256:notes",
        unsettled: false,
      });
    })
  );
  const definition = definitionOf("lease", "A timed claim on a shard.");
  restores.push(
    spyOn(api, "defineWords").mockResolvedValue({
      ...definition,
      definitions: [
        {
          links: ["dispatch://CORE-2/artifact/notes-md#b-intro"],
          meaning: "A timed claim on a shard.",
          words: "lease",
        },
      ],
    })
  );
  renderPopover();
  expect(await screen.findByRole("link", { name: /Intro/ })).toHaveAttribute(
    "href",
    "/issues/CORE-2/artifacts/notes-md#b-intro"
  );
  expect(asked).toEqual([
    "/api/v2/issues/CORE-2/artifacts?include_deleted=true&slug=notes-md",
    "/api/v2/artifacts/artifact-9?include=text&include=blocks",
  ]);
});

test("a scroll of the page moves the popover with the words while they are in view, and closes it once they leave the window", async () => {
  restores.push(
    spyOn(api, "defineWords").mockResolvedValue(definitionOf("lease", "A timed claim on a shard."))
  );
  giveTheWindowASize();
  let words = new DOMRect(40, 40, 80, 20);
  const range = {
    commonAncestorContainer: document.body,
    getBoundingClientRect: () => words,
  } as unknown as Range;
  const onClose = mock(() => {});
  renderPopover({ onClose, range });
  const dialog = await screen.findByRole("dialog", { name: "What “lease” means" });
  expect(await within(dialog).findByText("A timed claim on a shard.")).toBeTruthy();
  expect(await placed(dialog)).toEqual([16, 66]);

  words = new DOMRect(200, 300, 80, 20);
  act(() => {
    window.dispatchEvent(new Event("scroll"));
  });
  expect(screen.getByRole("dialog", { name: "What “lease” means" })).toBe(dialog);
  expect(await placed(dialog)).toEqual([200, 326]);
  expect(onClose).not.toHaveBeenCalled();

  words = new DOMRect(200, -60, 80, 20);
  act(() => {
    window.dispatchEvent(new Event("scroll"));
  });
  expect(onClose).toHaveBeenCalledTimes(1);
});

test("a dialog that opens by a key closes the popover", async () => {
  restores.push(
    spyOn(api, "defineWords").mockResolvedValue(definitionOf("lease", "A timed claim on a shard."))
  );
  const onClose = mock(() => {});
  renderPopover({ onClose });
  expect(await screen.findByText("A timed claim on a shard.")).toBeVisible();
  expect(onClose).not.toHaveBeenCalled();
  render(
    <KeymapProvider>
      <AppDialog label="New message" onClose={() => {}}>
        <button type="button">Send</button>
      </AppDialog>
    </KeymapProvider>
  );
  expect(onClose).toHaveBeenCalledTimes(1);
});

test("the popover opens at the words where they stand when it opens, not where they stood when the menu found them", async () => {
  restores.push(
    spyOn(api, "defineWords").mockResolvedValue(definitionOf("lease", "A timed claim on a shard."))
  );
  giveTheWindowASize();
  const range = {
    commonAncestorContainer: document.body,
    getBoundingClientRect: () => new DOMRect(200, 300, 80, 20),
  } as unknown as Range;
  renderPopover({ range, rect: new DOMRect(40, 40, 80, 20) });
  const dialog = await screen.findByRole("dialog", { name: "What “lease” means" });
  expect(await within(dialog).findByText("A timed claim on a shard.")).toBeTruthy();
  expect(await placed(dialog)).toEqual([200, 326]);
});

test("an open popover takes no focus and adds no stop to the way Tab goes through the page", async () => {
  const user = userEvent.setup();
  restores.push(
    spyOn(api, "defineWords").mockResolvedValue(definitionOf("lease", "A timed claim on a shard."))
  );
  renderPopover();
  expect(await screen.findByText("A timed claim on a shard.")).toBeVisible();
  expect(document.body).toHaveFocus();
  await user.tab();
  expect(screen.getByRole("button", { name: "Before the words" })).toHaveFocus();
  await user.tab();
  expect(screen.getByRole("button", { name: "After the words" })).toHaveFocus();
});

test("a citation that has the focus keeps it as the panels' script comes", async () => {
  const parts = await loader.importPanelParts();
  const script = Promise.withResolvers<loader.PanelParts>();
  resetPanelParts();
  const load = spyOn(loader, "importPanelParts").mockImplementation(() => script.promise);
  restores.push(
    {
      mockRestore: () => {
        script.resolve(parts);
        load.mockRestore();
      },
    },
    spyOn(api, "defineWords").mockResolvedValue({
      ...definitionOf("lease", "A timed claim on a shard."),
      definitions: [
        {
          links: ["https://example.test/leases"],
          meaning: "A timed claim on a shard.",
          words: "lease",
        },
      ],
    })
  );
  renderPopover();
  const citation = await screen.findByRole("link", { name: /leases/ });
  act(() => citation.focus());
  expect(citation).toHaveFocus();
  await act(async () => {
    script.resolve(parts);
    await script.promise;
  });
  expect(load).toHaveBeenCalledTimes(1);
  expect(screen.getByRole("link", { name: /leases/ })).toHaveFocus();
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
  giveTheWindowASize();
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
      expect(await placed(dialog)).toEqual([200, 326]);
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
      const againAtA1 = press(a1, 100);
      expect(sent()).toEqual(asked(a1));
      const atA2 = press(a2, 160);
      expect(sent()).toEqual(asked(a1, a2));
      const atB1 = press(b1, 220);
      expect(sent()).toEqual(asked(a1, a2, b1));
      const atAsk = press(ask, 280);
      expect(sent()).toEqual(asked(a1, a2, b1, ask));
      for (const dialog of [atA1, againAtA1, atA2, atB1, atAsk]) {
        expect(defining(dialog)).toBeTruthy();
      }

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
  expect(define).toHaveBeenCalledTimes(1);
  expect(watch.marks()).toEqual([{ aid: "define", outcome: "abandoned" }]);
});

test("the popover stands over the dialog that holds its words, and keeps the page's layer for words on the page", async () => {
  restores.push(
    spyOn(api, "defineWords").mockResolvedValue(definitionOf("lease", "A timed claim on a shard."))
  );
  render(
    <>
      <p>A lease on the page</p>
      <Dialog open>
        <DialogPopup aria-label="Inbox">
          <p>A lease in the drawer</p>
        </DialogPopup>
      </Dialog>
    </>
  );
  for (const [text, layer] of [
    ["A lease on the page", "z-50"],
    ["A lease in the drawer", "z-(--layer-popup-in-modal)"],
  ] as const) {
    const range = document.createRange();
    range.selectNodeContents(screen.getByText(text));
    const view = renderPopover({ range });
    const dialog = await screen.findByRole("dialog", { name: "What “lease” means" });
    await act(async () => undefined);
    expect(dialog.parentElement?.className).toBe(layer);
    view.unmount();
  }
});

test("on the new issue page the popup stands on that page's ground", async () => {
  restores.push(
    spyOn(api, "defineWords").mockResolvedValue(definitionOf("lease", "A timed claim on a shard."))
  );
  for (const tooltips of [true, false]) {
    const view = renderPopover({ tooltips });
    const dialog = await screen.findByRole("dialog", { name: "What “lease” means" });
    await act(async () => undefined);
    expect(dialog.getAttribute("data-palette")).toBe(tooltips ? null : "page");
    view.unmount();
  }
});
