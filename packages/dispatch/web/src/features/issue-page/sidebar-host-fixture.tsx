import { type Mock, spyOn } from "bun:test";
import { type ReactNode, useState } from "react";

import { api } from "../../api/client";
import type { IssueDetails } from "../../api/types";
import type { IssueRoute } from "../refs/page-routes";
import { SidebarSlot } from "./slots/sidebar";

/** The reads the sidebar's slot makes, each answered empty, and the one call that puts them
 *  back. `getMyState` is handed back because a case that pins the issue answers it otherwise,
 *  and `getIssueSubscribers` because the header's Agents following reads it as its own
 *  (`HeaderFollowing.tsx`), with answers of the case's making. */
export interface SidebarReads {
  readonly getIssueSubscribers: Mock<typeof api.getIssueSubscribers>;
  readonly getMyState: Mock<typeof api.getMyState>;
  readonly restore: () => void;
}

/**
 * For unit tests only: answers every read the sidebar's slot makes beside the issue's own -
 * the reader's state, the projects the gated steps are read from, the agents the claim and the
 * route are named from, the issue's subscribers, its events, its steps and its handoffs for the
 * History group, the architecture its Components row reads, and the three reads Your pins makes
 * - with the API's empty shape. The issue's asks are the host's own read: its header counts
 * what waits on the reader from them, so a fixture that answered them empty would take that
 * count away. A read that reached the network would fail the case
 * (`__tests__/network.ts`). The reader's login is left to the host, which holds it in the
 * client or answers `whoAmI` itself.
 *
 * It is the one fixture every file that draws the sidebar beside another surface uses
 * (`SidebarBeside`), so a read the slot gains is answered in one place.
 */
export function sidebarSlotReads(issueKey = "CORE-1"): SidebarReads {
  const reads = [
    spyOn(api, "listProjects").mockResolvedValue([]),
    spyOn(api, "listAgents").mockResolvedValue([]),
    spyOn(api, "listProjectArchitectureSources").mockResolvedValue([]),
    spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] }),
    spyOn(api, "getIssueEvents").mockResolvedValue([]),
    spyOn(api, "listSteps").mockResolvedValue({ issue: issueKey, tasks: [] }),
    spyOn(api, "listHandoffs").mockResolvedValue([]),
    spyOn(api, "listComments").mockResolvedValue([]),
    spyOn(api, "listIssueMessages").mockResolvedValue([]),
  ];
  const getIssueSubscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue([]);
  const getMyState = spyOn(api, "getMyState").mockResolvedValue({
    [issueKey]: { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 },
  });
  return {
    getIssueSubscribers,
    getMyState,
    restore: () => {
      for (const spy of reads) spy.mockRestore();
      getIssueSubscribers.mockRestore();
      getMyState.mockRestore();
    },
  };
}

/**
 * The sidebar beside the surface a case reads, as the page draws it (`IssueOutlinePage`): a box
 * of its own, into which the slot portals its groups. The approval chip, the gated steps and
 * the pull requests stand there now (the design's 11.2), so a case that reads one of them draws
 * this beside the header and finds it in the sidebar.
 */
export function SidebarBeside({
  issue,
  route,
}: {
  issue: IssueDetails;
  route: IssueRoute;
}): ReactNode {
  const [box, setBox] = useState<HTMLElement | null>(null);
  return (
    <>
      <aside aria-label="Issue properties" ref={setBox} />
      <SidebarSlot issue={issue} place={{ box, folded: false }} route={route} />
    </>
  );
}
