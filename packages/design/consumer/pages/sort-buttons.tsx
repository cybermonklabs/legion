import { CONTROL_ROW, IconButton, SortButton, type SortDirection } from "@legion/design/ui";
import { useState } from "react";

export const title = "Sort buttons";

const COLUMNS = [
  { heading: "#", width: "w-24" },
  { heading: "Service on the shared build cluster", width: "w-40" },
  { heading: "Newest event", width: "w-28", wrap: true },
  { align: "end", heading: "Triage, todo", width: "w-28", wrap: true },
] as const;

const NEXT = { ascending: "descending", descending: undefined, none: "ascending" } as const;

export function Page() {
  const [sort, setSort] = useState<{ heading: string; direction: SortDirection } | null>(null);
  const [filters, setFilters] = useState(0);
  const press = (heading: string) => {
    const direction = NEXT[sort?.heading === heading ? sort.direction : "none"];
    setSort(direction === undefined ? null : { direction, heading });
  };
  return (
    <div className="flex flex-col gap-6">
      <h1 className="text-xl font-semibold">Sort buttons</h1>
      <p role="status">Filters opened: {filters}</p>
      <table className="w-lg table-fixed">
        <thead>
          <tr>
            {COLUMNS.map(({ heading, width, ...look }) => {
              const sorted = sort?.heading === heading ? sort.direction : undefined;
              return (
                <th aria-sort={sorted} className={`${width} px-1 py-2`} key={heading}>
                  <div className={CONTROL_ROW}>
                    <SortButton {...look} onClick={() => press(heading)} sorted={sorted}>
                      {heading}
                    </SortButton>
                    <IconButton
                      icon="more"
                      label={`Filter ${heading}`}
                      onClick={() => setFilters((count) => count + 1)}
                      variant="ghost"
                    />
                  </div>
                </th>
              );
            })}
          </tr>
        </thead>
      </table>
      <div className="flex w-40 flex-col">
        <SortButton align="end" onClick={() => press("Runs")} sorted={undefined}>
          Runs
        </SortButton>
      </div>
    </div>
  );
}
