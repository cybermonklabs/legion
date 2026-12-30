import { useEffect, useLayoutEffect, useRef, useState } from "react";

import { SendStoppedError } from "../writes/keyed-write";
import { useWrites, type Write } from "../writes/write-store";

interface HeldRefusal {
  readonly askId: string;
  readonly error: Error;
  readonly id: number;
}

export interface KeptRefusal {
  readonly clear: () => void;
  readonly error: Error | undefined;
  readonly hold: (error: Error, write: Write) => void;
}

export function useKeptRefusal(
  askId: string,
  onRefusedAgain: (error: Error, write: Write) => boolean
): KeptRefusal {
  const writes = useWrites();
  const [held, setHeld] = useState<HeldRefusal | undefined>(undefined);
  const id = held?.id;
  const ofDrawnAsk = held?.askId === askId;
  const refusedAgain = useRef(onRefusedAgain);
  useLayoutEffect(() => {
    refusedAgain.current = onRefusedAgain;
  });
  useEffect(() => {
    if (id === undefined) return;
    return writes.onOutcome((outcome) => {
      if (outcome.write.id !== id) return;
      if (outcome.kind !== "refused" || outcome.refusal instanceof SendStoppedError) {
        setHeld((current) => (current?.id === id ? undefined : current));
        return;
      }
      const { refusal, write } = outcome;
      if (ofDrawnAsk && refusedAgain.current(refusal, write)) {
        setHeld((current) => (current?.id === id ? undefined : current));
        writes.supersede(id);
        return;
      }
      setHeld((current) => (current?.id === id ? { ...current, error: refusal } : current));
    });
  }, [id, ofDrawnAsk, writes]);
  return {
    clear: () => setHeld(undefined),
    error: held?.askId === askId ? held.error : undefined,
    hold: (error, write) => setHeld({ askId, error, id: write.id }),
  };
}
