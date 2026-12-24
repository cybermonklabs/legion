import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { statusTone } from "../../components/status-glyph";
import { textPrimaryOnSurface } from "../../theme/classes";
import { borderDefault, surfaceMutedBg, textSecondaryOnSurface } from "../../theme/shell-classes";
import { statusText } from "../project/board-model";
import { issueSummaryQuery } from "./reference-target";

export function ItemChip({
  hover,
  issue,
}: {
  readonly hover?: string;
  readonly issue: string;
}): ReactNode {
  const summary = useQuery(issueSummaryQuery(issue)).data;
  return (
    <span
      className={`not-prose inline-flex max-w-full items-center gap-1.5 rounded-md border px-1.5 align-middle text-sm leading-5 font-normal whitespace-nowrap no-underline ${borderDefault} ${surfaceMutedBg}`}
      data-testid="item-chip"
      title={
        hover === undefined || summary === undefined
          ? (hover ?? summary?.title)
          : `${summary.title} · ${hover}`
      }
    >
      <span className={`shrink-0 font-semibold ${textPrimaryOnSurface}`}>{issue}</span>
      {summary === undefined ? null : (
        <>
          <span
            aria-hidden="true"
            className={`size-2 shrink-0 rounded-full bg-current ${statusTone(summary.status)}`}
            data-status={summary.status}
            data-testid="item-chip-status"
            title={statusText(summary.status)}
          />
          <span className="sr-only">{statusText(summary.status)}</span>
          <span
            className={`min-w-0 truncate ${textSecondaryOnSurface}`}
            data-testid="item-chip-title"
          >
            {summary.title}
          </span>
        </>
      )}
    </span>
  );
}
