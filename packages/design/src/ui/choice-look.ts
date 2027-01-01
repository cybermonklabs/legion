export type ChoiceType = "checkbox" | "radio";

const FACE =
  "shrink-0 border border-border-choice bg-bg checked:border-primary data-[checked]:border-primary aria-disabled:cursor-default";

export const CHOICE_LOOK: Readonly<Record<ChoiceType, string>> = {
  checkbox: `${FACE} rounded-xs checked:bg-primary data-[checked]:bg-primary`,
  radio: `${FACE} rounded-full`,
};
