import type { AskRead } from "@legion/contracts";
import { createContext, type ReactNode, useCallback, useContext } from "react";
import { useTooltips } from "../../components/tooltips";
import { pageQuietText, textMutedOnSurface } from "../../theme/shell-classes";
import { THREAD_UNREAD_REFUSAL } from "../conversation/composer-words";
import { useInHeldFoot } from "../threads/held-foot-context";

export interface ReadHold {
  readonly press: () => void;
  readonly pressed: boolean;
}

export const ListedAskContext = createContext<AskRead | undefined>(undefined);

export const ReadHoldContext = createContext<ReadHold | undefined>(undefined);

export const ReadLandingContext = createContext(0);

export function useCardReadHold(): () => boolean {
  const hold = useContext(ReadHoldContext);
  return useCallback(() => {
    hold?.press();
    return hold !== undefined;
  }, [hold]);
}

export function useReadWait(): string | null {
  return useContext(ReadHoldContext) === undefined ? null : THREAD_UNREAD_REFUSAL;
}

export function useReadWaitShown(): boolean {
  return useContext(ReadHoldContext)?.pressed === true;
}

export function useReadLanding(): number {
  return useContext(ReadLandingContext);
}

export function ReadWaitLine({
  id,
  mark,
  place,
}: {
  readonly id?: string;
  readonly mark?: Readonly<Record<string, string>>;
  readonly place?: "below" | "notes";
}): ReactNode {
  const shown = useReadWaitShown();
  const below = !useInHeldFoot();
  const tooltips = useTooltips();
  if (!shown || (place !== undefined && (place === "below") !== below)) return null;
  return (
    <p
      className={`text-xs ${tooltips ? textMutedOnSurface : pageQuietText}`}
      data-read-wait=""
      id={id}
      {...mark}
    >
      {THREAD_UNREAD_REFUSAL}
    </p>
  );
}
