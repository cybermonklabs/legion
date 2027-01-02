import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import { exactTimeLabel } from "../../components/list/age";
import { safeExternalHref } from "../../lib/external-href";
import { textMutedOnCanvas } from "../../theme/classes";
import { borderDefault, linkHoverText, linkText } from "../../theme/shell-classes";
import { AgentName } from "../refs/AgentName";
import { buildIssuePath, buildPersonPath } from "../refs/page-routes";
import type { StuckActor, StuckWait } from "./stuck-answer";
import type { StuckGroup, StuckItem } from "./stuck-groups";
import { heldWords } from "./stuck-words";

const LINK = `truncate ${linkText} ${linkHoverText}`;

const ROW =
  "grid items-center gap-x-3 border-b py-0.5 md:h-10 md:py-0 " +
  "grid-cols-[minmax(0,1fr)_auto] " +
  "md:grid-cols-[minmax(0,2.4fr)_minmax(0,1.3fr)_3.5rem_minmax(0,11rem)]";

function WaitLink({ item, wait }: { readonly item: StuckItem; readonly wait: StuckWait }) {
  const label = wait.label;
  if (wait.ask !== null) {
    return (
      <Link
        className={LINK}
        to={buildIssuePath({ id: wait.ask, key: wait.issue ?? item.id, kind: "ask" })}
      >
        {label}
      </Link>
    );
  }
  if (wait.issue !== null) {
    return (
      <Link className={LINK} to={buildIssuePath({ key: wait.issue, kind: "issue" })}>
        {label}
      </Link>
    );
  }
  if (wait.session !== null) {
    return <AgentName className={LINK} inline sessionId={wait.session} storedTitle={label} />;
  }
  const href = wait.url === null ? null : safeExternalHref(wait.url);
  if (href !== null) {
    return (
      <a className={LINK} href={href} rel="noreferrer" target="_blank">
        {label}
      </a>
    );
  }
  return <span className="truncate">{label}</span>;
}

function WhoMoves({ actor }: { readonly actor: StuckActor }): ReactNode {
  if (actor.session !== null) {
    return (
      <AgentName
        className="truncate"
        inline
        sessionId={actor.session}
        storedTitle={actor.label ?? undefined}
      />
    );
  }
  if (actor.login !== null) {
    return (
      <Link className={LINK} to={buildPersonPath(actor.login)}>
        {actor.label ?? actor.login}
      </Link>
    );
  }
  if (actor.label !== null) return <span className="truncate">{actor.label}</span>;
  return (
    <span className={textMutedOnCanvas} title="Nobody can move it">
      —
    </span>
  );
}

function ItemName({ item }: { readonly item: StuckItem }): ReactNode {
  const shown = `${item.name} ${item.title}`.trim();
  if (item.outside) {
    const href = safeExternalHref(item.href);
    return href === null ? (
      <span className="truncate">{shown}</span>
    ) : (
      <a className={LINK} href={href} rel="noreferrer" target="_blank" title={shown}>
        <span className="font-medium">{item.name}</span> {item.title}
      </a>
    );
  }
  return (
    <Link className={LINK} title={shown} to={item.href}>
      <span className="font-medium">{item.name}</span> {item.title}
    </Link>
  );
}

function StuckRow({
  asOf,
  deep,
  item,
}: {
  readonly asOf: number;
  readonly deep: number;
  readonly item: StuckItem;
}): ReactNode {
  const { line } = item;
  const at = line.waits_on.since ?? line.last_moved_at;
  return (
    <>
      <li
        className={`${ROW} ${borderDefault}`}
        data-stuck-item={item.id}
        style={deep === 0 ? undefined : { paddingLeft: `${deep * 1.25}rem` }}
      >
        <div className="min-w-0 truncate text-sm">
          <ItemName item={item} />
        </div>
        <div
          className={`justify-self-end text-xs tabular-nums md:order-3 md:justify-self-start ${textMutedOnCanvas}`}
          title={exactTimeLabel(new Date(at))}
        >
          {heldWords(asOf - Date.parse(at))}
        </div>
        <div className="min-w-0 truncate text-sm md:order-2">
          <WaitLink item={item} wait={line.waits_on} />
        </div>
        <div className="min-w-0 justify-self-end truncate whitespace-nowrap text-sm md:order-4 md:justify-self-start">
          <WhoMoves actor={line.next_actor} />
        </div>
      </li>
      {item.children.map((child) => (
        <StuckRow asOf={asOf} deep={deep + 1} item={child} key={child.id} />
      ))}
    </>
  );
}

export function StuckList({
  asOf,
  groups,
}: {
  readonly asOf: string;
  readonly groups: readonly StuckGroup[];
}): ReactNode {
  const at = Date.parse(asOf);
  return (
    <div>
      {groups.map((group) => (
        <section aria-label={group.head} key={group.name}>
          <h2 className={`mt-4 mb-1 text-xs font-semibold uppercase ${textMutedOnCanvas}`}>
            {group.head} {group.items.length}
          </h2>
          <ul>
            {group.items.map((item) => (
              <StuckRow asOf={at} deep={0} item={item} key={item.id} />
            ))}
          </ul>
        </section>
      ))}
    </div>
  );
}
