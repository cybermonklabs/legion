import type { ReactNode } from "react";
import { Link } from "react-router-dom";
import type { Actor, DisplayTree, ReplyBlockWithTrees } from "../../api/types";
import { useInboxOpenElementTiming } from "../../lib/inbox-open-paint";
import { textMutedOnCanvas } from "../../theme/classes";
import { linkHoverText, secondaryButtonBorder } from "../../theme/shell-classes";
import {
  BYLINE_TAIL_ATTRIBUTE,
  CUT_LINE_INK_MUTED,
  CUT_LINE_INK_PAGE_MUTED,
} from "../refs/byline-classes";
import { CutByline } from "../refs/CutByline";
import { MarkdownPreview } from "../refs/MarkdownPreview";
import { DeletedBody, EditedMark } from "../refs/PostMarks";
import type { PostDeletion } from "../refs/post-marks";
import { ReferenceHostIs } from "../refs/reference-host";
import { EMPTY_CUT, WHOLE_TEXT } from "../refs/task-comments";
import type { TextSource } from "../refs/text-references";
import { type AgentNames, CachedAuthor } from "./CachedAuthor";
import { PAGE_QUOTE } from "./reply-quote-page";

const quoteClasses = `flex min-w-0 max-w-full items-center border-l-2 pl-2 text-xs ${secondaryButtonBorder} ${textMutedOnCanvas}`;

const TONES = {
  main: { cutInk: CUT_LINE_INK_MUTED, link: linkHoverText, quote: quoteClasses },
  page: {
    cutInk: CUT_LINE_INK_PAGE_MUTED,
    link: PAGE_QUOTE.link,
    quote: `flex min-w-0 max-w-full items-center border-l-2 pl-2 text-xs ${PAGE_QUOTE.rule}`,
  },
} as const;

export function passageItem<T extends { readonly id: string }>(
  block: ReplyBlockWithTrees,
  items: readonly T[]
): T | undefined {
  const id = block.node.slice(block.node.indexOf("/") + 1, block.node.lastIndexOf("#"));
  return items.find((item) => item.id === id);
}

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
  agentNames?: AgentNames;
  author: Actor | undefined;
  block?: ReplyBlockWithTrees | null;
  className?: string;
  deleted?: PostDeletion | null;
  edited?: string | null;
  excerpt: string;
  excerptTree?: DisplayTree;
  palette?: keyof typeof TONES;
  source?: TextSource;
  to?: string;
}): ReactNode {
  const passage = block !== undefined && block !== null;
  const quotedText = passage ? block.text : excerpt;
  const quotedTree = passage ? block.text_tree : excerptTree;
  const quotedSource =
    source === undefined || !passage || block.question_document === undefined
      ? source
      : { ...source, document: block.question_document };
  const unknownParent = passage ? "Replying to a passage" : "Replying to a message";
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
      <MarkdownPreview
        taskComments={passage ? EMPTY_CUT : WHOLE_TEXT}
        className="min-w-0"
        lead={author === undefined ? `${unknownParent}${quotedText === "" ? "" : " — "}` : "— "}
        lines={1}
        markdown={quotedText}
        source={quotedSource}
        surface="reply-quote"
        tree={quotedTree}
        wholeText={!passage}
      />
    ) : null;
  const scoped = useInboxOpenElementTiming() !== undefined;
  const cutsName = scoped && author?.kind === "session" && agentNames === "live";
  const byline = (ink: string): ReactNode =>
    author === undefined ? null : (
      <CutByline
        actor={author}
        className="min-w-0 truncate"
        cuts={cutsName}
        ink={ink}
        keepsName={false}
        words="Replying to "
      >
        {cutsName ? (
          <span {...{ [BYLINE_TAIL_ATTRIBUTE]: "" }}>
            {passage ? "'s passage" : ""}
            <EditedMark at={edited} deleted={deleted} />
          </span>
        ) : (
          <>
            {passage ? "'s passage" : ""}
            <EditedMark at={edited} deleted={deleted} />
          </>
        )}
        {quoted === null ? "" : " "}
      </CutByline>
    );
  if (agentNames === "cache" || palette === "page") {
    const tones = TONES[palette];
    return (
      <span className={`${tones.quote} gap-1 ${className}`}>
        {agentNames === "live" ? (
          byline(tones.cutInk)
        ) : author === undefined ? null : (
          <span className="min-w-0 truncate">
            Replying to <CachedAuthor actor={author} />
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
      {byline(TONES.main.cutInk)}
      {quoted === null ? null : to === undefined ? (
        <span className="min-w-0 flex-1">{quoted}</span>
      ) : (
        <ReferenceHostIs host="control">
          <Link className={`min-w-0 flex-1 ${linkHoverText}`} to={to}>
            {quoted}
          </Link>
        </ReferenceHostIs>
      )}
    </span>
  );
}
