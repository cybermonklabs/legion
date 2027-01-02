import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import { exactTimeLabel, Timestamp } from "../../components/list/age";
import { safeExternalHref } from "../../lib/external-href";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  borderDefault,
  card,
  linkHoverText,
  linkText,
  surfaceMutedBg,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { claimOf } from "../activity-shell/activity-claims";
import { ClaimNote } from "../activity-shell/ClaimNote";
import { buildAgentLivePath, buildIssuePath, buildPersonPath } from "../refs/page-routes";
import type { StuckActor, StuckWait } from "./stuck-answer";
import { otherIssues, type StuckLineRow } from "./stuck-lines";
import { creditedTo, pullName, STUCK_COLUMNS, WAIT_STARTED_NOT_KNOWN } from "./stuck-words";

const LINK = `underline ${linkText} ${linkHoverText}`;

const CELL = "px-4 py-3 align-top max-md:block max-md:px-0 max-md:py-0";

function AtLink({
  children,
  to,
}: {
  readonly children: ReactNode;
  readonly to: string;
}): ReactNode {
  return (
    <Link className={LINK} to={to}>
      {children}
    </Link>
  );
}

function OutsideLink({
  children,
  url,
}: {
  readonly children: ReactNode;
  readonly url: string;
}): ReactNode {
  const href = safeExternalHref(url);
  if (href === null) return children;
  return (
    <a className={LINK} href={href} rel="noreferrer" target="_blank">
      {children}
    </a>
  );
}

function Note({ children }: { readonly children: ReactNode }): ReactNode {
  return <p className={`mt-1 text-xs ${textMutedOnCanvas}`}>{children}</p>;
}

function Cell({
  children,
  label,
  wide = false,
}: {
  readonly children: ReactNode;
  readonly label: string;
  readonly wide?: boolean;
}): ReactNode {
  return (
    <td className={`${CELL}${wide ? " max-md:col-span-2" : ""}`}>
      <span
        aria-hidden="true"
        className={`mb-1 hidden text-xs max-md:block ${textMutedOnSurface}`}
        data-stuck-label={label}
      >
        {label}
      </span>
      {children}
    </td>
  );
}

function WaitTarget({
  issueKey,
  wait,
}: {
  readonly issueKey: string;
  readonly wait: StuckWait;
}): ReactNode {
  if (wait.ask !== null) {
    return (
      <AtLink to={buildIssuePath({ id: wait.ask, key: wait.issue ?? issueKey, kind: "ask" })}>
        {wait.label}
      </AtLink>
    );
  }
  if (wait.issue !== null) {
    return <AtLink to={buildIssuePath({ key: wait.issue, kind: "issue" })}>{wait.label}</AtLink>;
  }
  if (wait.session !== null) {
    return (
      <AtLink to={buildAgentLivePath({ left: wait.session, right: null })}>{wait.label}</AtLink>
    );
  }
  if (wait.url !== null) return <OutsideLink url={wait.url}>{wait.label}</OutsideLink>;
  return <>{wait.label}</>;
}

function ActorTarget({ actor }: { readonly actor: StuckActor }): ReactNode {
  const label = actor.label;
  if (label === null) return null;
  if (actor.session !== null) {
    return <AtLink to={buildAgentLivePath({ left: actor.session, right: null })}>{label}</AtLink>;
  }
  if (actor.login !== null) return <AtLink to={buildPersonPath(actor.login)}>{label}</AtLink>;
  if (actor.url !== null) return <OutsideLink url={actor.url}>{label}</OutsideLink>;
  return <>{label}</>;
}

function ItemCell({ row }: { readonly row: StuckLineRow }): ReactNode {
  const pull = row.pull;
  if (pull === null) {
    return (
      <Cell label={STUCK_COLUMNS[0]} wide>
        <AtLink to={buildIssuePath({ key: row.issue.key, kind: "issue" })}>{row.issue.key}</AtLink>{" "}
        <span>{row.issue.title}</span>
      </Cell>
    );
  }
  const credited = otherIssues(pull, row.issue.key);
  return (
    <Cell label={STUCK_COLUMNS[0]} wide>
      <span className={textMutedOnCanvas}>{row.issue.key} · </span>
      <OutsideLink url={pull.url}>{pullName(pull.repo, pull.number)}</OutsideLink>{" "}
      <span>{pull.title ?? ""}</span>
      {credited.length === 0 ? null : <Note>{creditedTo(credited)}</Note>}
    </Cell>
  );
}

function WaitStartedCell({
  asOf,
  wait,
}: {
  readonly asOf: string;
  readonly wait: StuckWait;
}): ReactNode {
  const claim = claimOf(wait.since, wait.since_unknown);
  return (
    <Cell label={STUCK_COLUMNS[2]}>
      <ClaimNote claim={claim} notKnown={WAIT_STARTED_NOT_KNOWN}>
        {(since) => (
          <>
            <Timestamp at={since} now={Date.parse(asOf)} />{" "}
            <time dateTime={since}>{exactTimeLabel(new Date(since))}</time>
          </>
        )}
      </ClaimNote>
      {wait.since_basis === null ? null : <Note>{wait.since_basis}</Note>}
    </Cell>
  );
}

function StuckRowLine({ asOf, row }: { readonly asOf: string; readonly row: StuckLineRow }) {
  const { line } = row;
  const actor = line.next_actor;
  const actorClaim = claimOf(
    actor.label,
    actor.label === null && actor.reason !== null
      ? { detail: actor.reason, reason: actor.kind }
      : null
  );
  return (
    <tr
      className={`border-b last:border-0 ${borderDefault} max-md:grid max-md:grid-cols-2 max-md:gap-x-3 max-md:gap-y-2 max-md:px-4 max-md:py-3`}
    >
      <ItemCell row={row} />
      <Cell label={STUCK_COLUMNS[1]}>
        <WaitTarget issueKey={row.issue.key} wait={line.waits_on} />
        {line.waits_on.reason === null ? null : <Note>{line.waits_on.reason}</Note>}
      </Cell>
      <WaitStartedCell asOf={asOf} wait={line.waits_on} />
      <Cell label={STUCK_COLUMNS[3]}>
        <Timestamp at={line.last_moved_at} now={Date.parse(asOf)} />{" "}
        <time dateTime={line.last_moved_at}>{exactTimeLabel(new Date(line.last_moved_at))}</time>
        <Note>{line.last_moved_by}</Note>
        {line.last_moved_reason === null ? null : <Note>{line.last_moved_reason}</Note>}
      </Cell>
      <Cell label={STUCK_COLUMNS[4]}>
        <ClaimNote claim={actorClaim} notKnown="No next actor is named">
          {() => <ActorTarget actor={actor} />}
        </ClaimNote>
        {actor.basis === null ? null : <Note>{actor.basis}</Note>}
        {actor.label === null || actor.reason === null ? null : <Note>{actor.reason}</Note>}
      </Cell>
    </tr>
  );
}

export function StuckTable({
  asOf,
  rows,
}: {
  readonly asOf: string;
  readonly rows: readonly StuckLineRow[];
}): ReactNode {
  return (
    <div className={`overflow-x-auto rounded-lg border ${card}`}>
      <table aria-label="Stuck work" className="w-full text-left text-sm max-md:block">
        <thead
          className={`border-b max-md:hidden ${surfaceMutedBg} ${borderDefault} ${textSecondaryOnSurface}`}
        >
          <tr>
            {STUCK_COLUMNS.map((column) => (
              <th className="px-4 py-3 font-semibold" key={column} scope="col">
                {column}
              </th>
            ))}
          </tr>
        </thead>
        <tbody className="max-md:block">
          {rows.map((row) => (
            <StuckRowLine asOf={asOf} key={row.id} row={row} />
          ))}
        </tbody>
      </table>
    </div>
  );
}
