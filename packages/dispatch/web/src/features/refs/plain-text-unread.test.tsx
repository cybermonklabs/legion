import { afterEach, beforeAll, expect, type Mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { displayTree } from "../../__tests__/display-trees";
import { graphNodeFields } from "../../__tests__/graph-fixture";
import { api } from "../../api/client";
import type { IssueReferenceSummary } from "../../api/types";
import { Publisher } from "../issue-page/projection-fixture";
import { warmMarkdownRenderer } from "./markdown-engine";
import { useReferenceNames, useReferenceNamesWhereUnread } from "./plain-text";
import { type PublishedReferences, ReferenceNamesProvider } from "./reference-names";

/**
 * `useReferenceNamesWhereUnread`, what a row of the new issue page names its words' references
 * by, against `useReferenceNames`, which it stands in for: wherever an address is one the page
 * answers nothing for, it asks the same reads of the same targets and names every address the
 * same; where the page answers every one, it draws no reads at all, and still names them the same.
 */

beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** The spies a row put on the API client, taken off again once it ends. */
const spies: { mockRestore(): void }[] = [];

afterEach(() => {
  for (const spy of spies.splice(0)) {
    spy.mockRestore();
  }
});

/** An issue the page published a name for: the page answers it, so no line reads it. */
const PUBLISHED = "dispatch://ACME-1";
/** Another issue's block the page's batch answered with no words: a line reads it on its own. */
const UNNAMED = "dispatch://ACME-2/spec#b-r1";
/** An issue the page never asked about: a line reads it on its own. */
const UNASKED = "dispatch://ACME-3";

/** The block's words, as its own read answers them. */
const BLOCK_WORDS = "Keep the queue drained.";

/** Each issue's summary, as its read answers it. */
const SUMMARIES: Readonly<Record<string, IssueReferenceSummary>> = {
  "ACME-2": {
    documents: [],
    key: "ACME-2",
    project: "ACME",
    status: "in_progress",
    title: "Drain the queue",
  },
  "ACME-3": { documents: [], key: "ACME-3", project: "ACME", status: "todo", title: "Ship it" },
};

/** What the page publishes of its batched read: `ACME-1` by its name, the block by no words. */
function publication(): PublishedReferences {
  return {
    ambiguous: new Set(),
    asked: new Set([PUBLISHED, UNNAMED]),
    deleted: new Map(),
    edited: new Set(),
    gone: new Set(),
    readings: new Map([[PUBLISHED, { words: "Fix the thing" }]]),
    unnamed: new Set([UNNAMED]),
  };
}

/** The reads of the API client the names' own reads make, each answered at once. */
function reads(): {
  references: Mock<typeof api.getReferences>;
  summaries: Mock<typeof api.getIssueSummary>;
} {
  const references = spyOn(api, "getReferences").mockImplementation(async (reference) => ({
    edges: [],
    node: {
      ...graphNodeFields(),
      block_id: "r1",
      document: "dispatch://ACME-2/spec",
      id: "ACME-2/spec#r1",
      issue_key: "ACME-2",
      kind: "block",
      project: "ACME",
      ref: reference,
      text: BLOCK_WORDS,
      text_tree: displayTree(BLOCK_WORDS),
    },
  }));
  const summaries = spyOn(api, "getIssueSummary").mockImplementation(async (key) => {
    const summary = SUMMARIES[key];
    if (summary === undefined) throw new Error(`no summary of ${key}`);
    return summary;
  });
  spies.push(references, summaries);
  return { references, summaries };
}

/** The names hook a probe reads `addresses` by. */
type NamesHook = typeof useReferenceNames;

/** Draws the reads `names` answers for `addresses` and, in `line`, each address's name, or the
 *  address itself where it has none; `drew` takes whether it drew any reads. */
function NamesProbe({
  addresses,
  drew,
  names: useNames,
}: {
  addresses: readonly string[];
  drew: (reads: boolean) => void;
  names: NamesHook;
}): ReactNode {
  const { names, reads: own } = useNames(addresses, undefined);
  drew(own !== null && own !== undefined);
  return (
    <>
      {own}
      <span data-testid="line">
        {addresses.map((address) => names.get(address)?.name ?? address).join(" | ")}
      </span>
    </>
  );
}

/** What one probe drew and asked: its line once settled, whether it drew reads, and the targets
 *  its own reads asked the API for, each list in order. The page publishes its batch before the
 *  probe is drawn, as a row is drawn under a page that has read its references. */
async function probe(
  names: NamesHook,
  addresses: readonly string[],
  settled: (line: string) => boolean
): Promise<{ drewReads: boolean; issues: string[]; line: string; references: string[] }> {
  const asked = reads();
  let drewReads = false;
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const published = publication();
  const page = (children: ReactNode) => (
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <ReferenceNamesProvider>
          <Publisher published={published} />
          {children}
        </ReferenceNamesProvider>
      </MemoryRouter>
    </QueryClientProvider>
  );
  const view = render(page(null));
  view.rerender(
    page(
      <NamesProbe
        addresses={addresses}
        drew={(drawn) => {
          drewReads = drawn;
        }}
        names={names}
      />
    )
  );
  try {
    let line = "";
    await waitFor(() => {
      line = view.getByTestId("line").textContent ?? "";
      expect(settled(line)).toBe(true);
    });
    return {
      drewReads,
      issues: asked.summaries.mock.calls.map(([key]) => key).sort(),
      line,
      references: asked.references.mock.calls.map(([reference]) => reference).sort(),
    };
  } finally {
    view.unmount();
    for (const spy of spies.splice(0)) {
      spy.mockRestore();
    }
  }
}

test("where an address is unread, it asks the names' reads useReferenceNames asks, and names each the same", async () => {
  const addresses = [PUBLISHED, UNNAMED, UNASKED];
  // Settled once every address reads as a name, not as the address its author wrote.
  const named = (line: string): boolean =>
    line.split(" | ").every((name, place) => name !== "" && name !== addresses[place]);
  const today = await probe(useReferenceNames, addresses, named);
  const row = await probe(useReferenceNamesWhereUnread, addresses, named);
  expect(today.references.length + today.issues.length).toBeGreaterThan(0);
  expect({ issues: row.issues, line: row.line, references: row.references }).toEqual({
    issues: today.issues,
    line: today.line,
    references: today.references,
  });
  expect(row.drewReads).toBe(true);
});

test("where the page answers every address, it draws no reads and asks none, and names each the same", async () => {
  const addresses = [PUBLISHED];
  const named = (line: string): boolean => line !== "" && line !== PUBLISHED;
  const today = await probe(useReferenceNames, addresses, named);
  const row = await probe(useReferenceNamesWhereUnread, addresses, named);
  expect(row.line).toBe(today.line);
  expect(row.references).toEqual([]);
  expect(row.issues).toEqual([]);
  expect({ row: row.drewReads, today: today.drewReads }).toEqual({ row: false, today: true });
});
