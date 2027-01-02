import type { ApprovalGateLine } from "@legion/contracts";
import { ChipText, DisclosureButton } from "@legion/design/ui";
import { useQueries } from "@tanstack/react-query";
import { type ReactNode, useEffect, useId, useMemo, useRef, useState } from "react";
import { Link } from "react-router-dom";
import type { IssueCheckIn } from "../../../../api/client";
import { Timestamp } from "../../../../components/list/age";
import { useTooltips } from "../../../../components/tooltips";
import { useAddressNavigate, usePageAddress } from "../../../../lib/page-address";
import { pageFailedText } from "../../../../theme/classes";
import { pageInkText, pageMutedText, pageQuietText } from "../../../../theme/shell-classes";
import { CheckInSchedule } from "../../../inbox/check-ins/CheckInFoot";
import {
  CHECK_IN_STANDING_WORDS,
  LatenessChip,
} from "../../../inbox/check-ins/CheckInStandingChips";
import {
  type CheckInReport,
  type CheckInReportFields,
  linkedAsks,
  saysNothing,
} from "../../../inbox/check-ins/check-in-report";
import { buildInboxPath, parseInboxSearch } from "../../../inbox/inbox-route";
import { RowApprovalMark } from "../../../inbox/RowMarks";
import { TURN_BYLINE_LINE, TurnByline } from "../../../inbox/TurnByline";
import { MarkdownBody } from "../../../refs/MarkdownBody";
import { useLoadedEngine } from "../../../refs/parsed-references";
import { askReferenceQuery } from "../../../refs/reference-target";
import { referenceRouteFromHref } from "../../../refs/routes";
import { WHOLE_TEXT } from "../../../refs/task-comments";
import { escapeMarkdownText } from "../../../threads/selection-markdown";
import type { IssueStanding } from "../issue-standing";
import { type FinishedSince, finishedCounts } from "../since-last-check";
import { useInboxAskStates } from "./CheckInStanding";
import type { WaitingOnYou } from "./waiting-on-you";

export const CHECK_IN_HEAD_WORDS = {
  answered: "Answered",
  blocked: "Blocked",
  doing: "Doing",
  done: "Done",
  due: (day: string) => `Due ${day}`,
  finish: "Finish",
  finished: "Finished",
  from_you: "From you",
  label: "How the issue stands",
  late_due: (day: string) => `Late · due ${day}`,
  next: "Next",
  report_from: "Report from",
  no_date: "No date",
  no_forecast: "No forecast",
  of: (done: number, of: number) => `${done} of ${of}`,
  resolved: "Resolved",
  since: "Since you last read this,",
  since_children: "Child issues closed",
  since_milestones: "Milestones done",
  since_pulls: "Pull requests merged",
  since_tasks: "Tasks done",
  tasks: "Tasks",
} as const;

/** The facts at a check-in's head, from Dispatch, and whether the issue waits on the reader. */
export interface CheckInHeadFacts {
  /** The issue waits for an issue that is not done, or a milestone not done is marked blocked. */
  readonly blocked: boolean;
  /** What finished since the Inbox's read mark of the thread before this visit, and that mark's
   *  time; none for a thread never read. */
  readonly since: { readonly at: string; readonly finished: FinishedSince } | undefined;
  /** How the issue stands by its chart (`issueStanding`); none until its reads land. */
  readonly standing: IssueStanding | undefined;
  /** Whether the issue waits on the reader, by a milestone's ask, an open ask the reader's Inbox
   *  holds for them or the newest report's From you (`waitingOnYou`); none where it does not. */
  readonly waitingOnYou: WaitingOnYou | undefined;
}

const VALUE = `text-sm ${pageInkText}`;
const LABEL = `text-xs ${pageQuietText}`;

/**
 * The head of a check-in in the Inbox's pane, above its chart: who reported and when, with the
 * issue's chips; the report's overall line; the facts Dispatch knows (finish, milestones done,
 * the next one); the report's rows (what the reader must do, what is blocked, what the agent is
 * doing, what it finished), each row absent where it says nothing; and, on a later look, what
 * finished since the last one. The report and the facts are its input; it reads only the states
 * of the asks the From you items link, as their links read them, so an answered one stands
 * quiet and last.
 * Where the agent answered in free text, its first sentence is the headline and the rows are
 * absent.
 */
export function CheckInHead({
  facts,
  gate,
  report,
  schedule,
  taskNames,
}: {
  facts: CheckInHeadFacts;
  /** The approval of the issue's documents, as the thread's row in the list shows it. */
  gate?: readonly ApprovalGateLine[] | undefined;
  report: CheckInReport | undefined;
  /** The check-in whose next time the byline names, where this thread is its thread. */
  schedule?: { readonly checkIn: IssueCheckIn; readonly issueKey: string } | undefined;
  /** The titles of the issue's plan tasks by their ids, for the report's task lines. */
  taskNames?: ReadonlyMap<string, string> | undefined;
}): ReactNode {
  const asks = useAskStates(report?.fields?.from_you);
  const rows = report?.fields === undefined ? undefined : saidRows(report.fields, taskNames, asks);
  const day = useMemo(() => {
    const format = new Intl.DateTimeFormat(undefined, { day: "numeric", month: "short" });
    return (at: number) => format.format(at);
  }, []);
  const chips = (
    <Chips
      blocked={facts.blocked}
      gate={gate}
      lateness={facts.standing?.lateness}
      waiting={facts.waitingOnYou}
    />
  );
  return (
    <div className="flex min-w-0 flex-col gap-3" data-check-in-head="">
      {report === undefined ? (
        <div className={`${TURN_BYLINE_LINE} justify-end empty:hidden`}>
          {schedule === undefined ? null : <CheckInSchedule {...schedule} />}
          {chips}
        </div>
      ) : (
        <>
          <div
            className={`${TURN_BYLINE_LINE} flex-wrap max-md:gap-y-1`}
            data-check-in-head-byline=""
          >
            {/* The picture and the name wrap as one; the schedule and the chips move to lines of
                their own where the pane is narrow. */}
            <span className="flex min-w-0 flex-1 items-center gap-2">
              <TurnByline author={report.author}>
                {" · "}
                <Timestamp at={report.at} />
              </TurnByline>
            </span>
            {schedule === undefined ? null : <CheckInSchedule {...schedule} />}
            {chips}
          </div>
          <Headline text={report.headline} />
        </>
      )}
      {facts.standing === undefined ? null : <Facts day={day} standing={facts.standing} />}
      {rows === undefined ? null : (
        <div className="flex min-w-0 flex-col items-start gap-1">
          {/* A free answer after the report leads; the report's parts stay, with their own time. */}
          {report?.report === undefined || report.report.commentId === report.commentId ? null : (
            <p className={`m-0 ${LABEL}`} data-check-in-head-report-at="">
              {CHECK_IN_HEAD_WORDS.report_from} <Timestamp at={report.report.at} />
            </p>
          )}
          <ReportRows rows={rows} />
        </div>
      )}
      {facts.since === undefined ? null : <Since {...facts.since} />}
    </div>
  );
}

/**
 * A headline cut after its first sentence: the sentence and the rest. None where it has one
 * sentence, or where the cut would fall inside a Markdown link, code span or bold run.
 */
export function leadSentence(text: string): { first: string; rest: string } | undefined {
  const trimmed = text.trim();
  const end = /[.!?](?=\s)/u.exec(trimmed);
  if (end === null) return undefined;
  const first = trimmed.slice(0, end.index + 1);
  const rest = trimmed.slice(end.index + 1).trim();
  if (rest === "") return undefined;
  const count = (mark: string) => first.split(mark).length - 1;
  const open =
    count("[") !== count("]") ||
    count("(") !== count(")") ||
    count("`") % 2 !== 0 ||
    count("**") % 2 !== 0;
  return open ? undefined : { first, rest };
}

/** The report's overall line: its first sentence bold, the rest in the text's own weight, so a
 *  long line reads as a lead and its detail. */
function Headline({ text }: { text: string }): ReactNode {
  const lead = leadSentence(text);
  const body = (markdown: string) => (
    <MarkdownBody
      markdown={markdown}
      surface="inbox-thread-turn"
      taskComments={WHOLE_TEXT}
      variant="inline"
      wholeText
    />
  );
  return (
    <div className="text-sm" data-check-in-head-headline="">
      <span className="font-semibold" data-check-in-head-lead="">
        {body(lead === undefined ? text : lead.first)}
      </span>
      {lead === undefined ? null : <> {body(lead.rest)}</>}
    </div>
  );
}

/** The issue's chips in the order of its row in the list: Waiting on you, Late, Blocked, then the
 *  approval. On a phone they stand on a line of their own, under the name. Waiting on you opens
 *  its ask where an ask says so; where only the report's From you does, it is plain, and the From
 *  you row below lists the items. */
function Chips({
  blocked,
  gate,
  lateness,
  waiting,
}: {
  blocked: boolean;
  gate: readonly ApprovalGateLine[] | undefined;
  lateness: IssueStanding["lateness"];
  waiting: WaitingOnYou | undefined;
}): ReactNode {
  const tooltips = useTooltips();
  if (waiting === undefined && lateness === undefined && !blocked && gate === undefined) {
    return null;
  }
  const ask = waiting?.ask;
  return (
    <span
      className="ml-auto flex shrink-0 flex-wrap items-center gap-1 max-md:ml-0 max-md:basis-full"
      data-check-in-head-chips=""
    >
      {ask === undefined ? null : (
        // Dense: a chip among chips, with no touch room that pushes the headline down.
        <Link
          className="flex max-w-full shrink-0 rounded-full"
          data-check-in-standing="waiting-on-you"
          data-design-dense=""
          title={ask.title}
          to={buildInboxPath({ item: ask.id })}
        >
          <ChipText label={CHECK_IN_STANDING_WORDS.waiting_on_you} tone="waiting" />
        </Link>
      )}
      {waiting === undefined || ask !== undefined ? null : (
        <span className="flex max-w-full shrink-0" data-check-in-standing="waiting-on-you">
          <ChipText label={CHECK_IN_STANDING_WORDS.waiting_on_you} tone="waiting" />
        </span>
      )}
      <LatenessChip lateness={lateness} />
      {blocked ? (
        <span className="flex max-w-full shrink-0" data-check-in-standing="blocked">
          <ChipText label={CHECK_IN_STANDING_WORDS.blocked} tone="waiting" />
        </span>
      ) : null}
      {gate === undefined ? null : (
        <span className="flex max-w-full shrink-0" data-check-in-head-approval="">
          <RowApprovalMark gate={gate} tooltip={tooltips} />
        </span>
      )}
    </span>
  );
}

/** Finish, Done and Next: three cells, label above value, the last one taking the room left; on a
 *  phone, three rows with the label on the left. */
function Facts({
  day,
  standing,
}: {
  day: (at: number) => string;
  standing: IssueStanding;
}): ReactNode {
  const { done, due, dueLate, finish, next } = standing;
  const dueLine =
    due === undefined
      ? undefined
      : dueLate
        ? { failed: true, text: CHECK_IN_HEAD_WORDS.late_due(day(due - 1)) }
        : { failed: false, text: CHECK_IN_HEAD_WORDS.due(day(due - 1)) };
  // "No forecast" stands only for an issue with milestones still to deliver, whose owners give
  // no date; an issue without milestones names a finish only where its tasks forecast one.
  const finishShown = finish?.kind === "at" || next !== undefined;
  if (!finishShown && done === undefined) return null;
  return (
    <dl
      className="m-0 grid grid-cols-[auto_auto_minmax(0,1fr)] gap-x-8 max-md:grid-cols-[auto_minmax(0,1fr)] max-md:gap-x-3 max-md:gap-y-1"
      data-check-in-head-facts=""
    >
      {finishShown ? (
        <Fact label={CHECK_IN_HEAD_WORDS.finish} name="finish" under={dueLine}>
          {finish?.kind === "at" ? (
            <span className={finish.late ? pageFailedText : undefined}>{day(finish.at)}</span>
          ) : (
            <span className={pageQuietText}>{CHECK_IN_HEAD_WORDS.no_forecast}</span>
          )}
        </Fact>
      ) : null}
      {done === undefined ? null : (
        <Fact label={CHECK_IN_HEAD_WORDS.done} name="done">
          {CHECK_IN_HEAD_WORDS.of(done.done, done.of)}
        </Fact>
      )}
      {next === undefined ? null : (
        <Fact
          label={CHECK_IN_HEAD_WORDS.next}
          name="next"
          under={{
            failed: false,
            text: next.at === undefined ? CHECK_IN_HEAD_WORDS.no_date : day(next.at),
          }}
        >
          <span
            className="block truncate max-md:line-clamp-2 max-md:whitespace-normal"
            title={next.name}
          >
            {next.name}
          </span>
        </Fact>
      )}
    </dl>
  );
}

/** One fact: its label, its value, and a small line under the value, red where it says the
 *  issue is late. */
function Fact({
  children,
  label,
  name,
  under,
}: {
  children: ReactNode;
  label: string;
  name: string;
  under?: { readonly failed: boolean; readonly text: string } | undefined;
}): ReactNode {
  return (
    <div className="flex min-w-0 flex-col max-md:contents" data-check-in-head-fact={name}>
      <dt className={LABEL}>{label}</dt>
      <dd className="m-0 min-w-0">
        <span className={`block font-medium ${VALUE}`}>{children}</span>
        {under === undefined ? null : (
          <span className={`block text-xs ${under.failed ? pageFailedText : pageMutedText}`}>
            {under.text}
          </span>
        )}
      </dd>
    </div>
  );
}

/** An item of a report's row: `at` is its place in the report, which names it while an ended
 *  item moves last; `done` names how its linked asks ended, where all of them have. */
interface ReportItem {
  readonly at: number;
  readonly done?: string | undefined;
  readonly text: string;
}

/** The asks each From you item links, by the item's text, and the states Dispatch reads for
 *  them, by their ids. */
interface LinkedAsks {
  readonly links: ReadonlyMap<string, readonly string[]>;
  readonly states: ReadonlyMap<string, string>;
}

interface SaidRows {
  readonly blocked: readonly ReportItem[];
  readonly doing: readonly ReportItem[];
  readonly finished: readonly ReportItem[];
  readonly fromYou: readonly ReportItem[];
  readonly tasks: readonly ReportItem[];
}

/** The states of the asks the From you items link, by their ids, read as their links read
 *  them; an ask not yet read has none. */
function useAskStates(fromYou: readonly string[] | undefined): LinkedAsks {
  const { engine } = useLoadedEngine();
  const links = useMemo(
    () =>
      new Map(
        (fromYou ?? []).map((item) => [item, engine === undefined ? [] : linkedAsks(engine, item)])
      ),
    [engine, fromYou]
  );
  const ids = useMemo(() => [...new Set([...links.values()].flat())], [links]);
  const reads = useQueries({ queries: ids.map((id) => askReferenceQuery(id)) });
  return {
    links,
    states: new Map(
      ids.flatMap((id, index): [string, string][] => {
        const state = reads[index]?.data?.ask.state;
        return state === undefined ? [] : [[id, state]];
      })
    ),
  };
}

/** How an item's linked asks ended, where Dispatch reads every one of them as answered or
 *  resolved; none for an item that links no ask or an open one. */
function doneWord(text: string, asks: LinkedAsks | undefined) {
  const states = (asks?.links.get(text) ?? []).map((id) => asks?.states.get(id));
  if (states.length === 0 || !states.every((state) => state === "answered" || state === "resolved"))
    return undefined;
  return states.every((state) => state === "resolved")
    ? CHECK_IN_HEAD_WORDS.resolved
    : CHECK_IN_HEAD_WORDS.answered;
}

/** The report's items that say something; a blocked item as its name, then its cause; a task line
 *  after its task's title in the plan, or alone where the plan does not name the task (never its
 *  bare id). */
function saidRows(
  fields: CheckInReportFields,
  taskNames: ReadonlyMap<string, string> | undefined,
  asks: LinkedAsks | undefined
): SaidRows {
  const said = (items: readonly string[]) =>
    items.flatMap((text, at) => (saysNothing(text) ? [] : [{ at, text }]));
  // What the reader must still do comes first; an item whose asks have ended follows, quiet.
  const fromYou = said(fields.from_you).map((item) => ({
    ...item,
    done: doneWord(item.text, asks),
  }));
  return {
    blocked: fields.blocked.flatMap((item, at) =>
      saysNothing(item.what)
        ? []
        : [
            {
              at,
              text: saysNothing(item.cause)
                ? `**${item.what}**`
                : `**${item.what}** — ${item.cause}`,
            },
          ]
    ),
    doing: said(fields.doing),
    finished: said(fields.finished),
    fromYou: [
      ...fromYou.filter((item) => item.done === undefined),
      ...fromYou.filter((item) => item.done !== undefined),
    ],
    tasks: fields.tasks.flatMap((item, at) => {
      if (saysNothing(item.line)) return [];
      const name = taskNames?.get(item.task);
      return [
        {
          at,
          text: name === undefined ? item.line : `**${escapeMarkdownText(name)}** — ${item.line}`,
        },
      ];
    }),
  };
}

/** The report's rows, labels in one column: on a phone each label stands above its text. A row
 *  with nothing to say is not drawn. */
function ReportRows({ rows }: { rows: SaidRows }): ReactNode {
  const report = useRef<HTMLDListElement>(null);
  useInboxAskLinks(report);
  const drawn: readonly {
    readonly items: readonly ReportItem[];
    readonly label: string;
    readonly name: string;
  }[] = [
    { items: rows.fromYou, label: CHECK_IN_HEAD_WORDS.from_you, name: "from-you" },
    { items: rows.blocked, label: CHECK_IN_HEAD_WORDS.blocked, name: "blocked" },
    { items: rows.doing, label: CHECK_IN_HEAD_WORDS.doing, name: "doing" },
    { items: rows.tasks, label: CHECK_IN_HEAD_WORDS.tasks, name: "tasks" },
    { items: rows.finished, label: CHECK_IN_HEAD_WORDS.finished, name: "finished" },
  ].filter((row) => row.items.length > 0);
  if (drawn.length === 0) return null;
  return (
    <dl
      className="m-0 grid w-full grid-cols-[auto_minmax(0,1fr)] items-baseline gap-x-4 gap-y-2 max-md:grid-cols-1 max-md:gap-y-1"
      data-check-in-head-report=""
      ref={report}
    >
      {drawn.map((row, index) => (
        <div className="contents" data-check-in-head-row={row.name} key={row.name}>
          <dt className={`${LABEL} ${index === 0 ? "" : "max-md:pt-2"}`}>{row.label}</dt>
          <dd className={`m-0 min-w-0 ${VALUE}`}>
            <Items items={row.items} />
          </dd>
        </div>
      ))}
    </dl>
  );
}

/** A press on a report's link to an ask the reader's Inbox holds opens that ask in the Inbox's
 *  pane, as a new entry of the history, so Back returns to the check-in. Any other link, and a
 *  press that opens another tab or window, goes where the link goes. */
function useInboxAskLinks(report: { readonly current: HTMLElement | null }): void {
  const held = useInboxAskStates();
  const navigate = useAddressNavigate();
  const { search } = usePageAddress();
  useEffect(() => {
    const element = report.current;
    if (element === null) return;
    const press = (event: MouseEvent) => {
      if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey)
        return;
      const anchor = event.target instanceof Element ? event.target.closest("a[href]") : null;
      const href = anchor?.getAttribute("href");
      const route = href == null ? undefined : referenceRouteFromHref(href);
      if (route?.kind !== "ask" || !held.has(route.id)) return;
      event.preventDefault();
      event.stopPropagation();
      navigate(buildInboxPath({ ...parseInboxSearch(search), item: route.id }), {
        replace: false,
      });
    };
    element.addEventListener("click", press, { capture: true });
    return () => element.removeEventListener("click", press, { capture: true });
  }, [held, navigate, report, search]);
}

/** Items of a report's row, each whole. A single item has no mark; a done item stands quiet, with
 *  how it ended after it. */
function Items({ items }: { items: readonly ReportItem[] }): ReactNode {
  return (
    <ul
      className={`m-0 flex min-w-0 flex-col ${items.length > 1 ? "list-disc pl-4" : "list-none p-0"}`}
    >
      {items.map((item) => (
        <li
          className={`min-w-0 ${item.done === undefined ? "" : pageQuietText}`}
          data-check-in-head-done={item.done === undefined ? undefined : ""}
          key={item.at}
        >
          <MarkdownBody
            markdown={item.text}
            surface="inbox-thread-turn"
            taskComments={WHOLE_TEXT}
            variant="inline"
            wholeText
          />
          {item.done === undefined ? null : (
            <>
              {" "}
              <span className="text-xs">{item.done}</span>
            </>
          )}
        </li>
      ))}
    </ul>
  );
}

/** Each name with a key of its own, since two names can be the same: the name, and how many
 *  equal names stand before it. */
function keyedNames(names: readonly string[]): readonly { key: string; name: string }[] {
  const seen = new Map<string, number>();
  return names.map((name) => {
    const before = seen.get(name) ?? 0;
    seen.set(name, before + 1);
    return { key: `${name}#${before}`, name };
  });
}

/** What finished since the reader's last look: one quiet line, its names on a press. Absent when
 *  nothing finished. */
function Since({ at, finished }: { at: string; finished: FinishedSince }): ReactNode {
  const [open, setOpen] = useState(false);
  const names = useId();
  const counts = finishedCounts(finished);
  if (counts === "") return null;
  const groups = [
    { label: CHECK_IN_HEAD_WORDS.since_milestones, names: finished.milestones },
    { label: CHECK_IN_HEAD_WORDS.since_tasks, names: finished.tasks },
    { label: CHECK_IN_HEAD_WORDS.since_children, names: finished.children },
    { label: CHECK_IN_HEAD_WORDS.since_pulls, names: finished.pulls },
  ].filter((group) => group.names.length > 0);
  return (
    <div className="min-w-0" data-check-in-head-since="">
      <DisclosureButton
        aria-controls={names}
        dense
        onClick={() => setOpen((held) => !held)}
        open={open}
      >
        <span className={`text-xs ${pageQuietText}`}>
          {CHECK_IN_HEAD_WORDS.since} <Timestamp at={at} />: {counts}
        </span>
      </DisclosureButton>
      <dl
        className="m-0 mt-1 grid grid-cols-[auto_minmax(0,1fr)] gap-x-4 gap-y-1 pl-4 text-xs max-md:grid-cols-1"
        hidden={!open}
        id={names}
      >
        {groups.map((group) => (
          <div className="contents" key={group.label}>
            <dt className={pageQuietText}>{group.label}</dt>
            <dd className={`m-0 min-w-0 ${pageMutedText}`}>
              <ul className="m-0 list-none p-0">
                {keyedNames(group.names).map((item) => (
                  <li key={item.key}>{item.name}</li>
                ))}
              </ul>
            </dd>
          </div>
        ))}
      </dl>
    </div>
  );
}
