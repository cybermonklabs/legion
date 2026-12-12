/** All breakpoints below read the allocated frame, not the browser window. */
export const ALLOCATED_WIDE_MARGIN_PX = 768;
export const ALLOCATED_CONTENTS_PANE_PX = 1024;
export const ALLOCATED_LARGE_CONTENTS_PX = 1241;
export const CONTENTS_MIN_WIDTH_PX = 240;
export const CONTENTS_MAX_WIDTH_PX = 260;

export const BODY_FRAME_CLASS =
  "@container/issue-body-frame min-w-0 w-full [overflow-wrap:anywhere]";
export const CONTENTS_FRAME_CLASS = "w-[240px] shrink-0 @[1241px]/issue-body-frame:w-[260px]";

export interface BodyFrameLayout {
  readonly width: number;
  readonly wide: boolean;
  readonly margin: "side" | "inline";
  readonly contents: "pane" | "sheet";
  readonly contentsWidth: 240 | 260;
}

/** The 1280/928 equal-frame pair must give the same answer, irrespective of its windows. */
export function bodyFrameLayout(allocatedWidth: number): BodyFrameLayout {
  const width = Math.max(0, allocatedWidth);
  const wide = width >= ALLOCATED_WIDE_MARGIN_PX;
  return {
    contents: width >= ALLOCATED_CONTENTS_PANE_PX ? "pane" : "sheet",
    contentsWidth:
      width >= ALLOCATED_LARGE_CONTENTS_PX ? CONTENTS_MAX_WIDTH_PX : CONTENTS_MIN_WIDTH_PX,
    margin: wide ? "side" : "inline",
    wide,
    width,
  };
}
