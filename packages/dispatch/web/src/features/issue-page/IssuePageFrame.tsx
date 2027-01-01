import { Skeleton } from "@legion/design/ui";
import type { ReactNode } from "react";
import { useLocation } from "react-router-dom";

import { useLoadingHold } from "../../hooks/useLoadingHold";
import { pagePaneBg } from "../../theme/classes";
import { pageLineBorder } from "../../theme/shell-classes";
import { parseIssuePath } from "../refs/page-routes";
import { addressPreset } from "./address-preset";

const INSET = "px-3 min-[761px]:px-6";
const TABS = ["w-20", "w-24", "w-16", "w-20", "w-16", "w-24", "w-16"] as const;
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
      <div aria-busy="true">{shown ? <FrameBars /> : null}</div>
    </>
  );
}

function FrameBars(): ReactNode {
  const { hash, pathname, search } = useLocation();
  const route = parseIssuePath(pathname, search);
  const contents = route !== undefined && addressPreset(route, search, hash) === "conversation";
  return (
    <div className="flex min-h-dvh flex-col">
      <div className={`flex flex-col pt-2 ${INSET}`}>
        <div className="flex h-9 items-center justify-between md:h-6">
          <Skeleton className="w-32" />
          <Skeleton className="w-16 max-md:hidden" />
        </div>
        <div className="flex flex-col py-px">
          <Skeleton className="w-4/5 md:w-2/5" line="title" />
          <Skeleton className="mt-1 w-1/2 md:hidden" line="title" />
        </div>
      </div>
      <div className={`flex h-12 items-center gap-3 border-b md:h-9 ${INSET} ${pageLineBorder}`}>
        <Skeleton className="w-24" />
        <Skeleton className="w-8" />
        <Skeleton className="w-16" />
      </div>
      <div
        className={`flex h-13 items-center justify-between gap-2 border-b md:h-11 lg:h-8.5 ${INSET} ${pageLineBorder}`}
      >
        <Skeleton className="flex-1 md:max-w-36 lg:hidden" line="title" />
        <div className="flex min-w-0 gap-8 pl-3 max-lg:hidden">
          {TABS.map((width, tab) => (
            // biome-ignore lint/suspicious/noArrayIndexKey: the frame's tabs never change
            <Skeleton className={`shrink-0 ${width}`} key={tab} />
          ))}
        </div>
        <Skeleton className="w-16 md:hidden" line="title" />
        <Skeleton className="w-12 max-md:hidden" />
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
              <div className="flex flex-col gap-2 pb-4 pl-7" key={row}>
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
