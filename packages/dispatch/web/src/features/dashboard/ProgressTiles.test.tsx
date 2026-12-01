import { expect, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import type { IssueAskRow, IssueDetails } from "../../api/types";
import { DASHBOARD_WORDS } from "../issue-page/page-words";
import { publishedNames } from "../issue-page/projection-fixture";
import { AppProviders } from "../issue-page/slots/stage-fixtures";
import { type PublishedReferences, usePublishReferenceNames } from "../refs/reference-names";
import { buildDispatchReference } from "../refs/routes";
import asksOpenBody from "./fixtures/asks-open.json";
import issueBody from "./fixtures/issue.json";
import { Tiles } from "./ProgressTiles";

const ISSUE: IssueDetails = issueBody as unknown as IssueDetails;
const ASKS: readonly IssueAskRow[] = asksOpenBody as unknown as IssueAskRow[];
const READER = "alice";

/** Publishes `published` to the names store, as Dashboard publishes its batched read. */
function Publisher({ published }: { published: PublishedReferences }): ReactNode {
  usePublishReferenceNames(published);
  return null;
}

// A list of open questions names each by its own words, as on `main`: one asker's questions
// named by their citations would all read the same words ("ACME-1 · question by …"), and a
// reader could not tell which question each link opens.
test("the open questions' list names each ask by its question, never by its citation", async () => {
  const author = { id: "dashboard-planner", kind: "session" } as const;
  const counted = ASKS.filter(
    (ask) => ask.waiting_on !== "human" || ask.waiting_on_person !== READER
  );
  expect(counted.length).toBeGreaterThan(1);
  const references = counted.map((ask) =>
    buildDispatchReference({ id: ask.id, key: ISSUE.key, kind: "ask" })
  );
  const published = publishedNames(
    new Map(counted.map((ask, index) => [references[index] ?? "", ask.question])),
    { cited: new Map(references.map((reference) => [reference, { author }])) }
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter>
      <AppProviders client={client}>
        <Publisher published={published} />
        <Tiles asks={ASKS} coverage={undefined} issue={ISSUE} results={undefined} viewer={READER} />
      </AppProviders>
    </MemoryRouter>
  );
  try {
    const name = DASHBOARD_WORDS.tiles.questions;
    await userEvent
      .setup()
      .click(screen.getByRole("button", { name: new RegExp(`^${name}`, "u") }));
    const list = screen.getByRole("list", { name });
    await waitFor(() =>
      expect(
        within(list)
          .getAllByRole("link")
          .map((link) => link.textContent)
      ).toEqual(counted.map((ask) => ask.question))
    );
  } finally {
    view.unmount();
  }
});
