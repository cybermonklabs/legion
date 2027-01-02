import { issuePriority } from "../../components/list/issue-priority";
import { LabelsGroup } from "../../components/list/labels";
import { PriorityControl } from "../../components/list/priority";
import type { LayoutColumns } from "../../components/table-layout";
import { FACT_COLUMNS, TwoLineAuthor, TwoLineTitle } from "./done-issues-columns";
import { issueTableLayout, type useIssueTableColumns } from "./issues-table-columns";
import { ALL_ROWS, PAGE_SIZES } from "./issues-table-model";
import { doneColumnIds } from "./issues-table-view";

const FACTS = FACT_COLUMNS.map(({ id }) => id);
const PINS = ["priority", "key", "title"] as const;
const PHONE_PINS = ["key"];

function doneLayout(): LayoutColumns {
  const layout = issueTableLayout(
    FACTS,
    [...PINS, "closed", ...FACTS, "assignee", "author", "labels"],
    {
      closed: { min: 108, size: 108 },
      key: { min: 108, size: 108 },
      priority: { leaves: 0, min: 97, size: 97 },
      title: { min: 276, size: 276 },
    },
    0,
    PINS
  );
  return {
    ...layout,
    ids: doneColumnIds.flatMap((id) => (id === "closed" ? [id, ...FACTS] : [id])),
    phoneLead: [...PHONE_PINS, "title"],
    pins: layout.pins && {
      ...layout.pins,
      phone: {
        ...layout.pins.phone,
        columns: PHONE_PINS,
        share: 0.93,
        widths: { ...layout.pins.phone.widths, plan: 140, retro: 200 },
      },
    },
  };
}

export const DONE_LAYOUT = doneLayout();

export const DONE_CELLS: Parameters<typeof useIssueTableColumns>[4]["cells"] = {
  author: ({ row }) => <TwoLineAuthor issue={row.original.issue} />,
  labels: ({ row }) => (
    <LabelsGroup
      className="grid grid-flow-col items-center justify-start gap-1 max-sm:min-h-11 max-xl:any-pointer-coarse:min-h-11 data-layout-open:flex data-layout-open:flex-wrap"
      issue={row.original.issue}
      max={2}
    />
  ),
  priority: ({ row }) => (
    <PriorityControl
      disabled
      issueKey={row.original.issue.key}
      priority={issuePriority(row.original.issue)}
      source="hover"
    />
  ),
  title: ({ row }) => <TwoLineTitle issue={row.original.issue} />,
};

export const DONE_PAGE_SIZES = PAGE_SIZES.filter((size) => size !== ALL_ROWS);
