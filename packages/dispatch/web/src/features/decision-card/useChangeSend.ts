import type { QueryClient } from "@tanstack/react-query";
import { useCallback, useRef, useState } from "react";

import type { DecisionEntry } from "../../api/types";
import type { KeptSurfaceWrite, KeyedWriteResult } from "../writes/useKeyedWrite";
import { type ChangeInput, readChangeAnchor } from "./change-anchor";
import { storedReading } from "./stored-reading";

/** What a Send of a Change (`useChangeSend`'s `sendChange`) stands for beyond its words, and what
 *  its surface is told where the Change does not land. */
export interface ChangeSend {
  /** The kept Change the new one stands for (`KeyedWriteResult.kept`). */
  readonly replacing?: KeptSurfaceWrite;
  /** Runs with its words where the Change ends without landing, refused by Dispatch or stopped
   *  by the reader. */
  readonly refused?: (body: string) => void;
  /** Runs where nothing was sent, because `replacing` was no longer the kept Change once the
   *  anchor was read. */
  readonly dropped?: () => void;
}

/**
 * The send of a decision's Change through its one Change write (`send`, made with
 * `changeWrite`), which the decision card (`useDecisionWrites`) and the issue page's controls
 * (`DecisionActions.tsx`) both press.
 *
 * `sendChange` posts `body` as a Change; `sent` runs once it lands, and `press` says what else the
 * Send stands for and what its surface is told (`ChangeSend`). Which of the quote's places in the
 * document is the decision's own is counted at the send, over the document's reading, read once
 * then (`readChangeAnchor`), so no render of a row pays for it (decision 92). With no reading -
 * the read failed - the anchor names no place: Dispatch takes it where the quote stands once and
 * refuses it where the quote stands more than once, which the form says with the draft kept.
 * `reading` holds while that read is out. `sendChange` is `undefined` for a decision with no
 * words to anchor on (`quote`), which draws no Change.
 *
 * `press.replacing` is the kept Change the new one stands for (`KeyedWriteResult.kept`). Once the
 * anchor is read, the store drops that kept write (`KeptSurfaceWrite.discard`), in the same turn
 * as the send and right before it, so the tab holds a record of the Change all the while the read
 * is out, and the new one goes only where the store answers that it dropped it. So of two Sends of
 * one kept Change, pressed on two surfaces during one read, one goes; and where the reader retried
 * or discarded that write from Pending changes while the read was out, none goes: that act on it
 * stands, and the surface is told (`dropped`).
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
  send: Pick<KeyedWriteResult<unknown, ChangeInput, unknown>, "mutate">;
}): {
  readonly reading: boolean;
  readonly sendChange: ((body: string, sent?: () => void, press?: ChangeSend) => void) | undefined;
} {
  const [reading, setReading] = useState(false);
  return {
    reading,
    sendChange:
      quote === undefined
        ? undefined
        : (body: string, sent?: () => void, { dropped, refused, replacing }: ChangeSend = {}) => {
            setReading(true);
            void readChangeAnchor(queryClient, decision, documentId, quote, storedReading).then(
              (anchor) => {
                setReading(false);
                if (replacing !== undefined && !replacing.discard()) {
                  dropped?.();
                  return;
                }
                send.mutate({ anchor, body }, { onError: () => refused?.(body), onSuccess: sent });
              }
            );
          },
  };
}

/**
 * The words in a Change form's field, held by the surface that draws the form (the decision
 * card's acts, the issue page's controls) rather than by the form, so that the surface writes
 * them as well as the reader: a kept Change's Send (`writeKeptWords`), and a Change that ends
 * without landing (`fieldAfterChangeError`). `now` reads them as last written, which an answer
 * that comes before the next render reads.
 */
export interface ChangeField {
  /** The words as the newest render draws them. */
  readonly words: string;
  readonly now: () => string;
  readonly write: (words: string) => void;
}

/** A Change form's field (`ChangeField`), holding `initial` at first. */
export function useChangeField(initial: string): ChangeField {
  const [words, setWords] = useState(initial);
  const latest = useRef(words);
  const write = useCallback((next: string) => {
    latest.current = next;
    setWords(next);
  }, []);
  const now = useCallback(() => latest.current, []);
  return { now, words, write };
}

/** Writes a kept Change's `words` into `field` where it is empty, so never over words the reader
 *  typed, and answers the press's take back, which the surface calls once the Change lands or
 *  nothing is sent (`ChangeSend.dropped`): it empties the field where it still holds `words`, and
 *  says whether it did. None where the field held the reader's words, which stay as they are. */
export function writeKeptWords(field: ChangeField, words: string): (() => boolean) | undefined {
  if (field.now().trim() !== "") return undefined;
  field.write(words);
  return () => {
    if (field.now() !== words) return false;
    field.write("");
    return true;
  };
}

/** What a Change form's field holds, from `field`, once the Change `words` ended without landing,
 *  refused by Dispatch or stopped by the reader (`ChangeSend.refused`): `words` where the field is
 *  empty, and a field that holds other words gets `words` before them, a blank line between, so
 *  neither text is lost and the reader edits the one field. A stop is no exception: the decision's
 *  Change write is the surface's own (`inline`), so the store keeps nothing of it once it ends. */
export function fieldAfterChangeError(field: string, words: string): string {
  if (field.trim() === "") return words;
  return field === words ? field : `${words}\n\n${field}`;
}
