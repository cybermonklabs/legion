/**
 * The classes a session's byline is drawn with (`SessionName.tsx`, `CutByline.tsx`,
 * `AskHeader.tsx`, `ReplyQuote.tsx`). It imports nothing, so the facts spec
 * (`e2e/inbox-open-facts.e2e.ts`) draws a byline with these same strings and cannot drift from
 * what the app draws.
 */

/** A session's root: a flex item may shrink below its text, and a long title breaks mid-word. */
export const AGENT_SPAN_CLASS = "min-w-0 [overflow-wrap:anywhere]";

/** A session's state mark, before the colour and shape of its state. */
export const MARK_CLASS = "mr-1 inline-block h-2 w-2 shrink-0 rounded-full align-middle";

/** A session's link: the link colour and its hover, with `main`'s focus ring. */
export const LINK_CLASS =
  "rounded outline-none focus-visible:ring-2 focus-visible:ring-focus text-link hover:text-link-hover";

/** `LINK_CLASS` inside `NoTooltips`: the new issue page's link, in the ink with its underline,
 *  since ink beside ink says link by the underline alone; the focus ring stays `main`'s, the
 *  application's one focus indicator. */
export const PAGE_LINK_CLASS =
  "rounded outline-none focus-visible:ring-2 focus-visible:ring-focus text-page-ink underline";

/** What a link inside a sentence adds: the inline link's line box (`styles.css`) and an underline,
 *  since the link colour alone does not reach 3:1 against the text around it in dark. */
export const INLINE_LINK_CLASS = "dispatch-inline-link underline";

/** What a session's link adds inside an Inbox result, so its name's words take its hover
 *  (`LINK_WORDS_CLASS`). Named, so a row's own `group` hover reaches none of them. */
export const BYLINE_LINK_GROUP = "group/byline";

/** The box a session's name is drawn in inside an Inbox result where its host cuts the line
 *  (`CUT_LINE_HOST`): an inline-block, so Chromium times it apart, lined up on the text's top as
 *  the words were. It cuts its own words, and its ellipsis takes the ink of the host
 *  (`--byline-cut-ink`), as the host's own ellipsis does where the name is plain words. Where no
 *  host sets that ink, there is no such host, and the box takes its link's colour. */
export const NAME_BOX_CLASS =
  "inline-block max-w-full overflow-hidden text-ellipsis align-top [color:var(--byline-cut-ink,currentColor)]";

/** The box a session's name is drawn in inside an Inbox result where its host wraps the line: an
 *  inline span, so the name breaks across lines as its words do, which Chromium times apart from
 *  its line's block because it is positioned (Chromium 156; a plain inline span is credited to
 *  the block). It takes its link's colour, underline and hover as the name's words do. */
export const WRAPPING_NAME_CLASS = "relative";

/** AskHeader's clamped asker name (`askerName`) around a session's name box in an Inbox result,
 *  where the box is all the clamp holds, as in a host's control: the box, as wide as the clamp,
 *  wraps and clamps its own words at one line as the name did. */
export const CLAMPED_SESSION_NAME =
  "[&>[data-inbox-open-text]]:block [&>[data-inbox-open-text]]:line-clamp-1";

/** The name's words in its box, in its link's colour and hover (`LINK_CLASS`), since the box
 *  carries the host's ink. */
export const LINK_WORDS_CLASS = "text-link group-hover/byline:text-link-hover";

/** `LINK_WORDS_CLASS` inside `NoTooltips`, in `PAGE_LINK_CLASS`'s ink. */
export const PAGE_LINK_WORDS_CLASS = "text-page-ink";

/** What follows a session's name on its line: its attribution, and the host's own words after
 *  it. A host that cuts its line (`CUT_LINE_HOST`) gives up their width before the name's. */
export const BYLINE_TAIL_ATTRIBUTE = "data-byline-tail";

/**
 * A host that cuts its one line around a session's name, inside an Inbox result. The host would
 * hide the name's box whole (`NAME_BOX_CLASS`), so it lays the line out as a row on the text's
 * baseline: its own words before the name keep their width, trailing space included
 * (`CUT_LINE_WORDS`); the state mark keeps its width and stands where `align-middle` put it, its
 * midpoint half an x-height above the baseline; what follows the name (`BYLINE_TAIL_ATTRIBUTE`)
 * gives up its width first, cut with an ellipsis of its own; then the name's root and its link
 * shrink, and the box draws the ellipsis where the host's line ends. The host's ink for that
 * ellipsis is the host's own (`CUT_LINE_INK_*`). On a touch screen narrower than 80rem the link
 * takes 6px of padding above and below for its hit box (`styles.css`), which in a row would grow
 * the row, so it takes the same margin back.
 */
export const CUT_LINE_HOST =
  "flex items-baseline [&>[data-agent-name]]:flex [&>[data-agent-name]]:items-baseline [&>[data-agent-name]>[role=img]]:relative [&>[data-agent-name]>[role=img]]:top-[calc(0.25rem_-_0.5ex)] [&>[data-agent-name]>a]:min-w-0 [&>[data-agent-name]>a]:max-[80rem]:any-pointer-coarse:-my-[6px] [&_[data-byline-tail]]:min-w-0 [&_[data-byline-tail]]:shrink-[1000000000] [&_[data-byline-tail]]:overflow-hidden [&_[data-byline-tail]]:text-ellipsis [&_[data-byline-tail]]:whitespace-pre";

/** A cut host's own words before the name: they keep their width and their trailing space. */
export const CUT_LINE_WORDS = "shrink-0 whitespace-pre";

/** The ink of a cut host's ellipsis, from the theme colour the host's words are drawn in: the
 *  block header's (`text-ink-muted-strong`), the reply quote's (`text-ink-muted`) and the new
 *  issue page's quote's (`text-page-muted`). */
export const CUT_LINE_INK_MUTED_STRONG = "[--byline-cut-ink:var(--color-ink-muted-strong)]";
export const CUT_LINE_INK_MUTED = "[--byline-cut-ink:var(--color-ink-muted)]";
export const CUT_LINE_INK_PAGE_MUTED = "[--byline-cut-ink:var(--color-page-muted)]";
