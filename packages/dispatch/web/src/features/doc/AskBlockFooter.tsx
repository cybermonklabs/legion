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
  detached: boolean;
  facts: AskBlockFacts;
  inBody: boolean;
  onAnswered?: AskAnswered;
  owner: DocumentOwner | undefined;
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

const COPY_STATE_LABELS: Record<string, string> = {
  answered: "answered there",
  open: "open there",
  resolved: "resolved there",
};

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
      {}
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
