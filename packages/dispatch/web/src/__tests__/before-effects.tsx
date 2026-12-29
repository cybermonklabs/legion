import { type QueryKey, type UseQueryOptions, useQuery } from "@tanstack/react-query";
import { type ReactNode, useLayoutEffect } from "react";

export interface StepBeforeEffects {
  next?: () => void;
}

export function stepBeforeEffects(): {
  beforeEffects: (run: () => void) => void;
  step: StepBeforeEffects;
} {
  const step: StepBeforeEffects = {};
  return {
    beforeEffects: (run) => {
      step.next = run;
    },
    step,
  };
}

export function BeforeEffects({ step }: { step: StepBeforeEffects }): null {
  useLayoutEffect(() => {
    const run = step.next;
    step.next = undefined;
    run?.();
  });
  return null;
}

export function BeforeEffectsOfRead<Data, Key extends QueryKey>({
  read,
  step,
}: {
  read: UseQueryOptions<Data, Error, Data, Key>;
  step: StepBeforeEffects;
}): ReactNode {
  const answered = useQuery({ ...read, enabled: false }).data !== undefined;
  return answered ? <BeforeEffects step={step} /> : null;
}
