import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { StatusMark } from "../../components/list/status";
import { textPrimaryOnSurface } from "../../theme/classes";
import { borderDefault, surfaceMutedBg, textSecondaryOnSurface } from "../../theme/shell-classes";
import { issueSummaryQuery } from "./reference-target";

export function ItemChip({
  hover,
  issue,
  reads = true,
  title,
  titled = true,
}: {
  readonly hover?: string;
  readonly issue: string;
  readonly reads?: boolean;
  readonly title?: string | undefined;
  readonly titled?: boolean;
}): ReactNode {
  const summary = useQuery({ ...issueSummaryQuery(issue), enabled: reads }).data;
  const named = summary?.title ?? title;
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
        <StatusMark status={summary.status} testId="item-chip-status" />
      )}
      {titled && named !== undefined ? (
        <span
          className={`min-w-0 truncate ${textSecondaryOnSurface}`}
          data-testid="item-chip-title"
        >
          {named}
        </span>
      ) : null}
    </span>
  );
}
