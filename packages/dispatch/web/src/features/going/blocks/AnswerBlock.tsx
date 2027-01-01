import { Button } from "@legion/design/ui";
import { type ReactNode, useRef, useState } from "react";

import type { GoingBlockData } from "../../../api/types";
import { clockWords } from "../../../lib/clock-words";
import { borderDefault, card, textSecondaryOnSurface } from "../../../theme/shell-classes";
import { useDialog } from "../../shell/useDialog";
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
    <figure className="w-full" data-kind={block.kind} data-testid="going-block">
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

function WholeBlock({
  asOf,
  block,
  onClose,
}: {
  readonly asOf: number | undefined;
  readonly block: GoingBlockData;
  readonly onClose: () => void;
}): ReactNode {
  const close = useRef<HTMLButtonElement>(null);
  const dialog = useDialog<HTMLDivElement>({ initialFocusRef: close, onClose, open: true });
  const caption = blockCaption(block.title, asOf);
  return (
    <div className="pointer-events-none fixed inset-x-0 top-12 bottom-0 z-[60] flex items-start justify-center xl:top-20 xl:bottom-4 xl:px-4">
      <div
        aria-label={caption === "" ? "Table" : caption}
        aria-modal="true"
        className={`pointer-events-auto flex h-full max-h-full w-full flex-col overflow-hidden border shadow-2xl md:h-[80dvh] md:max-w-180 md:rounded-lg ${card} ${borderDefault}`}
        ref={dialog.containerRef}
        role="dialog"
      >
        <div
          className={`flex shrink-0 items-center justify-between gap-2 border-b px-3 py-2 ${borderDefault}`}
        >
          <span className={`min-w-0 truncate text-xs font-medium ${textSecondaryOnSurface}`}>
            {caption}
          </span>
          <Button onClick={onClose} ref={close} variant="secondary-compact">
            Close
          </Button>
        </div>
        <div className="min-h-0 flex-1 overflow-auto p-3">{blockBody(block, undefined, true)}</div>
      </div>
    </div>
  );
}

export function AnswerBlocks({
  asOf,
  blocks,
}: {
  readonly asOf: number | undefined;
  readonly blocks: readonly GoingBlockData[];
}): ReactNode {
  const [whole, setWhole] = useState<number | undefined>(undefined);
  const shown = whole === undefined ? undefined : blocks[whole];
  return (
    <>
      {blocks.map((block, at) => (
        <AnswerBlock
          asOf={asOf}
          block={block}
          // biome-ignore lint/suspicious/noArrayIndexKey: an answer's blocks carry no id and never reorder.
          key={`${at}-${block.kind}`}
          onShowAll={() => setWhole(at)}
        />
      ))}
      {shown === undefined ? null : (
        <WholeBlock asOf={asOf} block={shown} onClose={() => setWhole(undefined)} />
      )}
    </>
  );
}
