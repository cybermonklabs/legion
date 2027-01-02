import { PaletteScope, Skeleton } from "@legion/design/ui";
import type { ReactNode } from "react";

import { pagePaneBg } from "../../theme/classes";
import { pageLineBorder } from "../../theme/shell-classes";
import { useComingDockWidth } from "./dock-width";
import {
  CONTENTS_ABOVE,
  CONTENTS_BESIDE,
  type IssueLoadingProps,
  PAGE_INSET,
} from "./frame-places";
import { useFrameShown, useLoadingHold } from "./issue-loading";

const HEAD_INSET = "px-3 min-[761px]:px-6";
const TABS = [1, 2, 3, 4, 5, 6, 7, 8] as const;
const ENTRIES = ["w-2/3", "w-1/2", "w-3/4", "w-1/3", "w-3/5"] as const;
const ROWS = [
  ["w-1/3", "w-2/3"],
  ["w-1/2", "w-3/4"],
  ["w-1/4", "w-1/2"],
  ["w-2/5", "w-3/5"],
  ["w-1/3", "w-1/2"],
  ["w-1/2", "w-2/3"],
] as const;

export function IssuePageFrame({ contents, part }: IssueLoadingProps): ReactNode {
  const shown = useLoadingHold(part !== "tab");
  return (
    <PaletteScope name="page">
      <div
        aria-busy={part === "head" ? undefined : true}
        className={shown ? undefined : "invisible"}
      >
        {part === "head" ? (
          <HeadBars />
        ) : part === "body" ? (
          <BodyBars contents={contents} />
        ) : part === "tab" ? (
          <div className="@container/tab" data-testid="issue-loading-tab">
            <BarsUnderTabs contents={contents} />
          </div>
        ) : (
          <WholeBars contents={contents} />
        )}
      </div>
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

function WholeBars({ contents }: { readonly contents: boolean }): ReactNode {
  const dock = useComingDockWidth();
  return (
    <div>
      <HeadBars />
      <div className="flex min-w-0 items-start">
        <div className={`min-w-0 flex-1 ${PAGE_INSET}`}>
          <BodyBars contents={contents} />
        </div>
        {dock === undefined ? null : (
          <div className="hidden shrink-0 min-[1280px]:block" style={dock} />
        )}
      </div>
    </div>
  );
}

function HeadBars(): ReactNode {
  return (
    <div data-testid="issue-loading-head">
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
        className={`box-content flex h-11 items-center gap-3 border-b max-[761px]:h-2 min-[761px]:h-9 any-pointer-coarse:h-11 any-pointer-coarse:max-[761px]:h-2 md:any-pointer-coarse:h-13 md:any-pointer-coarse:pb-2 ${HEAD_INSET} ${pageLineBorder}`}
      >
        <Skeleton className="w-12 max-[761px]:hidden" />
        <Skeleton className="w-32 max-[761px]:hidden" />
        <Skeleton className="w-14 max-[761px]:hidden" />
        <Skeleton className="w-24 max-[761px]:hidden" />
      </div>
    </div>
  );
}

function BodyBars({ contents }: { readonly contents: boolean }): ReactNode {
  return (
    <div className="@container/tab" data-testid="issue-loading-body">
      <div
        className={`box-content flex h-11 min-w-0 items-center gap-2 border-b md:max-[1025px]:h-9 min-[1025px]:h-7 any-pointer-coarse:max-[1025px]:h-9 md:any-pointer-coarse:max-[1025px]:h-8 md:any-pointer-coarse:mb-2 ${pageLineBorder}`}
      >
        <Skeleton className="w-36 min-[1025px]:hidden" line="title" />
        {contents ? <Skeleton className="ml-auto w-18 lg:hidden" line="title" /> : null}
        <div className="hidden min-w-0 gap-6 overflow-hidden pl-2 min-[1025px]:flex">
          {TABS.map((tab) => (
            <Skeleton className="w-20 shrink-0" key={tab} />
          ))}
        </div>
        <Skeleton className="ml-auto hidden w-12 shrink-0 min-[1025px]:block" />
      </div>
      <BarsUnderTabs contents={contents} />
    </div>
  );
}

function BarsUnderTabs({ contents }: { readonly contents: boolean }): ReactNode {
  return (
    <div className="flex min-w-0 items-stretch">
      {contents ? (
        <div
          className={`hidden shrink-0 border-r p-3 ${CONTENTS_BESIDE} ${pageLineBorder} ${pagePaneBg}`}
          data-testid="issue-loading-contents"
        >
          {ENTRIES.map((width) => (
            <div className="flex h-8 items-center" key={width}>
              <Skeleton className={width} />
            </div>
          ))}
        </div>
      ) : null}
      <div className="min-w-0 flex-1 pt-3" data-testid="issue-loading-rows">
        {contents ? <div className={`mb-2 h-7 ${CONTENTS_ABOVE}`} /> : null}
        {ROWS.map(([title, words]) => (
          <div className="flex flex-col gap-2 pb-4 pl-6" key={`${title} ${words}`}>
            <Skeleton className={title} />
            <Skeleton className={words} />
          </div>
        ))}
      </div>
    </div>
  );
}
