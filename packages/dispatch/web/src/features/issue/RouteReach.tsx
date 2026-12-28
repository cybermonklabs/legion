import type { ReactNode } from "react";

import type { IssueDetails } from "../../api/types";
import { useTooltips } from "../../components/tooltips";
import { pageStateText, pageWaitingChip } from "../../theme/classes";
import {
  calloutWarningBg,
  calloutWarningBorder,
  calloutWarningText,
  textMutedOnSurface,
} from "../../theme/shell-classes";
import { AgentName, useAgentText } from "../refs/AgentName";
import { sessionOfAddress } from "../refs/party-mention";

type RoutedIssue = Pick<
  IssueDetails,
  "route" | "route_status" | "route_holder" | "route_status_reason"
>;

export function RouteReachUnknownMarker({
  className,
  testId,
}: {
  className?: string;
  testId?: string;
}): ReactNode {
  const tooltips = useTooltips();
  return (
    <span
      className={`${className === undefined ? "" : `${className} `}text-xs ${tooltips ? textMutedOnSurface : pageStateText.waiting}`}
      data-testid={testId}
      title={
        tooltips
          ? "The Envoy listener did not answer, so Dispatch cannot tell whether anyone receives this route."
          : undefined
      }
    >
      Route reach unknown
    </span>
  );
}

export function UnreachableRouteMarker({
  issue,
  showRoute = false,
  testId = "issue-route-unreachable",
}: {
  issue: RoutedIssue;
  showRoute?: boolean;
  testId?: string;
}): ReactNode {
  if (issue.route === null || issue.route_status !== "no_holder") {
    return null;
  }
  return <UnreachableRoute route={issue.route} showRoute={showRoute} testId={testId} />;
}

export function UnresponsiveRouteMarker({
  issue,
  showRoute = false,
}: {
  issue: RoutedIssue;
  showRoute?: boolean;
}): ReactNode {
  const text = useAgentText(issue.route_holder, issue.route, issue.route_status);
  const tooltips = useTooltips();
  if (issue.route === null || issue.route_status !== "holder_unresponsive") {
    return null;
  }
  const holder = issue.route_holder;
  const named =
    holder === null || holder === undefined ? "That session" : text.sessionShown(holder, undefined);
  const explanation = `${named} has missed its heartbeats without ending, so it still holds this route: what is sent to this issue is stored for it and waits until it answers. Nothing has to be done about it unless it stays this way - a session past the listener's gone horizon leaves the role unheld, and the route then reads as reaching nobody.`;
  return (
    <span
      className={`inline-flex min-w-0 max-w-full items-center gap-1 text-xs ${tooltips ? textMutedOnSurface : pageStateText.waiting}`}
      data-testid="issue-route-unresponsive"
      style={{ flexShrink: showRoute ? 1 : 0 }}
      title={tooltips ? explanation : undefined}
    >
      {showRoute ? (
        <span className={tooltips ? "min-w-0 truncate" : "min-w-0 [overflow-wrap:anywhere]"}>
          {issue.route}:
        </span>
      ) : null}
      <span className="shrink-0">Unresponsive, still reached</span>
      <span className="sr-only">. {explanation}</span>
    </span>
  );
}

function UnreachableRoute({
  route,
  showRoute,
  testId,
}: {
  route: string;
  showRoute: boolean;
  testId: string;
}): ReactNode {
  const text = useAgentText(route);
  const tooltips = useTooltips();
  const sessionId = sessionOfAddress(route);
  const explanation = `${sessionId === undefined ? `No running session holds ${route} right now` : `${text.sessionShown(sessionId, undefined)} is not running right now`}, so this issue's messages reach nobody at the moment. A session that is restarting or moving between boxes drops out of the listener for minutes and comes back under the same id, so this is a vacancy only when it is still true on a read ten minutes later; then staff the role, re-route it to a live holder, or clear the route and assign it.`;
  const verdict = showRoute
    ? "Messages on this issue reach nobody"
    : sessionId === undefined
      ? "Nobody holds it right now"
      : "Not running right now";
  return (
    <span
      className={`inline-flex min-w-0 max-w-full items-center gap-1 rounded-full border px-2 py-0.5 text-xs font-semibold ${tooltips ? `${calloutWarningBorder} ${calloutWarningBg} ${calloutWarningText}` : pageWaitingChip}`}
      data-testid={testId}
      style={{ flexShrink: showRoute ? 1 : 0 }}
      title={tooltips ? explanation : undefined}
    >
      <span aria-hidden="true" className="shrink-0">
        ⚠
      </span>
      {showRoute ? (
        <span className={tooltips ? "min-w-0 truncate" : "min-w-0 [overflow-wrap:anywhere]"}>
          {sessionId === undefined ? (
            route
          ) : (
            <AgentName inline sessionId={sessionId} storedTitle={undefined} />
          )}
          :
        </span>
      ) : null}
      <span
        className={
          tooltips
            ? showRoute
              ? "shrink-0"
              : "min-w-0 truncate"
            : "min-w-0 [overflow-wrap:anywhere]"
        }
      >
        {verdict}
      </span>
      <span className="sr-only">. {explanation}</span>
    </span>
  );
}
