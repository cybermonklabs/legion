import type { ReactNode, Ref } from "react";

import { AGENT_LIST_REFILLING } from "../../api/client";
import type { IssueDetails } from "../../api/types";
import { focusVisibleRing, pageInkText, pageQuietText } from "../../theme/shell-classes";
import {
  RouteReachUnknownMarker,
  UnreachableRouteMarker,
  UnresponsiveRouteMarker,
} from "../issue/RouteReach";
import { AgentName, useAgentText } from "../refs/AgentName";
import { sessionOfAddress } from "../refs/party-mention";
import { detailsOpener } from "./details-rows";
import { authorText, pageChrome } from "./page-structure";
import { CONTROL_LABELS } from "./page-words";
import { ROW_LINK } from "./row-references";
import type { IssueHeaderWrites } from "./useIssueHeaderWrites";

export function IssueRouteControl({
  controlRef,
  editing,
  isClosed,
  issue,
  onEdit,
  writes,
}: {
  controlRef: Ref<HTMLButtonElement>;
  editing: boolean;
  isClosed: boolean;
  issue: IssueDetails;
  onEdit: () => void;
  writes: IssueHeaderWrites;
}): ReactNode {
  const route = isClosed ? (issue.route ?? "") : writes.drafts.route;
  const agentText = useAgentText(route);
  const routeSession = sessionOfAddress(route);
  const routeLabel = `Messages default to ${
    route === ""
      ? "no route"
      : routeSession === undefined
        ? route
        : agentText.sessionText(routeSession, undefined)
  }`;
  const routeControl = (name: ReactNode) => (
    <button
      aria-label={routeLabel}
      className={`inline-flex min-h-11 max-w-full min-w-0 items-center rounded-[7px] text-left text-sm [overflow-wrap:anywhere] outline-none focus-visible:ring-2 disabled:cursor-not-allowed md:min-h-0 ${ROW_LINK} ${pageInkText} ${focusVisibleRing}`}
      disabled={isClosed}
      onClick={onEdit}
      ref={controlRef}
      type="button"
      {...authorText}
      {...detailsOpener}
    >
      {name}
    </button>
  );
  const routeName =
    route === "" ? (
      <span className={pageQuietText} {...pageChrome}>
        {CONTROL_LABELS.none}
      </span>
    ) : (
      route
    );
  const reachKnown = issue.route === null || issue.route_status !== "unknown";
  const reachUnknown = reachKnown ? null : issue.route_status_reason === "refilling" ? (
    <span className={`shrink-0 text-xs ${pageQuietText}`} data-testid="issue-route-refilling">
      Route reach unknown: {AGENT_LIST_REFILLING}
    </span>
  ) : (
    <RouteReachUnknownMarker className="shrink-0" testId="issue-route-unknown" />
  );
  return (
    <>
      {editing ? null : routeSession === undefined ? (
        routeControl(routeName)
      ) : (
        <AgentName
          className="inline-flex min-w-0 items-center"
          control={routeControl}
          kind="control"
          sessionId={routeSession}
          storedTitle={undefined}
        />
      )}
      {}
      {route === (issue.route ?? "") ? (
        <>
          <UnreachableRouteMarker issue={issue} testId="issue-details-route-unreachable" />
          <UnresponsiveRouteMarker issue={issue} />
          {reachUnknown}
        </>
      ) : null}
    </>
  );
}
