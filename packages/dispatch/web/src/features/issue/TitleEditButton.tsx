import type { ReactNode, Ref } from "react";

import { CONTROL_LABELS } from "../issue-page/page-words";
import { issueControlHeight } from "./issue-control-look";

export const titleEditHeading = "relative cursor-text hover:outline hover:outline-1 hover:outline-line-strong";

export function TitleEditButton({
  heading,
  ref,
}: {
  heading: string;
  ref?: Ref<HTMLButtonElement>;
}): ReactNode {
  return (
    <button
      aria-describedby={heading}
      aria-label={CONTROL_LABELS.edit_title}
      className={`ds-control static! [grid-area:1/1] ${issueControlHeight} w-full cursor-text self-start outline-none after:absolute after:inset-0 after:rounded-md after:content-[''] any-pointer-coarse:before:h-[max(calc(100%_+_8px),44px)]! focus-visible:after:ring-2 focus-visible:after:ring-focus`}
      ref={ref}
      type="button"
    />
  );
}
