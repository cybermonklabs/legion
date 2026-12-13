import { Button } from "@legion/design/components/Button";
import { RowBody } from "@legion/design/components/Row";
import type { ReactNode, Ref } from "react";
import { AGENT_LIST_REFILLING } from "../../api/client";
import type { IssueDetails } from "../../api/types";
import {
  RouteReachUnknownMarker,
  routeReachExplanation,
  UnreachableRouteMarker,
  UnresponsiveRouteMarker,
} from "../issue/RouteReach";
import { AgentControl, AgentControlName, useAgentText } from "../refs/AgentName";
import { sessionOfAddress } from "../refs/party-mention";
import { detailsOpener } from "./details-rows";
import { authorText, pageChrome } from "./page-structure";
import { CONTROL_LABELS } from "./page-words";
import type { IssueHeaderWrites } from "./useIssueHeaderWrites";

/**
 * Where a message on this issue goes, and whether it reaches anyone, in its row of Details: the
 * route as the control that opens its editor - a `session:` route named as `AgentName` names an
 * agent, with the agent's own live link beside it, a role route as its address, and no route as
 * the page's `None`, as every empty row of Details draws it - and its reach in words. The header
 * keeps one marker of its own, where the route reaches nobody; every other reading of the route
 * is here.
 *
 * The route is a value of Details, so it is drawn whole in the ink with the row's underline
 * (`ROW_LINK`), and never cut.
 */
export function IssueRouteControl({
  controlRef,
  editing,
  isClosed,
  issue,
  onEdit,
  writes,
}: {
  /** Takes the control, which the panel gives the focus back to as the reader leaves the
   *  editor (`IssueMarginPanel`). */
  controlRef: Ref<HTMLButtonElement>;
  /** Whether the route's editor is open under it, which hides the control that opens it. */
  editing: boolean;
  /** Whether the issue is closed: the control is disabled, and names the saved route rather
   *  than the draft, since Dispatch saves no route of a closed issue (`ISSUE_CLOSED`) and a
   *  draft it refused would otherwise be named until a reload. */
  isClosed: boolean;
  issue: IssueDetails;
  onEdit: () => void;
  writes: IssueHeaderWrites;
}): ReactNode {
  const agentText = useAgentText();
  // The route the control names and judges: the draft, so a route being saved reads at once; on
  // a closed issue, the saved route.
  const route = isClosed ? (issue.route ?? "") : writes.drafts.route;
  const routeSession = sessionOfAddress(route);
  const routeLabel = `Messages default to ${
    route === ""
      ? "no route"
      : routeSession === undefined
        ? route
        : agentText.sessionText(routeSession, undefined)
  }`;
  // Marked as the row's opener, which a press at the row presses (`useOpenDetailsAt`), and not
  // the agent's live link drawn beside it.
  const routeControl = (name: ReactNode) => (
    <Button
      aria-label={routeLabel}
      className="max-w-full min-w-0 text-left underline decoration-border-strong underline-offset-4 [overflow-wrap:anywhere]"
      disabled={isClosed}
      onClick={onEdit}
      ref={controlRef}
      type="button"
      variant="ghost"
      {...authorText}
      {...detailsOpener}
    >
      {name}
    </Button>
  );
  // The route's name in its control: the page's `None` where the issue has no route.
  const routeName =
    route === "" ? (
      <span className="text-text-muted" {...pageChrome}>
        {CONTROL_LABELS.none}
      </span>
    ) : (
      route
    );
  // A route whose reach is unknown says so; a listener refilling its agent list has not failed,
  // and says so rather than reading as a listener that did not answer.
  const reachKnown = issue.route === null || issue.route_status !== "unknown";
  const reachUnknown = reachKnown ? null : issue.route_status_reason === "refilling" ? (
    <span className="shrink-0 type-meta text-text-muted" data-testid="issue-route-refilling">
      Route reach unknown: {AGENT_LIST_REFILLING}
    </span>
  ) : (
    <RouteReachUnknownMarker
      className="shrink-0"
      reason={issue.route_status_reason}
      testId="issue-route-unknown"
    />
  );
  const explanation =
    route === (issue.route ?? "") ? routeReachExplanation(issue, agentText) : undefined;
  return (
    <>
      {editing ? null : routeSession === undefined ? (
        routeControl(routeName)
      ) : (
        <AgentControl
          className="inline-flex min-w-0 items-center"
          subject={{ sessionId: routeSession, storedTitle: undefined }}
        >
          {routeControl(<AgentControlName />)}
        </AgentControl>
      )}
      {/* Whether the route reaches anyone speaks for the saved route only, so a route being
          saved hides it until the next read judges it. */}
      {route === (issue.route ?? "") ? (
        <>
          <UnreachableRouteMarker issue={issue} testId="issue-details-route-unreachable" />
          <UnresponsiveRouteMarker issue={issue} />
          {reachUnknown}
          {explanation === undefined ? null : (
            <RowBody className="basis-full">
              <p
                className="min-w-0 max-w-full type-body [overflow-wrap:anywhere]"
                data-route-explanation=""
                {...pageChrome}
              >
                {explanation}
              </p>
            </RowBody>
          )}
        </>
      ) : null}
    </>
  );
}
