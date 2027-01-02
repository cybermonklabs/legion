import type { Ask } from "@legion/contracts";
import { memo, type ReactNode, useMemo, useState } from "react";
import { textMutedOnSurfaceMuted } from "../../theme/shell-classes";
import { AskCompletionCard } from "../ask-body/AskCompletionCard";
import { BlockQuestionSlot } from "../ask-body/block-question";
import { BlockInstructionsSlot } from "../ask-body/RewriteInstructionsBox";
import type { DocumentOwner } from "../refs/routes";
import { useAskBlockQuestion } from "./ask-block-question";
import { AskBlockFrame, AskBlockRecord } from "./TextAskBlockCard";
import { type AskBlockHost, askBlockFacts, type ServedAsk } from "./typed-block-drawing";

export type AskBlockCardProps = {
  ask: Ask | undefined;
  host: AskBlockHost;
  inBody: boolean;
  owner: DocumentOwner | undefined;
  rowResolution: boolean;
  served?: ServedAsk;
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
  const malformed = facts.malformedReason !== undefined;
  const hosted = !malformed && !readOnly && ask !== undefined && hostedCard !== undefined;
  const [instructionsSlot, setInstructionsSlot] = useState<HTMLDivElement | null>(null);
  const question = useAskBlockQuestion(host, facts, hosted);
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
          <BlockQuestionSlot.Provider value={question ?? null}>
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
