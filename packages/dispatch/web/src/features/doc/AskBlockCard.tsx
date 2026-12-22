import { memo, type ReactNode, useLayoutEffect, useState } from "react";
import { createPortal } from "react-dom";
import { Link } from "react-router-dom";

import type { Ask } from "../../api/types";
import { Timestamp } from "../../components/list/age";
import { textPrimaryOnSurface } from "../../theme/classes";
import { dangerText, surfaceBg, textMutedOnSurfaceMuted } from "../../theme/shell-classes";
import { AskCompletionCard } from "../ask-body/AskCompletionCard";
import { AskHeader, RECORD_DOT } from "../ask-body/AskHeader";
import { AskOptionList } from "../ask-body/AskOptionList";
import type { AskAnswered } from "../ask-body/ask-writes";
import { AskCard } from "../inbox/AskCard";
import { AskMoreMenu, sessionHandles } from "../inbox/AskFrameHead";
import { useControlName } from "../inbox/useControlName";
import { blockFragment } from "../refs/block-reference";
import {
  type DocumentOwner,
  itemRoute,
  parseNodeReference,
  referenceHref,
  shortForm,
} from "../refs/routes";
import { askTextSource } from "../refs/text-references";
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

/** The editor owns the block's frame and question. A live indexed ask portals its shared head
 * and byline above the question, and its answer or record below it. Read-only, copied and
 * malformed blocks instead show the facts recorded on the block and its served answer. */
export const AskBlockCard = memo(function AskBlockCard({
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
  const [headIn, setHeadIn] = useState<HTMLElement | null>(null);
  const [bylineIn, setBylineIn] = useState<HTMLElement | null>(null);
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
  return (
    <>
      {createPortal(
        <>
          {hosted ? (
            <header
              data-ask-at={ask.created_at}
              data-ask-header=""
              data-ask-state={facts.state}
              data-ask-urgency={facts.urgency}
            >
              <div className="-mx-4" ref={setHeadIn} />
              <div data-ask-block-byline="" ref={setBylineIn} />
            </header>
          ) : (
            <AskHeader
              ask={ask}
              block={{ malformed, state: facts.state, urgency: facts.urgency }}
              carded={resolvedRow !== undefined}
              leading={<strong className={textPrimaryOnSurface}>Decision</strong>}
              owner={owner}
              place="block"
              showCopy={false}
              trailing={
                <>
                  {ask === undefined ? null : <BlockAskMore ask={ask} owner={owner} />}
                  {answered ? (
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
          )}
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
              head={{
                issue: { placement: "head" },
                kindMark: { kind: "decision" },
                urgency: facts.urgency,
              }}
              headIn={headIn}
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
              owner={owner}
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
});

/** A read-only block with an indexed ask keeps the same reference and session copy handles. */
function BlockAskMore({ ask, owner }: { ask: Ask; owner: DocumentOwner | undefined }): ReactNode {
  const { name, reads } = useControlName(ask, undefined);
  return (
    <>
      {reads}
      <AskMoreMenu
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
          on its own card; a block with no ask row behind it has none, and its `#id`s stay text.
          The ask's read names the document whose map a `#id` reads (`question_document`); where
          the read leaves it unnamed, the document the block stands on does, with no read of the
          ask's own (`TextSource.document`). */}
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
