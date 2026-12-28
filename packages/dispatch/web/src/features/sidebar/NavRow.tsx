import { Status } from "@legion/design/forms";
import { CONTROL_FACE, CONTROL_TARGET } from "@legion/design/ui/compact";
import { DeferredTooltip as Tooltip } from "@legion/design/ui/deferred-tooltip";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";
import { AgentName } from "../refs/AgentName";
import { WorkspaceLink } from "../refs/WorkspaceLink";
import { keyTokens } from "../shell/keymap";
import { NavCount } from "./NavCount";

export function NavSurface({ children }: { children: ReactNode }) {
  return (
    <nav
      aria-label="Navigation"
      className="flex w-full min-w-0 flex-col gap-2 bg-surface text-text md:any-pointer-coarse:gap-4"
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
  countLabel?: string;
  detail?: string;
  description?: string;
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
  countLabel,
  description,
  detail,
  label,
  onNavigate,
  pending,
  replace = false,
  shortcut = "Enter",
  status,
  to,
}: NavRowProps) {
  const RowLink = agent ? WorkspaceLink : Link;
  const title = detail ? `${label} ${detail}` : label;
  return (
    <Tooltip label={description ?? title} shortcut={keyTokens(shortcut).join(" ")}>
      <RowLink
        aria-current={active ? "page" : undefined}
        aria-label={agent ? label : countLabel ? `${label} ${countLabel}` : undefined}
        className={`${CONTROL_FACE} ${CONTROL_TARGET} flex! min-h-0! min-w-0 flex-auto items-center gap-2 rounded-md px-2 text-sm text-text hover:bg-surface-hover focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-focus aria-[current=page]:bg-surface-muted-strong aria-[current=page]:text-text aria-[current=page]:hover:bg-surface-muted-strong forced-colors:aria-[current=page]:underline`}
        data-design-focus=""
        data-inbox-count-pending={pending || undefined}
        data-slot="nav-row"
        onClick={onNavigate}
        replace={replace}
        to={to}
      >
        {status ? <Status value={{ domain: "issue", state: status }} /> : null}
        {agent ? (
          <AgentName
            className="min-w-0 flex-1 [&[data-agent-state=running]>[role=img]]:bg-success [&[data-agent-state=not-running]>[role=img]]:border-text-muted"
            kind="static"
            sessionId={agent}
            storedTitle={label}
          />
        ) : (
          <span className="shrink-0 font-medium">{label}</span>
        )}
        {description ? <span className="sr-only">{description}</span> : null}
        {detail ? (
          <span className="line-clamp-1 min-w-0 flex-1 wrap-anywhere text-text-muted">
            {detail}
          </span>
        ) : null}
        {countLabel ? (
          <span className="ml-auto text-xs text-text-muted tabular-nums">{countLabel}</span>
        ) : (
          <span className="ml-auto">
            <NavCount attention={attention} value={count} />
          </span>
        )}
      </RowLink>
    </Tooltip>
  );
}
