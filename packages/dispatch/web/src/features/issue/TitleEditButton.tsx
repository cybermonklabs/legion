import type { ReactNode, Ref } from "react";

import { focusVisibleRing } from "../../theme/shell-classes";
import { CONTROL_LABELS } from "../issue-page/page-words";
import { issueControlHeight } from "./issue-control-look";

// The heading opens the editor on click. Activating its button sends the same click.
export function TitleEditButton({
  heading,
  ref,
}: {
  heading: string;
  ref: Ref<HTMLButtonElement>;
}): ReactNode {
  return (
    <button
      aria-describedby={heading}
      aria-label={CONTROL_LABELS.edit_title}
      className={`ds-control relative [grid-area:1/1] ${issueControlHeight} w-full cursor-text self-start rounded-md outline-none focus-visible:ring-2 ${focusVisibleRing}`}
      ref={ref}
      type="button"
    />
  );
}
