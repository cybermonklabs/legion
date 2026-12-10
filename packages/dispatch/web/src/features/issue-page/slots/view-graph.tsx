import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useCallback, useLayoutEffect, useMemo, useRef, useState } from "react";
import { useLocation } from "react-router-dom";

import { primarySpec } from "../../../api/issue-cache";
import { whoAmIQuery } from "../../../api/queries";
import { cardPaths } from "../../decision-card/adapters";
import { EVENT_FRESH } from "../../refs/reference-target";
import { GraphViewBody } from "../graph-view/GraphViewBody";
import { resolveGraphAddress } from "../graph-view/graph-model";
import { issueAddress } from "../issue-address";
import { NoTooltips } from "../NoTooltips";
import type { OutlineReadFailure, OutlineSource } from "../outline/outline-source";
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
  failure,
  issue,
  onAddressDrawn,
  onNextPage,
  onSettled,
  route,
  source,
}: ViewGraphSlotProps): ReactNode {
  const { hash, search } = useLocation();
  const spec = primarySpec(issue);
  const { target } = issueAddress(route, search, hash, spec?.slug);
  // The node the address names, by the read's own id. A node the answer holds none of keeps the
  // id the address wrote, so the body says it draws none of it once the last page is in.
  const addressed =
    target?.kind === "item" || target?.kind === "block"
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
  // The frame the stage allocates the view, measured from the view's own box: the row layout
  // reads this width and never the window's.
  const box = useRef<HTMLDivElement>(null);
  const [width, setWidth] = useState(0);
  useLayoutEffect(() => {
    const element = box.current;
    if (element === null) return undefined;
    setWidth(element.getBoundingClientRect().width);
    if (typeof ResizeObserver === "undefined") return undefined;
    const observer = new ResizeObserver((entries) => {
      const measured = entries[0]?.contentRect.width;
      if (measured !== undefined) setWidth(measured);
    });
    observer.observe(element);
    return () => observer.disconnect();
  }, []);
  return (
    <NoTooltips>
      <div className="flex w-full min-w-0 flex-col" ref={box}>
        <GraphViewBody
          allocatedFrameWidthPx={width}
          issueKey={issue.key}
          onAddressDrawn={onAddressDrawn}
          onSettled={reread}
          paths={paths}
          source={source}
          {...(acts === undefined ? {} : { addressActs: acts })}
          {...(addressed === undefined ? {} : { addressedNodeId: addressed })}
          {...(drawMemo === undefined ? {} : { drawMemo })}
          {...(failure === undefined ? {} : { failure })}
          {...(onNextPage === undefined ? {} : { onNextPage })}
          {...(reader === undefined ? {} : { reader })}
        />
      </div>
    </NoTooltips>
  );
}
