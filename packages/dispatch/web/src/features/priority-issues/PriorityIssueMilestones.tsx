import type { IssueListItemV2 } from "@legion/contracts/dispatch-api-v2";
import { useQuery } from "@tanstack/react-query";
import type { Row } from "@tanstack/react-table";
import { Fragment, type ReactNode } from "react";
import { Link } from "react-router-dom";

import { drawsPinnedDivider } from "../../components/DataTable";
import { StatusPill } from "../../components/list/status";
import { statusText } from "../../lib/issue-status";
import { surfaceMutedHoverBg, textMutedOnCanvas } from "../../theme/classes";
import {
  borderDefault,
  dangerText,
  linkHoverText,
  linkText,
  surfaceBg,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import {
  type MilestoneAsk,
  type MilestoneSign,
  SignGlyph,
  signLook,
} from "../issue-page/timeline/milestone-entry";
import { AgentName } from "../refs/AgentName";
import { buildIssuePath } from "../refs/page-routes";
import {
  type DayWords,
  forecastPiece,
  lineDay,
  type MilestoneLine,
  PRIORITY_ISSUE_WORDS,
  type StatePiece,
} from "./priority-issue-lines";
import type { PriorityIssueItem } from "./priority-issues-model";
import { milestoneMembersQuery } from "./priority-issues-read";

const BLOCKED_SIGN: MilestoneSign = {
  by: "owner",
  found: { from: "nothing", kind: "not_started" },
  kind: "blocked",
  note: null,
  setAt: undefined,
  setBy: undefined,
};

/** The amber of the blocked sign, so "1 blocked" has the colour of the ring it counts. */
export const BLOCKED_TONE = signLook(BLOCKED_SIGN).tone;

const MOST_WAITS = 2;

function askPath(ask: MilestoneAsk): string {
  return buildIssuePath({ id: ask.id, key: ask.issue_key, kind: "ask" });
}

function issuePath(key: string): string {
  return buildIssuePath({ key, kind: "issue" });
}

export function Piece({ piece }: { piece: StatePiece }): ReactNode {
  if (piece.tone === "late")
    return <span className={`font-medium ${dangerText}`}>{piece.text}</span>;
  if (piece.tone === "blocked")
    return <span className={`font-medium ${BLOCKED_TONE}`}>{piece.text}</span>;
  if (piece.tone === "you")
    return <span className={`font-medium ${textPrimaryOnCanvas}`}>{piece.text}</span>;
  if (piece.tone === "quiet") return <span className={textMutedOnCanvas}>{piece.text}</span>;
  return <span>{piece.text}</span>;
}

/** The ring at a fixed size, centred on the first line of the name beside it. */
function Ring({ sign }: { sign: MilestoneSign }): ReactNode {
  return (
    <span className="flex h-5 w-5 shrink-0 items-center [&>svg]:mr-0">
      <SignGlyph sign={sign} />
    </span>
  );
}

function Name({ children, line }: { children?: ReactNode; line: MilestoneLine }): ReactNode {
  return (
    <span
      className={`flex min-w-0 items-start gap-2 pl-6 text-sm ${line.done ? textSecondaryOnCanvas : textPrimaryOnCanvas}`}
    >
      <Ring sign={line.sign} />
      <span className="block min-w-0 space-y-1">
        <span className="block break-words">{line.name}</span>
        {children}
      </span>
    </span>
  );
}

function Waits({ line }: { line: MilestoneLine }): ReactNode {
  const named = [
    ...line.waitsIssues.map((key) => ({ key, link: true })),
    ...line.waitsMilestones.map((place) => ({
      key: PRIORITY_ISSUE_WORDS.milestone_place(place),
      link: false,
    })),
  ];
  if (named.length === 0 && line.waitsMore === 0) return null;
  const shown = named.slice(0, MOST_WAITS);
  const more = named.length - shown.length + line.waitsMore;
  return (
    <span>
      {`${PRIORITY_ISSUE_WORDS.needs} `}
      {shown.map((one, at) => (
        <Fragment key={one.key}>
          {at === 0
            ? null
            : more === 0 && at === shown.length - 1
              ? ` ${PRIORITY_ISSUE_WORDS.and} `
              : ", "}
          {one.link ? (
            <Link className={`${linkText} ${linkHoverText}`} to={issuePath(one.key)}>
              {one.key}
            </Link>
          ) : (
            one.key
          )}
        </Fragment>
      ))}
      {more === 0 ? null : ` ${PRIORITY_ISSUE_WORDS.and_more(more)}`}
    </span>
  );
}

function WaitingOnYou({ asks }: { asks: readonly MilestoneAsk[] }): ReactNode {
  const first = asks[0];
  if (first === undefined) return null;
  return (
    <Link
      aria-label={PRIORITY_ISSUE_WORDS.waiting_on_you_title(first.title)}
      className={`font-medium ${linkText} ${linkHoverText}`}
      to={askPath(first)}
    >
      {asks.length === 1
        ? PRIORITY_ISSUE_WORDS.waiting_on_you
        : `${PRIORITY_ISSUE_WORDS.waiting_on_you}, ${asks.length}`}
    </Link>
  );
}

function StateWords({ line }: { line: MilestoneLine }): ReactNode {
  const look = signLook(line.sign);
  return (
    <span
      className={`flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-1 text-xs ${textSecondaryOnCanvas}`}
    >
      {line.done ? null : look.words === undefined ? (
        <span>{look.state}</span>
      ) : (
        <span className={`font-medium ${look.tone}`}>{look.words}</span>
      )}
      <WaitingOnYou asks={line.forYou} />
      {line.asksOthers === 0 ? null : (
        <span>{PRIORITY_ISSUE_WORDS.asks_others(line.asksOthers)}</span>
      )}
      <Waits line={line} />
    </span>
  );
}

function Forecast({ days, line }: { days: DayWords; line: MilestoneLine }): ReactNode {
  const piece = forecastPiece(line, days);
  if (piece === undefined) return null;
  return (
    <span className="block" data-priority-issue-forecast="">
      <Piece piece={piece} />
    </span>
  );
}

function Days({ days, line }: { days: DayWords; line: MilestoneLine }): ReactNode {
  return (
    <span className={`block text-xs ${textSecondaryOnCanvas}`}>
      <Piece piece={lineDay(line, days)} />
      <Forecast days={days} line={line} />
    </span>
  );
}

function Holder({ holder }: { holder: IssueListItemV2 | undefined }): ReactNode {
  const claim = holder?.claim;
  if (holder === undefined || claim == null || holder.closed_at !== null) return null;
  return (
    <span
      className={`min-w-0 break-words ${textSecondaryOnCanvas}`}
      title={PRIORITY_ISSUE_WORDS.holder_since(new Date(claim.at).toLocaleString())}
    >
      <AgentName actor={claim.actor} />
    </span>
  );
}

function Work({
  holders,
  line,
  wide,
}: {
  holders: ReadonlyMap<string, IssueListItemV2> | undefined;
  line: MilestoneLine;
  wide: boolean;
}): ReactNode {
  if (line.members.length === 0) {
    return line.done ? null : (
      <span className={`block text-xs ${textMutedOnCanvas}`}>
        {PRIORITY_ISSUE_WORDS.no_members}
      </span>
    );
  }
  return (
    <ul className="space-y-1 text-xs">
      {line.members.map((member) => (
        <li
          className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1"
          data-priority-issue-member={member.key}
          key={member.key}
        >
          <Link className={`font-semibold ${linkText} ${linkHoverText}`} to={issuePath(member.key)}>
            {member.key}
          </Link>
          {wide ? (
            <span className={`min-w-0 break-words ${textSecondaryOnCanvas}`}>{member.title}</span>
          ) : null}
          <StatusPill status={member.status}>{statusText(member.status)}</StatusPill>
          <Holder holder={holders?.get(member.key)} />
        </li>
      ))}
      {line.membersMore === 0 ? null : (
        <li className={textMutedOnCanvas}>{PRIORITY_ISSUE_WORDS.and_more(line.membersMore)}</li>
      )}
    </ul>
  );
}

function useHolders(lines: readonly MilestoneLine[]) {
  const keys = lines.flatMap((line) =>
    line.members.filter((member) => member.closed_at === null).map(({ key }) => key)
  );
  return useQuery(milestoneMembersQuery([...new Set(keys)])).data;
}

function cellOf(
  id: string,
  line: MilestoneLine,
  days: DayWords,
  holders: ReadonlyMap<string, IssueListItemV2> | undefined,
  compact: boolean
): ReactNode {
  if (id === "title") {
    if (!compact) return <Name line={line} />;
    return (
      <Name line={line}>
        <span className="flex min-w-0 flex-wrap items-start gap-x-2 gap-y-1">
          {line.done ? null : <StateWords line={line} />}
          <Days days={days} line={line} />
          <Work holders={holders} line={line} wide={false} />
        </span>
      </Name>
    );
  }
  if (id === "state") return <StateWords line={line} />;
  if (id === "next") return <Days days={days} line={line} />;
  if (id === "status") return <Work holders={holders} line={line} wide />;
  return null;
}

/** The rows of an opened issue's milestones, under its row, in the table's own columns. */
export function MilestoneRows({
  compact,
  days,
  item,
  row,
}: {
  compact: boolean;
  days: DayWords;
  item: PriorityIssueItem;
  row: Row<PriorityIssueItem>;
}): ReactNode {
  const lines = item.milestones.kind === "read" ? item.milestones.lines : [];
  const holders = useHolders(lines);
  const cells = row.getVisibleCells();
  if (item.milestones.kind !== "read") return null;
  const drawn = lines.length === 0 ? [undefined] : lines;
  if (compact) {
    return drawn.map((line) => (
      <tr
        className={`align-top ${surfaceMutedHoverBg}`}
        data-priority-issue-milestone={line?.id ?? "none"}
        data-priority-issue-of={item.issue.key}
        key={line?.id ?? "none"}
      >
        <td className={`border-b px-2 py-2 ${borderDefault}`} colSpan={cells.length}>
          {line === undefined ? (
            <span className={`block pl-6 text-xs ${textMutedOnCanvas}`}>
              {PRIORITY_ISSUE_WORDS.none}
            </span>
          ) : (
            cellOf("title", line, days, holders, true)
          )}
        </td>
      </tr>
    ));
  }
  return drawn.map((line) => (
    <tr
      className={`align-top hover:*:data-pinned:bg-inherit ${surfaceMutedHoverBg}`}
      data-priority-issue-milestone={line?.id ?? "none"}
      data-priority-issue-of={item.issue.key}
      key={line?.id ?? "none"}
    >
      {cells.map((cell) => {
        const pinned = cell.column.getIsPinned() === "left";
        return (
          <td
            className={`overflow-hidden border-b px-2 py-2 ${borderDefault} ${pinned ? `sticky z-10 ${surfaceBg}` : ""} ${drawsPinnedDivider(cell.column, false) ? "border-r" : ""}`}
            data-pinned={pinned || undefined}
            key={cell.id}
            style={{
              left: pinned ? cell.column.getStart("left") : undefined,
              width: cell.column.getSize(),
            }}
          >
            {line === undefined ? (
              cell.column.id === "title" ? (
                <span className={`block pl-6 text-xs ${textMutedOnCanvas}`}>
                  {PRIORITY_ISSUE_WORDS.none}
                </span>
              ) : null
            ) : (
              cellOf(cell.column.id, line, days, holders, compact)
            )}
          </td>
        );
      })}
    </tr>
  ));
}
