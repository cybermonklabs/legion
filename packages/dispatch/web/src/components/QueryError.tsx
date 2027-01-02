import { RefusalNote } from "@legion/design/ui";
import { type ReactNode, type Ref, useState } from "react";

import { AGENT_LIST_REFILLING, canReadAgain, isAgentListRefilling } from "../api/client";
import { pageQuietText, textSecondaryOnSurface } from "../theme/shell-classes";
import { useReadPress } from "./held-press";
import { usePageWords } from "./tooltips";

export interface QueryErrorProps {
  alert?: boolean;
  callerMovesFocus?: boolean;
  error?: unknown;
  failure?: number | undefined;
  message: string;
  onRetry?: (() => unknown) | undefined;
  refused?: string | undefined;
  retryLabel?: string;
  retryName?: string;
  retryRef?: Ref<HTMLButtonElement> | undefined;
  retrying?: boolean;
  tone?: string;
}

export function AgentListRefilling({ className }: { className?: string }): ReactNode {
  return (
    <p className={className} data-testid="agent-list-refilling" role="status">
      {AGENT_LIST_REFILLING}
    </p>
  );
}

export function QueryError({
  alert = true,
  callerMovesFocus = false,
  error,
  failure,
  message,
  onRetry,
  refused,
  retryLabel = "Retry",
  retryName,
  retryRef,
  retrying = false,
  tone,
}: QueryErrorProps): ReactNode {
  const refilling = isAgentListRefilling(error);
  const helps = canReadAgain(error);
  const [helped, setHelped] = useState(helps);
  if (!retrying && helped !== helps) setHelped(helps);
  const offersRetry = onRetry !== undefined && helped;
  const readPress = useReadPress(retrying, () => onRetry?.());
  const words = usePageWords();
  const onPage = words !== null;
  const quiet = onPage ? pageQuietText : textSecondaryOnSurface;
  const note = {
    alert: alert && !refilling,
    palette: onPage ? ("page" as const) : undefined,
    retry: offersRetry
      ? {
          held: retrying,
          label: retryLabel,
          marks: words?.pageChrome,
          name: retryName,
          onPress: callerMovesFocus ? () => void onRetry() : readPress.onClick,
          ref: retryRef,
          refused,
        }
      : undefined,
    tone: refilling ? quiet : tone,
  };
  return refilling ? (
    <RefusalNote {...note}>
      <AgentListRefilling className={onPage ? quiet : undefined} />
    </RefusalNote>
  ) : (
    <RefusalNote {...note} times={failure} words={message} />
  );
}
