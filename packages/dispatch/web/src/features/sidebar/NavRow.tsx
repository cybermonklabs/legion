import { IssueStatus } from "@legion/design/forms";
import { CONTROL_GAP, CONTROL_TARGET } from "@legion/design/ui";
import { DeferredTooltip as Tooltip } from "@legion/design/ui/deferred-tooltip";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";
import { TruncatedText } from "../../components/TruncatedText";
import { AgentName } from "../refs/AgentName";
import { WorkspaceLink } from "../refs/WorkspaceLink";
import { keyTokens } from "../shell/keymap";
import { NavCount } from "./NavCount";

export function NavSurface({ children }: { children: ReactNode }) {
  return (
    <nav
      aria-label="Navigation"
      className={`flex w-full min-w-0 flex-col bg-surface text-text ${CONTROL_GAP}`}
      data-slot="nav-surface"
    >
      {children}
    </nav>
  );
}

interface NavRowProps {
  label: string;
  to: string;
  onNavigate: (() => void) | undefined;
  count?: number | undefined;
  detail?: string;
  description?: string;
  tooltip?: string;
  status?: string;
  active?: boolean;
  shortcut?: string;
  pending?: boolean;
  agent?: string;
  replace?: boolean;
  attention?: boolean;
}

export function NavRow({
  active,
  agent,
  attention = false,
  count,
  description,
  detail,
  label,
  onNavigate,
  pending,
  replace = false,
  shortcut = "Enter",
  status,
  to,
  tooltip,
}: NavRowProps) {
  const RowLink = agent ? WorkspaceLink : Link;
  const words = tooltip ?? description ?? (detail ? `${label} ${detail}` : label);
  return (
    <Tooltip label={words} shortcut={keyTokens(shortcut).join(" ")}>
      <RowLink
        aria-current={active ? "page" : undefined}
        className={`${CONTROL_TARGET} flex! min-h-9! min-w-0 flex-auto flex-wrap items-center gap-x-2 rounded-md px-2 py-1 text-sm text-text md:min-h-7! hover:bg-surface-hover focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-focus aria-[current=page]:bg-surface-hover aria-[current=page]:text-accent forced-colors:aria-[current=page]:underline`}
        data-design-focus=""
        data-inbox-count-pending={pending || undefined}
        data-slot="nav-row"
        onClick={onNavigate}
        replace={replace}
        to={to}
      >
        {agent ? (
          <TruncatedText className="min-w-0 flex-1">
            <AgentName kind="static" sessionId={agent} storedTitle={undefined} />
          </TruncatedText>
        ) : (
          <span className="flex min-w-0 items-center gap-2 font-medium">
            {status ? (
              <span aria-hidden="true" className="inline-flex shrink-0 scheme-dark">
                <IssueStatus state={status} />
              </span>
            ) : null}
            <span className="min-w-0 wrap-anywhere">{label}</span>
          </span>
        )}
        {description ? <span className="sr-only">{description}</span> : null}
        {detail ? (
          <TruncatedText className="min-w-0 grow basis-16 text-text-muted">{detail}</TruncatedText>
        ) : null}
        {count === undefined ? null : (
          <span className="ml-auto flex">
            <NavCount attention={attention} value={count} />
          </span>
        )}
      </RowLink>
    </Tooltip>
  );
}
