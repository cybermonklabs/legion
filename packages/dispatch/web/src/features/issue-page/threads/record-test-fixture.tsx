import type { AskRead, IssueAskThreadRow } from "@legion/contracts";
import type { QueryClient } from "@tanstack/react-query";
import { type RenderResult, render } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { newQueryClient, signedInAsReader } from "../../../__tests__/draft-matrix-fixture";
import {
  dismissedThreadsQuery,
  inboxThreadsQuery,
  myRepliesOwnerQuery,
} from "../../../api/queries";
import type { IssueDetails } from "../../../api/types";
import type { PublishedReferences } from "../../refs/reference-names";
import { NoTooltips } from "../NoTooltips";
import { Publisher } from "../projection-fixture";
import { AppProviders } from "../slots/stage-fixtures";
import { issueAskThreadsQuery } from "../useIssueTree";
import repliesBody from "./fixtures/replies-limit-200.json";
import { OpenedRecord } from "./ThreadRecord";
import type { ThreadRecord } from "./thread-records";
import { ISSUE } from "./threads-view-fixture";

/** Draw the real record over captured threads without mounting its list or copying wire shapes.
 * Inbox-state tests leave those two reads unseeded so they exercise the versioned contract. The
 * drawn view and the client it reads, typed by name, so the declaration names no type of a
 * package the repository does not import. */
export function drawOpenedRecord(
  record: ThreadRecord,
  {
    ask,
    client = signedInAsReader(newQueryClient()),
    issue = ISSUE,
    published,
    seedInbox = true,
  }: {
    readonly ask?: AskRead;
    readonly client?: QueryClient;
    readonly issue?: IssueDetails;
    readonly published?: PublishedReferences;
    readonly seedInbox?: boolean;
  } = {}
): RenderResult & { readonly client: QueryClient } {
  const empty = { ...repliesBody, rows: [], total: 0 };
  client.setQueryData(myRepliesOwnerQuery({ issue: issue.key }).queryKey, empty);
  if (seedInbox) {
    client.setQueryData([...inboxThreadsQuery().queryKey, { issue: issue.key }], empty);
    client.setQueryData([...dismissedThreadsQuery().queryKey, { issue: issue.key }], {
      pages: [empty],
      pageParams: [undefined],
    });
  }
  if (record.kind === "ask" && ask !== undefined) {
    const { ask: root, ...thread } = ask;
    client.setQueryData(issueAskThreadsQuery(issue.key).queryKey, [
      { ...root, thread } as IssueAskThreadRow,
    ]);
  }
  const view = render(
    <MemoryRouter>
      <AppProviders client={client}>
        {published === undefined ? null : <Publisher published={published} />}
        <NoTooltips>
          <OpenedRecord issue={issue} marks={undefined} record={record} thread={[record]} />
        </NoTooltips>
      </AppProviders>
    </MemoryRouter>
  );
  return { ...view, client };
}
