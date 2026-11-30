import { expect, test } from "bun:test";
import type { QueryClient } from "@tanstack/react-query";
import { act, type RenderResult, render } from "@testing-library/react";
import type { ReactNode } from "react";

import type { IssueDetails } from "../../api/types";
import { issueDetails, KEY, SPEC_DOCUMENT } from "./decisions-filter/decisions-fixtures";
import {
  fixture,
  graphWrapper,
  renamed,
  signedIn,
  versionReadsOutline,
} from "./graph-edit/graph-edit-fixtures";
import { useOutlineEditing } from "./IssuePresetPanels";
import { outlineQuery, type TreeAnswer } from "./tree-read/tree-read";
import type { OnEditing } from "./useNodeEditing";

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

/** The outline's editing of `issue` as a body holds it: the panels the body draws under the
 *  outline, which are where the editing a row asks for is held and recorded, drawn under the
 *  page's providers over `client`. `onEditing` is what the body hands the rows, one function for
 *  the life of the body. */
function drawEditing(
  client: QueryClient,
  issue: IssueDetails
): { readonly onEditing: OnEditing; readonly view: RenderResult } {
  const held: { onEditing?: OnEditing } = {};
  function Body(): ReactNode {
    const editing = useOutlineEditing(issue);
    held.onEditing = editing.onEditing;
    return editing.panels;
  }
  const view = render(<Body />, { wrapper: graphWrapper(client) });
  const { onEditing } = held;
  if (onEditing === undefined) throw new Error("the body drew no editing");
  return { onEditing, view };
}

// From the row's editing of the spec until no row edits it, the spec is open in the room: the
// reader's version of it reads no outline, while a version of another document does. Once no row
// edits it, or the outline's body goes, the reader's version of it reads the outline again. The
// record is kept wherever the editing stands, whether or not the editor of the document is
// drawn: the issue the body is drawn for here holds no document of its own, as an issue whose
// documents a page has not read holds none, so the panels draw no editor and open no room.
test("the document a row edits is recorded as open in the room while its editor is drawn", () => {
  const client = signedIn();
  const read = renamed(fixture.tree.converted.person.body) as unknown as TreeAnswer;
  client.setQueryData(outlineQuery(KEY, "graph").queryKey, read);
  const { onEditing, view } = drawEditing(client, { ...issueDetails(), artifacts: [] });
  expect(versionReadsOutline(client, SPEC_DOCUMENT.id), "before a row edits the spec").toBe(true);
  act(() => onEditing(SPEC_DOCUMENT.id));
  expect(versionReadsOutline(client, SPEC_DOCUMENT.id), "while a row edits the spec").toBe(false);
  expect(versionReadsOutline(client, OTHER_DOCUMENT), "another document, meanwhile").toBe(true);
  act(() => onEditing(undefined));
  expect(versionReadsOutline(client, SPEC_DOCUMENT.id), "once no row edits the spec").toBe(true);
  act(() => onEditing(SPEC_DOCUMENT.id));
  expect(versionReadsOutline(client, SPEC_DOCUMENT.id), "while a row edits it again").toBe(false);
  view.unmount();
  expect(versionReadsOutline(client, SPEC_DOCUMENT.id), "once the body is gone").toBe(true);
});
