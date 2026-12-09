import { type ReactNode, useState } from "react";

import type { Ask, AskResolution, AskUrgency } from "../../api/types";
import { Dot } from "../../components/RowMarks";
import { TruncatedText } from "../../components/TruncatedText";
import { useTooltips } from "../../components/tooltips";
import { UrgencyWord } from "../../components/UrgencyWord";
import { badgeLow, pageLabelChip } from "../../theme/classes";
import { badgeBlocking, textMutedOnSurfaceMuted } from "../../theme/shell-classes";
import { AgentName, useAgentText } from "../refs/AgentName";
import { askResolutionBadge } from "../refs/actor";
import { CopyRefButton } from "../refs/CopyRefButton";
import { buildDispatchReference, type DocumentOwner, itemRoute } from "../refs/routes";
import { Timestamp } from "../refs/Timestamp";
import { ASK_CARD_WORDS, ASK_LINE_WORDS, ASK_RECORD_WORDS } from "./ask-body-words";

/** What a decision block's own attributes say about its ask (`askBlockFacts`): what a block with
 *  no ask row - a past version, a block copied from another document - has to draw from. */
export interface AskHeaderBlock {
  /** The block cannot be answered as written, so its urgency mark gives way to `Malformed`. */
  readonly malformed: boolean;
  readonly state: string;
  readonly urgency: AskUrgency;
}

export interface AskHeaderProps {
  /** The indexed ask row. A decision block drawn from a past version, or copied from another
   *  document, has none and shows only the fields its own attributes hold. */
  ask?: Ask;
  /** What the hosting decision block's own attributes say. */
  block?: AskHeaderBlock;
  /** The decision block hosts an ask card of its own, whose byline names who asked and when,
   *  under this header and above the question (`doc/AskBlockCard.tsx`); the block's own header
   *  then draws neither. It draws the state label and the copy control (or the "⋯" menu that
   *  holds it) either way: the card a block hosts draws no head of its own. */
  carded?: boolean;
  /** The host's own part at the head of the line: the block's Decision. */
  leading?: ReactNode;
  /** The "⋯" menu the header draws in its copy control's place: a question inside a block is
   *  hosted by a card with no frame head of its own, so the menu that holds the session's copy
   *  handles stands here (`doc/AskBlockCard.tsx`; the design's Part 2, 9.3 row 12 and 9.4). */
  more?: ReactNode;
  /** The project document that owns an ask with no issue, so the header can name the ask's
   *  `dispatch://` reference (only Inbox rows carry `document` themselves). */
  owner?: DocumentOwner;
  /** The host's own end of the line: the block's "Answered by" and `Copied from`. */
  trailing?: ReactNode;
}

const PILL_CLASS = "rounded-full px-2 py-0.5 text-[10px] font-semibold tracking-wide uppercase";

/**
 * The colour the header draws inside `NoTooltips` (`components/tooltips.tsx`), the new issue
 * page's, by the role `main`'s colour has: the state label is the page's label chip.
 *
 * It stands in this table, not beside `main`'s classes, because `theme/text-on-background.test.ts`
 * pairs each text class with the nearest enclosing ground of the same file across both branches
 * of a ternary: a page colour written beside `main`'s would pair `main`'s words with the page's
 * paper and the page's words with `main`'s card.
 */
const ON_PAGE = {
  state: pageLabelChip,
} as const;

/** The asker's name, as the one naming rule spells it, and the tooltip the host puts on it. */
interface AskHeaderAsker {
  readonly label: string;
  readonly title: string;
}

/**
 * A decision block's own portalled header (`features/doc/AskBlockCard.tsx`): its urgency, who
 * asked, when, the control that copies its `dispatch://` reference, and the label naming where
 * the ask stands. The block stands in the document it quotes, so the header draws no anchor, and
 * the editor holds the question, so the header is all the block draws of its own. The parts that
 * are the block's alone - its `Decision`, "Answered by" and `Copied from` - come in through
 * `leading` and `trailing`.
 *
 * The state label is drawn as text, and its words are one function of where the ask stands
 * (`askStateLabel`): `Open`, `Answered`, and for a resolved ask the word naming how it was
 * resolved. A decision block reads its own attributes, which hold a state and no resolution,
 * and it draws the label itself even where its footer draws a card: the card a block hosts
 * draws no head of its own (`inbox/AskCard.tsx`, `AskFrameHead`), since the block's frame stands
 * over it, so the block's header is the one place that can name the state. A malformed block,
 * whose state cannot be read, draws none.
 * `data-ask-state` carries the state beside `data-ask-urgency`, `data-ask-asker`, `data-ask-at`
 * and `data-ask-copy`: the fields the browser rows read, with the label's own text. A field the
 * header does not hold carries no attribute at all.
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
  const agentText = useAgentText();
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
 * The facts the header draws from the ask and the block, computed once: the attributes one
 * browser row reads, the copy control, the urgency mark, the state label and the time it was
 * asked. Pure, and the only place that derives the attributes, the copy control and the state
 * label from `carded` and the block's own fields.
 */
interface AskHeaderFacts {
  readonly askedAt: ReactNode;
  readonly attributes: Record<string, string>;
  /** The copy control, or nothing where this header draws none, with the class the header puts
   *  on its button (`CopyRefButton`'s own `className`) to stand it where its layout needs it,
   *  and the header's line for a failed copy's words (`useCopyControl`). */
  readonly copy: (className: string, failureIn: Element | null) => ReactNode;
  /** Whether this header draws who asked and when: a carded decision block's card names both in
   *  its byline, under this header, so the block's own header then draws neither. */
  readonly provenance: boolean;
  /** The state label's words and its attributes, which the header draws in a span of its own
   *  classes, or null where this header draws no label. */
  readonly stateLabel: {
    readonly attributes: Record<string, string>;
    readonly words: string;
  } | null;
  readonly urgencyPill: ReactNode;
}

function askHeaderFacts(
  { ask, block, carded = false, owner }: AskHeaderProps,
  asker: AskHeaderAsker | undefined
): AskHeaderFacts {
  // The reference stands in the header in every state. The card the block's footer hosts draws
  // no head of its own inside a block (`inbox/AskCard.tsx`; the design's Part 2, 9.6: the
  // block's frame draws the kind and the question), and the card's head is where the copy
  // control and the state word otherwise are, so a carded block keeps both here: the control
  // below, and the label `stateLabel` draws for every block that is not malformed.
  const reference = ask === undefined ? undefined : itemRoute("ask", ask, owner);
  const urgency = block?.urgency ?? ask?.urgency;
  const state = block?.state ?? ask?.state;
  const provenance = ask !== undefined && !carded;

  const attributes: Record<string, string> = { "data-ask-header": "" };
  if (urgency !== undefined) attributes["data-ask-urgency"] = urgency;
  if (state !== undefined) attributes["data-ask-state"] = state;
  if (provenance && ask !== undefined) attributes["data-ask-at"] = ask.created_at;
  if (asker !== undefined) attributes["data-ask-asker"] = asker.label;
  if (reference !== undefined) attributes["data-ask-copy"] = buildDispatchReference(reference);

  // The urgency as the word the card's head draws (`components/UrgencyWord.tsx`, its `card`
  // place): 12 px, weight 600, in its own tone, with no fill behind it. A filled, 10 px,
  // upper-case pill said the kind by colour and drew a type size off the design language's scale
  // (the design's Part 2, 9.4; Part 5, 21.2 rules 7 and 8; step 9's review, fix 26).
  const urgencyPill =
    block === undefined ? null : block.malformed ? (
      <span className={`${PILL_CLASS} ${badgeBlocking.bg} ${badgeBlocking.text}`}>
        {ASK_LINE_WORDS.malformed}
      </span>
    ) : (
      // The urgency word in the ink the card's head gives it (`components/UrgencyWord.tsx`, its
      // `card` place): red for Blocking, the ink for High, and the quiet grey for Medium and
      // Low. Drawn in the Medium badge's blue it said a kind by colour, which is blue's own
      // job nowhere but links, focus, the selected item and the unread dot
      // (`doc-block-ask-linux1622-1440x900.png`; the design's Part 5, 21.2 rule 7). The span
      // keeps the handle the rows read the block's urgency by.
      <span className="inline-flex" data-dispatch-ask-pill={block.urgency}>
        <UrgencyWord place="card" urgency={block.urgency} />
      </span>
    );
  // A block reads its own attributes alone, so a later withdrawal never shows on a saved version;
  // a header with no block reads the ask row, whose resolution names how a resolved ask ended.
  const resolution = block === undefined ? ask?.resolution : undefined;
  const labelAttributes: Record<string, string> = { "data-ask-state-label": "" };
  // The handle the rows that read how an ask ended have always found its badge by.
  if (state === "resolved" && resolution !== undefined) {
    labelAttributes["data-testid"] = "ask-resolution-badge";
  }
  const stateLabel =
    state === undefined || block?.malformed === true
      ? null
      : {
          attributes: labelAttributes,
          words: askStateLabel(state, resolution),
        };

  return {
    askedAt: ask === undefined ? null : <Timestamp at={ask.created_at} />,
    attributes,
    copy: (className, failureIn) =>
      reference === undefined ? null : (
        <CopyRefButton
          className={className}
          copiedMark={true}
          failureIn={failureIn}
          route={reference}
        />
      ),
    provenance,
    stateLabel,
    urgencyPill,
  };
}

type BlockAskHeaderProps = AskHeaderProps & {
  asker: AskHeaderAsker | undefined;
  facts: AskHeaderFacts;
  /** False inside `NoTooltips` (`components/tooltips.tsx`). */
  tooltips: boolean;
};

function DrawnAskHeader(props: AskHeaderProps & { asker: AskHeaderAsker | undefined }): ReactNode {
  const tooltips = useTooltips();
  const facts = askHeaderFacts(props, props.asker);
  return <BlockAskHeader {...props} facts={facts} tooltips={tooltips} />;
}

/** A decision block's own portalled header, with nothing of its own between the anchor and the
 *  provenance - the editor holds the question. Its layout is chosen by the header's own width
 *  (`@container`), not the viewport's: one block stands in a document's column and in the
 *  Inbox's reading pane, which a reader can narrow to 30% of its two columns at a desktop
 *  width. From 36rem of header (`ask-block-line`, named in `styles.css`'s `@theme`) it is the
 *  one wrapping row it was before it drew a label: the urgency, the block's `Decision`, the
 *  state label, who asked and when, and the copy control stand in one line that never wraps -
 *  the asker's name truncates, with the whole name in its tooltip - and the host's "Answered
 *  by" (`AskBlockCard`) follows on that row where the line's whole content fits beside it, the
 *  asker's whole name included, and on the next where it does not: the line takes its own width
 *  as its basis (`flex-auto`), so "Answered by" never takes the room the name needs. From a zero
 *  basis the line gave it that room, and from 36rem to 40rem of header the name was cut to
 *  nothing and the time drawn over the "⋯" menu (`e2e/ask-header-sweep.e2e.ts`, a closed
 *  issue's answered block). Only the name gives up width, so a narrower line would cut it to
 *  nothing, then draw the time over the copy control and push the control out of the header.
 *  Below 36rem the line gives way to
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
function BlockAskHeader({
  ask,
  asker,
  facts,
  leading,
  more,
  tooltips,
  trailing,
}: BlockAskHeaderProps): ReactNode {
  const author = ask?.author;
  // A failed copy's words take the header's last row, under "Answered by" too. They are the
  // header's own copy control's; the menu's control prints a failed copy inside the menu, as
  // the card's head does.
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
      <span className="flex min-w-0 flex-auto items-center gap-x-2 whitespace-nowrap @max-ask-block-line:contents">
        <span className="flex min-w-0 items-baseline gap-x-2 @max-ask-block-line:contents">
          <span className="flex shrink-0 items-baseline gap-x-2 @max-ask-block-line:flex-1 @max-ask-block-line:flex-wrap @max-ask-block-line:gap-y-1 @max-ask-block-line:self-center">
            {facts.urgencyPill}
            {leading}
            {facts.stateLabel === null ? null : (
              <span
                // The state is a word, not a filled pill: one filled badge stands on a page,
                // the issue's status, and a grey fill behind "Open" read as a second
                // (`doc-block-ask-linux1622-1440x900.png`; the design's Part 5, 21.2 rule 8).
                className={`inline-block text-xs font-medium ${tooltips ? badgeLow.text : ON_PAGE.state}`}
                {...facts.stateLabel.attributes}
              >
                {facts.stateLabel.words}
              </span>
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
                  <TruncatedText className="min-w-0" title={asker.title}>
                    {`${ASK_LINE_WORDS.asked_by} `}
                    <AgentName actor={author} inline unnamedAs={ASK_CARD_WORDS.unnamed_agent} />
                  </TruncatedText>
                  <Dot />
                </>
              )}
              <span className="shrink-0">{facts.askedAt}</span>
            </span>
          )}
        </span>
        {/* The "⋯" menu, which holds Copy reference and the asking session's copy handles, in
            the copy icon's own place: the design's Part 2, 9.4 takes away "the copy icon on a
            line of its own" and gives the menu the handles, so the header keeps one control and
            the rows it had (`doc/AskBlockCard.tsx`'s `BlockAskMore`; INFRA-6758's architect,
            2026-12-03). A header with no menu - a block drawn from a version or copied from
            another document, which has no ask row - keeps the copy control itself. */}
        {more === undefined ? (
          copy
        ) : (
          <span className="flex shrink-0 @min-ask-block-line:ml-auto">{more}</span>
        )}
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
 * The header's copy control (`copy`, with `className` on its button) and the line it draws a
 * failed copy's words on (`failureLine`), which the header puts on a line of its own with
 * `lineClassName`; both are nothing where the header draws no copy control. The control draws
 * the words in that line's element once it is on the page (`CopyButton`'s `failureIn`). The
 * words print the whole reference, which does not fit on the first line beside the label and
 * the copy control. The line is empty, and takes no room, until a copy fails; the reference in
 * it stays selectable text (`CopyButton`'s `select-all`). A copy that succeeds is confirmed in
 * the control's own box (`copiedMark`: a check mark, with "Copied" as its status for a screen
 * reader), so a press changes no line of the header and moves none of its parts: a word beside
 * the control would take width from who asked and when, and the header would change its lines
 * while the word shows.
 */
function useCopyControl(
  facts: AskHeaderFacts,
  className: string,
  lineClassName: string
): { copy: ReactNode; failureLine: ReactNode } {
  const [failureIn, setFailureIn] = useState<HTMLDivElement | null>(null);
  const copy = facts.copy(className, failureIn);
  return {
    copy,
    failureLine:
      copy === null ? null : (
        <div
          className={`${FAILURE_LINE} ${lineClassName}`}
          data-ask-copy-failure=""
          ref={setFailureIn}
        />
      ),
  };
}

/** The dot between who answered a decision block and when ("Answered by bob · 2 hours ago",
 *  `doc/AskBlockCard.tsx`), held to the words on both sides of it by no-break spaces: the line
 *  wraps as text does, at any other space, and so never starts or ends a line on a bare dot.
 *  Inside the document's editor, which is editable content, WebKit breaks a line at a no-break
 *  space as it does at a space, and the decision block's line started and ended on the dot
 *  there; its `-webkit-nbsp-mode: normal` keeps the spaces unbreakable. No other engine reads
 *  that property, and none breaks at a no-break space. */
export const RECORD_DOT = <span className="[-webkit-nbsp-mode:normal]">{"\u00a0·\u00a0"}</span>;
