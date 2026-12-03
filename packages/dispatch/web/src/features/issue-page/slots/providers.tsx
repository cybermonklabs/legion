import type { ReactNode } from "react";

import { DocumentAdmissionProvider } from "../document-admission";
import { FocusedNodeProvider } from "../focused-node";
import { NoTooltips } from "../NoTooltips";
import { OutlineRequestProvider } from "../outline-request";
import { OutlineWriterProvider } from "../outline-writer";
import type { SlotProps } from "../slot-props";
import { DocumentToolbarsProvider } from "../useDocumentToolbars";
import { FirstFrameProvider, useFirstFrameGate } from "./first-frame";

/** Filled by INFRA-1196 part G, "A node's row". */
export function ProvidersSlot({
  children,
  issue,
  route,
}: SlotProps & { readonly children: ReactNode }): ReactNode {
  // The page's first frame, computed once here and read by the view row and every view
  // (`slots/first-frame.ts`), so what waits on it opens in one commit.
  const firstFrame = useFirstFrameGate({ issue, route });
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
  // it yet (`useDocumentToolbars.ts`).
  //
  // Innermost, what each document's room last admitted the page to, which the body's row editor
  // reports and the outline's rows read, so no row of a document its room admitted read-only
  // draws the cue that it takes typing (`document-admission.tsx`).
  //
  // Around them all, the page's first frame (`FirstFrameProvider`), which the view row and each
  // view's slot wait on.
  return (
    <FirstFrameProvider value={firstFrame}>
      <NoTooltips>
        <OutlineWriterProvider issueKey={issue.key} openAsks={issue.open_asks}>
          {/* A later part adds the providers that two slots share here, by lines added. */}
          <FocusedNodeProvider key={issue.key}>
            <OutlineRequestProvider>
              <DocumentToolbarsProvider>
                <DocumentAdmissionProvider>
                  {/* Each slot the root draws. */}
                  {children}
                </DocumentAdmissionProvider>
              </DocumentToolbarsProvider>
            </OutlineRequestProvider>
          </FocusedNodeProvider>
        </OutlineWriterProvider>
      </NoTooltips>
    </FirstFrameProvider>
  );
}
