import { useEffect, useState } from "react";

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

export function useKeptRefusal(askId: string): KeptRefusal {
  const writes = useWrites();
  const [held, setHeld] = useState<HeldRefusal | undefined>(undefined);
  const id = held?.id;
  useEffect(() => {
    if (id === undefined) return;
    return writes.onOutcome((outcome) => {
      if (outcome.write.id !== id) return;
      setHeld((current) => {
        if (current?.id !== id) return current;
        return outcome.kind === "refused" && !(outcome.refusal instanceof SendStoppedError)
          ? { ...current, error: outcome.refusal }
          : undefined;
      });
    });
  }, [id, writes]);
  return {
    clear: () => setHeld(undefined),
    error: held?.askId === askId ? held.error : undefined,
    hold: (error, write) => setHeld({ askId, error, id: write.id }),
  };
}
