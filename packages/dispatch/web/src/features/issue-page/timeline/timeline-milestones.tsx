import { DisclosureButton } from "@legion/design/ui";
import { Fragment } from "react";
import { Link } from "react-router-dom";
import { statusText } from "../../../lib/issue-status";
import {
  pageMarkBg,
  pagePaperBg,
  pageTimelineDocument,
  pageTimelineExpected,
  pageTimelineExpectedLate,
  pageTimelineLate,
} from "../../../theme/classes";
import { focusVisibleRing } from "../../../theme/shell-classes";
import { buildInboxPath } from "../../inbox/inbox-route";
import { actorLabelText } from "../../refs/AgentName";
import { buildIssuePath } from "../../refs/page-routes";
import { authorText, pageChrome } from "../page-marks";
import { iso } from "../plan-filter/GanttTimeMarks";
import { MINUTE } from "../plan-filter/gantt-time";
import { asksForReader, type MilestoneAsk, NeedsYouLink, useReader } from "./milestone-asks";
import { compactMilestoneWords } from "./milestone-dates";
import { MilestoneDueControl } from "./milestone-due-control";
import { type MilestoneSign, SignGlyph, signLook } from "./milestone-sign";
import type { MilestoneStanding } from "./milestone-standing";
import { childIssueHref, type Frame, type RowParts, share } from "./TimelineRows";
import { hoursWords, instant, type Span } from "./timeline-arithmetic";
import type { MilestoneItem, MilestoneMember } from "./timeline-milestone-rows";
import { TIMELINE_WORDS } from "./timeline-words";

const BAR = "absolute top-[13px] block h-3 rounded-xs max-[761px]:top-[3px]";
export const MILESTONE_WORKED_LOOK = pageTimelineDocument;
export const MILESTONE_EXPECTED_LOOK = pageTimelineExpected;
export const MILESTONE_LATE_WORKED_LOOK = pageTimelineLate;
export const MILESTONE_LATE_EXPECTED_LOOK = pageTimelineExpectedLate;
const DUE_SHAPE = "rotate-45 rounded-xs border-[1.5px]";
export const MILESTONE_DUE_LOOK = `${DUE_SHAPE} border-page-ink bg-page-paper`;
const MILESTONE_LATE_DUE_LOOK = `${DUE_SHAPE} border-page-failed ${pageTimelineLate}`;

function dueDayOf(standing: MilestoneStanding, frame: Frame): string | undefined {
  return standing.due === undefined ? undefined : frame.day(standing.due - 1);
}

function lateAfterDue(standing: MilestoneStanding): boolean {
  return standing.state.kind === "open" || standing.state.kind === "empty";
}

interface WordPiece {
  readonly silent?: true;
  readonly text: string;
  readonly tone?: "blocked" | "failed" | "quiet";
}

/** The words a milestone's row in a pane says beside its bar. */
const PANE_FACT_WORDS = {
  blocked: "Blocked",
  waiting_on_you: "Waiting on you",
  late: (day: string) => `Late: due ${day}`,
  late_expected: (day: string) => `Late: ${day}`,
  likely_late: (day: string) => `Likely late: ${day}`,
} as const;

/** How far past a bar's end, in px, the words after it need the track to reach; nearer the
 *  track's end they stand before the bar's end. */
const PANE_FACTS_ROOM = 160;

/** Whether a milestone still to deliver is late - its due day is over, or, without one, its
 *  expected day is - or likely late: expected on or after its due day, or so a certain forecast
 *  says. */
function paneLateness(item: MilestoneItem, now: number): "late" | "likely_late" | undefined {
  if (!lateAfterDue(item.standing)) return undefined;
  const due = item.standing.due;
  const at = item.estimate?.at;
  if (due === undefined ? at !== undefined && at <= now : now >= due) return "late";
  if (due === undefined) return undefined;
  return (at !== undefined && at >= due) || certainForecast(item) !== undefined
    ? "likely_late"
    : undefined;
}

/** A milestone's words in a pane, right after its bar's end on its track, and only for what needs
 *  the reader: "Waiting on you" while it waits for a question asked of the reader, as a link that
 *  opens the question in the Inbox; "Late" or "Likely late" with its day, in red; "Blocked". Near
 *  the track's end they stand before the bar's end. The row's dates stay for a screen reader
 *  (`compactMilestoneWords`), and its open details say them. */
function CompactFacts({ frame, item }: { frame: Frame; item: MilestoneItem }) {
  const { sign, spans, standing } = item;
  const asks = asksForReader(item.milestone, standing, useReader());
  const { words } = compactMilestoneWords(item, frame.now, frame.day);
  const lateness = paneLateness(item, frame.now);
  const blocked = sign.kind === "blocked";
  const heard = <span className="sr-only">{words}</span>;
  if (asks.length === 0 && lateness === undefined && !blocked) return heard;
  const end = Math.max(
    ...[spans.expected?.to, spans.worked?.to, standing.due].flatMap((at) => at ?? [])
  );
  const place = Number.isFinite(end) ? Math.min(100, Math.max(0, share(frame.axis, end))) : 0;
  const before = ((100 - place) / 100) * frame.room < PANE_FACTS_ROOM;
  const lateDay = item.estimate?.at ?? standing.due;
  const firstAsk = asks[0];
  return (
    <>
      {heard}
      <span
        className={`pointer-events-auto absolute top-1/2 inline-flex -translate-y-1/2 items-center gap-2 px-1 whitespace-nowrap ${pagePaperBg}`}
        data-timeline-milestone-facts=""
        style={before ? { right: `${100 - place}%` } : { left: `${place}%` }}
        {...pageChrome}
      >
        {firstAsk === undefined ? null : (
          <Link
            aria-label={TIMELINE_WORDS.needs_you_title(firstAsk.title)}
            className={`font-semibold text-page-step underline-offset-2 hover:underline ${focusVisibleRing}`}
            data-timeline-milestone-needs-you={firstAsk.id}
            tabIndex={-1}
            to={inboxAskPath(firstAsk)}
          >
            {PANE_FACT_WORDS.waiting_on_you}
          </Link>
        )}
        {lateness === undefined || lateDay === undefined ? null : (
          <span
            className="font-semibold text-page-failed"
            data-timeline-milestone-late={lateness === "late" ? "late" : "likely-late"}
          >
            {lateness === "likely_late"
              ? PANE_FACT_WORDS.likely_late(frame.day(lateDay))
              : standing.due === undefined
                ? PANE_FACT_WORDS.late_expected(frame.day(lateDay))
                : PANE_FACT_WORDS.late(frame.day(standing.due - 1))}
          </span>
        )}
        {blocked ? (
          <span
            className={`font-semibold ${signLook(sign).tone}`}
            data-timeline-milestone-blocked=""
          >
            {PANE_FACT_WORDS.blocked}
          </span>
        ) : null}
      </span>
    </>
  );
}

function certainForecast(
  item: MilestoneItem
): { readonly at: number; readonly sooner: boolean } | undefined {
  const state = item.standing.state;
  return state.kind === "open" && state.finish?.lateness === "late" ? state.finish : undefined;
}

function pastDue(item: MilestoneItem, now: number): boolean {
  const due = item.standing.due;
  if (due === undefined || !lateAfterDue(item.standing)) return false;
  return (
    now >= due ||
    (item.estimate !== undefined && item.estimate.at >= due) ||
    certainForecast(item) !== undefined
  );
}

export function milestonePieces(item: MilestoneItem, frame: Frame): readonly WordPiece[] {
  const pieces = datePieces(item, frame);
  if (item.sign.kind !== "blocked") return pieces;
  const reason = TIMELINE_WORDS.milestone_blocked_reason(item.sign.note);
  const [first, ...rest] = pieces;
  return [
    {
      silent: true,
      text: TIMELINE_WORDS.milestone_blocked_lead(reason !== undefined),
      tone: "blocked",
    },
    ...(reason === undefined ? [] : [{ text: ` ${reason}`, tone: "blocked" as const }]),
    ...(first === undefined ? [] : [{ ...first, text: ` ${first.text.trimStart()}` }]),
    ...rest,
  ];
}

function datePieces(item: MilestoneItem, frame: Frame): readonly WordPiece[] {
  const { estimate, standing } = item;
  const state = standing.state;
  if (state.kind === "done") {
    return [{ text: TIMELINE_WORDS.milestone_done(frame.day(state.at), state.daysLate) }];
  }
  if (state.kind === "finished") {
    return [
      {
        text:
          state.from === "issues"
            ? TIMELINE_WORDS.milestone_issues_closed
            : TIMELINE_WORDS.milestone_finished,
      },
    ];
  }
  if (
    state.kind === "empty" &&
    estimate === undefined &&
    item.members.length === 0 &&
    item.membersMore === 0 &&
    item.waitsFor.length === 0 &&
    item.waitsMore === 0 &&
    standing.due === undefined
  ) {
    return [{ text: TIMELINE_WORDS.milestone_empty }];
  }
  const due = dueDayOf(standing, frame);
  const lead: WordPiece =
    due === undefined
      ? { text: TIMELINE_WORDS.milestone_no_due }
      : pastDue(item, frame.now)
        ? { text: TIMELINE_WORDS.milestone_late(due), tone: "failed" }
        : { text: TIMELINE_WORDS.milestone_due(due) };
  const forecast = certainForecast(item);
  const pieces = ((): readonly WordPiece[] => {
    if (estimate === undefined) return [lead, { text: TIMELINE_WORDS.milestone_no_estimate }];
    const day = frame.day(estimate.at);
    if (estimate.at <= frame.now) {
      return [lead, { text: TIMELINE_WORDS.milestone_expected_passed(day), tone: "failed" }];
    }
    const firstAt = estimate.firstAt;
    return firstAt === undefined || frame.sameDay(firstAt, estimate.at)
      ? [lead, { text: TIMELINE_WORDS.milestone_expected(day) }]
      : [
          lead,
          { text: TIMELINE_WORDS.milestone_expected_moved(day) },
          { text: TIMELINE_WORDS.milestone_first_said(frame.day(firstAt)), tone: "quiet" },
        ];
  })();
  return forecast === undefined
    ? pieces
    : [
        ...pieces,
        {
          text: TIMELINE_WORDS.milestone_forecast_late(frame.day(forecast.at), forecast.sooner),
          tone: "failed",
        },
      ];
}

export function milestoneWords(item: MilestoneItem, frame: Frame): string {
  return milestonePieces(item, frame)
    .map((piece) => piece.text)
    .join("");
}

const TONES = { failed: "whitespace-nowrap text-page-failed", quiet: "text-page-quiet" } as const;

function askPath(ask: MilestoneAsk): string {
  return buildIssuePath({ id: ask.id, key: ask.issue_key, kind: "ask" });
}

/** Where a question asked of the reader opens from a pane in the Inbox: its own row there. */
function inboxAskPath(ask: MilestoneAsk): string {
  return buildInboxPath({ item: ask.id });
}

function Facts({ frame, item }: { frame: Frame; item: MilestoneItem }) {
  const state = item.standing.state;
  const ink = state.kind === "finished" || (state.kind === "done" && state.daysLate > 0);
  const asks = asksForReader(item.milestone, item.standing, useReader());
  return (
    <span
      className={`block text-xs ${ink ? "text-page-ink" : "text-page-muted"}`}
      data-timeline-milestone-facts=""
      {...pageChrome}
    >
      {asks.length === 0 ? null : (
        <>
          <NeedsYouLink asks={asks} to={askPath} />
          {" · "}
        </>
      )}
      {milestonePieces(item, frame).map((piece) => {
        if (piece.tone === undefined) return piece.text;
        const words = piece.text.trimStart();
        return (
          <Fragment key={piece.text}>
            {piece.text.slice(0, piece.text.length - words.length)}
            <span
              aria-hidden={piece.silent}
              className={
                piece.tone === "blocked"
                  ? `${signLook(item.sign).tone} wrap-anywhere`
                  : TONES[piece.tone]
              }
            >
              {words}
            </span>
          </Fragment>
        );
      })}
    </span>
  );
}

function Member({
  frame,
  member,
  tabbable,
}: {
  frame: Frame;
  member: MilestoneMember;
  tabbable: boolean;
}) {
  const href = childIssueHref(member.key);
  const closed = instant(member.closed_at);
  return (
    <span className="block" data-timeline-milestone-member={member.key}>
      {href === undefined ? (
        member.key
      ) : (
        <Link
          className={`rounded-xs font-semibold underline-offset-2 hover:underline ${focusVisibleRing}`}
          tabIndex={tabbable ? 0 : -1}
          to={href}
        >
          {member.key}
        </Link>
      )}
      <span {...authorText}>{` ${member.title}`}</span>
      {` · ${closed === undefined ? statusText(member.status) : TIMELINE_WORDS.milestone_member_closed(frame.day(closed))}`}
    </span>
  );
}

function Question({ ask, tabbable }: { ask: MilestoneAsk; tabbable: boolean }) {
  return (
    <span className="block" data-timeline-milestone-ask={ask.id}>
      <Link
        className={`rounded-xs underline-offset-2 hover:underline ${focusVisibleRing}`}
        tabIndex={tabbable ? 0 : -1}
        to={askPath(ask)}
      >
        {ask.title}
      </Link>
      {` · ${TIMELINE_WORDS.milestone_ask_state[ask.state]}`}
    </span>
  );
}

/** A blocked milestone's whole note in a pane's opened row, where the row's facts cut it; who
 *  marked it blocked and when follow in its status lines (`StatusLines`). */
function BlockedNote({ sign }: { sign: Extract<MilestoneSign, { by: "owner" }> }) {
  return (
    <span className={`block ${signLook(sign).tone}`} data-timeline-milestone-blocked-note="">
      {TIMELINE_WORDS.milestone_blocked(sign.note)}
    </span>
  );
}

function Details({
  frame,
  item,
  tabbable,
}: {
  frame: Frame;
  item: MilestoneItem;
  tabbable: boolean;
}) {
  const { estimate, milestone, standing } = item;
  const state = standing.state;
  const setAt = instant(milestone.due_date_set_at);
  return (
    <div
      className="block text-xs text-page-muted"
      data-timeline-milestone-details=""
      {...pageChrome}
    >
      {frame.compact && item.sign.kind === "blocked" && item.sign.by === "owner" ? (
        <BlockedNote sign={item.sign} />
      ) : null}
      <span className="block">
        {TIMELINE_WORDS.milestone_tasks(standing.done, standing.found.length + standing.unseen)}
        {standing.unseen > 0 ? TIMELINE_WORDS.milestone_unseen(standing.unseen) : null}
        {standing.missing > 0 ? TIMELINE_WORDS.milestone_missing(standing.missing) : null}.
      </span>
      <span className="block">
        {TIMELINE_WORDS.milestone_hours(
          hoursWords(standing.used),
          hoursWords(standing.expected * MINUTE)
        )}
        {standing.unestimated > 0
          ? TIMELINE_WORDS.milestone_unestimated(standing.unestimated)
          : null}
        .
      </span>
      {state.kind === "open" && state.finish !== undefined ? (
        <span className="block">
          {TIMELINE_WORDS.milestone_tasks_point(
            frame.day(state.finish.at),
            state.finish.unestimated + state.finish.undated,
            state.finish.sooner
          )}
        </span>
      ) : null}
      {item.waitsFor.length === 0 && item.waitsMore === 0 ? null : (
        <span className="block">
          {TIMELINE_WORDS.milestone_waits_more(item.waitsFor, item.waitsMore)}
        </span>
      )}
      <StatusLines frame={frame} sign={item.sign} />
      {estimate?.setBy === undefined || estimate.setAt === undefined ? null : (
        <span className="block">
          {TIMELINE_WORDS.milestone_estimate_set_by(
            actorLabelText(estimate.setBy),
            frame.day(estimate.setAt)
          )}
        </span>
      )}
      {frame.closed || frame.compact ? null : (
        <MilestoneDueControl issueKey={frame.issueKey} milestone={milestone} tabbable={tabbable} />
      )}
      {milestone.due_date_by === null || setAt === undefined ? null : (
        <span className="block">
          {TIMELINE_WORDS.milestone_set_by(actorLabelText(milestone.due_date_by), frame.day(setAt))}
        </span>
      )}
      {item.asks.length === 0 && item.asksMore === 0 ? null : (
        <span className="block" data-timeline-milestone-asks="">
          {TIMELINE_WORDS.milestone_asks}
          {item.asks.map((ask) => (
            <Question ask={ask} key={ask.id} tabbable={tabbable} />
          ))}
          {item.asksMore === 0 ? null : (
            <span className="block">
              {item.asks.length === 0
                ? TIMELINE_WORDS.milestone_asks_hidden(item.asksMore)
                : TIMELINE_WORDS.milestone_asks_more(item.asksMore)}
            </span>
          )}
        </span>
      )}
      {item.members.length === 0 && item.membersMore === 0 ? null : (
        <span className="block" data-timeline-milestone-members="">
          {TIMELINE_WORDS.milestone_issues}
          {item.members.map((member) => (
            <Member frame={frame} key={member.key} member={member} tabbable={tabbable} />
          ))}
          {item.membersMore === 0 ? null : (
            <span className="block">
              {item.members.length === 0
                ? TIMELINE_WORDS.milestone_issues_hidden(item.membersMore)
                : TIMELINE_WORDS.milestone_issues_more(item.membersMore)}
            </span>
          )}
        </span>
      )}
    </div>
  );
}

function StatusLines({ frame, sign }: { frame: Frame; sign: MilestoneSign }) {
  if (sign.kind === "done" || sign.by !== "owner") return null;
  const { found, setAt, setBy } = sign;
  return (
    <>
      {setBy === undefined || setAt === undefined ? null : (
        <span className="block" data-timeline-milestone-status-by="">
          {TIMELINE_WORDS.milestone_status_set_by(
            sign.kind,
            actorLabelText(setBy),
            frame.day(setAt)
          )}
        </span>
      )}
      {found.from === "nothing" || found.kind === sign.kind ? null : (
        <span className="block" data-timeline-milestone-found="">
          {TIMELINE_WORDS.milestone_found(found.from, found.kind)}
        </span>
      )}
    </>
  );
}

function spanPlace(frame: Frame, span: Span) {
  const from = Math.max(span.from, frame.axis.from);
  const to = Math.min(span.to, frame.axis.to);
  if (to < from) return undefined;
  return {
    left: `${share(frame.axis, from)}%`,
    width: `${share(frame.axis, to) - share(frame.axis, from)}%`,
  };
}

function parts(
  span: Span | undefined,
  due: number | undefined
): readonly [Span | undefined, Span | undefined] {
  if (span === undefined) return [undefined, undefined];
  if (due === undefined || span.to <= due) return [span, undefined];
  if (span.from >= due) return [undefined, span];
  return [
    { from: span.from, to: due },
    { from: due, to: span.to },
  ];
}

function Piece({
  frame,
  look,
  mark,
  span,
}: {
  frame: Frame;
  look: string;
  mark: string;
  span: Span | undefined;
}) {
  const place = span === undefined ? undefined : spanPlace(frame, span);
  if (span === undefined || place === undefined) return null;
  return (
    <span
      aria-hidden="true"
      // A bar that goes on past the axis's end has no end line there.
      className={`${BAR} ${look} ${span.to > frame.axis.to ? "rounded-r-none border-r-0" : ""}`}
      data-from={iso(span.from)}
      data-plan-actual=""
      data-timeline-milestone-part={mark}
      data-to={iso(span.to)}
      style={{ ...place, minWidth: "2px" }}
    />
  );
}

function Bar({ frame, item }: { frame: Frame; item: MilestoneItem }) {
  const { standing, spans } = item;
  const due = lateAfterDue(standing) ? standing.due : undefined;
  const [worked, workedLate] = parts(spans.worked, due);
  const [expected, expectedLate] = parts(spans.expected, due);
  return (
    <>
      <Piece frame={frame} look={MILESTONE_WORKED_LOOK} mark="worked" span={worked} />
      <Piece frame={frame} look={MILESTONE_LATE_WORKED_LOOK} mark="worked-late" span={workedLate} />
      <Piece frame={frame} look={MILESTONE_EXPECTED_LOOK} mark="expected" span={expected} />
      <Piece
        frame={frame}
        look={MILESTONE_LATE_EXPECTED_LOOK}
        mark="expected-late"
        span={expectedLate}
      />
    </>
  );
}

function Diamond({ frame, item }: { frame: Frame; item: MilestoneItem }) {
  const { milestone, standing } = item;
  const due = standing.due;
  if (due === undefined) return null;
  const place = share(frame.axis, due);
  if (place < 0 || place > 100) return null;
  const late = pastDue(item, frame.now);
  const day = frame.day(due - 1);
  return (
    <>
      <span aria-hidden="true" className="absolute inset-y-0 block" style={{ left: `${place}%` }}>
        <span
          className={`absolute top-[19px] block size-2.5 -translate-x-1/2 -translate-y-1/2 max-[761px]:top-[9px] ${
            late ? MILESTONE_LATE_DUE_LOOK : MILESTONE_DUE_LOOK
          }`}
          data-timeline-milestone-due=""
          title={TIMELINE_WORDS.milestone_diamond(milestone.name, day)}
        />
      </span>
      <span
        className="relative z-(--layer-rail-overlap) hidden pt-6 text-xs text-page-ink max-[761px]:grid"
        style={{ gridTemplateColumns: `${place}% minmax(0, 1fr)` }}
      >
        <span
          className={`min-w-0 max-w-full font-semibold break-words ${pageMarkBg}`}
          data-timeline-milestone-due-label=""
          style={{ gridColumn: place < 50 ? 2 : 1, justifySelf: place < 50 ? "start" : "end" }}
          {...pageChrome}
        >
          {TIMELINE_WORDS.milestone_phone_due(day)}
        </span>
      </span>
    </>
  );
}

export function milestoneParts({
  focused,
  frame,
  item,
  onToggle,
  open,
}: {
  focused: boolean;
  frame: Frame;
  item: MilestoneItem;
  onToggle: () => void;
  open: boolean;
}): RowParts {
  const { milestone, sign } = item;
  return {
    details: open ? <Details frame={frame} item={item} tabbable={focused} /> : null,
    facts: frame.compact ? (
      <CompactFacts frame={frame} item={item} />
    ) : (
      <Facts frame={frame} item={item} />
    ),
    label: frame.compact ? (
      <span className="block min-w-0" data-timeline-milestone-name="" {...pageChrome}>
        <DisclosureButton dense onClick={onToggle} open={open} tabIndex={-1} title={milestone.name}>
          <span
            className={`min-w-0 ${
              open
                ? "break-words"
                : "truncate max-[761px]:line-clamp-2 max-[761px]:whitespace-normal"
            }`}
          >
            <SignGlyph sign={sign} />
            <span className="sr-only">{`${signLook(sign).state}: `}</span>
            {milestone.name}
          </span>
        </DisclosureButton>
      </span>
    ) : (
      <span
        className="min-w-0 text-sm font-semibold"
        data-timeline-milestone-name=""
        {...pageChrome}
      >
        <DisclosureButton dense onClick={onToggle} open={open} tabIndex={-1}>
          <span className="min-w-0">
            <SignGlyph sign={sign} />
            <span className="sr-only">{`${signLook(sign).state}: `}</span>
            {milestone.name}
          </span>
        </DisclosureButton>
      </span>
    ),
    track: (
      <span className="absolute inset-0 block max-[761px]:relative max-[761px]:inset-auto">
        <Bar frame={frame} item={item} />
        <Diamond frame={frame} item={item} />
      </span>
    ),
  };
}

export function headingParts(): RowParts {
  return {
    details: null,
    facts: null,
    label: (
      <span
        className="font-semibold text-page-muted"
        data-timeline-milestone-outside=""
        {...pageChrome}
      >
        {TIMELINE_WORDS.milestone_outside}
      </span>
    ),
    track: null,
  };
}

export function milestoneKeyEntries(
  items: readonly MilestoneItem[],
  frame: Frame
): readonly { readonly look: string; readonly shown: boolean; readonly words: string }[] {
  const onAxis = (at: number | undefined) =>
    at !== undefined && at >= frame.axis.from && at <= frame.axis.to;
  const afterDue = items.some((item) => {
    const due = item.standing.due;
    if (!lateAfterDue(item.standing) || due === undefined) return false;
    return [item.spans.worked, item.spans.expected].some(
      (span) => span !== undefined && span.to > due && onAxis(Math.max(due, span.from))
    );
  });
  return [
    {
      look: `w-2.5! h-2.5! ${MILESTONE_DUE_LOOK}`,
      shown: items.some((item) => onAxis(item.standing.due)),
      words: TIMELINE_WORDS.milestone_due_key,
    },
    {
      look: MILESTONE_LATE_EXPECTED_LOOK,
      shown: afterDue,
      words: TIMELINE_WORDS.milestone_after_due_key,
    },
  ];
}
