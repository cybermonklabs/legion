import { expect, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import type { IssueAskRow, IssueDetails } from "../../api/types";
import { DASHBOARD_WORDS, NODE_TYPE_NAMES } from "../issue-page/page-words";
import { Publisher, publishedNames } from "../issue-page/projection-fixture";
import { AppProviders } from "../issue-page/slots/stage-fixtures";
import { buildDispatchReference } from "../refs/routes";
import asksOpenBody from "./fixtures/asks-open.json";
import issueBody from "./fixtures/issue.json";
import { Tiles } from "./ProgressTiles";

const ISSUE: IssueDetails = issueBody as unknown as IssueDetails;
const ASKS: readonly IssueAskRow[] = asksOpenBody as unknown as IssueAskRow[];
const READER = "alice";

/** The open asks the questions tile counts for the reader: those whose turn is not theirs. */
const COUNTED = ASKS.filter(
  (ask) => ask.waiting_on !== "human" || ask.waiting_on_person !== READER
);

/** Dashboard's tiles, with the page's batched read published as naming each counted ask by
 *  `words(ask)` and citing it as one session's, and the questions tile pressed open: the words of
 *  each link of its list, read once `ready` holds of them. */
async function questionsList(
  words: (ask: IssueAskRow) => string,
  ready: (drawn: readonly (string | null)[]) => void
): Promise<void> {
  const author = { id: "dashboard-planner", kind: "session" } as const;
  const reference = (ask: IssueAskRow) =>
    buildDispatchReference({ id: ask.id, key: ISSUE.key, kind: "ask" });
  const published = publishedNames(new Map(COUNTED.map((ask) => [reference(ask), words(ask)])), {
    cited: new Map(COUNTED.map((ask) => [reference(ask), { author }])),
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter>
      <AppProviders client={client}>
        <Publisher published={published} />
        <Tiles
          asks={ASKS}
          coverage={undefined}
          issue={ISSUE}
          page="today"
          results={undefined}
          viewer={READER}
        />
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
      ready(
        within(list)
          .getAllByRole("link")
          .map((link) => link.textContent)
      )
    );
  } finally {
    view.unmount();
  }
}

// One asker's questions named by their citations would all read the same words ("ACME-1 ·
// question by …"), and a reader could not tell which question each link opens.
test("the open questions' list names each ask by its question, never by its citation", async () => {
  expect(COUNTED.length).toBeGreaterThan(1);
  await questionsList(
    (ask) => ask.question,
    (drawn) => expect(drawn).toEqual(COUNTED.map((ask) => ask.question))
  );
});

// An ask whose words have not projected - here a reading that projects to none - reads the
// page's word for an ask, as every entry does before the batched read answers, and never its
// citation, which the store holds from the read's facts alone. The first ask's question is
// drawn in the same answer, so the list is read once the store holds both.
test("an open question whose words have not projected reads the word for an ask, not its citation", async () => {
  const [first] = COUNTED;
  if (first === undefined) throw new Error("the fixture counts no open question");
  await questionsList(
    (ask) => (ask === first ? ask.question : ""),
    (drawn) =>
      expect(drawn).toEqual(
        COUNTED.map((ask) => (ask === first ? ask.question : NODE_TYPE_NAMES.ask))
      )
  );
});
