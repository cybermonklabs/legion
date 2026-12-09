import { type ReactNode, useLayoutEffect, useState } from "react";
import { createPortal } from "react-dom";
import { Link } from "react-router-dom";

import type { Ask } from "../../api/types";
import { textPrimaryOnSurface } from "../../theme/classes";
import { dangerText, textMutedOnSurfaceMuted } from "../../theme/shell-classes";
import { AskCompletionCard } from "../ask-body/AskCompletionCard";
import { AskHeader, RECORD_DOT } from "../ask-body/AskHeader";
import { AskOptionList } from "../ask-body/AskOptionList";
import { ASK_KIND_WORDS } from "../ask-body/ask-body-words";
import type { AskAnswered } from "../ask-body/ask-writes";
import { AskCard } from "../inbox/AskCard";
import { AskMoreMenu, KindMark, sessionHandles } from "../inbox/AskFrameHead";
import { useControlName } from "../inbox/useControlName";
import { blockFragment } from "../refs/block-reference";
import {
  type DocumentOwner,
  itemRoute,
  parseNodeReference,
  referenceHref,
  shortForm,
} from "../refs/routes";
import { Timestamp } from "../refs/Timestamp";
import { textSourceOf } from "../refs/text-references";
import {
  type AskBlockFacts,
  type AskBlockHost,
  askBlockFacts,
  type ServedAsk,
} from "./typed-block-drawing";

export interface AskBlockCardProps {
  /** The indexed ask row for this block, once the server has created it. */
  ask: Ask | undefined;
  /** The block stands in text no server reads - a comment, ask or message body - so nothing
   *  ever activates it: a malformed one is not told to fix its text to re-activate. */
  detached?: boolean;
  host: AskBlockHost;
  /** Whether the block stands in a body a reader reads - a comment, an ask or a message - where
   *  no answer can be given at all, so the card says so. Every caller says which it is: a
   *  document surface draws the same block without that line, a preview of a document among
   *  them. */
  inBody: boolean;
  /** Called once the server has recorded the reader's answer from this block. */
  onAnswered?: AskAnswered;
  /** The project document holding the block, for an ask that has no issue to be referenced
   *  under; an issue document's asks carry their `issue_key`. */
  owner: DocumentOwner | undefined;
  readOnly: boolean;
  /** Whether a resolved block whose indexed ask row is resolved too shows the row's resolution
   *  record: the current document of a closed issue, whose close withdrew the ask. A saved
   *  version reads its own attributes only, so a later withdrawal never appears on it. */
  rowResolution: boolean;
  /** The server's read of the ask the block shows, keyed by its block id: its own ask, or a
   *  copy's source, the ask of the owner's asks the live text names as its source
   *  (`servedAskOfBlock`), or, for a copy whose source they do not list, what the live text
   *  answers for the block in its asks (`liveAskOf`). The block's state, answer, answerer, time
   *  and a copy's source are read from it, since the answer is held on the ask alone; without it
   *  the block's own attributes are read, as a text body and a version that holds them carry
   *  them, and a block that records no state reads as open. */
  served?: ServedAsk;
}

/** The decision block's host for the one ask card every surface shares. It portals into the
 * node view's two slots (see `AskBlockView`): the header names the block type and urgency; the
 * footer is the Inbox's `AskCard` — the exchange, and the composer or the recorded outcome —
 * once the server has indexed the block into an ask row and the surface is live, and that card's
 * byline, who asked and when, stands in the header under its line, above the question, as the
 * first line stands above the question on every other surface (root R42). Until then, and on a
 * read-only surface (closed issue, version view), the block reads its own attributes: the
 * options with the chosen ones ticked and the note, and the header names who asked and when and
 * who answered. The one exception is `rowResolution`: there a block whose attribute and ask row
 * are both resolved shows the row's resolution record, with no composer, under the header that
 * names who asked and when above the question, as a read-only block's does; the record under the
 * question says how it ended and names no asker of its own. A block copied from another
 * document's ask has no ask of its own: it shows its source's state, and the header links to the
 * document where that ask is answered. Under all of that, a block standing in a body a reader
 * reads (`inBody`) draws one line: the question is text, and it must be opened as an ask before
 * anyone can answer it. The question itself is the editor's content, so no part of this card
 * repeats it. */
export function AskBlockCard({
  ask,
  detached = false,
  host,
  inBody,
  onAnswered,
  owner,
  readOnly,
  rowResolution,
  served,
}: AskBlockCardProps): ReactNode {
  const facts = askBlockFacts(host.node, served);
  // The frame's state stamp (`data-dispatch-ask-state`) is what the document's styles read to keep
  // the source option list folded under the caret once the decision is no longer open. The node
  // view stamps the block's own `state` at every redraw of the shell (`applyAskBlockShell`), and
  // the block no longer records an answer, so the card stamps the state it shows over it: the
  // server's read of the ask where it holds one. A new host comes with each redraw, so the stamp
  // follows it.
  useLayoutEffect(() => {
    host.header.parentElement?.setAttribute("data-dispatch-ask-state", facts.state);
  }, [host, facts.state]);
  const malformed = facts.malformedReason !== undefined;
  const answered = facts.state === "answered";
  const hosted = !malformed && !readOnly && ask !== undefined;
  const resolvedRow =
    !malformed && rowResolution && facts.state === "resolved" && ask?.state === "resolved"
      ? ask
      : undefined;
  // Only a hosted card names who asked, in its byline, which stands in the header's own slot
  // under its line (`bylineIn`), above the question; so the header then draws neither who asked
  // nor when (`carded`). A resolved row's record is no such card: the header names who asked and
  // when above the question, and the record draws no asker of its own under it (`sourceLine`).
  const [bylineIn, setBylineIn] = useState<HTMLElement | null>(null);
  return (
    <>
      {createPortal(
        <>
          <AskHeader
            ask={ask}
            block={{ malformed, state: facts.state, urgency: facts.urgency }}
            carded={hosted}
            leading={
              /* The kind with its mark, as every other head draws it: "◆ Decision" (the
                 design's Part 2, 9.2 row 1; Part 5, 21.2 rules 1 and 7). Drawn as a bare word
                 it stood off the head's 28 px indent and said its kind by nothing but the
                 word (`doc-block-ask-linux1622-1440x900.png`). The word gives the pair its
                 baseline (`self-baseline`), so on the header's one line it stands level with
                 who asked and when: from the mark's 12 px glyph, at a 20 px default font the
                 words beside it stood 2 px above "Decision" (`e2e/ask-header-sweep.e2e.ts`, a
                 closed issue's answered block at 36rem). */
              <span className="inline-flex items-center gap-2">
                <KindMark kind="decision" />
                <strong className={`self-baseline ${textPrimaryOnSurface}`}>
                  {ASK_KIND_WORDS.decision}
                </strong>
              </span>
            }
            more={ask === undefined ? undefined : <BlockAskMore ask={ask} owner={owner} />}
            owner={owner}
            trailing={
              <>
                {!hosted && answered ? (
                  // From 36rem of header it follows the header's first line where it fits and
                  // takes the next row where it does not; below 36rem it is a row of its own,
                  // under who asked and when (`BlockAskHeader`). Its words wrap as text does, the
                  // dot held to the words beside it (`RECORD_DOT`), so no line of it starts or
                  // ends on a bare dot.
                  <span
                    className="@max-ask-block-line:order-2 @max-ask-block-line:basis-full"
                    data-dispatch-ask-answered=""
                  >
                    Answered by {facts.answeredBy}
                    {facts.answeredAt === undefined ? null : (
                      <>
                        <span aria-hidden="true">{RECORD_DOT}</span>
                        <Timestamp at={facts.answeredAt} />
                      </>
                    )}
                  </span>
                ) : null}
                {ask === undefined && !malformed && facts.copiedFrom !== undefined ? (
                  <CopiedFromLink
                    blockId={facts.blockId}
                    copied={facts.copiedFrom}
                    state={facts.state}
                  />
                ) : null}
              </>
            }
          />
          {hosted ? <div data-ask-block-byline="" ref={setBylineIn} /> : null}
          {malformed ? (
            <p className={`mb-2 text-sm font-medium ${dangerText}`}>{facts.malformedReason}</p>
          ) : null}
        </>,
        host.header
      )}
      {createPortal(
        <>
          {malformed ? (
            detached ? null : (
              <p className={`mt-3 text-sm ${textMutedOnSurfaceMuted}`}>
                Fix the block text; the decision re-activates once it parses.
              </p>
            )
          ) : hosted ? (
            <AskCard
              ask={ask}
              bylineIn={bylineIn}
              frame="block"
              markRead
              onAnswered={onAnswered}
              owner={owner}
              thread="collapsed"
              variant="compact"
            />
          ) : resolvedRow !== undefined ? (
            <AskCompletionCard
              artifactSlug={undefined}
              ask={resolvedRow}
              documentLink={false}
              edits={[]}
              frame="block"
              sourceLine={null}
            />
          ) : (
            <AttributeRecord ask={ask} facts={facts} />
          )}
          {inBody ? (
            <p className={`mt-3 text-sm ${textMutedOnSurfaceMuted}`} data-dispatch-ask-text-only="">
              This question is text: it must be opened as an ask before anyone can answer it.
            </p>
          ) : null}
        </>,
        host.footer
      )}
    </>
  );
}

/** The block ask's "⋯" menu: Copy reference and the asking session's copy handles - its id, the
 * title the session gave itself and its tmux target - as every other drawing of the card keeps
 * them in its frame head (`inbox/AskFrameHead.tsx`'s `AskMoreMenu`; the design's Part 2, 9.3
 * row 12 and 9.4). A card inside a block draws no frame head, so the block's own header mounts
 * the menu: without it no press on the block reached those handles, since the chevron that held
 * them on the asker's name went with the rest of the old header (step 9's review, fix 26).
 *
 * The menu takes the copy icon's place rather than standing beside it: 9.4 reads "The copy icon
 * on a line of its own, and the chevron on the asker's name | The '⋯' menu holds the copy
 * handles", so the block's header keeps one control and the one row it had (INFRA-6758's
 * architect, 2026-12-03; `e2e/ask-header-at-width.e2e.ts`, `e2e/ask-header-sweep.e2e.ts`). The
 * reference is the ask's own, read exactly as the header read it (`itemRoute`), so the words
 * copied do not change with the place the control stands in.
 *
 * It is named after the question, as the card's own menu is, because one document can hold
 * several decision blocks and two controls called "More" would name the same thing twice.
 */
function BlockAskMore({ ask, owner }: { ask: Ask; owner: DocumentOwner | undefined }): ReactNode {
  const { name, reads } = useControlName(ask, undefined);
  return (
    <>
      {reads}
      <AskMoreMenu
        assign={null}
        label={name}
        namesQuestion
        openPage={undefined}
        reference={itemRoute("ask", ask, owner)}
        sessionAuthor={sessionHandles(ask.author)}
      />
    </>
  );
}

/** The read-only card a body shows, for a decision block in a text body (a comment, ask or
 *  message): what the app provides as `TextAskCard`, so `useRenderedMarkdown` mounts it into
 *  each `ask` shell the body draws. The block reads its own attributes, never an ask row, and
 *  the footer says the question is text no one can answer where it stands. */
export function TextAskBlockCard({ host }: { host: AskBlockHost }): ReactNode {
  return (
    <AskBlockCard
      ask={undefined}
      detached
      host={host}
      inBody
      owner={undefined}
      readOnly
      rowResolution={false}
    />
  );
}

/** Where a copied block's source stands, by the state the server reads of it. */
const COPY_STATE_LABELS: Record<string, string> = {
  answered: "answered there",
  open: "open there",
  resolved: "resolved there",
};

/** Where a copied block is answered: the document its source ask is on, linked at the block,
 * and the source's state there, both read from the server's read of that ask
 * (`servedAskOfBlock`), or from the block's attributes on a version that records them. The
 * document's reference is the server's, read whatever the length of its name. */
function CopiedFromLink({
  blockId,
  copied,
  state,
}: {
  blockId: string;
  copied: NonNullable<AskBlockFacts["copiedFrom"]>;
  state: string;
}): ReactNode {
  const route = parseNodeReference(copied.document);
  const href = route === undefined ? undefined : referenceHref(route);
  // A reference naming no page of this dashboard - a person (R5) among them - is no link: the
  // words it would have shown stand on their own.
  const words =
    route === undefined
      ? "another document"
      : route.kind === "spec"
        ? "the spec"
        : shortForm(route);
  const there = COPY_STATE_LABELS[state] ?? "closed there";
  return (
    <span className="inline-flex items-center gap-x-2" data-dispatch-ask-copied-from={copied.ask}>
      <span aria-hidden="true">·</span>
      <span>
        Copied from{" "}
        {href === undefined ? words : <Link to={`${href}${blockFragment(blockId)}`}>{words}</Link>},{" "}
        {there}
      </span>
    </span>
  );
}

/** What the block's own attributes record: its options with the chosen ones ticked, and the
 * note. A still-open decision shows its options with nothing chosen. */
function AttributeRecord({
  ask,
  facts,
}: {
  ask: Ask | undefined;
  facts: AskBlockFacts;
}): ReactNode {
  const otherText =
    facts.state === "answered" && facts.options.length > 0 && facts.selected.length === 0
      ? facts.answerText
      : "";
  return (
    <div className="mt-3 space-y-2" data-dispatch-ask-record="">
      {/* The block's own attributes, read from the document's text: where the server has indexed
          the block into an ask, that ask is the record a `#id` in an option resolves against, as
          on its own card; a block with no ask row behind it has none, and its `#id`s stay text. */}
      <AskOptionList
        options={facts.options}
        selected={facts.selected}
        source={textSourceOf("ask", ask?.id, ask?.issue_key)}
      />
      {otherText === "" ? null : (
        <p className={`text-sm font-medium ${textPrimaryOnSurface}`}>Other</p>
      )}
      {facts.answerText === "" ? null : (
        <p className={`text-sm ${textMutedOnSurfaceMuted}`} data-dispatch-ask-answer="">
          {facts.answerText}
        </p>
      )}
    </div>
  );
}
