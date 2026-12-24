import { memo, type ReactNode, useLayoutEffect, useMemo, useState } from "react";
import { createPortal } from "react-dom";

import type { Ask } from "../../api/types";
import type { AskAnswered } from "../ask-body/ask-writes";
import { BlockInstructionsSlot } from "../ask-body/RewriteInstructionsBox";
import { ThreadHost } from "../inbox/early-thread";
import type { DocumentOwner } from "../refs/routes";
import { AskBlockFooter, AskBlockHeaderContent } from "./AskBlockFooter";
import {
  type AskBlockFooterHost,
  askBlockFooterChoice,
  askBlockHeaderChoice,
} from "./ask-block-footer";
import { type AskBlockHost, askBlockFacts, type ServedAsk } from "./typed-block-drawing";

export interface AskBlockCardProps {
  ask: Ask | undefined;
  detached?: boolean;
  footer?: AskBlockFooterHost;
  host: AskBlockHost;
  inBody: boolean;
  inboxResult?: string;
  onAnswered?: AskAnswered;
  owner: DocumentOwner | undefined;
  readOnly: boolean;
  rowResolution: boolean;
  served?: ServedAsk;
}

export const AskBlockCard = memo(function AskBlockCard({
  ask,
  detached = false,
  footer: moved,
  host,
  inBody,
  inboxResult,
  onAnswered,
  owner,
  readOnly,
  rowResolution,
  served,
}: AskBlockCardProps): ReactNode {
  const facts = useMemo(() => askBlockFacts(host.node, served), [host.node, served]);
  useLayoutEffect(() => {
    host.header.parentElement?.setAttribute("data-dispatch-ask-state", facts.state);
  }, [host, facts.state]);
  const [instructionsSlot, setInstructionsSlot] = useState<HTMLDivElement | null>(null);
  useLayoutEffect(() => {
    const block = host.header.parentElement;
    if (inboxResult === undefined || block === null) return;
    block.setAttribute("data-inbox-decision", inboxResult);
    return () => block.removeAttribute("data-inbox-decision");
  }, [host, inboxResult]);
  const onPlaced = moved?.onPlaced;
  const footer = askBlockFooterChoice({ ask, facts, readOnly, rowResolution });
  const header = askBlockHeaderChoice(footer, facts, ask);
  const own = (
    <AskBlockFooter
      ask={ask}
      choice={footer}
      detached={detached}
      facts={facts}
      inBody={inBody}
      onAnswered={onAnswered}
      owner={owner}
    />
  );
  useLayoutEffect(() => {
    onPlaced?.({ ask, facts, readOnly, rowResolution }, own, instructionsSlot);
  });
  return (
    <>
      {createPortal(
        <>
          <AskBlockHeaderContent ask={ask} choice={header} facts={facts} owner={owner} />
          <div data-dispatch-ask-instructions="" ref={setInstructionsSlot} />
        </>,
        host.header
      )}
      {createPortal(
        moved === undefined ? (
          <BlockInstructionsSlot.Provider value={instructionsSlot}>
            {own}
          </BlockInstructionsSlot.Provider>
        ) : (
          <ThreadHost hold={moved.hold} />
        ),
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
