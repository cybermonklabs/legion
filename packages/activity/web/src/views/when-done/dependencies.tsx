import type { ColumnDef } from "@tanstack/react-table";
import type { IssueWait, OpenDependencies } from "../../../../server/views/dependencies";
import type { Tree } from "../../../../shared/types";
import { RecordLink } from "../../lib/view-ui";
import { ActivityTable, dispatchHref } from "../status-since/presentation";

interface WaitRow extends IssueWait {
  title: string;
}

const columns: ColumnDef<WaitRow>[] = [
  {
    id: "issue",
    header: "Waiting issue",
    accessorFn: (row) => `${row.issue} ${row.title} ${row.parent ?? ""}`,
    cell: ({ row: { original } }) => (
      <>
        <RecordLink issue={original.issue} external={dispatchHref(original.issue)} ask>
          {original.issue}
        </RecordLink>
        {original.parent && (
          <div className="mt-1 text-xs text-text-muted">
            Child of{" "}
            <RecordLink issue={original.parent} external={dispatchHref(original.parent)}>
              {original.parent}
            </RecordLink>
          </div>
        )}
      </>
    ),
  },
  {
    id: "waitsFor",
    header: "Waits for",
    accessorFn: (row) => row.waitsFor.map(({ issue }) => issue).join(" "),
    cell: ({ row: { original } }) => (
      <ul className="flex max-w-xl flex-wrap gap-x-2 gap-y-1">
        {original.waitsFor.map((target) => (
          <li key={target.issue}>
            <RecordLink issue={target.issue} external={dispatchHref(target.issue)}>
              {target.issue}
            </RecordLink>
            {target.status === null ? (
              <span className="text-xs text-text-muted"> (state unknown)</span>
            ) : (
              !target.inScope && <span className="text-xs text-text-muted"> (outside tree)</span>
            )}
          </li>
        ))}
      </ul>
    ),
  },
];

export function DependencyPanel({ result, tree }: { result: OpenDependencies; tree: Tree }) {
  const titles = new Map(tree.nodes.map(({ key, title }) => [key, title]));
  const chain = result.cycle ?? result.longestChain ?? [];
  const unknown = result.waiting.some((row) =>
    row.waitsFor.some((target) => target.status === null)
  );
  return (
    <div className="flex min-h-0 flex-col gap-2">
      {chain.length > 0 && (
        <div className="shrink-0 rounded-md border border-border bg-surface px-3 py-2">
          <h2 className="text-xs font-semibold text-text-muted">
            {result.cycle ? "Recorded dependency loop" : "Longest recorded open chain"}
          </h2>
          <ol
            aria-label="Each issue waits for the next"
            className="mt-1 flex flex-wrap gap-x-2 gap-y-1 text-sm"
          >
            {chain.map((key, index) => (
              <li key={`${index}-${key}`} className="inline-flex gap-2">
                {index > 0 && (
                  <span aria-hidden="true" className="text-text-muted">
                    →
                  </span>
                )}
                <span title={titles.get(key)}>
                  <RecordLink issue={key}>{key}</RecordLink>
                </span>
              </li>
            ))}
          </ol>
          {result.cycle && (
            <p className="mt-1 text-xs text-text-muted">A loop prevents a longest chain.</p>
          )}
        </div>
      )}
      {(result.missingIssueKeys.length > 0 || unknown) && (
        <p className="text-xs text-text-muted">
          Some dependency records or blocker states are missing. The counts and chain use only
          recorded open blockers.
        </p>
      )}
      <ActivityTable
        rows={result.waiting.map((row) => ({ ...row, title: titles.get(row.issue) ?? "" }))}
        columns={columns}
        description="Recorded dependencies for open issues"
        matches="issue, parent or blocker"
        initialSorting={[{ id: "issue", desc: false }]}
        empty="No recorded open blockers."
        pageSize={3}
      />
    </div>
  );
}
