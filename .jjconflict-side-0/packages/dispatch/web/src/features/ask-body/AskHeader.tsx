import { type ReactNode, useContext, useState } from "react";

import type { Ask, AskResolution, AskUrgency } from "../../api/types";
import { InboxOpenTextBox } from "../../components/InboxOpenTextBox";
import { Dot } from "../../components/RowMarks";
import { useTooltips } from "../../components/tooltips";
import { useTurnFirstScreen } from "../../components/turn-first-screen";
import { useInboxOpenElementTiming } from "../../lib/inbox-open-paint";
import { INBOX_OPEN_BODY_ATTRIBUTE } from "../../lib/timing-contract";
import {
  askBlockPill,
  badgeHigh,
  badgeLow,
  badgeMed,
  pageFailedText,
  pageLabelChip,
  pagePaperBg,
  pageStateText,
} from "../../theme/classes";
import {
  badgeBlocking,
  pageQuietText,
  surfaceBg,
  textMutedOnSurface,
  textMutedOnSurfaceMuted,
} from "../../theme/shell-classes";
import type { AgentNames } from "../conversation/CachedAuthor";
import { askUrgency } from "../inbox/ask-urgency";
import { RewriteBadgeSizes } from "../inbox/RewriteBadge";
import { ReadingViewSlotsContext, StripMark } from "../inbox/reading-view-slots";
import { AgentName, useAgentText } from "../refs/AgentName";
import { askResolutionBadge } from "../refs/actor";
import { CUT_LINE_INK_MUTED_STRONG } from "../refs/byline-classes";
import { CopyRefButton } from "../refs/CopyRefButton";
import { CutByline } from "../refs/CutByline";
import { buildDispatchReference, type DocumentOwner, itemRoute } from "../refs/routes";
import type { SessionNameBox } from "../refs/SessionName";
import { Timestamp } from "../refs/Timestamp";
import { AskAnchorHeader } from "./AskAnchorLink";
import { AskAgent } from "./ask-agent";
import { ASK_LINE_WORDS, ASK_RECORD_WORDS, ASK_SHARED_WORDS } from "./ask-body-words";
import { type AskPalette, authored, ownPart, ownWords, type TextMarks } from "./ask-text";
import { useCardLineFit } from "./card-line-fit";

/**
 * Where a header is drawn. Each place keeps its own layout, and every one of them reads the same
 * six fields from the same ask: `card` is the ask body's first line, which every surface draws
 * an open ask with (`AskBody`, inside `inbox/AskCard.tsx`'s card in both variants, a decision
 * block's footer and Dashboard), `answered` and `resolved` its records (`AskCompletionCard`),
 * `block` the decision block's own portalled header (`features/doc/AskBlockCard.tsx`).
 */
export type AskHeaderPlace = "answered" | "block" | "card" | "resolved";

/** What a decision block's own attributes say about its ask (`askBlockFacts`): what a block with
 *  no ask row - a past version, a block copied from another document - has to draw from. */
export interface AskHeaderBlock {
  /** The block cannot be answered as written, so its urgency mark gives way to `Malformed`. */
  readonly malformed: boolean;
  readonly state: string;
  readonly urgency: AskUrgency;
}

export interface AskHeaderProps {
  /** How the header names agents (`ask-agent.tsx`): `live` on today's surfaces and in the Inbox,
   *  as the ask body's host says (`AskBodyProps.agentNames`). */
  agentNames?: AgentNames;
  /** The indexed ask row. A decision block drawn from a past version, or copied from another
   *  document, has none and shows only the fields its own attributes hold. */
  ask?: Ask;
  /** Optional badge drawn on the card's first line, after the time, in the part that holds who
   *  asked and when (`RewriteBadge`), excluded from Quote reply selections. Where one is passed,
   *  the line keeps room in its choice of layout for every state the rewrite badge draws
   *  (`RewriteBadgeSizes`), whatever this one draws now. */
  badge?: ReactNode;
  /** What the hosting decision block's own attributes say, where the header is a block's. */
  block?: AskHeaderBlock;
  /** The decision block's footer draws a card of its own, and that card's header carries the
   *  provenance; the block's own header then draws neither it nor the state the card records. */
  carded?: boolean;
  /** What the host draws inside the header. On the ask body's first line, the question's words,
   *  which `CardAskHeader` draws under the line (the kind, who asked and when, the label and the
   *  copy control) across the row's whole width; on a record, everything between its anchor and
   *  its line. A block's header has none - the editor holds the question. */
  children?: ReactNode;
  /** A control the host keeps around the asker's name (`AskAsker`'s popover). */
  control?: (name: ReactNode) => ReactNode;
  /** The header is drawn inside its own decision block, which already draws the frame, the
   *  urgency mark, the question and the kind. */
  inBlock?: boolean;
  /** The classes of the state label, where the host draws in a palette of its own: a record's
   *  (`AskCompletionCard`'s `TONES`). */
  labelTone?: string;
  /** The host's own parts at the head of the line: the first line's approval mark, urgency word
   *  and kind, or the block's `Decision`. */
  leading?: ReactNode;
  /** The classes of a record's line, in the palette of the record that hosts it. */
  lineTone?: string;
  /** The marks of a host that divides its own words from an author's (`AskBodyProps.marks`):
   *  each word of the header's own, and each dot, wears the mark of the body's words, and the
   *  asker's cached name the mark of a value. */
  marks?: TextMarks;
  /** The project document that owns an ask with no issue, so the header can name the ask's
   *  `dispatch://` reference (only Inbox rows carry `document` themselves). */
  owner?: DocumentOwner;
  /** The palette a record's anchor draws in (`AskPalette`). */
  palette?: AskPalette;
  place: AskHeaderPlace;
  /** The host's own end of the line: the answered and resolved records' own sentences, the
   *  block's `Copied from`. */
  trailing?: ReactNode;
}

const PILL_CLASS = "rounded-full px-2 py-0.5 text-[10px] font-semibold tracking-wide uppercase";

/** The urgency notch's text colour, matching the urgency badge of the same level. */
const URGENCY_NOTCH_TEXT: Record<AskUrgency, string> = {
  blocking: badgeBlocking.text,
  high: badgeHigh.text,
  low: badgeLow.text,
  med: badgeMed.text,
};

/**
 * Each colour the header draws inside `NoTooltips` (`components/tooltips.tsx`), the new issue
 * page's, by the role `main`'s colour has, as the ask body's own elements draw theirs: the first
 * line is the quiet words that qualify the question, the state label the page's label chip, and
 * the urgency notch stands on the page's paper in the colour of its level
 * (`PAGE_URGENCY_NOTCH_TEXT`).
 *
 * They stand in this table, not beside `main`'s classes, because `theme/text-on-background.test.ts`
 * pairs each text class with the nearest enclosing ground of the same file across both branches
 * of a ternary: a page colour written beside `main`'s would pair `main`'s words with the page's
 * paper and the page's words with `main`'s card.
 */
const ON_PAGE = {
  notch: pagePaperBg,
  quiet: pageQuietText,
  state: pageLabelChip,
} as const;

/** The urgency notch's words inside `NoTooltips`, matching `AskCard`'s `PAGE_URGENCY_ACCENT` on
 *  the page's paper. */
const PAGE_URGENCY_NOTCH_TEXT: Record<AskUrgency, string> = {
  blocking: pageFailedText,
  high: pageStateText.waiting,
  low: pageQuietText,
  med: "text-page-question",
};

/** Whether an ask draws its urgency notch, which hangs over the top edge of its card's own
 *  frame: that frame must be positioned and leave a row of room above it. A card inside a
 *  decision block draws none - the block's header has the urgency pill. */
function hasUrgencyNotch(ask: Pick<Ask, "urgency">, inBlock: boolean): boolean {
  return !inBlock && (ask.urgency === "blocking" || ask.urgency === "high");
}

/** Whether a card's frame leaves the row of room above it that its urgency notch hangs into: the
 *  open card's (`AskCard`) and each record's (`AskCompletionCard`). In a phone's reading view the
 *  mark stands in the view's strip instead (`AskUrgencyNotch`), so the frame there leaves none. */
export function useNotchRoom(ask: Pick<Ask, "urgency">, inBlock: boolean): boolean {
  const inReadingView = useContext(ReadingViewSlotsContext) !== null;
  return hasUrgencyNotch(ask, inBlock) && !inReadingView;
}

/** The urgency mark a card's frame wears (`hasUrgencyNotch`): the open card's (`AskCard`) and
 *  each record's (`AskCompletionCard`), drawn as a child of the positioned frame it hangs over.
 *  In a phone's reading view it stands in the view's strip beside the title instead
 *  (`StripMark`), so the question starts under the strip whatever the urgency. */
export function AskUrgencyNotch({
  ask,
  inBlock,
}: {
  ask: Pick<Ask, "urgency">;
  inBlock: boolean;
}): ReactNode {
  const tooltips = useTooltips();
  const dense = useContext(ReadingViewSlotsContext) !== null;
  if (!hasUrgencyNotch(ask, inBlock)) return null;
  const urgency = askUrgency(ask.urgency);
  const notchClass = `rounded px-1.5 text-[10px] leading-4 font-semibold tracking-wide uppercase ${tooltips ? `${surfaceBg} ${URGENCY_NOTCH_TEXT[urgency]}` : `${ON_PAGE.notch} ${PAGE_URGENCY_NOTCH_TEXT[urgency]}`}`;
  const notch = (
    <span
      aria-hidden="true"
      className={dense ? notchClass : `absolute -top-2 left-3 ${notchClass}`}
      data-ask-urgency-notch=""
    >
      {ASK_SHARED_WORDS.urgency[urgency].toUpperCase()}
    </span>
  );
  return dense ? <StripMark>{notch}</StripMark> : notch;
}

/** The asker's name, as the one naming rule spells it, and the tooltip the host puts on it. */
interface AskHeaderAsker {
  readonly label: string;
  readonly title: string;
}

/**
 * One ask's header, wherever the ask is drawn: its urgency, who asked, when, the control that
 * copies its `dispatch://` reference, and the label naming where it stands. Where the ask has an
 * anchor, one component draws it at every place (`AskAnchorHeader`): the ask body draws it above
 * its first line, a record's header draws it itself, and a decision block, which stands in the
 * document it quotes, draws none. Every place reads those fields from the same ask, so the ask
 * body's first line, the answered record, the resolved record and a document's decision block
 * cannot disagree about them.
 *
 * Each place keeps its own layout. The ask body's first line holds the kind, who asked and when,
 * then the state label and the copy control, on a line of their own above the question's words,
 * which the host passes as `children` and which take the row's whole width. A record draws its
 * anchor and the host's parts (`children`) above its one line, "Asked … · Answered by …", which
 * the label opens and the copy control ends. A block has no content of its own, and its header is
 * all it draws. The parts that are one place's alone - the first line's kind, the records' own
 * sentences, the block's `Decision`, "Answered by" and `Copied from` - come in through `leading`
 * and `trailing`.
 *
 * The state label is drawn at every place, as text, and its words are one function of where the
 * ask stands (`askStateLabel`): `Open`, `Answered`, and for a resolved ask the word naming how it
 * was resolved. A decision block reads its own attributes, which hold a state and no
 * resolution, and a block whose footer draws a card leaves the label to that card's header, so
 * one block draws one label; a malformed block, whose state cannot be read, draws none.
 * `data-ask-state` carries the state beside `data-ask-urgency`, `data-ask-asker`, `data-ask-at`
 * and `data-ask-copy`: the fields one browser row reads, with the label's own text, to hold the
 * four places to the same values. A field the place does not hold carries no attribute at all.
 *
 * Naming an asker reads the agent registry, which is a query: a header with no asker to name -
 * a decision block in a body of text, which has no ask row at all - is drawn by a surface that
 * need not have one, so only the branch that names one reads it. A block ask the server indexed
 * with no pending author has an empty login and no name to draw, and still says when it was
 * asked.
 */
export function AskHeader(props: AskHeaderProps): ReactNode {
  const { ask, carded = false } = props;
  return ask !== undefined && !carded && (ask.author.kind === "session" || ask.author.id !== "") ? (
    <NamedAskHeader {...props} ask={ask} />
  ) : (
    <DrawnAskHeader {...props} asker={undefined} />
  );
}

function NamedAskHeader(props: AskHeaderProps & { ask: Ask }): ReactNode {
  const agentText = useAgentText(props.ask.author);
  const { author } = props.ask;
  // `author` is `label` everywhere but inside `NoTooltips`, where it is the name `AgentName`
  // draws there: a session nothing names is the page's word for an agent, never its short id.
  const label = agentText.author(author);
  return (
    <DrawnAskHeader
      {...props}
      asker={{
        label,
        // A session's tooltip also carries its full id, since the innermost title is the one a
        // browser shows, and an untitled session's name is the short form `session:<8>…` that
        // sessions started in the same minute share.
        title: author.kind === "session" ? `${label} · ${author.id}` : label,
      }}
    />
  );
}

/**
 * The words of an ask's state label, the same wherever the ask is drawn: `Open`, `Answered`, and
 * for a resolved ask the badge naming how it was resolved (`askResolutionBadge`), or `Resolved`
 * where no resolution is known - a decision block's attributes hold none. A state this build
 * does not know reads `Closed`, as a decision block has always drawn it: the ask is no longer
 * open, and the label claims no more than that.
 */
export function askStateLabel(state: string, resolution: AskResolution | undefined): string {
  switch (state) {
    case "open":
      return ASK_LINE_WORDS.state.open;
    case "answered":
      return ASK_LINE_WORDS.state.answered;
    case "resolved":
      return resolution === undefined
        ? ASK_LINE_WORDS.state.resolved
        : askResolutionBadge(resolution);
    default:
      return ASK_LINE_WORDS.state.closed;
  }
}

/**
 * The facts every place draws from the same ask, computed once: the attributes one browser row
 * reads, the copy control, the urgency mark, the state label and the time it was asked. Pure,
 * and the only place that derives the attributes, the copy control, the notch and the state
 * label from `carded`, `inBlock` and the block's own fields - so a change to one place below
 * edits one branch and nothing else.
 */
interface AskHeaderFacts {
  readonly askedAt: ReactNode;
  readonly attributes: Record<string, string>;
  /** The copy control, or nothing where this header draws none, with the class the place puts
   *  on its button (`CopyRefButton`'s own `className`) to stand it where its layout needs it,
   *  and the place's line for a failed copy's words (`useCopyControl`). */
  readonly copy: (className: string, failureIn: Element | null) => ReactNode;
  readonly notch: ReactNode;
  /** Whether this header draws who asked, when, and the copy control: the card below a decision
   *  block draws all three, so the block's own header draws none of them. */
  readonly provenance: boolean;
  /** The state label's words and its attributes, which each place draws in a span of its own
   *  classes, or null where this header draws no label. */
  readonly stateLabel: {
    readonly attributes: Record<string, string>;
    readonly words: string;
  } | null;
  readonly urgencyPill: ReactNode;
}

function askHeaderFacts(
  { ask, block, carded = false, inBlock = false, marks, owner }: AskHeaderProps,
  asker: AskHeaderAsker | undefined
): AskHeaderFacts {
  const reference = ask === undefined ? undefined : itemRoute("ask", ask, owner);
  const urgency = block?.urgency ?? ask?.urgency;
  const state = block?.state ?? ask?.state;
  const provenance = ask !== undefined && !carded;
  const copied = provenance ? reference : undefined;

  const attributes: Record<string, string> = { "data-ask-header": "" };
  if (urgency !== undefined) attributes["data-ask-urgency"] = urgency;
  if (state !== undefined) attributes["data-ask-state"] = state;
  if (provenance && ask !== undefined) attributes["data-ask-at"] = ask.created_at;
  if (asker !== undefined) attributes["data-ask-asker"] = asker.label;
  if (copied !== undefined) attributes["data-ask-copy"] = buildDispatchReference(copied);

  const urgencyPill =
    block === undefined ? null : block.malformed ? (
      <span className={`${PILL_CLASS} ${badgeBlocking.bg} ${badgeBlocking.text}`}>
        {ASK_LINE_WORDS.malformed}
      </span>
    ) : (
      <span
        className={`${PILL_CLASS} ${askBlockPill[block.urgency].bg} ${askBlockPill[block.urgency].text}`}
        data-dispatch-ask-pill={block.urgency}
      >
        {ASK_SHARED_WORDS.urgency[block.urgency]}
      </span>
    );
  const notch = ask === undefined ? null : <AskUrgencyNotch ask={ask} inBlock={inBlock} />;
  // A block reads its own attributes alone, so a later withdrawal never shows on a saved version;
  // every other place reads the ask row, whose resolution names how a resolved ask ended.
  const resolution = block === undefined ? ask?.resolution : undefined;
  const labelAttributes: Record<string, string> = { "data-ask-state-label": "" };
  // The handle the rows that read how an ask ended have always found its badge by.
  if (state === "resolved" && resolution !== undefined) {
    labelAttributes["data-testid"] = "ask-resolution-badge";
  }
  const stateLabel =
    state === undefined || carded || block?.malformed === true
      ? null
      : {
          attributes: { ...labelAttributes, ...marks?.pageChrome },
          words: askStateLabel(state, resolution),
        };

  return {
    askedAt: ask === undefined ? null : <Timestamp at={ask.created_at} />,
    attributes,
    copy: (className, failureIn) =>
      copied === undefined ? null : (
        <CopyRefButton
          className={className}
          copiedMark={true}
          failureIn={failureIn}
          route={copied}
        />
      ),
    notch,
    provenance,
    stateLabel,
    urgencyPill,
  };
}

type PlaceProps = AskHeaderProps & {
  asker: AskHeaderAsker | undefined;
  facts: AskHeaderFacts;
  /** False inside `NoTooltips` (`components/tooltips.tsx`). */
  tooltips: boolean;
};

function DrawnAskHeader(props: AskHeaderProps & { asker: AskHeaderAsker | undefined }): ReactNode {
  const tooltips = useTooltips();
  const facts = askHeaderFacts(props, props.asker);
  if (props.place === "block") {
    return <BlockAskHeader {...props} facts={facts} tooltips={tooltips} />;
  }
  if (props.place === "card") {
    return <CardAskHeader {...props} facts={facts} tooltips={tooltips} />;
  }
  return <RecordAskHeader {...props} facts={facts} tooltips={tooltips} />;
}

/** A decision block's own portalled header, with nothing of its own between the anchor and the
 *  provenance - the editor holds the question. Its layout is chosen by the header's own width
 *  (`@container`), not the viewport's: one block stands in a document's column and in the
 *  Inbox's reading pane, which a reader can narrow to 30% of its two columns at a desktop
 *  width. From 36rem of header (`ask-block-line`, named in `styles.css`'s `@theme`) it is the
 *  one wrapping row it was before it drew a label: the urgency, the block's `Decision`, the
 *  state label, who asked and when, and the copy control stand in one line that never wraps -
 *  the asker's name truncates, with the whole name in its tooltip - and the host's "Answered
 *  by" (`AskBlockCard`) follows on that row where it fits, on the next where it does not. Only
 *  the name gives up width, so a narrower line would cut it to nothing, then draw the time over
 *  the copy control and push the control out of the header. Below 36rem the line gives way to
 *  rows instead, as a phone's does: the urgency, `Decision` and the label, then the copy control
 *  at the end of their row, who asked and when on the next (`order-1`), and "Answered by" on the
 *  row after it (`order-2`). The urgency, `Decision` and the label are one group that takes the
 *  row from a zero basis and wraps in itself, so where even those three and the copy control do
 *  not fit on one line (under about 290 px of header) the label takes a second line of the group
 *  and the copy control stays at the end of the first, rather than wrapping to a line of its
 *  own. The words of a line stand on one baseline, the urgency's 10 px, `Decision`'s and who
 *  asked's 14 px and the label's 12 px alike (`items-baseline`), and the words together are
 *  centred on the copy control beside them: centred one by one, words of three sizes would
 *  stand up to 2 px apart. */
function BlockAskHeader({ ask, asker, facts, leading, tooltips, trailing }: PlaceProps): ReactNode {
  const author = ask?.author;
  const labelBox = useInboxOpenElementTiming();
  const labelClass = `inline-block rounded-full px-2.5 py-1 text-xs font-medium ${tooltips ? `${badgeLow.bg} ${badgeLow.text}` : ON_PAGE.state}`;
  // Inside an Inbox result a session's name is a box the line's ellipsis cannot cut, so the line
  // is a row whose name cuts itself (`CutByline`).
  const cutsName = labelBox !== undefined && author?.kind === "session";
  // A failed copy's words take the header's last row, under "Answered by" too.
  const { copy, failureLine } = useCopyControl(
    facts,
    "@max-ask-block-line:self-start",
    "basis-full order-last"
  );
  return (
    <header
      className={`@container mb-3 flex flex-wrap items-baseline gap-x-2 gap-y-1 text-sm ${textMutedOnSurfaceMuted}`}
      {...facts.attributes}
    >
      <span className="flex min-w-0 items-center gap-x-2 whitespace-nowrap @max-ask-block-line:contents">
        <span className="flex min-w-0 items-baseline gap-x-2 @max-ask-block-line:contents">
          <span className="flex shrink-0 items-baseline gap-x-2 @max-ask-block-line:flex-1 @max-ask-block-line:flex-wrap @max-ask-block-line:gap-y-1 @max-ask-block-line:self-center">
            {facts.urgencyPill}
            {leading}
            {facts.stateLabel === null ? null : labelBox === undefined ? (
              <span className={labelClass} {...facts.stateLabel.attributes}>
                {facts.stateLabel.words}
              </span>
            ) : (
              // Inside an Inbox result the label is a timed body of its own, built again for each
              // generation and each wording: the block's question is the editor's content, and its
              // footer may draw no option.
              <InboxOpenTextBox
                attributes={{ ...facts.stateLabel.attributes, [INBOX_OPEN_BODY_ATTRIBUTE]: "" }}
                className={labelClass}
                identifier={labelBox}
                shows={[facts.stateLabel.words]}
              >
                {facts.stateLabel.words}
              </InboxOpenTextBox>
            )}
          </span>
          {!facts.provenance || author === undefined ? null : (
            <span
              className="flex min-w-0 items-baseline gap-x-2 @max-ask-block-line:order-1 @max-ask-block-line:basis-full"
              data-dispatch-ask-asked=""
            >
              {asker === undefined ? (
                <span className="shrink-0">{ASK_RECORD_WORDS.asked}</span>
              ) : (
                <>
                  <CutByline
                    actor={author}
                    className="truncate min-w-0"
                    cuts={cutsName}
                    ink={CUT_LINE_INK_MUTED_STRONG}
                    keepsName
                    title={asker.title}
                    words={`${ASK_LINE_WORDS.asked_by} `}
                  />
                  <Dot />
                </>
              )}
              <span className="shrink-0">{facts.askedAt}</span>
            </span>
          )}
        </span>
        {copy}
      </span>
      {trailing}
      {failureLine}
    </header>
  );
}

/** The classes of a failed copy's line (`useCopyControl`): as wide as the header at most, its
 *  words breaking anywhere, the reference among them, and out of the layout while empty. */
const FAILURE_LINE = "text-xs whitespace-normal [overflow-wrap:anywhere] empty:hidden";

/**
 * A place's copy control (`copy`, with `className` on its button) and the line it draws a failed
 * copy's words on (`failureLine`), which the place puts on a line of its own under its first
 * line with `place`'s classes; both are nothing where the header draws no copy control. The
 * control draws the words in that line's element once it is on the page (`CopyButton`'s
 * `failureIn`). The words print the whole reference, which does not fit on the first line beside
 * the label and the copy control. The line is empty, and takes no room, until a copy fails; the
 * reference in it stays selectable text (`CopyButton`'s `select-all`). A copy that succeeds is
 * confirmed in the control's own box (`copiedMark`: a check mark, with "Copied" as its status for
 * a screen reader), so a press changes no line of the header and moves none of its parts: a word
 * beside the control would take width from who asked and when, and the header would change its
 * lines while the word shows.
 */
function useCopyControl(
  facts: AskHeaderFacts,
  className: string,
  place: string
): { copy: ReactNode; failureLine: ReactNode } {
  const [failureIn, setFailureIn] = useState<HTMLDivElement | null>(null);
  const copy = facts.copy(className, failureIn);
  return {
    copy,
    failureLine:
      copy === null ? null : (
        <div className={`${FAILURE_LINE} ${place}`} data-ask-copy-failure="" ref={setFailureIn} />
      ),
  };
}

/** What clips the start of a line container's own lines: its left edge, 2 px out so a focus ring
 *  there is still drawn, and nothing on its other three sides. A part that starts one of its
 *  lines draws its separator (`SEPARATOR`) further left than that, so the separator is cut away
 *  and no line starts on a bare dot. Lengths in px, which `e2e/ask-header-geometry.ts` reads as
 *  the clip it is. */
const CLIPPED_START = "[clip-path:inset(-64px_-64px_-64px_-2px)]";

/** The dot that separates a part from the part before it, drawn by the later part as its first
 *  child: a 0.25rem box, its dot centred in it, pulled into the 0.75rem gap before the part and
 *  taking no width of its own, so the gap reads "word · word" as a dot between two 0.25rem
 *  spaces did. The gap is one that is gone where the part starts a line - a flex line's
 *  `gap-x-3` - so there the dot stands outside the line's start, where the line's container
 *  clips it (`CLIPPED_START`): a line never starts on a dot, and a part that moves to a line of
 *  its own takes its dot with it rather than leaving it at the end of the line above. */
const SEPARATOR = "-ml-2 mr-1 w-1 shrink-0 text-center";

/** Words on one line of their own text's height, centred on the copy control's height
 *  (`--copy-box`). */
const LINE_WORDS = "leading-6 my-[calc((var(--copy-box)_-_1.5rem)/2)]";

/** The kind's first text line, centred on the copy control's height. */
const LEADING_WORDS = "leading-6 mt-[calc((var(--copy-box)_-_1.5rem)/2)]";

/** The gap between the kind and who asked on the wide line: the kind's own margin there (`LED`),
 *  which the line's sizes read off a box of their own that wears this class too (`WIDE_GAP`),
 *  so both stay one length whichever layout the line has. */
const KIND_GAP = "@min-[32rem]/ask-body:mr-3";

/** The box of the line's sizes that wears the kind's gap (`KIND_GAP`), laid out only from 32rem
 *  of ask body, where the line has a layout to choose (`useCardLineFit`). */
const WIDE_GAP = `hidden @min-[32rem]/ask-body:block ${KIND_GAP}`;

/** The badge's wrapper after the time, which every state's size stands in too
 *  (`RewriteBadgeSizes`): a box of the copy control's height, the badge centred in it. */
const BADGE_BOX = "ml-1 flex h-(--copy-box) shrink-0 items-center";

/** Inside `NoTooltips`, the cell after the time that holds every state's size
 *  (`RewriteBadgeSizes`) and the badge's wrapper over one another: as wide as the widest state
 *  whichever shows, or none, so the time's line breaks as if the widest state were drawn. */
const BADGE_ROOM = "grid *:col-start-1 *:row-start-1";

/** The line's sizes (`useCardLineFit`): drawn nowhere, out of the line's flow, as wide as the
 *  line's end and of no height, and laid out at every width, since below 32rem of ask body too
 *  the widest badge state decides whether the time and the badge take a line of their own. */
const LINE_SIZES = "pointer-events-none invisible absolute inset-x-0 top-0 h-0 overflow-hidden";

/** A part's cached narrow rows, then those rows with overrides from 32rem of ask body.
 *  Slot 0 keeps the rows where the measured wide line cannot fit (`useCardLineFit`). */
type LinePart = readonly [rows: string, responsive: string];

function linePart(rows: string, wide: string): LinePart {
  return [rows, `${rows} ${wide}`];
}

/** Who asked and when in the narrow rows: the grid's whole second row, as tall as what it
 *  holds. Each of its parts is the copy control's height, so the row is one such line, or two
 *  where the time and the badge take a line of their own (`useCardLineFit`'s `split`); inside
 *  `NoTooltips` a name or a time that wraps adds the lines it takes. */
const NARROW_ASKED = "col-span-full row-start-2 w-full max-w-none";
const NARROW_END = "relative grid basis-full grid-cols-[minmax(0,1fr)_auto]";
const NARROW_LABEL = "col-start-2 row-start-1 min-h-(--copy-box)";

/** A header led by the kind: kind and label/copy on the first narrow row, provenance on the
 *  second. From 32rem, where the measured line fits, kind and label/copy room float beside
 *  provenance. Only this layout draws the kind, its room and provenance's leading dot. */
const LED = {
  asked: linePart(NARROW_ASKED, "@min-[32rem]/ask-body:w-auto @min-[32rem]/ask-body:min-w-min"),
  askedTips: linePart(
    "",
    "@min-[32rem]/ask-body:max-w-max @min-[32rem]/ask-body:grow @min-[32rem]/ask-body:basis-[min-content]"
  ),
  asker: linePart("grow basis-[min-content]", ""),
  end: linePart(NARROW_END, "@min-[32rem]/ask-body:block"),
  hidden: linePart("hidden", "@min-[32rem]/ask-body:inline"),
  kind: linePart(
    "col-start-1 row-start-1 self-start",
    `@min-[32rem]/ask-body:float-left ${KIND_GAP} @min-[32rem]/ask-body:mb-[calc((var(--copy-box)_-_1.5rem)/2)]`
  ),
  label: linePart(
    NARROW_LABEL,
    "@min-[32rem]/ask-body:absolute @min-[32rem]/ask-body:top-0 @min-[32rem]/ask-body:right-0 @min-[32rem]/ask-body:min-h-0"
  ),
  // Clipped only on the wide line: below 32rem the wrapper is `contents`, with no box of its
  // own, so it takes no clip (the header reader applies a clip to the element's own box).
  left: linePart(
    "contents",
    `${CLIPPED_START} @max-[32rem]/ask-body:[clip-path:none] @min-[32rem]/ask-body:flow-root`
  ),
  room: linePart("hidden", "@min-[32rem]/ask-body:flex"),
} as const satisfies Record<string, LinePart>;

/** A decision block's card has no kind. It keeps the same narrow rows, with only state/copy
 *  on the first. From 32rem, where the measured line fits, provenance stays at the left and
 *  state/copy at the right of their shared line. Only this layout draws the state label's dot. */
const UNLED = {
  asked: linePart(NARROW_ASKED, "@min-[32rem]/ask-body:w-auto"),
  askedTips: LED.askedTips,
  asker: linePart(LED.asker[0], "@min-[32rem]/ask-body:grow-0 @min-[32rem]/ask-body:basis-auto"),
  end: linePart(`${NARROW_END} items-start gap-x-1`, "@min-[32rem]/ask-body:flex"),
  label: linePart(`ml-auto ${NARROW_LABEL}`, "@min-[32rem]/ask-body:min-h-0"),
  labelDot: linePart("hidden", "@min-[32rem]/ask-body:contents"),
  // Clipped only on the wide line, as `LED.left` says.
  left: linePart(
    LED.left[0],
    `${CLIPPED_START} @max-[32rem]/ask-body:[clip-path:none] @min-[32rem]/ask-body:flex @min-[32rem]/ask-body:min-w-0 @min-[32rem]/ask-body:flex-wrap @min-[32rem]/ask-body:items-start @min-[32rem]/ask-body:gap-x-3`
  ),
} as const satisfies Record<string, LinePart>;

/**
 * The ask body's header groups, in reading order: the host's kind and optional approval/urgency
 * marks (`leading`), provenance (who asked, time, optional rewrite badge), then the state label
 * and copy control. The question (`children`) follows across the row's whole width. A decision
 * block's frame already draws the kind and question, so its card omits them here.
 *
 * Below 32rem of the ask body's container (`@container/ask-body`), the kind and state/copy group
 * occupy the first line; provenance always occupies its own full-width line under them, including
 * before Rewrite. Each line is the copy control's height (`--copy-box`), but where a value wraps
 * inside `NoTooltips`.
 *
 * From 32rem, a line its host hands the rewrite badge (`badge`), which draws nothing before
 * Rewrite, is wide where it holds every part at once: the kind, who asked at its least width -
 * the name's floor, a session's state mark, host control, attribution and live link - the time,
 * the widest state of the rewrite badge with its margin (`RewriteBadgeSizes`), and the
 * label/copy group, each at the size the page draws it, touch floor included. The kind,
 * provenance and state/copy group then share the first line. Where the line cannot hold them
 * all, the header keeps the same narrow rows by leaving out `LED`'s or `UNLED`'s wide overrides.
 * A line handed no badge - an approval request's - keeps the wide layout from 32rem, where
 * provenance moves below the floats if its least width does not fit beside them.
 *
 * On every body, where the width provenance has cannot hold who asked - at its least outside
 * `NoTooltips`, whole inside it - the time and the widest badge state, the time and the badge
 * take the next line together, under who asked, in every state (`useCardLineFit`'s `split`), so
 * no badge state stands past the card's edge. The header makes each of these choices before any
 * badge shows, from sizes no badge state changes, and keeps it through every state of the badge:
 * which badge shows, if any, never chooses the layout (`useCardLineFit`).
 *
 * Outside `NoTooltips`, who asked and the time each stand on one line of the copy control's
 * height. The asker's name and a session's attribution truncate before the time or the badge
 * gives up width, the name with its whole text as its tooltip, and the time and the badge never
 * wrap or shrink: a badge that comes takes its width from the name, and the time may move along
 * its line. No room is held for a badge before it appears: only the choice of lines counts it.
 * The time says its short form below 32rem and its long form above, whichever layout the line
 * takes there. Truncated names and attribution keep their full accessible text.
 *
 * Inside `NoTooltips`, where no title gives back cut text, the asker's name, its attribution and
 * the time are values that wrap inside their own elements, whole, and the time keeps its long
 * form at every width. The time's line holds the widest badge state's room after the time
 * whether a badge shows or not (`BADGE_ROOM`), so those lines break as if it were drawn and no
 * badge state, nor the badge's wrapper taken out of the layout, moves them; the room paints
 * nothing.
 *
 * A session's host control, state mark and separate live link keep their own minimum widths.
 * The badge follows the time in a `--copy-box`-high wrapper (`BADGE_BOX`), centred in every
 * state and absent from layout while empty. Dots belong to the part after them (`SEPARATOR`);
 * provenance's leading dot is hidden on its own narrow line, the time's where the time starts a
 * line of its own, and the state label's where no kind precedes it.
 * Each word and dot keeps the host's text marks, and `data-quote-skip` excludes the header from
 * Quote reply selections.
 */
function CardAskHeader({
  agentNames = "live",
  ask,
  asker,
  badge,
  children,
  control,
  facts,
  leading,
  marks,
  tooltips,
}: PlaceProps): ReactNode {
  const agentText = useAgentText(ask?.author);
  const firstScreen = useTurnFirstScreen();
  const author = ask?.author;
  const session = author?.kind === "session" ? author : undefined;
  const dot = ownPart(marks, <Dot />);
  // A decision block's frame supplies the kind; its card still keeps the narrow provenance row.
  const leads = leading !== null && leading !== undefined;
  const fit = useCardLineFit({ badged: badge != null, led: leads, whole: !tooltips });
  const lines = leads ? LED : UNLED;
  const slot = fit.stacked ? 0 : 1;
  // The asker's name keeps its whole text in the DOM. Outside `NoTooltips` it is one line
  // clamped at its end, with the whole name as its title: the clamp's min-content width is its
  // text floor (`min-w-4`), where `truncate` would ask for the whole name, so the name gives up
  // width first without making the whole name its minimum. Inside it no title gives back what
  // a clamp cut, so the name is a value that breaks anywhere and wraps inside its own element.
  // Inside an Inbox result a live session's clamp is its name's text box (`box`), so Chromium
  // times the clamp's own paint and the name keeps the clamp, title and ellipsis it has elsewhere.
  const askerPart = `max-w-max ${lines.asker[slot]}`;
  const askerName = (name: ReactNode, part = "", box?: SessionNameBox) => {
    const className = tooltips
      ? `min-w-4 line-clamp-1 whitespace-normal text-start [overflow-wrap:anywhere] ${LINE_WORDS} ${part}`
      : `min-w-0 text-start [overflow-wrap:anywhere] ${LINE_WORDS}`;
    const title = tooltips ? (asker?.title ?? ASK_LINE_WORDS.asked) : undefined;
    return box === undefined ? (
      <span className={className} data-ask-asker-name="" title={title}>
        {name}
      </span>
    ) : (
      <InboxOpenTextBox
        attributes={{ "data-ask-asker-name": "", title }}
        className={className}
        {...box}
      >
        {name}
      </InboxOpenTextBox>
    );
  };
  // Outside `NoTooltips` a session's name stands in a box of its own, the copy control's height,
  // which gives live and cached controls the same flex sizing and sizes a live session's own
  // parts (`AgentName`'s root's children), so that root keeps the classes every form of it
  // draws: the host control keeps its content minimum and the live link its width, and the
  // attribution takes the name's one-line clamp, so its least width is a small text floor rather
  // than the whole suffix. Inside `NoTooltips`, where the name, its attribution and the time are
  // values that wrap, the name is the line's part itself.
  const sessionParts =
    "[&>[data-agent-name]>button]:min-w-min [&>[data-agent-name]>a]:shrink-0 [&>[data-agent-name]>[data-agent-attribution]]:min-w-3 [&>[data-agent-name]>[data-agent-attribution]]:line-clamp-1 [&>[data-agent-name]>[data-agent-attribution]]:whitespace-pre-wrap";
  const sessionName = (name: ReactNode) =>
    tooltips ? (
      <span className={`flex min-h-(--copy-box) items-center ${sessionParts} ${askerPart}`}>
        {name}
      </span>
    ) : (
      name
    );
  const named =
    author === undefined
      ? null
      : asker === undefined || control === undefined
        ? askerName(
            asker === undefined ? (
              ownWords(marks, ASK_LINE_WORDS.asked)
            ) : (
              <AskAgent actor={author} agentNames={agentNames} marks={marks} />
            ),
            askerPart
          )
        : session !== undefined && agentNames === "live"
          ? sessionName(
              // `whitespace-pre` keeps the space before an attribution suffix, which a flex item
              // would drop; inside `NoTooltips` `whitespace-pre-wrap` keeps it too, and lets the
              // name and its attribution wrap.
              <AgentName
                actor={session}
                className={`flex min-h-(--copy-box) min-w-0 items-center ${tooltips ? "whitespace-pre" : "whitespace-pre-wrap"}`}
                control={(name, box) => control(askerName(name, "", box))}
                kind="control"
              />
            )
          : sessionName(
              control(
                askerName(
                  session !== undefined ? (
                    authored(marks, agentText.label(session))
                  ) : (
                    <AskAgent actor={author} agentNames={agentNames} marks={marks} />
                  )
                )
              )
            );
  const label = facts.stateLabel;
  const labelled = label !== null || facts.provenance;
  // The copy control, which an ask with no route of its own does not draw (`itemRoute`): the
  // room the label and the copy control are drawn over keeps a box for it only where it is
  // drawn. A failed copy's words take a line of their own (`basis-full`) under the end's lines,
  // over the question's words where the row draws them: the row wraps at every width, and the
  // line is out of the layout while it is empty, so the row's other lines are the ones it draws
  // without them.
  const { copy, failureLine } = useCopyControl(facts, "shrink-0", "mt-1 basis-full");
  const labelBox = useInboxOpenElementTiming();
  const labelClass = `inline-block shrink-0 rounded-full px-1 text-xs leading-5 font-medium ${tooltips ? `${badgeLow.bg} ${badgeLow.text}` : ON_PAGE.state}`;
  return (
    <div className="flex flex-wrap" data-ask-card-row="" {...facts.attributes}>
      {/* Narrow grid rows keep kind/state/copy above provenance in every badge state. The left
          wrapper becomes `contents` without clipping so both groups use the full grid width;
          its clipping, wide floats and hidden label/copy room are the wide layout's (`LED`).
          DOM order stays kind, provenance, state/copy, then the question. */}
      <div
        className={`min-w-0 text-xs leading-(--copy-box) ${lines.end[slot]} ${tooltips ? `shrink-0 whitespace-nowrap ${textMutedOnSurface}` : ON_PAGE.quiet}`}
        data-ask-card-end=""
        data-quote-skip=""
        ref={fit.parts.end}
      >
        <span className={lines.left[slot]}>
          {leads && labelled ? (
            // The room the label and the copy control take at the right of the end's first line:
            // the same dot, the label's words in the label's own type and padding, and a box of
            // the copy control's width, as wide as what is drawn over it. The control confirms a
            // copy in its own box (`copiedMark`), so a press changes none of it. Its words are
            // CSS's, so it holds no text of its own to read or to find.
            <span
              aria-hidden="true"
              className={`invisible float-right ml-1 h-(--copy-box) items-center gap-x-1 ${LED.room[slot]}`}
              ref={fit.parts.room}
            >
              {label === null ? null : (
                <>
                  <span className="before:content-['·']" />
                  <span
                    className="px-1 font-medium before:content-[attr(data-label)]"
                    data-label={label.words}
                  />
                </>
              )}
              {copy === null ? null : <span className="w-(--copy-box)" />}
            </span>
          ) : null}
          {leads ? (
            <span
              className={`flex flex-wrap items-center gap-x-1 ${LEADING_WORDS} ${LED.kind[slot]}`}
              ref={fit.parts.kind}
            >
              {leading}
            </span>
          ) : null}
          {!facts.provenance || ask === undefined ? null : (
            <span
              className={`flex min-w-0 items-start ${lines.asked[slot]} ${tooltips ? lines.askedTips[slot] : ""}`}
              data-ask-card-asked=""
              ref={fit.parts.asked}
            >
              {leads ? <span className={`${SEPARATOR} ${LED.hidden[slot]}`}>{dot}</span> : null}
              {/* Who asked, then the time with the badge after it, on one line, or on two where
                  they do not fit it with the widest badge state (`fit.split`). Outside
                  `NoTooltips` one-line names and times are centred on each other, so their tops
                  stay fixed; inside it a name or a time that wraps keeps its first line at the
                  top. */}
              <span
                className={`flex min-w-0 grow gap-x-3 ${tooltips ? "items-center" : "items-start"} ${fit.split ? "flex-wrap" : ""} ${CLIPPED_START}`}
                ref={fit.parts.line}
              >
                {named}
                {/* The time and the badge never split. Outside `NoTooltips` they never wrap or
                    shrink, and the name and attribution give up width instead; inside it the
                    time is a value that wraps. On a line of their own they start it, so the dot
                    before them is taken out. */}
                <span
                  className={`flex items-start ${tooltips ? "shrink-0 whitespace-nowrap" : "min-w-0"} ${fit.split ? "basis-full" : ""}`}
                >
                  <span className={`${SEPARATOR} ${fit.split ? "hidden" : ""}`}>{dot}</span>
                  {/* A flex item, so the box that holds the time's text: in the Conversation
                      tab's first card, the tab's first screen. */}
                  {tooltips ? (
                    <Timestamp
                      at={ask.created_at}
                      className="shrink-0"
                      elementTiming={firstScreen.elementtiming}
                      shortUnder="ask-body"
                    />
                  ) : (
                    <Timestamp
                      at={ask.created_at}
                      className={LINE_WORDS}
                      elementTiming={firstScreen.elementtiming}
                    />
                  )}
                  {badge == null ? null : tooltips ? (
                    // A box of the copy control's height whatever the badge's state, its badge
                    // centred in it: Rewriting…'s 20 px pill and a pressable state's button, a
                    // 44 px tap target where the box is 44 px too (`styles.css`), both stand
                    // inside the line's height. The badge decides in its own render whether it
                    // draws (`RewriteBadge` draws nothing with no rewrite), so the box takes
                    // itself out of the layout while it holds nothing (`empty:hidden`) and a card
                    // with no badge keeps no room for one.
                    <span className={`${BADGE_BOX} empty:hidden`}>{badge}</span>
                  ) : (
                    // Inside `NoTooltips` the name and the time wrap rather than give up width, so
                    // the line holds the widest state's room after the time whether a badge shows
                    // or not (`BADGE_ROOM`): they break as if it were drawn, and the badge, or its
                    // wrapper taken out of the layout, moves neither. The room paints nothing.
                    <span className={BADGE_ROOM}>
                      <RewriteBadgeSizes box={BADGE_BOX} ref={fit.parts.sizes} />
                      <span className={`${BADGE_BOX} empty:hidden`}>{badge}</span>
                    </span>
                  )}
                </span>
              </span>
            </span>
          )}
        </span>
        {!labelled ? null : (
          <span
            className={`flex shrink-0 items-center gap-x-1 ${lines.label[slot]}`}
            ref={fit.parts.label}
          >
            {label === null ? null : (
              <>
                {leads ? (
                  dot
                ) : (
                  <span className={UNLED.labelDot[slot]} ref={fit.parts.dot}>
                    {dot}
                  </span>
                )}
                {labelBox === undefined ? (
                  <span className={labelClass} {...label.attributes}>
                    {label.words}
                  </span>
                ) : (
                  // Inside an Inbox result the label is a timed body of its own, built again for
                  // each generation and each wording: in its decision's block the card draws no
                  // question, and it may draw no option and no reply.
                  <InboxOpenTextBox
                    attributes={{ ...label.attributes, [INBOX_OPEN_BODY_ATTRIBUTE]: "" }}
                    className={labelClass}
                    identifier={labelBox}
                    shows={[label.words]}
                  >
                    {label.words}
                  </InboxOpenTextBox>
                )}
              </>
            )}
            {copy}
          </span>
        )}
        {!facts.provenance || ask === undefined || badge == null ? null : (
          // What the line's layout is chosen by (`useCardLineFit`), outside the badge's wrapper
          // so that whether a badge shows never chooses it: the line's end's width, the gap
          // after the kind, and, outside `NoTooltips`, every state of the badge in the wrapper
          // it shows in. Nothing here draws, holds text or takes a press.
          <span aria-hidden="true" className={LINE_SIZES} ref={fit.parts.strip}>
            <span className={WIDE_GAP} ref={fit.parts.gap} />
            {tooltips ? <RewriteBadgeSizes box={BADGE_BOX} ref={fit.parts.sizes} /> : null}
          </span>
        )}
      </div>
      {failureLine}
      {children}
    </div>
  );
}

/** The dot between two parts of a record's sentence ("alice · Asked …", "… · Answered by …"),
 *  held to the words on both sides of it by no-break spaces: the sentence wraps as text does,
 *  at any other space, and so never starts or ends a line on a bare dot. Inside the document's
 *  editor, which is editable content, WebKit breaks a line at a no-break space as it does at a
 *  space, and the decision block's record started and ended lines on the dot there; its
 *  `-webkit-nbsp-mode: normal` keeps the spaces unbreakable. No other engine reads that
 *  property, and none breaks at a no-break space. */
export const RECORD_DOT = <span className="[-webkit-nbsp-mode:normal]">{"\u00a0·\u00a0"}</span>;

/** The answered and resolved records (`AskCompletionCard`): one sentence of provenance, in the
 *  tone of the record it stands in (`lineTone`), with the copy control at the end of its first
 *  line. The sentence wraps as text does, in a box of its own beside the control, so the control
 *  stays on the label's line at every width rather than following the time onto whichever line
 *  the time wraps to; its dots stay with the words beside them (`RECORD_DOT`). */
function RecordAskHeader({
  agentNames = "live",
  ask,
  asker,
  children,
  facts,
  inBlock = false,
  labelTone = `${badgeLow.bg} ${badgeLow.text}`,
  lineTone = textMutedOnSurface,
  palette = "main",
  place,
  trailing,
}: PlaceProps): ReactNode {
  const author = ask?.author;
  const firstScreen = useTurnFirstScreen();
  const labelBox = useInboxOpenElementTiming();
  const labelClass = `inline-block rounded-full px-2.5 py-1 text-xs font-medium ${labelTone}`;
  // A failed copy's words take a line of their own under the record's sentence.
  const { copy, failureLine } = useCopyControl(facts, "shrink-0", "mt-1");
  return (
    <div {...facts.attributes}>
      {facts.notch}
      {ask === undefined ? null : (
        <AskAnchorHeader
          ask={ask}
          inBlock={inBlock}
          palette={palette}
          tone={place === "answered" ? "success" : "surface"}
        />
      )}
      {children}
      <div className={`mt-2 flex items-start gap-x-1.5 text-xs ${lineTone}`} data-ask-record-row="">
        <span className="min-w-0 [&>[data-ask-state-label]]:mr-1.5" {...firstScreen}>
          {facts.stateLabel === null ? null : labelBox === undefined ? (
            <span className={labelClass} {...facts.stateLabel.attributes}>
              {facts.stateLabel.words}
            </span>
          ) : (
            // Inside an Inbox result the label is the record's timed part: a box of its own that
            // holds no link or control, built again for each generation and each wording.
            <InboxOpenTextBox
              attributes={facts.stateLabel.attributes}
              className={labelClass}
              identifier={labelBox}
              shows={[facts.stateLabel.words]}
            >
              {facts.stateLabel.words}
            </InboxOpenTextBox>
          )}
          {!facts.provenance || author === undefined ? null : (
            <>
              {asker === undefined ? null : (
                <>
                  <AskAgent actor={author} agentNames={agentNames} inline />
                  {RECORD_DOT}
                </>
              )}
              {`${ASK_RECORD_WORDS.asked} `}
              {facts.askedAt}
            </>
          )}
          {trailing}
        </span>
        {copy}
      </div>
      {failureLine}
    </div>
  );
}
