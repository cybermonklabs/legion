import type { IssueDetails } from "@legion/contracts";
import { Icon } from "@legion/design/ui";
import type { ReactNode } from "react";
import { Timestamp } from "../../components/list/age";
import { useTooltips } from "../../components/tooltips";
import { pageStateText, pageWaitingChip } from "../../theme/classes";
import {
  calloutWarningBg,
  calloutWarningBorder,
  calloutWarningText,
  pageQuietText,
  textMutedOnSurface,
} from "../../theme/shell-classes";
import { AgentName, useAgentText } from "../refs/AgentName";
import { addressNames, registeredAgent, useAgentRegistry } from "../refs/agent-registry";
import { partyOfAddress, sessionOfAddress } from "../refs/party-mention";
import { roleHolders } from "../refs/role-holders";

type RoutedIssue = Pick<
  IssueDetails,
  "route" | "route_status" | "route_holder" | "route_status_reason"
>;

function useRouteLastSeen(route: string | null): string | undefined {
  const { rows } = useAgentRegistry(addressNames([route]), route !== null);
  const party = route === null ? undefined : partyOfAddress(route);
  const holder =
    party?.kind === "role"
      ? roleHolders(rows ?? []).get(party.role)
      : party?.kind === "agent-session"
        ? registeredAgent(rows, party.session)
        : undefined;
  return holder?.last_seen == null ? undefined : new Date(holder.last_seen).toISOString();
}

export function RouteReachUnknownMarker({
  className,
  issue,
  testId,
}: {
  className?: string;
  issue: Pick<RoutedIssue, "route" | "route_status_reason">;
  testId?: string;
}): ReactNode {
  const tooltips = useTooltips();
  const absenceUnknown = issue.route_status_reason === "absence_unknown";
  const seen = useRouteLastSeen(absenceUnknown ? issue.route : null);
  return (
    <span
      className={`${className === undefined ? "" : `${className} `}text-xs ${tooltips ? textMutedOnSurface : absenceUnknown ? pageQuietText : pageStateText.waiting}`}
      data-testid={testId}
      title={
        tooltips
          ? absenceUnknown
            ? "Envoy can't tell right now which agents are running, so Dispatch cannot tell whether anyone receives this route."
            : "The Envoy listener did not answer, so Dispatch cannot tell whether anyone receives this route."
          : undefined
      }
    >
      Route reach unknown
      {seen === undefined ? null : (
        <>
          {" "}
          · last seen <Timestamp at={seen} form="short" />
        </>
      )}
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
  const verdict = sessionId === undefined ? "Nobody holds it right now" : "Not running right now";
  return (
    <span
      className={`inline-flex min-h-5 min-w-0 max-w-full items-center gap-1 rounded-full border px-2 text-xs font-semibold ${tooltips ? `${calloutWarningBorder} ${calloutWarningBg} ${calloutWarningText}` : pageWaitingChip}`}
      data-testid={testId}
      style={{ flexShrink: showRoute ? 1 : 0 }}
      title={tooltips ? explanation : undefined}
    >
      <Icon name="warning" />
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
