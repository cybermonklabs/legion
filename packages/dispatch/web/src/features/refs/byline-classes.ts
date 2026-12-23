export const AGENT_SPAN_CLASS = "min-w-0 [overflow-wrap:anywhere]";

export const MARK_CLASS = "mr-1 inline-block h-2 w-2 shrink-0 rounded-full align-middle";

export const LINK_CLASS =
  "rounded outline-none focus-visible:ring-2 focus-visible:ring-focus text-link hover:text-link-hover";

export const PAGE_LINK_CLASS =
  "rounded outline-none focus-visible:ring-2 focus-visible:ring-focus text-page-ink underline";

export const INLINE_LINK_CLASS = "dispatch-inline-link underline";

export const BYLINE_LINK_GROUP = "group/byline";

export const NAME_BOX_CLASS =
  "inline-block max-w-full overflow-hidden text-ellipsis align-top [color:var(--byline-cut-ink,currentColor)]";

export const WRAPPING_NAME_CLASS = "relative";

export const LINK_WORDS_CLASS = "text-link group-hover/byline:text-link-hover";

export const PAGE_LINK_WORDS_CLASS = "text-page-ink";

export const BYLINE_TAIL_ATTRIBUTE = "data-byline-tail";

export const CUT_LINE_HOST =
  "flex items-baseline [&>[data-agent-name]]:flex [&>[data-agent-name]]:items-baseline [&>[data-agent-name]>[role=img]]:relative [&>[data-agent-name]>[role=img]]:top-[calc(0.25rem_-_0.5ex)] [&>[data-agent-name]>a]:min-w-0 [&>[data-agent-name]>a]:max-[80rem]:any-pointer-coarse:-my-[6px] [&_[data-byline-tail]]:min-w-0 [&_[data-byline-tail]]:shrink-[1000000000] [&_[data-byline-tail]]:overflow-hidden [&_[data-byline-tail]]:text-ellipsis [&_[data-byline-tail]]:whitespace-pre";

export const CUT_LINE_WORDS = "shrink-0 whitespace-pre";

export const CUT_LINE_INK_MUTED_STRONG = "[--byline-cut-ink:var(--color-ink-muted-strong)]";
export const CUT_LINE_INK_MUTED = "[--byline-cut-ink:var(--color-ink-muted)]";
export const CUT_LINE_INK_PAGE_MUTED = "[--byline-cut-ink:var(--color-page-muted)]";
