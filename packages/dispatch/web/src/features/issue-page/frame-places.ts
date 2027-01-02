export const PAGE_INSET = "px-3 pt-2 min-[761px]:px-6";

export const CONTENTS_BESIDE = "w-[clamp(280px,calc(25cqw+26px),420px)] @min-[57.5rem]/tab:block";

export const CONTENTS_ABOVE = "@min-[57.5rem]/tab:hidden max-[1024px]:hidden!";

export interface IssueLoadingProps {
  readonly contents: boolean;
  readonly part?: "body" | "head" | "tab";
}
