import { expect, test } from "bun:test";
import { matchQuery, type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { eventRefreshTargets } from "../../api/event-refresh";
import { dropOwnReads } from "../../api/own-writes";
import type { DispatchEvent } from "../../api/types";
import { issueDetails, KEY, SPEC_DOCUMENT } from "./decisions-filter/decisions-fixtures";
import { fixture, renamed, signedIn } from "./graph-edit/graph-edit-fixtures";
import { useOutlineEditing } from "./IssuePresetPanels";
import { outlineQuery, type TreeAnswer } from "./tree-read/tree-read";

/**
 * The document a row of the outline edits, held open in the page's room while it does (the issue
 * page's change writes: R3 of that issue, its Design's "Versions of the room"):
 * `IssuePresetPanels.tsx`' `useOutlineEditing`, which holds the id of the document a row edits and
 * draws its one editor, and records that id in `api/own-writes.ts` as open in the room of its
 * issue. What the record does is read as the event feed reads it: a version of the document the
 * reader writes through the room - no key, alice with no `act` - asks for no outline read of the
 * issue (`dropOwnReads` over `eventRefreshTargets`).
 */

/** Another document of the issue, which no row edits. */
const OTHER_DOCUMENT = "artifact-plan";

/** The page's query client and router, over `client`, as a hook's wrapper. */
function wrapperOf(client: QueryClient) {
  return ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[`/issues/${KEY}/graph`]}>{children}</MemoryRouter>
    </QueryClientProvider>
  );
}

let eventId = 10;

/** Whether the version of the document `artifact` that alice writes through the room, heard now,
 *  asks for Graph's outline read of the issue `client` holds, as the event feed asks for an
 *  event's reads. */
function versionReadsOutline(client: QueryClient, artifact: string): boolean {
  eventId += 1;
  const event = {
    actor: { id: "alice", kind: "user" },
    created_at: "2026-01-01T00:00:00Z",
    id: eventId,
    issue_key: KEY,
    notify: true,
    payload: { artifact_id: artifact, name: "spec", version: eventId },
    project: "CORE",
    seq: eventId,
    type: "artifact.version",
  } as unknown as DispatchEvent;
  const targets = eventRefreshTargets(event, "alice");
  dropOwnReads(client, event, "alice", targets);
  const { queryKey } = outlineQuery(KEY, "graph");
  const outline = client.getQueryCache().find({ exact: true, queryKey });
  if (outline === undefined) throw new Error("the page holds no outline read");
  return targets.some(
    (target) =>
      matchQuery(target, outline) &&
      (target.when === undefined || target.when(outline.state.data, outline, client))
  );
}

// From the row's editing of the spec until no row edits it, the spec is open in the room: the
// reader's version of it reads no outline, while a version of another document does. Once no row
// edits it, or the outline's body goes, the reader's version of it reads the outline again.
test("the document a row edits is recorded as open in the room while its editor is drawn", () => {
  const client = signedIn();
  const read = renamed(fixture.tree.converted.person.body) as unknown as TreeAnswer;
  client.setQueryData(outlineQuery(KEY, "graph").queryKey, read);
  const issue = issueDetails();
  const view = renderHook(() => useOutlineEditing(issue), { wrapper: wrapperOf(client) });
  expect(versionReadsOutline(client, SPEC_DOCUMENT.id), "before a row edits the spec").toBe(true);
  act(() => view.result.current.onEditing(SPEC_DOCUMENT.id));
  expect(versionReadsOutline(client, SPEC_DOCUMENT.id), "while a row edits the spec").toBe(false);
  expect(versionReadsOutline(client, OTHER_DOCUMENT), "another document, meanwhile").toBe(true);
  act(() => view.result.current.onEditing(undefined));
  expect(versionReadsOutline(client, SPEC_DOCUMENT.id), "once no row edits the spec").toBe(true);
  act(() => view.result.current.onEditing(SPEC_DOCUMENT.id));
  expect(versionReadsOutline(client, SPEC_DOCUMENT.id), "while a row edits it again").toBe(false);
  view.unmount();
  expect(versionReadsOutline(client, SPEC_DOCUMENT.id), "once the body is gone").toBe(true);
});
