/**
 * The header and footer a decision block draws around its question, as `ask-block-footer.ts`
 * chooses them: the placed card (`AskBlockCard`) portals them into the editor's block, and the
 * Inbox's early form of a decision draws them around the question's own text.
 */

import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import type { Ask } from "../../api/types";
import { InboxOpenTextBox } from "../../components/InboxOpenTextBox";
import { useInboxOpenElementTiming } from "../../lib/inbox-open-paint";
import { INBOX_OPEN_BODY_ATTRIBUTE } from "../../lib/timing-contract";
import { textPrimaryOnSurface } from "../../theme/classes";
import { dangerText, surfaceBg, textMutedOnSurfaceMuted } from "../../theme/shell-classes";
import { AskCompletionCard } from "../ask-body/AskCompletionCard";
import { AskHeader, RECORD_DOT } from "../ask-body/AskHeader";
import { AskOptionList } from "../ask-body/AskOptionList";
import type { AskAnswered } from "../ask-body/ask-writes";
import { AskCard } from "../inbox/AskCard";
import { blockFragment } from "../refs/block-reference";
import { type DocumentOwner, parseNodeReference, referenceHref, shortForm } from "../refs/routes";
import { Timestamp } from "../refs/Timestamp";
import { askTextSource } from "../refs/text-references";
import type { AskBlockFooterChoice, AskBlockHeaderChoice } from "./ask-block-footer";
import type { AskBlockFacts } from "./typed-block-drawing";

/** The block's header: its type and urgency, who asked unless the footer's card says so, who
 *  answered where no card does, a copy's source, and why a malformed block cannot be answered. */
export function AskBlockHeaderContent({
  ask,
  choice,
  facts,
  owner,
}: {
  ask: Ask | undefined;
  choice: AskBlockHeaderChoice;
  facts: AskBlockFacts;
  owner: DocumentOwner | undefined;
}): ReactNode {
  const reason = choice.malformedReason;
  const malformed = reason !== undefined;
  const reasonBox = useInboxOpenElementTiming();
  const reasonClass = `mb-2 text-sm font-medium ${dangerText}`;
  return (
    <>
      <AskHeader
        ask={ask}
        block={{ malformed, state: facts.state, urgency: facts.urgency }}
        carded={choice.carded}
        leading={<strong className={textPrimaryOnSurface}>Decision</strong>}
        owner={owner}
        place="block"
        trailing={
          <>
            {choice.answered === undefined ? null : (
              // From 36rem of header it follows the header's first line where it fits and
              // takes the next row where it does not; below 36rem it is a row of its own,
              // under who asked and when (`BlockAskHeader`). Its words wrap as text does, the
              // dot held to the words beside it (`RECORD_DOT`), so no line of it starts or
              // ends on a bare dot.
              <span
                className="@max-ask-block-line:order-2 @max-ask-block-line:basis-full"
                data-dispatch-ask-answered=""
              >
                Answered by {choice.answered.by}
                {choice.answered.at === undefined ? null : (
                  <>
                    <span aria-hidden="true">{RECORD_DOT}</span>
                    <Timestamp at={choice.answered.at} />
                  </>
                )}
              </span>
            )}
            {choice.copiedFrom === undefined ? null : (
              <CopiedFromLink
                blockId={facts.blockId}
                copied={choice.copiedFrom}
                state={facts.state}
              />
            )}
          </>
        }
      />
      {reason === undefined ? null : reasonBox === undefined ? (
        <p className={reasonClass}>{reason}</p>
      ) : (
        // Inside an Inbox result the reason is the block's timed body, built again for each
        // generation and each reason: a malformed block draws no state label and no card.
        <InboxOpenTextBox
          attributes={{ "data-ask-malformed-reason": "", [INBOX_OPEN_BODY_ATTRIBUTE]: "" }}
          className={reasonClass}
          element="div"
          identifier={reasonBox}
          shows={[reason]}
        >
          {reason}
        </InboxOpenTextBox>
      )}
    </>
  );
}

/** The block's footer: the shared ask card, a closed owner's resolution record, or the block's
 *  own record, and for a block in a body a reader reads, the line that says it is text. */
export function AskBlockFooter({
  ask,
  choice,
  detached,
  facts,
  inBody,
  onAnswered,
  owner,
  sourceRetired = false,
}: {
  ask: Ask | undefined;
  choice: AskBlockFooterChoice;
  /** The block stands in text no server reads, so a malformed one is not told to fix its text
   *  to re-activate. */
  detached: boolean;
  facts: AskBlockFacts;
  inBody: boolean;
  onAnswered?: AskAnswered;
  owner: DocumentOwner | undefined;
  /** The block's document is retired, so its card offers nothing that writes it. */
  sourceRetired?: boolean;
}): ReactNode {
  const drawn = (): ReactNode => {
    switch (choice.kind) {
      case "malformed":
        return detached ? null : (
          <p className={`mt-3 text-sm ${textMutedOnSurfaceMuted}`}>
            Fix the block text; the decision re-activates once it parses.
          </p>
        );
      case "card":
        return (
          <AskCard
            ask={choice.ask}
            frame="block"
            markRead
            onAnswered={onAnswered}
            owner={owner}
            thread="collapsed"
            sourceRetired={sourceRetired}
            variant="compact"
          />
        );
      case "resolution":
        return (
          <AskCompletionCard
            artifactSlug={undefined}
            ask={choice.ask}
            documentLink={false}
            edits={[]}
            frame="block"
            owner={owner}
          />
        );
      case "record":
        return <AttributeRecord ask={ask} facts={facts} />;
    }
  };
  return (
    <>
      {drawn()}
      {inBody ? (
        <p className={`mt-3 text-sm ${textMutedOnSurfaceMuted}`} data-dispatch-ask-text-only="">
          This question is text: it must be opened as an ask before anyone can answer it.
        </p>
      ) : null}
    </>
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
          on its own card; a block with no ask row behind it has none, and its `#id`s stay text.
          The ask names the document its block stands on, whose map a `#id` reads with no read
          of the ask's own (`TextSource.document`). */}
      <AskOptionList
        options={facts.options}
        rowClassName={surfaceBg}
        selected={facts.selected}
        source={ask === undefined ? undefined : askTextSource(ask)}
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
