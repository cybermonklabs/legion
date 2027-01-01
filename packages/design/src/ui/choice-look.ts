export type ChoiceType = "checkbox" | "radio";

const ON_PAPER =
  "checked:[print-color-adjust:exact] data-[checked]:[print-color-adjust:exact] data-[indeterminate]:[print-color-adjust:exact]";

const FACE = `${ON_PAPER} shrink-0 border border-border-choice bg-bg checked:border-primary data-[checked]:border-primary aria-disabled:cursor-default`;

export const CHOICE_LOOK: Readonly<Record<ChoiceType, string>> = {
  checkbox: `${FACE} rounded-xs checked:bg-primary data-[checked]:bg-primary`,
  radio: `${FACE} rounded-full`,
};
