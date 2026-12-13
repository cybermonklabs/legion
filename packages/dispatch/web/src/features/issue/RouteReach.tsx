import { useTooltips } from "@legion/design/components/surface";
import { Tooltip } from "@legion/design/components/Tooltip";
import {
  calloutWarningBg,
  calloutWarningBorder,
  calloutWarningText,
  textMutedOnSurface,
} from "@legion/design/theme/shell-classes";
import { type ReactNode, useLayoutEffect, useRef, useState } from "react";
import type { IssueDetails } from "../../api/types";
import { AgentName, type AgentText, useAgentText } from "../refs/AgentName";
import { sessionOfAddress } from "../refs/party-mention";

// Inside `NoTooltips` every marker here is the new issue page's warning, the waiting orange of
// what needs a person's eye: a route that reaches nobody is the page's waiting chip, and a reach
// nobody could judge or a holder that stopped answering is its words in that colour, as the
// page's margin says such a state. There a route a marker names is a value, so it breaks
// anywhere rather than ellipsize behind a tooltip that page does not draw; everywhere else it
// ellipsizes, as on `main`.

type RoutedIssue = Pick<
  IssueDetails,
  "route" | "route_status" | "route_holder" | "route_status_reason"
>;

export function unknownRouteExplanation(reason: IssueDetails["route_status_reason"]): string {
  return reason === "refilling"
    ? "The Envoy listener is refilling its agent list, so Dispatch cannot tell yet whether anyone receives this route."
    : "The Envoy listener did not answer, so Dispatch cannot tell whether anyone receives this route.";
}

function unresponsiveExplanation(named: string): string {
  return `${named} has missed its heartbeats without ending, so it still holds this route: what is sent to this issue is stored for it and waits until it answers. Nothing has to be done about it unless it stays this way - a session past the listener's gone horizon leaves the role unheld, and the route then reads as reaching nobody.`;
}

function unreachableExplanation(route: string, sessionName?: string): string {
  return `${sessionName === undefined ? `No running session holds ${route} right now` : `${sessionName} is not running right now`}, so this issue's messages reach nobody at the moment. A session that is restarting or moving between boxes drops out of the listener for minutes and comes back under the same id, so this is a vacancy only when it is still true on a read ten minutes later; then staff the role, re-route it to a live holder, or clear the route and assign it.`;
}

/** The same explanation on a marker or in its owner's body, from that owner's route snapshot. */
export function routeReachExplanation(
  issue: RoutedIssue,
  text: Pick<AgentText, "sessionShown">
): string | undefined {
  if (issue.route === null || issue.route === "") return undefined;
  if (issue.route_status === "unknown") return unknownRouteExplanation(issue.route_status_reason);
  if (issue.route_status === "holder_unresponsive") {
    return unresponsiveExplanation(
      issue.route_holder == null ? "That session" : text.sessionShown(issue.route_holder, undefined)
    );
  }
  if (issue.route_status === "no_holder") {
    const session = sessionOfAddress(issue.route);
    return unreachableExplanation(
      issue.route,
      session === undefined ? undefined : text.sessionShown(session, undefined)
    );
  }
  return undefined;
}

/** The `Route reach unknown` marker for a route the Envoy listener could not judge
 *  (`route_status: unknown`), shown in the issue header and on an ask's route row
 *  (`AskRecipients`), with a title that says why. It claims neither that the route reaches
 *  someone nor that nobody holds it; the caller decides when to show it. `className` adds the
 *  call site's layout classes and `testId` its test id: the header's marker carries
 *  `issue-route-unknown` and an ask card's none, since the issue page shows both. */
export function RouteReachUnknownMarker({
  className,
  reason = null,
  testId,
}: {
  className?: string;
  reason?: IssueDetails["route_status_reason"];
  testId?: string;
}): ReactNode {
  // The marker adds no explanation on a tooltip-free surface; its owner draws the same facts.
  const tooltips = useTooltips();
  return (
    <Tooltip content={tooltips ? unknownRouteExplanation(reason) : undefined}>
      {/* biome-ignore lint/a11y/noNoninteractiveTabindex: the marker's reason has no existing focus owner, so the marker takes a stop of its own while the reason is a tooltip. */}
      <span
        className={`${className === undefined ? "" : `${className} `}type-meta ${tooltips ? textMutedOnSurface : "text-attention"}`}
        data-testid={testId}
        tabIndex={tooltips ? 0 : undefined}
      >
        Route reach unknown
      </span>
    </Tooltip>
  );
}

/**
 * The warning an issue carries wherever it is shown - the issue header, a List row, a Board
 * card - when its route reaches nobody: `route_status` is `no_holder`, meaning a role nobody
 * running holds, or a session that is not running, as of the server's copy of the listener's
 * session list, at most 5 s old. The server resolves the status on every issue read, so this
 * names it and judges nothing. A route that reaches a live session, an
 * unrouted issue, and a route the listener could not judge (`unknown`) render nothing here, so
 * healthy routes stay quiet and a listener restart does not mark every card.
 *
 * `showRoute` names the route in the label, for the header, where the marker sits in the state
 * row rather than beside the route: a role as its address, a session by `AgentName`. A name can
 * be long, so in a box narrower than the whole chip the route and the verdict each shorten inside
 * themselves, as `UnreachableRoute` says.
 */
export function UnreachableRouteMarker({
  issue,
  showRoute = false,
  testId = "issue-route-unreachable",
}: {
  issue: RoutedIssue;
  showRoute?: boolean;
  /** The marker's test id: the header's is the one every check reads, and a second reading of
   *  the same route on a page carries its own, so the two are never one ambiguous name. */
  testId?: string;
}): ReactNode {
  if (issue.route === null || issue.route_status !== "no_holder") {
    return null;
  }
  return <UnreachableRoute route={issue.route} showRoute={showRoute} testId={testId} />;
}

/**
 * The marker for a route whose session - the routed session, or the role's holder - has missed
 * its heartbeats without ending (`route_status: holder_unresponsive`). It is neither of the
 * other two: the route does reach that session, because the listener stores what is sent while
 * it is silent, so this is not the warning `UnreachableRouteMarker` paints, and it is not the
 * `unknown` of a listener that could not judge the route either - the listener judged it and
 * said the session is stalled. It therefore shares the warning chip's shape, to sit in the same
 * row, in the muted tone a state that needs no action wears (dispatch://INFRA-392).
 */
export function UnresponsiveRouteMarker({
  issue,
  showRoute = false,
}: {
  issue: RoutedIssue;
  showRoute?: boolean;
}): ReactNode {
  const text = useAgentText();
  const tooltips = useTooltips();
  if (issue.route === null || issue.route_status !== "holder_unresponsive") {
    return null;
  }
  const explanation = routeReachExplanation(issue, text);
  return (
    <Tooltip content={tooltips ? explanation : undefined}>
      {/* biome-ignore lint/a11y/noNoninteractiveTabindex: the route shown here is text, so the holder's explanation has no existing focus owner while it is a tooltip. */}
      <span
        className={`inline-flex min-w-0 max-w-full items-center gap-1 type-meta ${tooltips ? textMutedOnSurface : "text-attention"}`}
        data-testid="issue-route-unresponsive"
        style={{ flexShrink: showRoute ? 1 : 0 }}
        tabIndex={tooltips ? 0 : undefined}
      >
        {showRoute ? (
          <span className={tooltips ? "min-w-0 truncate" : "min-w-0 [overflow-wrap:anywhere]"}>
            {issue.route}:
          </span>
        ) : null}
        <span className="shrink-0">Unresponsive, still reached</span>
        <span className="sr-only">. {explanation}</span>
      </span>
    </Tooltip>
  );
}

/**
 * The chip that says an issue's route reaches nobody. Its groups, in this order: Mark (⚠), Route
 * (the route, or the session it names, when `showRoute`) and Verdict ("Nobody holds it right now"
 * or "Not running right now"); the explanation follows for screen readers only. The mark never
 * shrinks. When a narrow cell, card or header row holds less than all of it, the chip gives way
 * inside itself: with the route shown, the route alone ends in an ellipsis and the verdict keeps
 * its words, as on `main`; with no route, the verdict ends in one. Each cut is under the chip's
 * own title, which says it whole, and inside `NoTooltips`, which draws no title, each wraps
 * inside itself.
 */
function UnreachableRoute({
  route,
  showRoute,
  testId,
}: {
  route: string;
  showRoute: boolean;
  testId: string;
}): ReactNode {
  const text = useAgentText();
  const tooltips = useTooltips();
  const sessionId = sessionOfAddress(route);
  const explanation = unreachableExplanation(
    route,
    sessionId === undefined ? undefined : text.sessionShown(sessionId, undefined)
  );
  const verdict = sessionId === undefined ? "Nobody holds it right now" : "Not running right now";
  const root = useRef<HTMLSpanElement>(null);
  const nameLink = useRef<HTMLElement | null>(null);
  const [ownStop, setOwnStop] = useState(false);
  // A named session's link already takes the focus here; an untitled one's carries its full id's
  // tooltip, and a role is text, so the chip then takes a stop of its own.
  useLayoutEffect(() => {
    nameLink.current =
      root.current?.querySelector<HTMLElement>(
        "[data-agent-name]:not([data-agent-fallback]) a[href]"
      ) ?? null;
    setOwnStop(tooltips && nameLink.current === null);
  });
  return (
    <Tooltip content={tooltips ? explanation : undefined} keyboardOwner={ownStop ? root : nameLink}>
      {/* biome-ignore lint/a11y/noNoninteractiveTabindex: a chip with no named session's link has no existing focus owner for its explanation. */}
      <span
        className={`inline-flex min-w-0 max-w-full items-center gap-1 rounded-full border px-2 py-1 type-meta font-semibold ${calloutWarningBorder} ${calloutWarningBg} ${calloutWarningText}`}
        data-testid={testId}
        ref={root}
        style={{ flexShrink: showRoute ? 1 : 0 }}
        tabIndex={ownStop ? 0 : undefined}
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
    </Tooltip>
  );
}
