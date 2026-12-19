import type { ReactNode } from "react";
import { Link } from "react-router-dom";
import type { Actor, DisplayTree, ReplyBlockWithTrees } from "../../api/types";
import { useInboxOpenElementTiming } from "../../lib/inbox-open-paint";
import { textMutedOnCanvas } from "../../theme/classes";
import { linkHoverText, secondaryButtonBorder } from "../../theme/shell-classes";
import { AgentName } from "../refs/AgentName";
import {
  BYLINE_TAIL_ATTRIBUTE,
  CUT_LINE_HOST,
  CUT_LINE_INK_MUTED,
  CUT_LINE_INK_PAGE_MUTED,
  CUT_LINE_WORDS,
} from "../refs/byline-classes";
import { MarkdownPreview } from "../refs/MarkdownPreview";
import { DeletedBody, EditedMark } from "../refs/PostMarks";
import type { PostDeletion } from "../refs/post-marks";
import { ReferenceHostIs } from "../refs/reference-host";
import { BylineCutsLine } from "../refs/SessionName";
import { EMPTY_CUT, WHOLE_TEXT } from "../refs/task-comments";
import type { TextSource } from "../refs/text-references";
import { type AgentNames, CachedAuthor } from "./CachedAuthor";
import { PAGE_QUOTE } from "./reply-quote-page";

// Below 1280 px, where a pointer of the device is coarse, `styles.css` makes the link an
// inline-flex 44 px tap target. The quote truncates in an inner element because an inline-flex
// link does not truncate its own text.
const quoteClasses = `flex min-w-0 max-w-full items-center border-l-2 pl-2 text-xs ${secondaryButtonBorder} ${textMutedOnCanvas}`;

/** The quote's rule and words, and its link's hover, by the palette its host hands (`palette`),
 *  which the return for a cached author or the new page's palette draws: `main`'s are
 *  `quoteClasses` and `linkHoverText`, as on every surface of today's pages, and the new issue
 *  page's are its own (`PAGE_QUOTE`) on the quote's frame. */
const TONES = {
  main: { cutInk: CUT_LINE_INK_MUTED, link: linkHoverText, quote: quoteClasses },
  page: {
    cutInk: CUT_LINE_INK_PAGE_MUTED,
    link: PAGE_QUOTE.link,
    quote: `flex min-w-0 max-w-full items-center border-l-2 pl-2 text-xs ${PAGE_QUOTE.rule}`,
  },
} as const;

/** The comment or message among `items` (the thread a reply sits in) that `block`, the reply's
 *  `reply_block`, is a block of: its node reads `<kind>/<id>#<block id>`. A comment reply's
 *  `reply_to` is its thread's head, so the passage it answers can be another reply's. */
export function passageItem<T extends { readonly id: string }>(
  block: ReplyBlockWithTrees,
  items: readonly T[]
): T | undefined {
  const id = block.node.slice(block.node.indexOf("/") + 1, block.node.lastIndexOf("#"));
  return items.find((item) => item.id === id);
}

/** The one rendering of "this message answers that one": the quoted parent under a reply turn
 *  and the Replying-to chip in the composer, worded `Replying to <author> — <body>` so both
 *  read the same. The prefix is the app's own words and stays plain; the parent's body is
 *  Markdown and renders as such, bold and code and references formatted, cut to the quote's
 *  one line after rendering. Without a loaded parent the author is unknown and the quote says
 *  `Replying to a message`. With `to` it links to the parent's turn.
 *
 *  A reply that names one block of its parent (`block`, the reply's `reply_block`) quotes that
 *  passage instead, worded `Replying to <author>'s passage — <text>`; once the parent's edit
 *  removed the passage, the quote says so in place of its text. Once the parent's author
 *  deleted the parent, the quote says that instead of either: no read of the parent gives its
 *  body, and a reply's read carries the quote with the parent's mark and no text (only the
 *  reply's own events keep the preview they froze).
 *
 *  A parent its author edited carries ` · edited` after its author's name, as its own byline
 *  does (`edited`); without a loaded parent there is no author and no edit to mark.
 *
 *  The author is drawn by `AgentName`, whose name links to the agent, so it sits outside the
 *  quote's link, which holds the rest: the body, or with no author the whole line. */
export function ReplyQuote({
  agentNames = "live",
  author,
  block,
  className = "",
  deleted = null,
  edited,
  excerpt,
  excerptTree,
  palette = "main",
  source,
  to,
}: {
  /** How the author is named: `live`, as everywhere, draws `AgentName`, whose session form reads
   *  the live agent registry and starts the agents poll; `cache` names the author from the
   *  registry the cache already holds (`useAgentText`) and starts no read, for a caller that
   *  sends no agents read when it draws (dispatch://INFRA-5702/spec#b-r-reads). */
  agentNames?: AgentNames;
  author: Actor | undefined;
  /** The block of the parent the reply answers; null or absent when it answers the whole. */
  block?: ReplyBlockWithTrees | null;
  className?: string;
  /** The parent's deletion, where the host read one; null for a parent nobody deleted. */
  deleted?: PostDeletion | null;
  /** When the parent's author last replaced its body, where the host read the parent; null or
   *  absent for a parent nobody edited. */
  edited?: string | null;
  /** The quoted parent's body as its author wrote it (Markdown); `""` when none is known. */
  excerpt: string;
  /** The reading Go made of `excerpt`, which the quote draws; absent where the caller holds no
   *  tree for it (a draft quoting a write the server has not stored yet). */
  excerptTree?: DisplayTree;
  /** The palette the quote draws in (`TONES`): `main`'s, unless its host hands the new issue
   *  page's. */
  palette?: keyof typeof TONES;
  /** The record the quoted text is - the parent message or comment, whose own passage a block
   *  quote is (`TextSource`) - so a `#id` in it resolves against that record's document, as it
   *  does where the parent itself is drawn. */
  source?: TextSource;
  to?: string;
}): ReactNode {
  const passage = block !== undefined && block !== null;
  const quotedText = passage ? block.text : excerpt;
  const quotedTree = passage ? block.text_tree : excerptTree;
  const unknownParent = passage ? "Replying to a passage" : "Replying to a message";
  // The dash opens the quoted body, so the body is never an element of its own text: a reader
  // (or a test) matching the parent's body finds the parent's turn, not its every quote.
  const quoted =
    deleted !== null ? (
      <span className="block truncate">
        {author === undefined ? `${unknownParent} — ` : "— "}
        <DeletedBody deleted={deleted} />
      </span>
    ) : passage && block.removed ? (
      <span className="block truncate">
        {author === undefined ? `${unknownParent} — ` : "— "}
        This passage was removed.
      </span>
    ) : author === undefined || quotedText !== "" ? (
      // A passage is a block cut from inside the parent's body, a piece; the parent's body quoted
      // whole is a whole stored text (`MarkdownPreview`'s `wholeText`).
      <MarkdownPreview
        // api/display_trees.go newReplyBlockRead carries a passage excerpt; the parent body is whole.
        taskComments={passage ? EMPTY_CUT : WHOLE_TEXT}
        className="min-w-0"
        lead={author === undefined ? `${unknownParent}${quotedText === "" ? "" : " — "}` : "— "}
        lines={1}
        markdown={quotedText}
        source={source}
        surface="reply-quote"
        tree={quotedTree}
        wholeText={!passage}
      />
    ) : null;
  // Inside an Inbox result a session's name is a box the line's ellipsis cannot cut, so the line
  // is a row whose name cuts itself (`CUT_LINE_HOST`), its ellipsis in the quote's own ink.
  const scoped = useInboxOpenElementTiming() !== undefined;
  const cutLine = (ink: string): ReactNode =>
    author === undefined ? null : (
      <span className={`min-w-0 truncate ${CUT_LINE_HOST} ${ink}`}>
        <span className={CUT_LINE_WORDS}>{"Replying to "}</span>
        <BylineCutsLine value>
          <AgentName actor={author} inline />
        </BylineCutsLine>
        <span {...{ [BYLINE_TAIL_ATTRIBUTE]: "" }}>
          {passage ? "'s passage" : ""}
          <EditedMark at={edited} deleted={deleted} />
        </span>
        {quoted === null ? "" : " "}
      </span>
    );
  const cutsName = scoped && author?.kind === "session" && agentNames === "live";
  // A quote that names its author from the cache, or draws in the new page's palette, is drawn
  // here, so the return below stays `main`'s, which every surface of today's pages draws.
  if (agentNames === "cache" || palette === "page") {
    const tones = TONES[palette];
    return (
      <span className={`${tones.quote} gap-1 ${className}`}>
        {cutsName ? (
          cutLine(tones.cutInk)
        ) : author === undefined ? null : (
          <span className="min-w-0 truncate">
            Replying to{" "}
            {agentNames === "cache" ? (
              <CachedAuthor actor={author} />
            ) : (
              <AgentName actor={author} inline />
            )}
            {passage ? "'s passage" : ""}
            <EditedMark at={edited} deleted={deleted} />
            {quoted === null ? "" : " "}
          </span>
        )}
        {quoted === null ? null : to === undefined ? (
          <span className="min-w-0 flex-1">{quoted}</span>
        ) : (
          <ReferenceHostIs host="control">
            <Link className={`min-w-0 flex-1 ${tones.link}`} to={to}>
              {quoted}
            </Link>
          </ReferenceHostIs>
        )}
      </span>
    );
  }
  return (
    <span className={`${quoteClasses} gap-1 ${className}`}>
      {cutsName ? (
        cutLine(TONES.main.cutInk)
      ) : author === undefined ? null : (
        <span className="min-w-0 truncate">
          Replying to <AgentName actor={author} inline />
          {passage ? "'s passage" : ""}
          <EditedMark at={edited} deleted={deleted} />
          {quoted === null ? "" : " "}
        </span>
      )}
      {quoted === null ? null : to === undefined ? (
        <span className="min-w-0 flex-1">{quoted}</span>
      ) : (
        // The quote is the one link here, so the parent's own references read as links inside
        // it and are none: the click belongs to the turn this quote opens.
        <ReferenceHostIs host="control">
          <Link className={`min-w-0 flex-1 ${linkHoverText}`} to={to}>
            {quoted}
          </Link>
        </ReferenceHostIs>
      )}
    </span>
  );
}
