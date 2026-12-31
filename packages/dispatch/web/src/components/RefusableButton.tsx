import { type MouseEventHandler, type ReactNode, type Ref, useId } from "react";

import {
  cardHoverBorder,
  chipRemoveButton,
  pagePaperBg,
  pageSend,
  primaryButton,
  primaryButtonDisabled,
  splitButtonRefusedAction,
} from "../theme/classes";
import {
  borderDefault,
  pageInkFill,
  pageLineBorder,
  pageMutedText,
  primaryButtonBg,
  primaryButtonEnabledHoverBg,
  secondaryButton,
  secondaryButtonCompact,
  secondaryButtonDisabledText,
  textSecondaryOnSurface,
} from "../theme/shell-classes";
import { dsControlBox } from "./design-controls";
import { armHeldClick } from "./held-press";
import { useTooltips } from "./tooltips";

const LOOKS = {
  card: `${dsControlBox} font-semibold ${primaryButtonBg} ${primaryButtonEnabledHoverBg} ${primaryButtonDisabled}`,
  "card-action": `${dsControlBox} font-semibold ${primaryButtonBg} ${primaryButtonEnabledHoverBg} refused:bg-surface ${splitButtonRefusedAction}`,
  "card-secondary": `${dsControlBox} border font-medium ${borderDefault} ${textSecondaryOnSurface} ${cardHoverBorder} ${secondaryButtonDisabledText}`,
  "chip-remove": chipRemoveButton,
  "page-send": pageSend,
  primary: primaryButton,
  secondary: secondaryButton,
  "secondary-compact": secondaryButtonCompact,
  "secondary-small": `min-h-6 rounded-md border px-2 text-xs font-medium ${pageLineBorder} ${pagePaperBg} ${pageMutedText} refused:text-page-quiet`,
} as const;

const PAGE_LOOKS: Record<keyof typeof LOOKS, string> = {
  card: `${dsControlBox} font-semibold ${pageInkFill} refused:cursor-not-allowed refused:bg-page-hair refused:text-page-muted`,
  "card-action": `${dsControlBox} font-semibold ${pageInkFill} refused:cursor-not-allowed refused:bg-page-paper refused:text-page-quiet`,
  "card-secondary": `${dsControlBox} border font-medium ${pageLineBorder} ${pageMutedText} refused:text-page-quiet`,
  "chip-remove": `font-medium ${pageMutedText} hover:text-page-failed refused:cursor-not-allowed refused:opacity-50`,
  "page-send": pageSend,
  primary: `rounded-lg px-3 py-2 text-sm font-semibold ${pageInkFill} refused:cursor-not-allowed refused:bg-page-hair refused:text-page-muted`,
  secondary: `min-h-11 rounded-lg border px-3 py-2 text-sm font-medium ${pageLineBorder} ${pagePaperBg} ${pageMutedText} refused:text-page-quiet`,
  "secondary-compact": `min-h-11 shrink-0 rounded-lg border px-3 py-1 text-xs font-medium whitespace-nowrap sm:min-h-7 sm:px-2 ${pageLineBorder} ${pagePaperBg} ${pageMutedText} refused:text-page-quiet`,
  "secondary-small": `min-h-6 rounded-md border px-2 text-xs font-medium ${pageLineBorder} ${pagePaperBg} ${pageMutedText} refused:text-page-quiet`,
};

export function RefusableButton({
  busy,
  children,
  className = "",
  describedBy,
  held = false,
  look = "primary",
  onMouseDown,
  onPress,
  onRefusedPress,
  ref,
  refusal,
  refusalShownBy,
  tabIndex,
  title,
  type = "button",
  wordsMark,
}: {
  readonly busy?: string | true;
  readonly children: ReactNode;
  readonly className?: string;
  readonly describedBy?: string;
  readonly held?: boolean;
  readonly look?: keyof typeof LOOKS;
  readonly onMouseDown?: MouseEventHandler<HTMLButtonElement>;
  readonly onPress?: MouseEventHandler<HTMLButtonElement>;
  readonly onRefusedPress?: () => void;
  readonly ref?: Ref<HTMLButtonElement>;
  readonly refusal: string | null;
  readonly refusalShownBy?: string;
  readonly tabIndex?: number;
  readonly title?: string | undefined;
  readonly type?: "button" | "submit";
  readonly wordsMark?: Readonly<Record<string, string>>;
}): ReactNode {
  const tooltips = useTooltips();
  const ownReasonId = useId();
  const reasonId = refusal === null ? undefined : (refusalShownBy ?? ownReasonId);
  const description = [reasonId, describedBy].filter((id) => id !== undefined).join(" ");
  return (
    <>
      <button
        aria-describedby={description === "" ? undefined : description}
        aria-disabled={refusal === null && busy === undefined && !held ? undefined : true}
        className={`${(tooltips ? LOOKS : PAGE_LOOKS)[look]} ${className}`}
        onClick={(event) => {
          if (busy !== undefined) {
            event.preventDefault();
            return;
          }
          if (refusal !== null) {
            event.preventDefault();
            onRefusedPress?.();
            return;
          }
          if (held) {
            event.preventDefault();
            return;
          }
          armHeldClick(event);
          onPress?.(event);
        }}
        onMouseDown={onMouseDown}
        ref={ref}
        tabIndex={tabIndex}
        title={tooltips ? (refusal ?? title) : undefined}
        type={type}
        {...wordsMark}
      >
        {typeof busy === "string" ? busy : children}
      </button>
      {refusal === null || refusalShownBy !== undefined ? null : (
        <span className="sr-only" id={ownReasonId}>
          {refusal}
        </span>
      )}
    </>
  );
}

export { PAGE_LOOKS };

export function refusableLook(look: keyof typeof LOOKS, tooltips: boolean): string {
  return (tooltips ? LOOKS : PAGE_LOOKS)[look];
}
