import { Button, PaletteScope } from "@legion/design/ui";
import { type ReactNode, type Ref, useState } from "react";

import { AGENT_LIST_REFILLING, canReadAgain, isAgentListRefilling } from "../api/client";
import { pageChrome } from "../features/issue-page/page-structure";
import { pageFailedText } from "../theme/classes";
import { dangerText, pageQuietText, textSecondaryOnSurface } from "../theme/shell-classes";
import { useReadPress } from "./held-press";
import { useTooltips } from "./tooltips";

export interface QueryErrorProps {
  alert?: boolean;
  children?: ReactNode;
  compact?: boolean;
  error?: unknown;
  failure?: number | undefined;
  message: string;
  onRetry?: (() => unknown) | undefined;
  refused?: string | undefined;
  retryLabel?: string;
  retryName?: string;
  retryRef?: Ref<HTMLButtonElement> | undefined;
  retrying?: boolean;
  surface?: "app" | "page";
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
  children,
  compact = false,
  error,
  failure,
  message,
  onRetry,
  refused,
  retryLabel = "Retry",
  retryName,
  retryRef,
  retrying = false,
  surface = "app",
  tone = surface === "page" ? pageFailedText : dangerText,
}: QueryErrorProps): ReactNode {
  const refilling = isAgentListRefilling(error);
  const helps = canReadAgain(error);
  const [helped, setHelped] = useState(helps);
  if (!retrying && helped !== helps) setHelped(helps);
  const offersRetry = onRetry !== undefined && helped;
  const readPress = useReadPress(retrying, () => onRetry?.());
  const tooltips = useTooltips();
  const onPage = surface === "page";
  const role = refilling || !alert ? undefined : "alert";
  const quiet = onPage ? pageQuietText : textSecondaryOnSurface;
  const ink = refilling ? quiet : tone;
  return (
    <div
      className={`flex flex-wrap items-center gap-3 text-sm ${compact ? "min-w-0" : ""} ${onPage ? "" : ink}`}
      role={onPage ? undefined : role}
    >
      {refilling ? (
        <AgentListRefilling className={onPage ? ink : undefined} />
      ) : (
        <p
          className={`wrap-anywhere whitespace-pre-line ${compact ? "min-w-0" : ""} ${onPage ? ink : ""}`}
          key={failure}
          role={onPage ? role : undefined}
        >
          {message}
        </p>
      )}
      {!offersRetry && children == null ? null : (
        <span className="flex shrink-0 items-center gap-3 any-pointer-coarse:min-h-11">
          {offersRetry ? (
            <PaletteScope name={onPage || !tooltips ? "page" : null}>
              <Button
                {...(onPage ? pageChrome : undefined)}
                aria-label={retryName}
                onClick={onPage ? () => void onRetry() : readPress.onClick}
                pending={retrying}
                ref={retryRef}
                refused={refused}
                variant="link"
              >
                {retryLabel}
              </Button>
            </PaletteScope>
          ) : null}
          {children}
        </span>
      )}
    </div>
  );
}
