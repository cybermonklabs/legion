import type { ReactNode } from "react";

import { storedReading } from "../../decision-card/stored-reading";
import { DocumentAdmissionProvider } from "../document-admission";
import { FocusedNodeProvider } from "../focused-node";
import { StoredReaderContext } from "../issue-tree-reads";
import { NoTooltips } from "../NoTooltips";
import { OutlineRequestProvider } from "../outline-request";
import { OutlineWriterProvider } from "../outline-writer";
import type { SlotProps } from "../slot-props";
import { DocumentToolbarsProvider } from "../useDocumentToolbars";
import { ViewPressProvider } from "./view-press";

/** Filled by INFRA-1196 part G, "A node's row". */
export function ProvidersSlot({
  children,
  issue,
}: SlotProps & { readonly children: ReactNode }): ReactNode {
  // Outermost, the reader of a stored text the issue's tree reads an ask's question and a
  // decision's stored words by (`issue-tree-reads.ts`'s `StoredReaderContext`): it comes with the
  // page's chunk, never the entry, so every slot's tree reads by it and the reads the shell
  // starts before that chunk arrives read by none.
  //
  // The row writer (`outline-writer.tsx`): what the reader's next words answer, which the
  // body's rows set and the foot's box and Details' history read, so it stands above all of
  // them (part G's R7, decisions 18 and 29). Inside `NoTooltips`, so it names a reply's target
  // as the page names an author.
  //
  // Inside it, the outline's three: the node the reader's focus is on, which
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
    <StoredReaderContext.Provider value={storedReading}>
      <NoTooltips>
        <OutlineWriterProvider issueKey={issue.key} openAsks={issue.open_asks}>
          {/* A later part adds the providers that two slots share here, by lines added. */}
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
        </OutlineWriterProvider>
      </NoTooltips>
    </StoredReaderContext.Provider>
  );
}
