/**
 * The single rule registry read by both the UI census scanner (`ui-census.ts`) and UI lint.
 * Declares policy constants only: no file allowlist and no count baseline.
 */

export interface UiRule {
  readonly id: "control" | "value" | "free";
  readonly name: string;
  readonly description: string;
}

/** Native interactive elements that draw a control (`input` exempts `type="hidden"` or `hidden`). */
export const UI_CONTROL_TAGS = ["button", "select", "textarea", "dialog", "input"] as const;

/** ARIA roles that draw a control outside the foundation components. */
export const UI_CONTROL_ROLES = [
  "button",
  "menu",
  "menubar",
  "menuitem",
  "menuitemcheckbox",
  "menuitemradio",
  "listbox",
  "option",
  "combobox",
  "dialog",
  "alertdialog",
  "tooltip",
  "tab",
  "tablist",
  "tree",
  "treeitem",
  "radiogroup",
  "radio",
  "checkbox",
  "switch",
  "searchbox",
] as const;

/** Allowed Tailwind spacing scale steps: 0, 4, 8, 12, 16, 24, and 32 px. */
export const UI_SPACING_STEPS = ["0", "1", "2", "3", "4", "6", "8"] as const;

/** The four named text styles allowed by the design sheet. */
export const UI_TEXT_STYLES = ["type-title", "type-body", "type-prose", "type-meta"] as const;

/** Allowed border-radius utility classes. */
export const UI_RADII = [
  "rounded-control",
  "rounded-card",
  "rounded-full",
  "rounded-none",
] as const;

/** Allowed z-index layer utility classes. */
export const UI_LAYERS = [
  "z-popup",
  "z-modal",
  "z-popup-modal",
  "z-notice",
  "z-0",
  "z-auto",
] as const;

/** The sixteen colour roles declared by the design sheet. */
export const UI_SHEET_COLOR_ROLES = [
  "bg",
  "surface",
  "surface-hover",
  "border",
  "border-strong",
  "text",
  "text-muted",
  "accent",
  "primary",
  "on-primary",
  "attention",
  "attention-tint",
  "danger",
  "success",
  "progress",
  "merged",
] as const;

/** Foundation components that own header and row composition. */
export const UI_FOUNDATION_HEADER_COMPONENTS = ["CardHeader", "Row", "ItemRow"] as const;

/** Attribution components that own a standalone person + time pair. */
export const UI_ATTRIBUTION_COMPONENTS = ["Attribution", "AttributionForm"] as const;

interface ActionControlModule {
  readonly names: readonly string[];
  readonly root?: true;
  readonly nativeTrigger?: true;
}

/** A composite action need not forward the native ref, identity and events a Tooltip injects. */
export const UI_ACTION_CONTROL_MODULES: Readonly<Record<string, ActionControlModule>> = {
  Button: { names: ["Button"], root: true, nativeTrigger: true },
  CopyButton: { names: ["CopyButton"] },
  Checkbox: { names: ["Checkbox"], root: true, nativeTrigger: true },
  Radio: { names: ["Radio"], root: true, nativeTrigger: true },
  Switch: { names: ["Switch"], root: true, nativeTrigger: true },
  Field: { names: ["FieldControl"], root: true, nativeTrigger: true },
  Combobox: {
    names: ["ComboboxInput", "ComboboxTextarea", "ComboboxTrigger", "ComboboxChipRemove"],
    root: true,
    nativeTrigger: true,
  },
  Select: { names: ["SelectTrigger"], root: true, nativeTrigger: true },
  Menu: { names: ["MenuTrigger", "MenuSubTrigger"], root: true, nativeTrigger: true },
  MultiSelect: { names: ["MultiSelect"] },
  Popover: { names: ["PopoverTrigger", "PopoverClose"], root: true, nativeTrigger: true },
  Dialog: { names: ["DialogTrigger", "DialogClose"], root: true, nativeTrigger: true },
  FoundationTabs: { names: ["Tab"], root: true, nativeTrigger: true },
  Segmented: { names: ["SegmentedItem"], root: true, nativeTrigger: true },
  StepButton: { names: ["StepButton"] },
  "forms/Link": {
    names: ["Link", "IssueLink", "PullRequestLink"],
    root: true,
    nativeTrigger: true,
  },
};

/** Person forms whose pairing with a time form outside a header/attribution draws a byline by hand. */
export const UI_PERSON_COMPONENTS = ["Person", "AgentName", "PersonForm"] as const;

/** Time forms whose pairing with a person form outside a header/attribution draws a byline by hand. */
export const UI_TIME_COMPONENTS = ["Time", "Timestamp", "TimeForm"] as const;

/** Title, issue, priority, kind, status, and action siblings that place an Attribution in header context. */
export const UI_HEADER_SIBLING_COMPONENTS = [
  "IssueLink",
  "IssueRef",
  "IssueForm",
  "Priority",
  "PriorityForm",
  "PriorityControl",
  "PriorityEditor",
  "Kind",
  "KindForm",
  "KindMark",
  "Status",
  "StatusForm",
  "StatusPill",
  "StatusGlyph",
  "Button",
  "Menu",
  "ActionMenu",
  "CopyButton",
  "SplitButton",
  "MoreMenu",
  "BarAction",
] as const;

/** `@assistant-ui/react` trigger popover primitives exempted from foundation wrapping. */
export const UI_ASSISTANT_EXEMPT_CONTROLS = ["Unstable_TriggerPopover"] as const;

/** `@assistant-ui/react` runtime and structural containers that render no interactive control. */
export const UI_ASSISTANT_STRUCTURAL_CONTAINERS = [
  "AssistantRuntimeProvider",
  "ThreadPrimitive.Root",
  "ThreadPrimitive.Viewport",
  "ThreadPrimitive.Messages",
  "ThreadPrimitive.Empty",
  "ThreadPrimitive.If",
  "MessagePrimitive.Root",
  "MessagePrimitive.Parts",
  "MessagePrimitive.Content",
  "MessagePrimitive.If",
  "MessagePrimitive.Error",
  "ComposerPrimitive.Root",
  "ComposerPrimitive.If",
  "ComposerPrimitive.Attachments",
  "ActionBarPrimitive.Root",
  "BranchPickerPrimitive.Root",
  "BranchPickerPrimitive.Number",
  "BranchPickerPrimitive.Count",
] as const;

/** Prop types (outside `children`) that draw an untyped free element: an element, a node, or a
 *  component, which is a function that returns one. */
export const UI_FREE_ELEMENT_TYPES = [
  "ReactNode",
  "ReactElement",
  "ReactPortal",
  "JSX.Element",
  "ComponentType",
  "FC",
  "FunctionComponent",
  "ElementType",
  "JSXElementConstructor",
] as const;

/** Style properties checked for literal spacing, typography, radius, colour, and layer values. */
export const UI_STYLE_PROPERTIES: {
  readonly js: ReadonlySet<string>;
  readonly css: ReadonlySet<string>;
} = {
  js: new Set([
    "padding",
    "paddingTop",
    "paddingRight",
    "paddingBottom",
    "paddingLeft",
    "paddingBlock",
    "paddingBlockStart",
    "paddingBlockEnd",
    "paddingInline",
    "paddingInlineStart",
    "paddingInlineEnd",
    "margin",
    "marginTop",
    "marginRight",
    "marginBottom",
    "marginLeft",
    "marginBlock",
    "marginBlockStart",
    "marginBlockEnd",
    "marginInline",
    "marginInlineStart",
    "marginInlineEnd",
    "gap",
    "rowGap",
    "columnGap",
    "inset",
    "insetBlock",
    "insetBlockStart",
    "insetBlockEnd",
    "insetInline",
    "insetInlineStart",
    "insetInlineEnd",
    "top",
    "right",
    "bottom",
    "left",
    "fontSize",
    "lineHeight",
    "borderRadius",
    "borderTopLeftRadius",
    "borderTopRightRadius",
    "borderBottomLeftRadius",
    "borderBottomRightRadius",
    "borderStartStartRadius",
    "borderStartEndRadius",
    "borderEndStartRadius",
    "borderEndEndRadius",
    "color",
    "background",
    "backgroundColor",
    "borderColor",
    "borderTopColor",
    "borderRightColor",
    "borderBottomColor",
    "borderLeftColor",
    "zIndex",
  ]),
  css: new Set([
    "padding",
    "padding-top",
    "padding-right",
    "padding-bottom",
    "padding-left",
    "padding-block",
    "padding-block-start",
    "padding-block-end",
    "padding-inline",
    "padding-inline-start",
    "padding-inline-end",
    "margin",
    "margin-top",
    "margin-right",
    "margin-bottom",
    "margin-left",
    "margin-block",
    "margin-block-start",
    "margin-block-end",
    "margin-inline",
    "margin-inline-start",
    "margin-inline-end",
    "gap",
    "row-gap",
    "column-gap",
    "inset",
    "inset-block",
    "inset-block-start",
    "inset-block-end",
    "inset-inline",
    "inset-inline-start",
    "inset-inline-end",
    "top",
    "right",
    "bottom",
    "left",
    "font-size",
    "line-height",
    "border-radius",
    "border-top-left-radius",
    "border-top-right-radius",
    "border-bottom-left-radius",
    "border-bottom-right-radius",
    "border-start-start-radius",
    "border-start-end-radius",
    "border-end-start-radius",
    "border-end-end-radius",
    "color",
    "background",
    "background-color",
    "border-color",
    "border-top-color",
    "border-right-color",
    "border-bottom-color",
    "border-left-color",
    "z-index",
  ]),
};

/** Metadata for each rule family and sub-rule enforced by census and lint. */
export const UI_RULES: readonly UiRule[] = [
  {
    id: "control",
    name: "native-control-tag",
    description:
      "Native interactive elements (button, select, textarea, dialog, visible input) must draw through foundation controls.",
  },
  {
    id: "control",
    name: "control-role-and-popover",
    description:
      "Hand-written ARIA control roles, native popover attributes, and intrinsic title tooltips must draw through foundation controls.",
  },
  {
    id: "control",
    name: "moved-control-marks",
    description:
      "Hand-written search boxes, list filters, chips, choice menus or radiogroups, and data-control marks are refused.",
  },
  {
    id: "control",
    name: "assistant-ui-primitive",
    description:
      "@assistant-ui/react primitives other than Unstable_TriggerPopover must delegate rendering to a foundation component via asChild or render.",
  },
  {
    id: "control",
    name: "header-composition",
    description:
      "Bylines, header-context Attribution forms, and declared header cards must compose through CardHeader or Row.",
  },
  {
    id: "control",
    name: "compound-action-controls",
    description:
      "Compound RowFragment actions accept direct foundation controls only, with no application wrapper, fact, raw element, renderer, extra slot or opaque registry.",
  },
  {
    id: "value",
    name: "class-tokens",
    description:
      "Class strings must use the design sheet spacing steps, named text styles, radii, layer tokens, and sheet or feature colour tokens.",
  },
  {
    id: "value",
    name: "style-literals",
    description:
      "Inline style objects and application CSS declarations must not hard-code literal spacing, typography, radius, colour, or z-index values.",
  },
  {
    id: "free",
    name: "free-element-prop",
    description:
      "Component props other than children must not accept ReactNode, ReactElement, JSX.Element, or render functions returning them.",
  },
];
