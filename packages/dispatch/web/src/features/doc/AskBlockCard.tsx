import type { Ask } from "@legion/contracts";
import { memo, type ReactNode, useLayoutEffect, useMemo, useState } from "react";
import { textMutedOnSurfaceMuted } from "../../theme/shell-classes";
import { AskCompletionCard } from "../ask-body/AskCompletionCard";
import { BlockQuestionSlot } from "../ask-body/block-question";
import { BlockInstructionsSlot } from "../ask-body/RewriteInstructionsBox";
import type { DocumentOwner } from "../refs/routes";
import { AskBlockFrame, AskBlockRecord } from "./TextAskBlockCard";
import { type AskBlockHost, askBlockFacts, type ServedAsk } from "./typed-block-drawing";

export type AskBlockCardProps = {
  ask: Ask | undefined;
  host: AskBlockHost;
  inBody: boolean;
  owner: DocumentOwner | undefined;
  rowResolution: boolean;
  served: ServedAsk | undefined;
} & (
  | { hostedCard?: undefined; readOnly: true }
  | {
      // biome-ignore lint/plugin/free-element-prop: a render callback, so AskBlockCard's chunk does not carry AskCard; ProofDocument, which draws the card, supplies it, which keeps the document routes inside their size budgets
      hostedCard: (ask: Ask) => ReactNode;
      readOnly: boolean;
    }
);

export const AskBlockCard = memo(function AskBlockCard({
  ask,
  hostedCard,
  host,
  inBody,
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
  const malformed = facts.malformedReason !== undefined;
  const hosted = !malformed && !readOnly && ask !== undefined && hostedCard !== undefined;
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
  return (
    <AskBlockFrame
      ask={ask}
      carded={hosted || resolvedRow !== undefined}
      facts={facts}
      host={host}
      inBody={inBody}
      instructionsRef={setInstructionsSlot}
      owner={owner}
    >
      {malformed ? (
        <p className={`mt-3 text-sm ${textMutedOnSurfaceMuted}`}>
          Fix the block text; the decision re-activates once it parses.
        </p>
      ) : hosted ? (
        <BlockInstructionsSlot.Provider value={instructionsSlot}>
          <BlockQuestionSlot.Provider value={{ editorQuestion, slot: questionSlot }}>
            {hostedCard(ask)}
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
        <AskBlockRecord ask={ask} facts={facts} />
      )}
    </AskBlockFrame>
  );
});
