/** The list-help control's name on every writing surface that offers its panel. */
export const LIST_TAB_HELP_LABEL = "List keyboard help";

/** The list keys, shared by writing-box descriptions, panels and rich editors' inline help. */
export const LIST_TAB_HELP_LINES = Object.freeze({
  list_tab_indent: "Tab indents a list item.",
  list_tab_outdent: "Shift+Tab outdents it.",
  list_tab_exit: "Press Ctrl+M, then immediately Tab or Shift+Tab to leave the box.",
  list_tab_cancel: "Another key or leaving the box cancels the exit.",
  list_tab_plain: "Outside a list, Tab moves focus.",
} as const);

export const LIST_TAB_HELP = Object.values(LIST_TAB_HELP_LINES).join(" ");
