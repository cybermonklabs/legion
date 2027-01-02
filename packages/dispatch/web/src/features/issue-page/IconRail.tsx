import { Icon, IconButton, type IconName, PaletteScope } from "@legion/design/ui";
import { type ReactNode, useRef } from "react";
import { Link } from "react-router-dom";

import type { SignedInUser } from "../../api/queries";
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
import type { OpenNavigation, ShellSearchOpening } from "../shell/shell-navigation";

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
  onOpenNavigation: OpenNavigation;
  project: string | undefined;
  search: ShellSearchOpening;
  user: SignedInUser;
}): ReactNode {
  const rail = useRef<HTMLElement>(null);
  useColumnSide(rail, true);
  return (
    <nav
      aria-label="App"
      className={`fixed inset-y-0 left-0 z-(--layer-page-bar) flex w-14 flex-col overflow-y-auto py-2 ${iconRailBg} ${iconRailText}`}
      data-testid="icon-rail"
      ref={rail}
    >
      <Link
        aria-label="Dispatch"
        className={`mb-3 flex h-10 shrink-0 items-center justify-center ${focusVisibleRing}`}
        to="/"
      >
        <i aria-hidden="true" className={`block size-3 rounded-full ${iconRailAccentBg}`} />
      </Link>
      {/* biome-ignore lint/plugin/native-control: the rail draws this control as a full-width row, as it draws its links; the design IconButton draws only a square button */}
      <button
        aria-expanded={search.open}
        aria-haspopup="dialog"
        aria-label="Search and actions"
        className={`flex h-10 w-full shrink-0 items-center justify-center ${iconRailHoverBg} ${focusVisibleRing}`}
        onClick={search.onOpen}
        type="button"
      >
        <Icon name="search" />
      </button>
      <RailLink
        icon="inbox"
        label={inboxCount === undefined || inboxCount === 0 ? "Inbox" : `Inbox ${inboxCount}`}
        to="/"
      />
      <RailLink icon="agents" label="Agents" to="/agents" />
      <RailLink icon="priorities" label="Priorities" to={PRIORITIES_PATH} />
      {}
      {project === undefined ? null : (
        <RailLink
          current
          icon="project"
          label={project}
          to={buildProjectPath({ kind: "project", project })}
        />
      )}
      <div className="flex-1" />
      {user.kind === "user" ? <RailLink icon="settings" label="Settings" to="/settings" /> : null}
      <PaletteScope name="icon-rail">
        <div className="flex h-10 shrink-0 items-center justify-center any-pointer-coarse:h-11">
          <IconButton
            aria-expanded={navigationOpen}
            aria-haspopup="dialog"
            icon="chevron-right"
            label="Open navigation"
            onClick={onOpenNavigation}
          />
        </div>
      </PaletteScope>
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
  icon: IconName;
  label: string;
  to: string;
}): ReactNode {
  return (
    <Link
      aria-current={current ? "true" : undefined}
      aria-label={label}
      className={`flex h-10 w-full shrink-0 items-center justify-center ${
        current ? iconRailActive : iconRailHoverBg
      } ${focusVisibleRing}`}
      to={to}
    >
      <Icon name={icon} />
    </Link>
  );
}
