import type { ReactNode } from "react";
import { useLocation } from "react-router-dom";

import { primarySpec } from "../../../api/issue-cache";
import { ActReadsProvider } from "../act-reads";
import { DocumentAdmissionProvider } from "../document-admission";
import { FocusedNodeProvider } from "../focused-node";
import { issueAddress } from "../issue-address";
import { NoTooltips } from "../NoTooltips";
import { OutlineRequestProvider } from "../outline-request";
import { OutlineWriterProvider } from "../outline-writer";
import type { SlotProps } from "../slot-props";
import { DocumentToolbarsProvider } from "../useDocumentToolbars";
import { readsAddress, useViewReads } from "../view-reads";
import { ViewPressProvider } from "./view-press";

/** Filled by INFRA-1196 part G, "A node's row". */
export function ProvidersSlot({
  children,
  issue,
  route,
}: SlotProps & { readonly children: ReactNode }): ReactNode {
  // The reads of the view the address opens (`view-reads.ts`), which the writer observes under
  // the keys its view reads them by, so it sends no read its view does not:
  // each slot reads the same address the same way (`readsAddress`), so the keys are one.
  const { hash, search } = useLocation();
  const address = issueAddress(route, search, hash, primarySpec(issue)?.slug);
  const view = useViewReads(issue, readsAddress(address, route, search));
  // The row writer (`outline-writer.tsx`): what the reader's next words answer, which the
  // body's rows set and the foot's box and Details' history read, so it stands above all of
  // them (part G's R7, decisions 18 and 29). Inside `NoTooltips`, so it names a reply's target
  // as the page names an author.
  //
  // Inside it, what the reader's acts on the outline drew that the view's first load did not
  // read (`act-reads.tsx`), which every reader of the issue's tree reads, held for one issue; and
  // the outline's three: the node the reader's focus is on, which
  // the outline sets and Details reads, held for one issue (`focused-node.tsx`); what the
  // Contents list asks of the outline, and its Focus branch, which the pane, the sheet and the
  // outline share (`outline-request.tsx`); and each open document's toolbar, which the body's
  // row editor reports and the view row's version control is to read: nothing reads
  // it yet (`useDocumentToolbars.ts`). Beside the outline's request, the press of a view control
  // that the stage took and has not followed yet, which the view row hands the stage and draws as
  // the view on, held for one issue (`view-press.tsx`).
  //
  // Innermost, what each document's room last admitted the page to, which the body's row editor
  // reports and the outline's rows read, so no row of a document its room admitted read-only
  // draws the cue that it takes typing (`document-admission.tsx`).
  return (
    <NoTooltips>
      <OutlineWriterProvider issueKey={issue.key} openAsks={issue.open_asks} view={view}>
        {/* A later part adds the providers that two slots share here, by lines added. */}
        <ActReadsProvider key={issue.key}>
          <FocusedNodeProvider key={issue.key}>
            <OutlineRequestProvider>
              <ViewPressProvider>
                <DocumentToolbarsProvider>
                  <DocumentAdmissionProvider>
                    {/* Each slot the root draws. */}
                    {children}
                  </DocumentAdmissionProvider>
                </DocumentToolbarsProvider>
              </ViewPressProvider>
            </OutlineRequestProvider>
          </FocusedNodeProvider>
        </ActReadsProvider>
      </OutlineWriterProvider>
    </NoTooltips>
  );
}
