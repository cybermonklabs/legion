import { memo, type ReactNode, useLayoutEffect, useMemo } from "react";
import { createPortal } from "react-dom";

import type { Ask } from "../../api/types";
import type { AskAnswered } from "../ask-body/ask-writes";
import type { DocumentOwner } from "../refs/routes";
import { AskBlockFooter, AskBlockHeaderContent } from "./AskBlockFooter";
import {
  type AskBlockFooterHost,
  askBlockFooterChoice,
  askBlockHeaderChoice,
} from "./ask-block-footer";
import { type AskBlockHost, askBlockFacts, type ServedAsk } from "./typed-block-drawing";

export interface AskBlockCardProps {
  /** The indexed ask row for this block, once the server has created it. */
  ask: Ask | undefined;
  /** The block stands in text no server reads - a comment, ask or message body - so nothing
   *  ever activates it: a malformed one is not told to fix its text to re-activate. */
  detached?: boolean;
  /** A footer drawn elsewhere and moved into this block (the Inbox's footer of a decision it
   *  selected), which this card draws in place of its own, telling it what the block reads now
   *  and handing it the footer the card would draw itself. */
  footer?: AskBlockFooterHost;
  host: AskBlockHost;
  /** Whether the block stands in a body a reader reads - a comment, an ask or a message - where
   *  no answer can be given at all, so the card says so. Every caller says which it is: a
   *  document surface draws the same block without that line, a preview of a document among
   *  them. */
  inBody: boolean;
  /** The selected Inbox decision's result, whose boundary encloses the header, question and
   *  whichever footer this block draws. */
  inboxResult?: string;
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
 * editor's content, so no part of this card repeats it. It draws again only when its own props
 * change: its document draws again at each title of a reference that answers. */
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
  // Kept while the block's node and served ask hold: the card hands its block upward at each draw,
  // and its host takes a block whose facts are the same object as the one it holds as unchanged
  // (`samePlacedBlock`).
  const facts = useMemo(() => askBlockFacts(host.node, served), [host.node, served]);
  // The frame's state stamp (`data-dispatch-ask-state`) is what the document's styles read to keep
  // the source option list folded under the caret once the decision is no longer open. The node
  // view stamps the block's own `state` at every redraw of the shell (`applyAskBlockShell`), and
  // the block no longer records an answer, so the card stamps the state it shows over it: the
  // server's read of the ask where it holds one. A new host comes with each redraw, so the stamp
  // follows it.
  useLayoutEffect(() => {
    host.header.parentElement?.setAttribute("data-dispatch-ask-state", facts.state);
  }, [host, facts.state]);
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
    onPlaced?.({ ask, facts, readOnly, rowResolution }, own);
  });
  return (
    <>
      {createPortal(
        <AskBlockHeaderContent ask={ask} choice={header} facts={facts} owner={owner} />,
        host.header
      )}
      {createPortal(
        moved === undefined ? (inboxResult === undefined ? own : null) : moved.host,
        host.footer
      )}
    </>
  );
});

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
