import { PaletteScope, Skeleton } from "@legion/design/ui";
import type { ReactNode } from "react";

import { IssuePageFrame } from "./features/issue-page/IssuePageFrame";
import { usePageReadsPending } from "./features/refs/reference-reads-together";
import { NAV_INSET, NAV_WIDTH } from "./features/sidebar/nav-look";
import { canvasText, railBg, railBorder, railText } from "./theme/shell-classes";

function LoadingLines({ rows }: { rows: readonly number[] }): ReactNode {
  return rows.map((row) => <Skeleton key={row} />);
}

export function PageFallback(): ReactNode {
  usePageReadsPending(true);
  return (
    <div aria-busy="true" className="space-y-4">
      <Skeleton className="w-16" />
      <Skeleton className="w-2/3" line="title" />
      <LoadingLines rows={[0, 1, 2, 3]} />
    </div>
  );
}

export function IssueFrameFallback({ contents }: { contents: boolean }): ReactNode {
  usePageReadsPending(true);
  return <IssuePageFrame contents={contents} />;
}

export function ShellSkeleton(): ReactNode {
  return (
    <div aria-busy="true" className={`xl:flex ${canvasText}`}>
      <header
        className={`flex items-center px-3 xl:hidden ${railBorder} ${railBg} ${railText} border-b`}
      >
        <span className="flex min-h-9 items-center text-sm font-semibold any-pointer-coarse:min-h-11">
          Dispatch
        </span>
      </header>
      <PaletteScope name="rail">
        <aside
          className={`hidden ${NAV_INSET} xl:block xl:min-h-dvh ${NAV_WIDTH} xl:border-r ${railBorder} ${railBg} ${railText}`}
        >
          <span className="flex h-7 items-center pr-2 pl-8 text-sm font-medium">Dispatch</span>
          <div aria-label="Loading navigation" className="mt-4 space-y-2" role="status">
            <LoadingLines rows={[0, 1, 2, 3]} />
          </div>
        </aside>
      </PaletteScope>
      <main className="min-w-0 flex-1 p-6">
        <div aria-label="Loading Dispatch" className="space-y-3" role="status">
          <LoadingLines rows={[0, 1, 2]} />
        </div>
      </main>
    </div>
  );
}
