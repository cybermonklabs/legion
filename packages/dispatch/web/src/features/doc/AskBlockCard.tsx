import { type ReactNode, useLayoutEffect, useState } from "react";
import { createPortal } from "react-dom";
import { Link } from "react-router-dom";

import type { Ask } from "../../api/types";
import { askBlockPill, badgeLow, textPrimaryOnSurface } from "../../theme/classes";
import {
  badgeBlocking,
  dangerText,
  surfaceBg,
  textMutedOnSurfaceMuted,
} from "../../theme/shell-classes";
import { AskCompletionCard } from "../ask-body/AskCompletionCard";
import { AskOptionList } from "../ask-body/AskOptionList";
import { AskCard } from "../inbox/AskCard";
import { URGENCY_LABELS } from "../inbox/ask-urgency";
import { AgentName } from "../refs/AgentName";
import { blockFragment } from "../refs/block-reference";
import { CopyRefButton } from "../refs/CopyRefButton";
import { itemRoute, parseNodeReference, referenceHref, shortForm } from "../refs/routes";
import { Timestamp } from "../refs/Timestamp";
import { textSourceOf } from "../refs/text-references";
import {
  type AskBlockFacts,
  type AskBlockHost,
  askBlockFacts,
  type ServedAsk,
} from "./typed-block-drawing";

const PILL_CLASS = "rounded-full px-2 py-0.5 text-[10px] font-semibold tracking-wide uppercase";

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
  onAnswered?: (id: string) => void;
  /** The project document holding the block, for an ask that has no issue to be referenced
   *  under; an issue document's asks carry their `issue_key`. */
  owner: { project: string; slug: string } | undefined;
  readOnly: boolean;
  /** Whether a resolved block whose indexed ask row is resolved too shows the row's resolution
   *  record: the current document of a closed issue, whose close withdrew the ask. A saved
   *  version reads its own attributes only, so a later withdrawal never appears on it. */
  rowResolution: boolean;
  /** The server's read of the ask the block shows, keyed by its block id: its own ask, or a
   *  copy's source, from the owner's asks (`servedAskOf`) or, for a copy whose source they do not
   *  list, from what the live text answers for the block in its asks (`liveAskOf`). The block's
   *  state, answer, answerer, time and a copy's source are read from it, since the answer is held
   *  on the ask alone; without it the block's own attributes are read, as a text body and a
   *  version that holds them carry them, and a block that records no state reads as open. */
  served?: ServedAsk;
}

/** The decision block's host for the one ask card every surface shares. It portals into the
 * node view's two slots (see `AskBlockView`): the header names the block type and urgency; the
 * footer is the Inbox's `AskCard` — who asked and when, the exchange, and the composer or the
 * recorded outcome — once the server has indexed the block into an ask row and the surface is
 * live. Until then, and on a read-only surface (closed issue, version view), the block reads its
 * own attributes: the options with the chosen ones ticked and the note, and the header names who
 * answered. The one exception is `rowResolution`: there a block whose attribute and ask row are
 * both resolved shows the row's resolution record (its badge and who resolved it), with no
 * composer. A block copied from another document's ask has no ask of its own: it shows its
 * source's state, and the header links to the document where that ask is answered. Under all of
 * that, a block standing in a body a reader reads (`inBody`) draws one line: the question is
 * text, and it must be opened as an ask before anyone can answer it. The question itself is the
 * editor's content, so no part of this card repeats it. */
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
  const open = facts.state === "open";
  const answered = facts.state === "answered";
  const hosted = !malformed && !readOnly && ask !== undefined;
  const resolvedRow =
    !malformed && rowResolution && facts.state === "resolved" && ask?.state === "resolved"
      ? ask
      : undefined;
  // Whether the footer shows a card naming who asked and how it ended, so the header does not.
  const carded = hosted || resolvedRow !== undefined;
  const pill = askBlockPill[facts.urgency];
  // A block ask indexed without an actor (the server settled it with no pending author, an
  // empty login) still shows when it was asked; "asked by" waits for a name.
  const named = ask !== undefined && (ask.author.kind === "session" || ask.author.id !== "");
  const reference = ask === undefined ? undefined : itemRoute("ask", ask, owner);
  // Where an open hosted card draws its first line - who asked, when, the rewrite's badge and,
  // at the header's right end, the reference - in this header, above the document's text
  // (`AskCard`'s `provenanceSlot`), so the badge stays where it was pressed while the card swaps
  // the block's wording in place. The slot is `display: contents`, so the line's parts sit in the
  // header's own row.
  const [provenanceSlot, setProvenanceSlot] = useState<HTMLElement | null>(null);
  const cardInHeader = hosted && ask.state === "open";
  return (
    <>
      {createPortal(
        <>
          <header
            className={`mb-3 flex flex-wrap items-center gap-x-2 gap-y-1 text-sm ${textMutedOnSurfaceMuted}`}
          >
            {malformed ? (
              <span className={`${PILL_CLASS} ${badgeBlocking.bg} ${badgeBlocking.text}`}>
                Malformed
              </span>
            ) : (
              <span
                className={`${PILL_CLASS} ${pill.bg} ${pill.text}`}
                data-dispatch-ask-pill={facts.urgency}
              >
                {URGENCY_LABELS[facts.urgency]}
              </span>
            )}
            <strong className={textPrimaryOnSurface}>Decision</strong>
            {cardInHeader ? (
              <span className="contents" data-dispatch-ask-provenance="" ref={setProvenanceSlot} />
            ) : null}
            {carded || ask === undefined ? null : (
              <span className="inline-flex items-center gap-x-2" data-dispatch-ask-asked="">
                <span aria-hidden="true">·</span>
                <span>
                  {named ? (
                    <>
                      asked by <AgentName actor={ask.author} inline />
                    </>
                  ) : (
                    "asked"
                  )}
                </span>
                {named ? <span aria-hidden="true">·</span> : null}
                <Timestamp at={ask.created_at} />
              </span>
            )}
            {/* The open card's first line carries the reference itself, in the slot above; the
                record it shows once answered or resolved does not, so the header keeps it then. */}
            {cardInHeader || reference === undefined ? null : <CopyRefButton route={reference} />}
            {!carded && answered ? (
              <span className="inline-flex items-center gap-x-2" data-dispatch-ask-answered="">
                <span aria-hidden="true">·</span>
                <span>Answered by {facts.answeredBy}</span>
                {facts.answeredAt === undefined ? null : (
                  <>
                    <span aria-hidden="true">·</span>
                    <Timestamp at={facts.answeredAt} />
                  </>
                )}
              </span>
            ) : null}
            {!carded && !malformed && !open && !answered ? (
              <span className={`${PILL_CLASS} ${badgeLow.bg} ${badgeLow.text}`}>
                {facts.state === "resolved" ? "Resolved" : "Closed"}
              </span>
            ) : null}
            {ask === undefined && !malformed && facts.copiedFrom !== undefined ? (
              <CopiedFromLink
                blockId={facts.blockId}
                copied={facts.copiedFrom}
                state={facts.state}
              />
            ) : null}
          </header>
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
              frame="block"
              markRead
              onAnswered={onAnswered}
              owner={owner}
              provenanceSlot={cardInHeader ? provenanceSlot : undefined}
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
 * and the source's state there, both read from the server's read of that ask (`servedAskOf`),
 * or from the block's attributes on a version that records them. The document's reference is
 * the server's, read whatever the length of its name. */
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
        rowClassName={surfaceBg}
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
