import type { QueryClient } from "@tanstack/react-query";
import { useCallback, useRef, useState } from "react";

import type { DecisionEntry } from "../../api/types";
import { pressForLaterWrite } from "../../components/focus-place";
import type { KeptSurfaceWrite, KeyedWriteResult } from "../writes/useKeyedWrite";
import { type ChangeInput, readChangeAnchor } from "./change-anchor";

export interface ChangeSend {
  readonly replacing?: KeptSurfaceWrite;
  readonly refused?: (body: string) => void;
  readonly dropped?: () => void;
}

export function useChangeSend({
  decision,
  documentId,
  queryClient,
  quote,
  send,
}: {
  decision: Pick<DecisionEntry, "document" | "ref" | "text" | "text_tree">;
  documentId: string;
  queryClient: QueryClient;
  quote: string | undefined;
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
            const press = pressForLaterWrite();
            void readChangeAnchor(queryClient, decision, documentId, quote)
              .then((anchor) => {
                setReading(false);
                if (replacing !== undefined && !replacing.discard()) {
                  dropped?.();
                  return;
                }
                press.write(() =>
                  send.mutate({ anchor, body }, { onError: () => refused?.(body), onSuccess: sent })
                );
              })
              .finally(press.end);
          },
  };
}

export interface ChangeField {
  readonly words: string;
  readonly now: () => string;
  readonly write: (words: string) => void;
}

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

export function writeKeptWords(field: ChangeField, words: string): (() => boolean) | undefined {
  if (field.now().trim() !== "") return undefined;
  field.write(words);
  return () => {
    if (field.now() !== words) return false;
    field.write("");
    return true;
  };
}

export function fieldAfterChangeError(field: string, words: string): string {
  if (field.trim() === "") return words;
  return field === words ? field : `${words}\n\n${field}`;
}
