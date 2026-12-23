import type { ReactNode } from "react";

import type { IssueDetails } from "../../../api/types";
import { Timestamp } from "../../../components/list/age";
import { usePageWords, useTooltips } from "../../../components/tooltips";
import { PROPERTY_LABELS as SHARED_PROPERTY_LABELS } from "../../issue-page/property-labels";
import { AgentName, useAgentText } from "../../refs/AgentName";
import { EmptyValue, SidebarGroup, SidebarRow } from "../IssueSidebar";

/** The sidebar's About group (the design's Part 2, 11.2): who opened the issue and when, and
 *  when it was last updated. */
export function AboutGroup({ issue }: { issue: IssueDetails }): ReactNode {
  const agentText = useAgentText(issue.created_by);
  // Whether this surface draws tooltips: today's page does, and the new issue page does not -
  // no element of it, outside the application's shell, carries one (root R6). Inside
  // `NoTooltips` the page's own words and marks are there too (`usePageWords`).
  const tooltips = useTooltips();
  const page = usePageWords();
  return (
    <SidebarGroup title="About">
      {/* Who opened the issue and when, both (the design's 11.2, About; step 9's review, fix
          19): the row said who alone, and the reader had to read the history for the day. */}
      <SidebarRow label={SHARED_PROPERTY_LABELS.opened_by}>
        {issue.created_by == null ? (
          <EmptyValue>Unknown</EmptyValue>
        ) : tooltips ? (
          <span title={agentText.label(issue.created_by)}>
            <AgentName actor={issue.created_by} inline />
          </span>
        ) : (
          // Where the page carries no tooltip (root R6), the row draws
          // in words what the tooltip said: the author's whole label, their name with the
          // owner it acts for. Today's page keeps the tooltip, which R6 does not bind.
          // Terminal icon-font characters have no glyph in the page's fonts. Keep the
          // author's words, but not a missing-glyph box or blank before them.
          <span {...page?.authorText}>
            {agentText
              .label(issue.created_by)
              .replace(/\p{Co}/gu, "")
              .trim()}
          </span>
        )}
        <Timestamp at={issue.created_at} />
      </SidebarRow>
      <SidebarRow label="Updated">
        <Timestamp at={issue.updated_at} />
      </SidebarRow>
    </SidebarGroup>
  );
}
