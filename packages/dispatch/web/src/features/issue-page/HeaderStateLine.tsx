import type { IssueDetails } from "@legion/contracts";
import { PaletteScope, TextButton } from "@legion/design/ui";
import type { ReactNode } from "react";
import { PriorityEditor } from "../../components/list/priority";
import { StatusSelect } from "../../components/list/status-select";
import { dsOrangeText, pageWaitingBg } from "../../theme/classes";
import { pageQuietText } from "../../theme/shell-classes";
import { useWaitingItems } from "../dashboard/useWaitingItems";
import { waitingOnHuman } from "../inbox/BlockedOnYou";
import { UnreachableRouteMarker } from "../issue/RouteReach";
import type { IssuePriorityWrite } from "../issue/useIssuePriority";
import { PullRequestLink } from "./PullRequestLink";
import { authorText, pageChrome } from "./page-structure";
import { PROPERTY_LABELS } from "./property-labels";
import { useIssueWrites } from "./useIssueHeaderWrites";
import { useWaitingPress, WaitingPressHold } from "./waiting";

export type HeaderStatePart = "all" | "pull" | "state";

export function HeaderStateLine({
  isClosed,
  issue,
  onPickStatus,
  part,
  priorityWrite,
  status,
}: {
  readonly isClosed: boolean;
  readonly issue: IssueDetails;
  readonly onPickStatus: (status: string) => void;
  readonly part: HeaderStatePart;
  readonly priorityWrite: IssuePriorityWrite;
  readonly status: string;
}): ReactNode {
  const { drafts } = useIssueWrites();
  const drawsState = part !== "pull";
  const drawsPull = part !== "state";
  return (
    <>
      {drawsState ? (
        <>
          <WaitingPressHold />
          <span className="inline-flex shrink-0" data-header-status={status}>
            <StatusSelect
              isClosed={isClosed}
              label={PROPERTY_LABELS.status}
              onPick={onPickStatus}
              status={status}
            />
          </span>
          <PriorityEditor
            disabled={isClosed}
            issueKey={issue.key}
            variant="design"
            write={priorityWrite}
          />
        </>
      ) : null}
      {drawsPull ? <PullRequestLink pullRequest={issue.pull_request} /> : null}
      {drawsState ? <WhoseTurn issue={issue} /> : null}
      {drawsState && drafts.route === (issue.route ?? "") ? (
        <UnreachableRouteMarker issue={issue} showRoute />
      ) : null}
    </>
  );
}

function WhoseTurn({ issue }: { readonly issue: IssueDetails }): ReactNode {
  const waiting = useWaitingItems(issue.key, { trees: true }).items;
  const openAsks = (issue.open_asks ?? []).filter((ask) => ask.state === "open");
  const knowsWhoseTurn = openAsks.every((ask) => ask.waiting_on !== undefined);
  const agentsTurn = openAsks.length - waitingOnHuman(openAsks).length;
  if (waiting.length > 0) return <WaitingCount count={waiting.length} issueKey={issue.key} />;
  if (agentsTurn === 0 || !knowsWhoseTurn) return null;
  return (
    <span
      className={`inline-flex shrink-0 items-center text-xs font-semibold ${pageQuietText}`}
      data-testid="issue-whose-turn"
      {...pageChrome}
    >
      <span>
        {PROPERTY_LABELS.waiting_on_agents} · <span {...authorText}>{agentsTurn}</span>
      </span>
    </span>
  );
}

function WaitingCount({
  count,
  issueKey,
}: {
  readonly count: number;
  readonly issueKey: string;
}): ReactNode {
  const press = useWaitingPress(issueKey);
  return (
    <PaletteScope name="page">
      <span className="inline-flex min-h-9 max-w-full shrink-0 md:min-h-7">
        <TextButton
          data-testid="issue-whose-turn"
          onClick={press}
          tone="inherit"
          wrap
          {...pageChrome}
        >
          <span className={`flex items-center gap-2 text-xs font-semibold ${dsOrangeText}`}>
            <span aria-hidden="true" className={`size-2 shrink-0 rounded-full ${pageWaitingBg}`} />
            <span>
              {PROPERTY_LABELS.waiting_on_you} · <span {...authorText}>{count}</span>
            </span>
          </span>
        </TextButton>
      </span>
    </PaletteScope>
  );
}
