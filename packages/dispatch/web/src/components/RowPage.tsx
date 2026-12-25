import { Fragment, type ReactNode } from "react";

import { textSecondaryOnCanvas } from "../theme/shell-classes";
import { StepButton } from "./StepButton";

export const ROW_PAGE_SIZE = 20;

export interface RowPageProps<Row> {
  readonly rows: readonly Row[];
  readonly rowKey: (row: Row) => string;
  readonly children: (row: Row) => ReactNode;
  readonly offset: number;
  readonly total: number;
  readonly onPage: (offset: number) => void;
  readonly label: string;
  readonly noun: string;
  readonly pageSize?: number;
  readonly as?: "ol" | "ul";
}

export function RowPage<Row>({
  as: List = "ul",
  children,
  label,
  noun,
  offset,
  onPage,
  pageSize: asked = ROW_PAGE_SIZE,
  rowKey,
  rows,
  total,
}: RowPageProps<Row>): ReactNode {
  const pageSize = Math.min(Math.max(1, asked), ROW_PAGE_SIZE);
  const shown = rows.slice(0, pageSize);
  const first = shown.length === 0 ? 0 : offset + 1;
  const last = offset + shown.length;
  return (
    <div className="flex flex-col gap-2">
      <List aria-label={label}>
        {shown.map((row) => (
          <Fragment key={rowKey(row)}>{children(row)}</Fragment>
        ))}
      </List>
      {total > pageSize ? (
        <div className={`flex flex-wrap items-center gap-3 text-sm ${textSecondaryOnCanvas}`}>
          <StepButton
            ariaDisabled={offset === 0}
            onClick={() => onPage(Math.max(0, offset - pageSize))}
          >
            ‹ Previous
          </StepButton>
          <span aria-live="polite">
            {`${noun.charAt(0).toLocaleUpperCase()}${noun.slice(1)} ${first}–${last} of ${total}`}
          </span>
          <StepButton
            ariaDisabled={offset + pageSize >= total}
            onClick={() => onPage(offset + pageSize)}
          >
            Next ›
          </StepButton>
        </div>
      ) : null}
    </div>
  );
}
