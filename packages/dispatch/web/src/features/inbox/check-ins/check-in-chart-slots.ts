import type { ApprovalGateLine } from "@legion/contracts";
import { type ComponentType, createContext } from "react";

/**
 * The two places where the Inbox draws an issue's timeline for a check-in: the head and chart
 * above a check-in thread in the pane, and the standing chips of a check-in's row in the list.
 * Both read the issue's timeline, so they live with the timeline
 * (features/issue-page/timeline/check-in), and app.tsx puts them here, as it does the ask card of
 * a text block (refs/markdown-cards.ts). The Inbox draws nothing where a slot is empty.
 */
export const CheckInChartSlot = createContext<
  | ComponentType<{
      gate?: readonly ApprovalGateLine[] | undefined;
      issueKey: string;
      readThrough: string | undefined;
      threadId: string;
    }>
  | undefined
>(undefined);

export const CheckInStandingSlot = createContext<
  ComponentType<{ fromYou?: boolean; issueKey: string; threadId: string }> | undefined
>(undefined);
