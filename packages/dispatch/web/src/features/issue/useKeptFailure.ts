import { useState } from "react";

export interface KeptFailure {
  readonly keep: () => void;
  readonly retry: (() => void) | undefined;
  readonly saving: boolean;
  readonly shown: boolean;
}

type Kept = "asked" | "out" | null;

const nothing = () => undefined;

export function useKeptFailure({
  failed,
  pending,
  retry,
}: {
  readonly failed: boolean;
  readonly pending: boolean;
  readonly retry: (() => void) | undefined;
}): KeptFailure {
  const [kept, setKept] = useState<Kept>(null);
  const now: Kept =
    kept === null ? null : pending ? "out" : kept === "asked" && failed ? "asked" : null;
  if (now !== kept) setKept(now);
  const saving = now === "out" && !failed;
  return {
    keep: () => {
      if (failed && retry !== undefined) setKept("asked");
    },
    retry: saving ? nothing : retry,
    saving,
    shown: failed || saving,
  };
}
