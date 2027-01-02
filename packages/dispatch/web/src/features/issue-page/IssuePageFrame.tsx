import { PaletteScope, Skeleton } from "@legion/design/ui";
import { type ReactNode, useState } from "react";
import { useLocation } from "react-router-dom";

import { pagePaneBg } from "../../theme/classes";
import { pageLineBorder } from "../../theme/shell-classes";
import { clampMarginWidth } from "../margin/margin-width";
import { parseIssuePath } from "../refs/page-routes";
import { addressPreset } from "./address-preset";
import { useContentsPaneWidth } from "./contents-pane-fit";
import { DETAILS_DOCK_ATTRIBUTE } from "./DrawerDock";
import { useFrameShown, useLoadingHold } from "./issue-loading";
import { useMarginDrawer } from "./margin-slot";
import { PAGE_INSET } from "./page-inset";

const HEAD_INSET = "px-3 min-[761px]:px-6";
const TABS = [1, 2, 3, 4, 5, 6, 7] as const;
const ENTRIES = ["w-2/3", "w-1/2", "w-3/4", "w-1/3", "w-3/5"] as const;
const ROWS = [
  ["w-1/3", "w-2/3"],
  ["w-1/2", "w-3/4"],
  ["w-1/4", "w-1/2"],
  ["w-2/5", "w-3/5"],
  ["w-1/3", "w-1/2"],
  ["w-1/2", "w-2/3"],
] as const;

export function IssuePageFrame(): ReactNode {
  const shown = useLoadingHold();
  return (
    <PaletteScope name="page">
      <div aria-busy="true">{shown ? <FrameBars /> : null}</div>
    </PaletteScope>
  );
}

export function IssueLoadingStatus(): ReactNode {
  return (
    <p className="sr-only" role="status">
      {useFrameShown() ? "Loading issue…" : null}
    </p>
  );
}

function FrameBars(): ReactNode {
  const { hash, pathname, search } = useLocation();
  const route = parseIssuePath(pathname, search);
  const contents = route !== undefined && addressPreset(route, search, hash) === "conversation";
  const [body, setBody] = useState<HTMLDivElement | null>(null);
  const pane = useContentsPaneWidth(body);
  const outlined = contents && pane === undefined;
  const dock = useDetailsDockWidth();
  return (
    <div className="flex min-h-dvh flex-col">
      <div className={`pt-2 pb-1 min-[761px]:pb-0 ${HEAD_INSET}`}>
        <div className="flex h-9 items-center gap-2 md:h-7">
          <Skeleton className="w-9 md:hidden" line="title" />
          <Skeleton className="w-24" />
          <Skeleton className="ml-auto w-24" />
        </div>
      </div>
      <div className={HEAD_INSET}>
        <div className="flex h-12 items-center gap-3 min-[761px]:hidden">
          <Skeleton className="w-12" />
          <Skeleton className="w-32" />
        </div>
        <div className="any-pointer-coarse:pb-px any-pointer-coarse:max-[761px]:-mb-1 any-pointer-coarse:min-[761px]:mt-3">
          <Skeleton className="w-4/5 md:w-2/5" line="title" />
          <Skeleton className="relative top-1 w-1/2 min-[761px]:hidden" line="title" />
        </div>
      </div>
      <div
        className={`flex items-center border-b py-1 md:any-pointer-coarse:pt-2 md:any-pointer-coarse:pb-4 ${HEAD_INSET} ${pageLineBorder}`}
      >
        <div className="flex h-7 items-center gap-3 any-pointer-coarse:h-9 max-[761px]:hidden">
          <Skeleton className="w-24" />
          <Skeleton className="w-14" />
        </div>
      </div>
      <div
        className={`box-content flex h-13 items-center gap-2 border-b md:h-11 ${outlined ? "" : "xl:h-8.25"} ${PAGE_INSET} ${pageLineBorder}`}
      >
        <Skeleton className={`flex-1 md:max-w-36 ${outlined ? "" : "xl:hidden"}`} line="title" />
        {outlined ? <Skeleton className="w-20" line="title" /> : null}
        {outlined ? null : (
          <div className="flex min-w-0 gap-6 overflow-hidden pl-3 max-xl:hidden">
            {TABS.map((tab) => (
              <Skeleton className="w-20 shrink-0" key={tab} />
            ))}
          </div>
        )}
        <Skeleton className="w-18 min-[480px]:hidden" line="title" />
        <Skeleton className="ml-auto w-12 max-md:hidden" />
      </div>
      <div className="flex min-w-0 flex-1" ref={setBody}>
        {contents && pane !== undefined ? (
          <div
            className={`shrink-0 border-r p-3 ${pageLineBorder} ${pagePaneBg}`}
            style={{ width: pane }}
          >
            {ENTRIES.map((width) => (
              <div className="flex h-8 items-center" key={width}>
                <Skeleton className={width} />
              </div>
            ))}
          </div>
        ) : null}
        <div className={`min-w-0 flex-1 pt-3 ${PAGE_INSET}`}>
          <div className="mx-auto max-w-250">
            {ROWS.map(([title, words]) => (
              <div className="flex flex-col gap-2 pb-4 pl-6" key={`${title} ${words}`}>
                <Skeleton className={title} />
                <Skeleton className={words} />
              </div>
            ))}
          </div>
        </div>
        <div className="shrink-0" style={{ width: dock }} {...{ [DETAILS_DOCK_ATTRIBUTE]: "" }} />
      </div>
    </div>
  );
}

function useDetailsDockWidth(): number {
  const drawer = useMarginDrawer();
  return drawer?.docks === true && drawer.dockWidth !== undefined
    ? clampMarginWidth(drawer.dockWidth)
    : 0;
}
