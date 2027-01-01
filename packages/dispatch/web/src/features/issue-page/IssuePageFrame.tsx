import { PaletteScope, Skeleton } from "@legion/design/ui";
import type { ReactNode } from "react";
import { useLocation } from "react-router-dom";

import { useLoadingHold } from "../../hooks/useLoadingHold";
import { pagePaneBg } from "../../theme/classes";
import { pageLineBorder } from "../../theme/shell-classes";
import { parseIssuePath } from "../refs/page-routes";
import { addressPreset } from "./address-preset";

const INSET = "px-3 min-[761px]:px-6";
const TABS = [1, 2, 3, 4, 5, 6, 7] as const;
const ENTRIES = ["w-2/3", "w-1/2", "w-3/4", "w-1/3", "w-1/2"] as const;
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
    <>
      <p className="sr-only" role="status">
        {shown ? "Loading issue…" : null}
      </p>
      <PaletteScope name="page">
        <div aria-busy="true">{shown ? <FrameBars /> : null}</div>
      </PaletteScope>
    </>
  );
}

function FrameBars(): ReactNode {
  const { hash, pathname, search } = useLocation();
  const route = parseIssuePath(pathname, search);
  const contents = route !== undefined && addressPreset(route, search, hash) === "conversation";
  return (
    <div className="flex min-h-dvh flex-col">
      <div className={`pt-2 pb-1 min-[761px]:pb-0 ${INSET}`}>
        <div className="flex h-9 items-center gap-2 md:h-7">
          <Skeleton className="w-9 md:hidden" line="title" />
          <Skeleton className="w-24" />
          <Skeleton className="ml-auto w-24" />
        </div>
      </div>
      <div className={INSET}>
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
        className={`box-content flex h-8 items-center gap-3 border-b any-pointer-coarse:max-[761px]:h-12 min-[761px]:h-9 md:any-pointer-coarse:h-14 md:any-pointer-coarse:pb-2 ${INSET} ${pageLineBorder}`}
      >
        <Skeleton className="w-12 max-[761px]:hidden" />
        <Skeleton className="w-32 max-[761px]:hidden" />
        <Skeleton className="w-14" />
        <Skeleton className="w-24" />
      </div>
      <div
        className={`box-content flex h-13 items-center gap-2 border-b md:h-11 xl:h-8.25 ${INSET} ${pageLineBorder}`}
      >
        <Skeleton className="flex-1 md:max-w-36 xl:hidden" line="title" />
        {contents ? <Skeleton className="w-20 lg:hidden" line="title" /> : null}
        <div className="flex min-w-0 gap-6 overflow-hidden pl-3 max-xl:hidden">
          {TABS.map((tab) => (
            <Skeleton className="w-20 shrink-0" key={tab} />
          ))}
        </div>
        <Skeleton className="w-18 min-[480px]:hidden" line="title" />
        <Skeleton className="ml-auto w-12 max-md:hidden" />
      </div>
      <div className="flex min-w-0 flex-1">
        {contents ? (
          <div
            className={`w-[25vw] max-w-105 min-w-70 shrink-0 border-r p-3 max-lg:hidden ${pageLineBorder} ${pagePaneBg}`}
          >
            {ENTRIES.map((width, entry) => (
              // biome-ignore lint/suspicious/noArrayIndexKey: the frame's entries never change
              <div className="flex h-8 items-center" key={entry}>
                <Skeleton className={width} />
              </div>
            ))}
          </div>
        ) : null}
        <div className={`min-w-0 flex-1 pt-3 ${INSET}`}>
          <div className="mx-auto max-w-250">
            {ROWS.map(([title, words], row) => (
              // biome-ignore lint/suspicious/noArrayIndexKey: the frame's rows never change
              <div className="flex flex-col gap-2 pb-4 pl-6" key={row}>
                <Skeleton className={title} />
                <Skeleton className={words} />
              </div>
            ))}
          </div>
        </div>
      </div>
    </div>
  );
}
