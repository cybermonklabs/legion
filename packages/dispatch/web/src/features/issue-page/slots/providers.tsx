import type { ReactNode } from "react";

import { RowReadsProvider } from "../../../hooks/row-reads";
import { DocumentAdmissionProvider } from "../document-admission";
import { FocusedNodeProvider } from "../focused-node";
import { NoTooltips } from "../NoTooltips";
import { OutlineRequestProvider } from "../outline-request";
import { OutlineWriterProvider } from "../outline-writer";
import type { SlotProps } from "../slot-props";
import { DocumentToolbarsProvider } from "../useDocumentToolbars";
import { IssueWritesProvider } from "../useIssueHeaderWrites";
import { ViewPressProvider } from "./view-press";

export function ProvidersSlot({
  children,
  issue,
}: SlotProps & { readonly children: ReactNode }): ReactNode {
  return (
    <NoTooltips>
      <OutlineWriterProvider issueKey={issue.key} openAsks={issue.open_asks}>
        {}
        <FocusedNodeProvider key={issue.key}>
          <OutlineRequestProvider>
            <ViewPressProvider>
              <DocumentToolbarsProvider>
                <DocumentAdmissionProvider>
                  <IssueWritesProvider issue={issue}>
                    {}
                    <RowReadsProvider>{children}</RowReadsProvider>
                  </IssueWritesProvider>
                </DocumentAdmissionProvider>
              </DocumentToolbarsProvider>
            </ViewPressProvider>
          </OutlineRequestProvider>
        </FocusedNodeProvider>
      </OutlineWriterProvider>
    </NoTooltips>
  );
}
