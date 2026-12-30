import { memo, type ReactNode, useLayoutEffect, useMemo, useState } from "react";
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
import { BlockQuestionSlot } from "../ask-body/block-question";
import { BlockInstructionsSlot } from "../ask-body/RewriteInstructionsBox";
import { AskCard } from "../inbox/AskCard";
import { blockFragment } from "../refs/block-reference";
import { type DocumentOwner, parseNodeReference, referenceHref, shortForm } from "../refs/routes";
import { askTextSource } from "../refs/text-references";
import {
  type AskBlockFacts,
  type AskBlockHost,
  askBlockFacts,
  type ServedAsk,
} from "./typed-block-drawing";

export interface AskBlockCardProps {
  ask: Ask | undefined;
  detached?: boolean;
  host: AskBlockHost;
  inBody: boolean;
  onAnswered?: AskAnswered;
  owner: DocumentOwner | undefined;
  readOnly: boolean;
  rowResolution: boolean;
  served?: ServedAsk;
}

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
  const facts = useMemo(() => askBlockFacts(host.node, served), [host.node, served]);
  const editorQuestion = useMemo(() => {
    const paragraphs = host.node.children.filter((child) => child.type.name === "paragraph");
    const document = host.node.type.schema.topNodeType.create(null, paragraphs);
    const text = document.textBetween(0, document.content.size, " ", (leaf) =>
      leaf.type.name === "hardbreak" ? "\n" : ""
    );
    return {
      blockId: facts.blockId,
      document,
      multiple: facts.multiple,
      options: facts.options,
      text,
      witness: host.witness,
    };
  }, [facts.blockId, facts.multiple, facts.options, host.node, host.witness]);
  useLayoutEffect(() => {
    host.header.parentElement?.setAttribute("data-dispatch-ask-state", facts.state);
  }, [host, facts.state]);
  const malformed = facts.malformedReason !== undefined;
  const answered = facts.state === "answered";
  const hosted = !malformed && !readOnly && ask !== undefined;
  const [instructionsSlot, setInstructionsSlot] = useState<HTMLDivElement | null>(null);
  const [questionSlot, setQuestionSlot] = useState<HTMLElement | null>(null);
  useLayoutEffect(() => {
    const text = host.header.parentElement?.querySelector<HTMLElement>(
      ":scope > [data-proof-block-content]"
    );
    if (!hosted || text == null) return undefined;
    const slot = document.createElement("div");
    slot.setAttribute("contenteditable", "false");
    slot.setAttribute("data-dispatch-ask-question", "");
    slot.className = text.className;
    const paragraph = getComputedStyle(text.querySelector(":scope > p") ?? text);
    const later = text.querySelector(":scope > p + p");
    for (const [name, value] of [
      ["--block-text-size", paragraph.fontSize],
      ["--block-text-leading", paragraph.lineHeight],
      ["--block-text-weight", paragraph.fontWeight],
      ["--block-text-tracking", paragraph.letterSpacing],
      ["--block-text-gap", paragraph.marginBottom],
      ["--block-text-gap-before", later === null ? "0px" : getComputedStyle(later).marginTop],
    ] as const) {
      slot.style.setProperty(name, value);
    }
    text.before(slot);
    setQuestionSlot(slot);
    return () => {
      slot.remove();
      setQuestionSlot(null);
    };
  }, [host.header, hosted]);
  const resolvedRow =
    !malformed && rowResolution && facts.state === "resolved" && ask?.state === "resolved"
      ? ask
      : undefined;
  const carded = hosted || resolvedRow !== undefined;
  return (
    <>
      {createPortal(
        <>
          <AskHeader
            ask={ask}
            block={{ malformed, state: facts.state, urgency: facts.urgency }}
            carded={carded}
            leading={<strong className={textPrimaryOnSurface}>Decision</strong>}
            owner={owner}
            place="block"
            trailing={
              <>
                {!carded && answered ? (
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
          {malformed ? (
            <p className={`mb-2 text-sm font-medium ${dangerText}`}>{facts.malformedReason}</p>
          ) : null}
          <div data-dispatch-ask-instructions="" ref={setInstructionsSlot} />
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
            <BlockInstructionsSlot.Provider value={instructionsSlot}>
              <BlockQuestionSlot.Provider value={{ editorQuestion, slot: questionSlot }}>
                <AskCard
                  ask={ask}
                  frame="block"
                  markRead
                  onAnswered={onAnswered}
                  owner={owner}
                  thread="collapsed"
                  variant="compact"
                />
              </BlockQuestionSlot.Provider>
            </BlockInstructionsSlot.Provider>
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
