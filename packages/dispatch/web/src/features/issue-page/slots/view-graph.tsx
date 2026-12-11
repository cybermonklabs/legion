import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useCallback, useMemo } from "react";
import { useLocation } from "react-router-dom";

import { primarySpec } from "../../../api/issue-cache";
import { whoAmIQuery } from "../../../api/queries";
import { cardPaths } from "../../decision-card/adapters";
import { EVENT_FRESH } from "../../refs/reference-target";
import { useBodyFrame } from "../body-frame/BodyFrame";
import { GraphViewBody } from "../graph-view/GraphViewBody";
import { resolveGraphAddress } from "../graph-view/graph-model";
import { issueAddress } from "../issue-address";
import { NoTooltips } from "../NoTooltips";
import { usePageOutline } from "../outline/CanonicalOutlineProvider";
import type { OutlineReadFailure, OutlineSource } from "../outline/outline-source";
import { CanonicalOutlineControls } from "./canonical-outline";
import type { ViewSlotProps } from "./stage";

export interface ViewGraphSlotProps extends ViewSlotProps {
  /** Graph's canonical answer as projected (`projectOutline(pages, "graph")`), which the page's
   *  one outline read hands every view; undefined while its first page is out. */
  readonly source?: OutlineSource;
  /** The outline read that stands failed: its line and Retry are drawn where the unread rows go,
   *  and the rows already drawn stay. */
  readonly failure?: OutlineReadFailure;
  /** Reads the next page of the outline. */
  readonly onNextPage?: () => void;
  /** Called after a settle landed and the issue's reads were asked again, for a host that holds
   *  the outline's pages itself. */
  readonly onSettled?: (nodeId: string) => void;
  /** False where the page's frame already draws the memo's sentences beside this view. */
  readonly drawMemo?: boolean;
}

/**
 * The Graph view's slot: what the stage draws in place of the outline with Graph on. It is
 * `GraphViewBody` over the canonical answer the host hands it, at the width the stage's column
 * gives it, with the node the address names resolved against that answer. It sends no read of
 * its own; after a settle it asks every read of the issue again (the outline, the coverage and
 * the open view, R18.12), which the reads' own keys carry out.
 */
export function ViewGraphSlot({
  acts,
  drawMemo,
  failure: givenFailure,
  issue,
  onAddressDrawn,
  onNextPage: givenNextPage,
  onSettled,
  route,
  source: givenSource,
}: ViewGraphSlotProps): ReactNode {
  const { hash, search } = useLocation();
  const canonical = usePageOutline()?.outline;
  const source = givenSource ?? canonical?.source;
  const failure = givenFailure ?? canonical?.failure;
  const nextPage = useCallback(() => canonical?.requestPage("press"), [canonical]);
  const onNextPage = givenNextPage ?? (canonical === undefined ? undefined : nextPage);
  const spec = primarySpec(issue);
  const { target } = issueAddress(route, search, hash, spec?.slug);
  // The node the address names, by the read's own id. A node the answer holds none of keeps the
  // id the address wrote, so the body says it draws none of it once the last page is in.
  const addressed =
    route.kind === "graph" && route.node !== undefined
      ? route.node
      : target?.kind === "item" || target?.kind === "block"
        ? ((source === undefined ? undefined : resolveGraphAddress(source, target)) ?? target.id)
        : undefined;
  // Who is reading, as every view reads it: the shell's one read of who is signed in.
  const reader = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH }).data?.login;
  const paths = useMemo(() => cardPaths(issue.key, spec), [issue.key, spec]);
  const queryClient = useQueryClient();
  const reread = useCallback(
    (nodeId: string) => {
      void queryClient.invalidateQueries({ queryKey: ["issue", issue.key] });
      onSettled?.(nodeId);
    },
    [issue.key, onSettled, queryClient]
  );
  const { width } = useBodyFrame();
  return (
    <NoTooltips>
      <div className="flex w-full min-w-0 flex-col">
        <GraphViewBody
          allocatedFrameWidthPx={width}
          issueKey={issue.key}
          isClosed={issue.closed_at !== null}
          nodeEditorTransport={undefined}
          onAddressDrawn={onAddressDrawn}
          onSettled={reread}
          ownerMode="document"
          paths={paths}
          source={source}
          {...(acts === undefined ? {} : { addressActs: acts })}
          {...(addressed === undefined ? {} : { addressedNodeId: addressed })}
          {...(drawMemo === undefined ? {} : { drawMemo })}
          {...(canonical === undefined && failure !== undefined ? { failure } : {})}
          {...(onNextPage === undefined ? {} : { onNextPage })}
          {...(reader === undefined ? {} : { reader })}
        />
        {canonical === undefined ? null : (
          <CanonicalOutlineControls outline={canonical} pageNext={false} />
        )}
      </div>
    </NoTooltips>
  );
}
