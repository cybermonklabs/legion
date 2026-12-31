import type { ReactNode } from "react";
import { useState } from "react";

import type { WriteMethod } from "../../api/client";
import { textMutedOnSurface } from "../../theme/shell-classes";
import { SendStoppedError } from "../writes/keyed-write";
import { type Attempt, plainWrite, type Writes } from "../writes/write-store";

export interface OfferRow {
  readonly busy?: boolean;
  readonly id: string;
  readonly kind: "offer";
  readonly label: string;
  readonly select: () => void;
  readonly step?: { readonly verb: string; readonly words: string };
}

export interface Offer {
  readonly row: OfferRow | undefined;
  readonly said: ReactNode;
}

export function useWordsState<T extends { readonly words: string }>(
  words: string
): readonly [T | undefined, (state: T) => void] {
  const [state, setState] = useState<T | undefined>(undefined);
  if (state !== undefined && state.words !== words) {
    setState(undefined);
  }
  return [state?.words === words ? state : undefined, setState];
}

export const barNoteClassName = `shrink-0 px-3 py-2 text-xs ${textMutedOnSurface}`;

export function press<T>(
  writes: Writes,
  label: string,
  method: WriteMethod,
  write: Attempt<T>
): Promise<T | null> {
  return writes.run({
    detail: null,
    inline: true,
    kind: plainWrite,
    label,
    method,
    presentation: "indicator",
    write,
  });
}

export type UnconfirmedWrite =
  | { readonly kind: "refused"; readonly refusal: string }
  | { readonly kind: "stopped" };

export function refusalText(error: unknown, whenSilent: string): string {
  return error instanceof Error && error.message !== "" ? error.message : whenSilent;
}

export function unconfirmedWrite(error: unknown, whenSilent: string): UnconfirmedWrite {
  if (error instanceof SendStoppedError) {
    return { kind: "stopped" };
  }
  return { kind: "refused", refusal: refusalText(error, whenSilent) };
}

export type UnconfirmedPress = UnconfirmedWrite & { readonly words: string };

export function unconfirmedPress(
  error: unknown,
  words: string,
  whenSilent: string
): UnconfirmedPress {
  return { ...unconfirmedWrite(error, whenSilent), words };
}
