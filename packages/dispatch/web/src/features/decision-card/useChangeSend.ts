import type { QueryClient } from "@tanstack/react-query";
import { useRef, useState } from "react";

import type { DecisionEntry } from "../../api/types";
import type { KeptSurfaceWrite, KeyedWriteResult } from "../writes/useKeyedWrite";
import { type ChangeInput, readChangeAnchor } from "./change-anchor";

/**
 * The send of a decision's Change through its one Change write (`send`, made with
 * `changeWrite`), which the decision card (`useDecisionWrites`) and the issue page's controls
 * (`DecisionActions.tsx`) both press.
 *
 * `sendChange` posts `body` as a Change; `sent` runs once it lands. Which of the quote's places in
 * the document is the decision's own is counted at the send, over the document's reading, read
 * once then (`readChangeAnchor`), so no render of a row pays for it (decision 92). With no
 * reading - the read failed - the anchor names no place: Dispatch takes it where the quote stands
 * once and refuses it where the quote stands more than once, which the form says with the draft
 * kept. `reading` holds while that read is out. `sendChange` is `undefined` for a decision with no
 * words to anchor on (`quote`), which draws no Change.
 *
 * `replacing` is the kept Change the new one stands for (`send.kept`). Once the anchor is read,
 * the new one goes only while that write is still the kept Change the store shows, and the kept
 * one goes then, in the same turn as the send and right before it, so the tab holds a record of
 * the Change all the while the read is out. Where the reader retried or discarded that write from
 * Pending changes while the read was out, nothing is sent: the reader's own act on it stands.
 */
export function useChangeSend({
  decision,
  documentId,
  queryClient,
  quote,
  send,
}: {
  decision: Pick<DecisionEntry, "document" | "ref" | "text" | "text_tree">;
  /** The document the decision's block stands in, whose text the send reads. */
  documentId: string;
  queryClient: QueryClient;
  /** The decision's words the Change is anchored on (`anchorQuote`). */
  quote: string | undefined;
  /** The decision's one Change write (`useKeyedWrite` over `changeWrite`). */
  send: Pick<KeyedWriteResult<unknown, ChangeInput, unknown>, "kept" | "mutate">;
}): {
  readonly reading: boolean;
  readonly sendChange:
    | ((body: string, sent?: () => void, replacing?: KeptSurfaceWrite) => void)
    | undefined;
} {
  const [reading, setReading] = useState(false);
  // The kept Change the store shows at the newest render, which a send reads once its anchor read
  // answers.
  const keptRef = useRef(send.kept);
  keptRef.current = send.kept;
  return {
    reading,
    sendChange:
      quote === undefined
        ? undefined
        : (body: string, sent?: () => void, replacing?: KeptSurfaceWrite) => {
            setReading(true);
            void readChangeAnchor(queryClient, decision, documentId, quote).then((anchor) => {
              setReading(false);
              if (replacing !== undefined) {
                if (keptRef.current?.id !== replacing.id) return;
                replacing.discard();
              }
              send.mutate({ anchor, body }, sent === undefined ? undefined : { onSuccess: sent });
            });
          },
  };
}
