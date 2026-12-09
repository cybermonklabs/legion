import type { ReactNode } from "react";

import { textPrimaryOnCanvas } from "../../theme/shell-classes";
import { IssuesTable } from "../project/IssuesTable";
import { useKeymapScope } from "../shell/keymap";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { IssuesListControls } from "./IssuesListControls";
import { useListAddress } from "./list-address";

/**
 * `/issues`: the Issues list across every project the reader may see.
 * Its groups, in this order, each on a line of its own: Heading (the page's name), then the
 * Issues table's listing across projects (`IssuesTable`'s `{ across }`), whose own groups are
 * Controls (`IssuesListControls`: the view chips, the filters, the grouping and the order),
 * Notices (a read that failed, with its retry) and Table (the rows, a page at a time, each with
 * the shared Force start control after its columns for a reader the signed-in answer grants it,
 * or the loading state while the list's first page is out, or the sentence of a list with no row).
 *
 * The address holds the view, every filter, the grouping and the order (`useListAddress`), and
 * each control change pushes one history entry, so a reload, a shared link and Back and Forward
 * show the same list. The rows' keys are the Issues scope's (`list-keys.ts`), on while the page is.
 */
export function IssuesListPage(): ReactNode {
  useDocumentTitle("Issues · Dispatch");
  useKeymapScope("issues");
  const [address, change] = useListAddress();
  return (
    <section>
      <header className="mb-3 flex flex-wrap items-center gap-2 md:min-h-12">
        <h1 className={`text-[22px] font-semibold tracking-tight ${textPrimaryOnCanvas}`}>
          Issues
        </h1>
      </header>
      <IssuesTable
        controls={({ rows, visibleProjects }) => (
          <IssuesListControls
            address={address}
            onChange={change}
            rows={rows}
            visibleProjects={visibleProjects}
          />
        )}
        empty="No issues in this view."
        label="Issues"
        listing={{ across: address }}
      />
    </section>
  );
}
