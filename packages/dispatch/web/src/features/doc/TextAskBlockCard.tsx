import type { Ask } from "@legion/contracts";
import { memo, type ReactNode, type Ref, useLayoutEffect, useMemo } from "react";
import { createPortal } from "react-dom";
import { Link } from "react-router-dom";
import { Timestamp } from "../../components/list/age";
import { textPrimaryOnSurface } from "../../theme/classes";
import { dangerText, surfaceBg, textMutedOnSurfaceMuted } from "../../theme/shell-classes";
import { BlockAskHeader, RECORD_DOT } from "../ask-body/AskHeader";
import { AskOptionList } from "../ask-body/AskOptionList";
import { blockFragment } from "../refs/block-reference";
import { type DocumentOwner, parseNodeReference, referenceHref, shortForm } from "../refs/routes";
import { askTextSource } from "../refs/text-references";
import {
  type AskBlockFacts,
  type AskBlockHost,
  askBlockFacts,
  recordedAnswer,
} from "./typed-block-drawing";

interface AskBlockFrameProps {
  ask?: Ask | undefined;
  carded: boolean;
  children: ReactNode;
  facts: AskBlockFacts;
  host: AskBlockHost;
  inBody: boolean;
  instructionsRef?: Ref<HTMLDivElement>;
  owner?: DocumentOwner | undefined;
}

export function AskBlockFrame({
  ask,
  carded,
  children,
  facts,
  host,
  inBody,
  instructionsRef,
  owner,
}: AskBlockFrameProps): ReactNode {
  const { header } = host;
  const { state } = facts;
  useLayoutEffect(() => {
    const frame = header.parentElement;
    if (frame === null || state === undefined) return undefined;
    frame.setAttribute("data-dispatch-ask-state", state);
    return () => frame.removeAttribute("data-dispatch-ask-state");
  }, [header, state]);
  const malformed = facts.malformedReason !== undefined;
  return (
    <>
      {createPortal(
        <>
          <BlockAskHeader
            ask={ask}
            block={{ malformed, state, urgency: facts.urgency }}
            carded={carded}
            owner={owner}
          >
            {!carded && state === "answered" ? (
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
            {ask === undefined &&
            !malformed &&
            facts.copiedFrom !== undefined &&
            state !== undefined ? (
              <CopiedFromLink blockId={facts.blockId} copied={facts.copiedFrom} state={state} />
            ) : null}
          </BlockAskHeader>
          {malformed ? (
            <p className={`mb-2 text-sm font-medium ${dangerText}`}>{facts.malformedReason}</p>
          ) : null}
          <div data-dispatch-ask-instructions="" ref={instructionsRef} />
        </>,
        header
      )}
      {createPortal(
        <>
          {children}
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

export const TextAskBlockCard = memo(function TextAskBlockCard({
  host,
}: {
  host: AskBlockHost;
}): ReactNode {
  const facts = useMemo(
    () => askBlockFacts(host.node, { rendered: recordedAnswer(host.node.attrs) }),
    [host.node]
  );
  return (
    <AskBlockFrame carded={false} facts={facts} host={host} inBody>
      {facts.malformedReason === undefined ? <AskBlockRecord facts={facts} /> : null}
    </AskBlockFrame>
  );
});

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

export function AskBlockRecord({
  ask,
  facts,
}: {
  ask?: Ask | undefined;
  facts: AskBlockFacts;
}): ReactNode {
  const otherText =
    facts.state === "answered" && facts.options.length > 0 && facts.selected.length === 0
      ? facts.answerText
      : "";
  return (
    <div className="mt-3 space-y-2" data-dispatch-ask-record="">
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
