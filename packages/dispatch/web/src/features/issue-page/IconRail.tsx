import { type ReactNode, useRef } from "react";
import { Link } from "react-router-dom";

import type { AuthenticatedUser } from "../../api/types";
import { useColumnSide } from "../../hooks/useColumnEdges";
import {
  iconRailAccentBg,
  iconRailActive,
  iconRailBg,
  iconRailHoverBg,
  iconRailText,
} from "../../theme/classes";
import { focusVisibleRing } from "../../theme/shell-classes";
import { PRIORITIES_PATH } from "../priorities/priority-routes";
import { buildProjectPath } from "../refs/page-routes";
import type { ShellSearch } from "../shell/shell-navigation";

export function IconRail({
  inboxCount,
  navigationOpen,
  onOpenNavigation,
  project,
  search,
  user,
}: {
  inboxCount: number | undefined;
  navigationOpen: boolean;
  onOpenNavigation: () => void;
  project: string | undefined;
  search: ShellSearch;
  user: AuthenticatedUser;
}): ReactNode {
  const rail = useRef<HTMLElement>(null);
  useColumnSide(rail, true);
  return (
    <nav
      aria-label="App"
      className={`fixed inset-y-0 left-0 z-10 flex w-14 flex-col overflow-y-auto py-2.5 ${iconRailBg} ${iconRailText}`}
      data-testid="icon-rail"
      ref={rail}
    >
      <Link
        aria-label="Dispatch"
        className={`mb-3 flex h-10 shrink-0 items-center px-[22px] ${focusVisibleRing}`}
        to="/"
      >
        <i aria-hidden="true" className={`block size-3 rounded-full ${iconRailAccentBg}`} />
      </Link>
      {/* biome-ignore lint/plugin/native-control: the icon rail draws its own controls, as its Open navigation button does; the design Button takes no className, so it cannot draw this control */}
      <button
        aria-expanded={search.open}
        aria-haspopup="dialog"
        aria-label="Search and actions"
        className={`flex h-10 w-full shrink-0 items-center justify-center ${iconRailHoverBg} ${focusVisibleRing}`}
        onClick={search.onOpen}
        type="button"
      >
        {SEARCH_ICON}
      </button>
      <RailLink
        icon={INBOX_ICON}
        label={inboxCount === undefined || inboxCount === 0 ? "Inbox" : `Inbox ${inboxCount}`}
        to="/"
      />
      <RailLink icon={AGENTS_ICON} label="Agents" to="/agents" />
      <RailLink icon={PRIORITIES_ICON} label="Priorities" to={PRIORITIES_PATH} />
      {}
      {project === undefined ? null : (
        <RailLink
          current
          icon={PROJECT_ICON}
          label={project}
          to={buildProjectPath({ kind: "project", project })}
        />
      )}
      <div className="flex-1" />
      {user.kind === "user" ? (
        <RailLink icon={SETTINGS_ICON} label="Settings" to="/settings" />
      ) : null}
      <button
        aria-expanded={navigationOpen}
        aria-haspopup="dialog"
        aria-label="Open navigation"
        className={`flex h-10 w-full shrink-0 items-center px-[18px] ${iconRailHoverBg} ${focusVisibleRing}`}
        onClick={onOpenNavigation}
        type="button"
      >
        {EXPAND_ICON}
      </button>
    </nav>
  );
}

function RailLink({
  current = false,
  icon,
  label,
  to,
}: {
  current?: boolean;
  icon: ReactNode;
  label: string;
  to: string;
}): ReactNode {
  return (
    <Link
      aria-current={current ? "true" : undefined}
      aria-label={label}
      className={`flex h-10 w-full shrink-0 items-center px-[18px] ${
        current ? iconRailActive : iconRailHoverBg
      } ${focusVisibleRing}`}
      to={to}
    >
      {icon}
    </Link>
  );
}

function icon(children: ReactNode): ReactNode {
  return (
    <svg
      aria-hidden="true"
      className="size-5 shrink-0"
      fill="none"
      stroke="currentColor"
      strokeWidth="1.6"
      viewBox="0 0 20 20"
    >
      {children}
    </svg>
  );
}

const INBOX_ICON = icon(
  <>
    <path d="M3 11l2-7h10l2 7v5H3z" />
    <path d="M3 11h4l1 2h4l1-2h4" />
  </>
);
const AGENTS_ICON = icon(
  <>
    <circle cx="10" cy="7" r="3" />
    <path d="M4 17c1-3.5 3.3-5 6-5s5 1.5 6 5" />
  </>
);
const PRIORITIES_ICON = icon(
  <>
    <path d="M5 17V3" />
    <path d="M5 4h10l-2.5 3.5L15 11H5" />
  </>
);
const PROJECT_ICON = icon(<path d="M3 6h5l1.5 2H17v8H3z" />);
const SETTINGS_ICON = icon(
  <>
    <circle cx="10" cy="10" r="2.5" />
    <path d="M10 2.5v2M10 15.5v2M2.5 10h2M15.5 10h2M4.7 4.7l1.4 1.4M13.9 13.9l1.4 1.4M4.7 15.3l1.4-1.4M13.9 6.1l1.4-1.4" />
  </>
);
const EXPAND_ICON = icon(<path d="M7 5l5 5-5 5" />);
const SEARCH_ICON = icon(
  <path d="M8.75 3.5a5.25 5.25 0 1 0 0 10.5 5.25 5.25 0 0 0 0-10.5ZM12.6 12.6l3.9 3.9" />
);
