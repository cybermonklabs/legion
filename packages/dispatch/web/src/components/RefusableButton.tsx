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

export function useRefusal(refusal: string | null): {
  readonly props: { readonly "aria-describedby"?: string; readonly title?: string };
  // biome-ignore lint/plugin/free-element-prop: what the hook gives its control to draw, no prop that a caller fills
  readonly words: ReactNode;
} {
  const tooltips = useTooltips();
  const id = useId();
  if (refusal === null) return { props: {}, words: null };
  return {
    props: { "aria-describedby": id, ...(tooltips ? { title: refusal } : {}) },
    words: (
      <span className="sr-only" id={id}>
        {refusal}
      </span>
    ),
  };
}

export function RefusableButton({
  busy,
  children,
  className = "",
  held = false,
  look = "primary",
  onPress,
  onRefusedPress,
  ref,
  refusal,
  refusalShownBy,
  tabIndex,
  type = "button",
  wordsMark,
}: {
  readonly busy?: string | true;
  readonly children: ReactNode;
  readonly className?: string;
  readonly held?: boolean;
  readonly look?: keyof typeof LOOKS;
  readonly onPress?: MouseEventHandler<HTMLButtonElement>;
  readonly onRefusedPress?: () => void;
  readonly ref?: Ref<HTMLButtonElement>;
  readonly refusal: string | null;
  readonly refusalShownBy?: string;
  readonly tabIndex?: number;
  readonly type?: "button" | "submit";
  readonly wordsMark?: Readonly<Record<string, string>>;
}): ReactNode {
  const tooltips = useTooltips();
  const { props: reason, words } = useRefusal(refusalShownBy === undefined ? refusal : null);
  const reasonId = refusal === null ? undefined : (refusalShownBy ?? reason["aria-describedby"]);
  return (
    <>
      <button
        aria-describedby={reasonId}
        aria-disabled={refusal === null && busy === undefined && !held ? undefined : true}
        className={`${(tooltips ? LOOKS : PAGE_LOOKS)[look]} ${className}`}
        data-acts-at-once=""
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
        ref={ref}
        tabIndex={tabIndex}
        title={tooltips ? (refusal ?? undefined) : undefined}
        type={type}
        {...wordsMark}
      >
        {typeof busy === "string" ? busy : children}
      </button>
      {words}
    </>
  );
}

export { PAGE_LOOKS };

export function refusableLook(look: keyof typeof LOOKS, tooltips: boolean): string {
  return (tooltips ? LOOKS : PAGE_LOOKS)[look];
}
