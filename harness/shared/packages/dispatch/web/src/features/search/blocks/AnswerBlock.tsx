import type { ReactNode } from "react";

import type { GoingBlockData } from "../../../api/types";
import { clockWords } from "../../../lib/clock-words";
import { textSecondaryOnSurface } from "../../../theme/shell-classes";
import { AgentStatusBlock } from "./AgentStatusBlock";
import { ChartBlock } from "./ChartBlock";
import { IssueListBlock } from "./IssueListBlock";
import { MetricBlock } from "./MetricBlock";
import { ProgressBlock } from "./ProgressBlock";
import { TableBlock } from "./TableBlock";
import { TimelineBlock } from "./TimelineBlock";

function blockBody(
  block: GoingBlockData,
  onShowAll: (() => void) | undefined,
  whole: boolean
): ReactNode {
  switch (block.kind) {
    case "chart":
      return <ChartBlock block={block} />;
    case "progress":
      return <ProgressBlock block={block} />;
    case "table":
      return <TableBlock block={block} onShowAll={onShowAll} whole={whole} />;
    case "issue_list":
      return <IssueListBlock block={block} />;
    case "agent_status":
      return <AgentStatusBlock block={block} />;
    case "metric":
      return <MetricBlock block={block} />;
    case "timeline":
      return <TimelineBlock block={block} />;
    default:
      return null;
  }
}

export function blockCaption(title: string, asOf: number | undefined): string {
  if (asOf === undefined) return title;
  const when = `as of ${clockWords(asOf)}`;
  return title === "" ? `${when.charAt(0).toUpperCase()}${when.slice(1)}` : `${title} · ${when}`;
}

export function AnswerBlock({
  asOf,
  block,
  onShowAll,
  whole = false,
}: {
  readonly asOf?: number;
  readonly block: GoingBlockData;
  readonly onShowAll?: () => void;
  readonly whole?: boolean;
}): ReactNode {
  const body = blockBody(block, onShowAll, whole);
  if (body === null) {
    return null;
  }
  const caption = blockCaption(block.title, asOf);
  return (
    <figure className="mt-3 w-full" data-kind={block.kind} data-testid="going-block">
      {caption === "" ? null : (
        <figcaption
          className={`mb-1 text-xs font-medium ${textSecondaryOnSurface}`}
          data-testid="going-block-caption"
        >
          {caption}
        </figcaption>
      )}
      {body}
    </figure>
  );
}
