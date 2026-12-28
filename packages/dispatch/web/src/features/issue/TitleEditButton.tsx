import type { ReactNode, Ref } from "react";

import { focusVisibleRing, textMutedOnSurface } from "../../theme/shell-classes";
import { CONTROL_LABELS } from "../issue-page/page-words";
import { issueControlHeight } from "./issue-control-look";

export function TitleEditButton({
  heading,
  onClick,
  ref,
}: {
  heading: string;
  onClick: () => void;
  ref: Ref<HTMLButtonElement>;
}): ReactNode {
  return (
    <button
      aria-describedby={heading}
      aria-label={CONTROL_LABELS.edit_title}
      className={`ds-control inline-flex ${issueControlHeight} w-11 shrink-0 items-center justify-center rounded-md outline-none focus-visible:ring-2 ${textMutedOnSurface} ${focusVisibleRing}`}
      onClick={onClick}
      ref={ref}
      type="button"
    >
      <svg
        aria-hidden="true"
        className="size-4"
        viewBox="0 0 20 20"
        fill="none"
        stroke="currentColor"
        strokeWidth="1.5"
        strokeLinejoin="round"
      >
        <path d="M4 12 14 2l4 4L8 16l-5 1zM11 5l4 4" />
      </svg>
    </button>
  );
}
