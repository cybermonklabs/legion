import { afterEach, expect, mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { ApiError, api } from "../../api/client";
import { issuePageQuery } from "../../api/queries";
import type { Definition, IssueDetails } from "../../api/types";
import { type IssuePageRead, IssuePageReadContext } from "../issue/issue-page-read";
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

function renderPopover({
  client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  }),
  onClose = () => {},
  page,
  place = { ask_id: "ask-1" },
  range = document.createRange(),
  retryKey = "d",
}: {
  client?: QueryClient;
  onClose?: () => void;
  /** The issue page the popover opens inside (`IssuePageReadContext`); none outside the pages. */
  page?: IssuePageRead;
  place?: { readonly ask_id: string } | { readonly document: string };
  range?: Range;
  retryKey?: string;
} = {}) {
  return render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <IssuePageReadContext.Provider value={page}>
          <DefinePopover
            column={{ left: 0, right: 800 }}
            onClose={onClose}
            place={place}
            range={range}
            rect={new DOMRect(40, 40, 80, 20)}
            retryKey={retryKey}
            words="lease"
          />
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
