import { useFittedTitle } from "@legion/design/compositions";
import { KindGlyph } from "@legion/design/ui";
import {
  type MouseEvent,
  type ReactNode,
  type RefObject,
  useContext,
  useLayoutEffect,
  useRef,
} from "react";
import { Link } from "react-router-dom";

import type { Ask, AskUrgency, InboxThreadType, MyReplyRow } from "../../api/types";
import { ClockIcon, dsGhostControl, dsHeight } from "../../components/design-controls";
import { Timestamp } from "../../components/list/age";
import { PriorityControl } from "../../components/list/priority";
import { StatusGlyph } from "../../components/list/status";
import { UrgencyHeadWord } from "../../components/list/urgency";
import { RefusalHost } from "../../components/refusal-host";
import { usePageWords, useTooltips } from "../../components/tooltips";
import { pageHairBorder, pagePaperBg, textMutedOnCanvas } from "../../theme/classes";
import { pageInkText, pageMutedText } from "../../theme/shell-classes";
import type { PriorityView } from "../issue/issue-priority";
import { buildIssuePath, buildProjectPath } from "../refs/page-routes";
import { referenceTriggerProps } from "../refs/reference-trigger";
import type { DispatchReferenceRoute } from "../refs/routes";
import { WorkspaceLink } from "../refs/WorkspaceLink";
import { type AssignFacts, HeadAssign } from "./AssignToMe";
import { DismissControl, RowDismissContext } from "./DismissControl";
import { HeadActsContext } from "./head-acts";
import { AskMoreMenu } from "./head-more";
import { HeadStepControls } from "./head-steps";
import type { InboxListRow } from "./list-row";
import { MarkCheckbox, ThreadMarkCheckbox } from "./MarkCheckbox";
import { PANE_TIGHT_ICON } from "./pane-head-tight";
import { ReadingViewSlotsContext } from "./reading-view-slots";
import { SnoozeControl } from "./SnoozeControl";
import { isIndefinite } from "./snooze";

export interface HeadIssue {
  readonly document?: {
    readonly elementTiming: string | undefined;
    readonly look: "control" | "text";
    readonly name: string | undefined;
    readonly project: string;
    readonly slug: string;
    readonly to?: string | undefined;
  };
  readonly issue?: {
    readonly elementTiming: string | undefined;
    readonly issueKey: string;
    readonly title: string;
    readonly to?: string | undefined;
  };
  readonly session?: {
    readonly elementTiming: string;
    readonly name: string;
    readonly to: string;
  };
}

type MarkPress = (id: string, range: boolean) => void;

export type HeadMark =
  | {
      readonly id: string;
      readonly kind: "ask";
      readonly marked: boolean;
      readonly name: string;
      readonly onMark: MarkPress;
    }
  | {
      readonly kind: "thread";
      readonly marked: boolean;
      readonly onMark: MarkPress;
      readonly row: InboxListRow;
      readonly thread: MyReplyRow;
    };

export interface HeadUrgency {
  readonly priority?: {
    readonly chevron: boolean;
    readonly disabled: boolean;
    readonly issueKey: string;
    readonly priority: PriorityView;
  };
  readonly word?: AskUrgency;
}

export interface HeadStatus {
  readonly issue?: string;
  readonly record?: {
    readonly state: Ask["state"];
    readonly version: number | undefined;
    readonly word: string;
  };
}

export interface HeadMore {
  readonly askId?: string;
  readonly label: string;
  readonly namesQuestion: boolean;
  readonly onNextChange?: () => void;
  readonly onShowInDocument?: () => void;
  readonly onSkipToAnswer?: () => void;
  readonly openPage: string | undefined;
  readonly reference: DispatchReferenceRoute | undefined;
  readonly reviews?: { readonly artifactId: string; readonly issueKey: string | null };
  readonly sessionAuthor:
    | { readonly id: string; readonly title?: string; readonly tmux?: string }
    | undefined;
}

export interface HeadActions {
  readonly assign?: AssignFacts;
  readonly dismiss?: MyReplyRow;
  readonly more: HeadMore;
  readonly snooze?:
    | { readonly kind: "held" }
    | {
        readonly askId: string;
        readonly kind: "ready";
        readonly label: string;
        readonly until: string | null;
      };
}

export interface HeadSteps {
  readonly list: { readonly hidden: boolean; readonly onToggle: () => void };
  readonly next: ((event: MouseEvent) => void) | undefined;
  readonly previous: ((event: MouseEvent) => void) | undefined;
}

export interface HeadPlaces {
  readonly actions: HeadActions;
  readonly flow: "line" | "wrap";
  readonly issue?: HeadIssue;
  readonly kind?: {
    readonly compactInTightHead: keyof typeof TIGHT_KIND | undefined;
    readonly kind: InboxThreadType;
  };
  readonly mark?: HeadMark;
  readonly replied?: string;
  readonly status?: HeadStatus;
  readonly steps?: HeadSteps;
  readonly urgency: HeadUrgency;
}

export type MovedPart = "issue" | "mark";

export interface DrawnHead {
  readonly compactKind: boolean;
  readonly controlsRef: (element: HTMLSpanElement | null) => void;
  readonly head: HeadPlaces;
  readonly moved: RefObject<MovedPart | null>;
  readonly onRefusalHost: (host: HTMLSpanElement | null) => void;
  readonly phone: boolean;
  readonly refusalHost: HTMLSpanElement | null;
  readonly stacked: boolean;
}

const MOVED_CONTROL: Record<MovedPart, string> = {
  issue: "a[href]:not([data-inbox-mark] *)",
  mark: "[data-inbox-mark]",
};

function useFocusThatMoves(
  box: RefObject<HTMLElement | null>,
  moved: RefObject<MovedPart | null>
): void {
  useLayoutEffect(() => {
    const own = box.current;
    const part = moved.current;
    const control = part === null ? null : own?.querySelector<HTMLElement>(MOVED_CONTROL[part]);
    if (control != null) {
      moved.current = null;
      (control.querySelector<HTMLElement>("button, input") ?? control).focus({
        preventScroll: true,
      });
    }
    return () => {
      const focused = document.activeElement;
      if (own == null || focused === null || !own.contains(focused)) return;
      moved.current = focused.closest("[data-inbox-mark]") === null ? "issue" : "mark";
    };
  }, [box, moved]);
}

export const KIND_WORDS: Record<InboxThreadType, string> = {
  agent: "Agent message",
  approval: "Approval request",
  comment: "Comment",
  decision: "Decision",
  message: "Message",
  question: "Question",
};

const TIGHT_KIND = {
  ask: "@max-[22rem]/askhead:sr-only",
  thread: "@max-[30rem]/askhead:sr-only",
} as const;

const KIND_WORD_ROOM = "@max-[51rem]/askhead:sr-only";

function KindLabel({
  compact,
  compactInTightHead,
  kind,
  phone,
}: NonNullable<HeadPlaces["kind"]> & { compact: boolean; phone: boolean }): ReactNode {
  const page = usePageWords();
  const tooltips = useTooltips();
  return (
    <span
      className={`inline-flex h-7 shrink-0 items-center gap-2 whitespace-nowrap @max-[26rem]/askhead:gap-1 text-xs font-normal pointer-coarse:h-9 ${pageMutedText}`}
      data-ask-kind={kind}
      title={tooltips && (compact || !phone) ? KIND_WORDS[kind] : undefined}
      {...page?.pageChrome}
    >
      <span
        aria-hidden="true"
        className={`inline-flex size-5 shrink-0 items-center justify-center rounded-md border text-xs font-semibold ${pageHairBorder} ${pageMutedText}`}
        data-ask-glyph=""
      >
        <KindGlyph kind={kind} />
      </span>
      <span
        className={
          !phone
            ? KIND_WORD_ROOM
            : compact
              ? "sr-only"
              : compactInTightHead === undefined
                ? undefined
                : TIGHT_KIND[compactInTightHead]
        }
        data-ask-kind-word=""
      >
        {KIND_WORDS[kind]}
      </span>
    </span>
  );
}

function IssueTitle({ title }: { title: string }): ReactNode {
  const { ref, shown } = useFittedTitle(title, "empty");
  return (
    <span
      className={`w-0 min-w-0 flex-1 overflow-hidden whitespace-nowrap font-medium ${pageInkText}`}
      data-card-issue-title=""
      ref={ref}
    >
      {shown}
    </span>
  );
}

function IssueUnit({
  elementTiming,
  issueKey,
  title,
  to,
}: NonNullable<HeadIssue["issue"]>): ReactNode {
  const tooltips = useTooltips();
  const where = { key: issueKey, kind: "issue" } as const;
  const fullName = `${issueKey} ${title}`.trim();
  return (
    <Link
      aria-label={fullName}
      // biome-ignore lint/plugin/literal-style: the issue link's 4 px corner, which only its focus ring shows; rounded-md would round the ring around the key and title to 6 px
      className={`ds-control flex ${dsHeight} min-w-0 flex-1 items-center rounded-sm text-sm hover:underline`}
      data-issue-unit={issueKey}
      title={tooltips ? fullName : undefined}
      to={to ?? buildIssuePath(where)}
      {...referenceTriggerProps(where)}
    >
      <span className="flex w-full min-w-0 items-center overflow-hidden">
        <span
          className={`shrink-0 whitespace-nowrap pe-1 ${pageMutedText}`}
          data-ask-issue-key=""
          {...{ elementtiming: elementTiming }}
        >
          {`${issueKey}\u00a0`}
        </span>
        <IssueTitle title={title} />
      </span>
    </Link>
  );
}

// biome-ignore lint/plugin/literal-style: the document link's 4 px corner, as the issue link's above, which only its focus ring shows
const DOCUMENT_CONTROL = `ds-control flex ${dsHeight} min-w-0 flex-1 items-center rounded-sm text-sm hover:underline ${pageInkText}`;

function DocumentLink({ document }: { document: NonNullable<HeadIssue["document"]> }): ReactNode {
  const where = { kind: "document", project: document.project, slug: document.slug } as const;
  const control = document.look === "control";
  return (
    <Link
      className={control ? DOCUMENT_CONTROL : `min-w-0 py-1 text-sm hover:underline ${pageInkText}`}
      {...{ elementtiming: control ? document.elementTiming : undefined }}
      to={document.to ?? buildProjectPath(where)}
      {...referenceTriggerProps(where)}
    >
      <span {...{ elementtiming: document.elementTiming }}>
        <span className={pageMutedText}>{document.project}</span>
        {document.name === undefined ? null : ` ${document.name}`}
        <span className={pageMutedText}> · Project document</span>
      </span>
    </Link>
  );
}

function Mark({ mark, moved }: { mark: HeadMark; moved: RefObject<MovedPart | null> }): ReactNode {
  const box = useRef<HTMLSpanElement>(null);
  useFocusThatMoves(box, moved);
  return (
    <span className="contents" ref={box}>
      {mark.kind === "ask" ? (
        <MarkCheckbox id={mark.id} marked={mark.marked} name={mark.name} onMark={mark.onMark} />
      ) : (
        <ThreadMarkCheckbox
          marked={mark.marked}
          onMark={mark.onMark}
          row={mark.row}
          thread={mark.thread}
        />
      )}
    </span>
  );
}

const GIVES_WAY = {
  assign: {
    inHead: "md:not-empty:@min-[64rem]/askhead:flex",
    inMenu: "md:@min-[64rem]/askhead:hidden",
  },
  pin: {
    inHead: "md:not-empty:@min-[28rem]/askhead:flex",
    inMenu: "md:@min-[28rem]/askhead:hidden",
  },
} as const;

function GivesWay({
  children,
  place,
}: {
  children: ReactNode;
  place: keyof typeof GIVES_WAY;
}): ReactNode {
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: the head's place of a control that gives way to More in a narrower head: when a narrower window moves the focused control into More, More takes the focus; the control inside is the interactive element
    <span
      className={`hidden shrink-0 items-center pointer-coarse:[&_button]:h-9 ${GIVES_WAY[place].inHead}`}
      data-head-assign={place === "assign" ? "" : undefined}
      data-head-pin={place === "pin" ? "" : undefined}
      onBlur={({ currentTarget, relatedTarget, target }) => {
        if (relatedTarget !== null || !target.isConnected || target.getClientRects().length > 0)
          return;
        currentTarget
          .closest("[data-ask-head-controls]")
          ?.querySelector<HTMLElement>("[data-ask-more]")
          ?.focus({ preventScroll: true });
      }}
    >
      {children}
    </span>
  );
}

const SNOOZE_ROOM_LINES = ["Until you", "59 minutes"] as const;

function SnoozeRoom({ until }: { until: string | null }): ReactNode {
  return (
    <span
      className={`relative mr-1 grid shrink-0 text-xs @max-[30rem]/askhead:pointer-coarse:-mr-1 md:hidden ${textMutedOnCanvas}`}
      data-head-snooze-room=""
    >
      <span
        aria-hidden="true"
        className="invisible col-start-1 row-start-1"
        data-head-snooze-sizes=""
        inert
      >
        {SNOOZE_ROOM_LINES.map((line) => (
          <span className="block whitespace-nowrap" key={line}>
            {line}
          </span>
        ))}
      </span>
      <span className="absolute inset-0 flex items-center">
        <span className="text-balance" data-ask-snoozed="" role="status">
          {until === null ? null : <span className="sr-only">Snoozed: </span>}
          {until === null ? null : isIndefinite(until) ? (
            "Until you clear it"
          ) : (
            <>
              Back <Timestamp at={until} />
            </>
          )}
        </span>
      </span>
    </span>
  );
}

function Snooze({
  refusalHost,
  snooze,
}: {
  refusalHost: HTMLSpanElement | null;
  snooze: NonNullable<HeadActions["snooze"]>;
}): ReactNode {
  return (
    <span className="relative inline-flex shrink-0 items-center">
      <SnoozeRoom until={snooze.kind === "ready" ? snooze.until : null} />
      {snooze.kind === "ready" ? (
        <RefusalHost.Provider value={refusalHost}>
          <SnoozeControl
            askId={snooze.askId}
            label={snooze.label}
            look="design"
            snoozedUntil={snooze.until}
          />
        </RefusalHost.Provider>
      ) : (
        // biome-ignore lint/plugin/native-control: the held stand-in for SnoozeControl's own ghost control until the snooze state reads, icon below 768 px and word above it; the design Button takes only a string child and no className
        <button
          aria-disabled="true"
          className={`${dsGhostControl} ${PANE_TIGHT_ICON}`}
          type="button"
        >
          <ClockIcon className="hidden max-md:block @max-[40rem]/askhead:block @max-[51rem]/panehead:block" />
          <span className="max-md:sr-only @max-[40rem]/askhead:sr-only @max-[51rem]/panehead:sr-only">
            Snooze
          </span>
        </button>
      )}
    </span>
  );
}

export function HeadIssuePlace({
  drawn,
  inLine = false,
}: {
  drawn: DrawnHead;
  inLine?: boolean;
}): ReactNode {
  const { issue, mark } = drawn.head;
  const box = useRef<HTMLSpanElement>(null);
  useFocusThatMoves(box, drawn.moved);
  if (issue === undefined) return null;
  return (
    <span
      className={`flex min-w-0 items-center gap-2 ${inLine ? "flex-1" : ""}`}
      data-ask-head-issue=""
      ref={box}
    >
      {mark === undefined || inLine ? null : <Mark mark={mark} moved={drawn.moved} />}
      {issue.issue === undefined ? null : <IssueUnit {...issue.issue} />}
      {issue.document === undefined ? null : <DocumentLink document={issue.document} />}
      {issue.session === undefined ? null : (
        <WorkspaceLink
          className={`min-w-0 truncate text-sm font-semibold ${pageInkText}`}
          title={issue.session.name}
          to={issue.session.to}
          {...{ elementtiming: issue.session.elementTiming }}
        >
          {issue.session.name}
        </WorkspaceLink>
      )}
    </span>
  );
}

export function HeadControlsPlace({
  below = false,
  drawn,
}: {
  below?: boolean;
  drawn: DrawnHead;
}): ReactNode {
  const tooltips = useTooltips();
  const inReadingView = useContext(ReadingViewSlotsContext) !== null;
  const { controlsRef, head, refusalHost, stacked } = drawn;
  const { actions, mark, replied, status, urgency } = head;
  const { assign, more, snooze } = actions;
  const dismiss = useContext(RowDismissContext) === undefined ? undefined : actions.dismiss;
  const headActs = useContext(HeadActsContext);
  const phone = drawn.phone;
  const actsOf = actions.dismiss?.thread_id;
  const pin = actsOf === undefined || phone ? null : headActs(actsOf);
  const inLine = head.issue !== undefined && !stacked;
  const wrap = head.flow === "wrap";
  const ofThread =
    wrap && dismiss !== undefined
      ? "@max-[24rem]/askhead:basis-full @max-[30rem]/askhead:pointer-coarse:-mr-2"
      : "";
  const place = below ? "ds-press-below col-span-2 row-start-2" : "";
  return (
    <span
      className={
        wrap
          ? `flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 @max-[26rem]/askhead:gap-x-1 @max-[37rem]/panehead:pointer-fine:gap-x-1 pointer-coarse:gap-y-2 md:flex-nowrap ${place}`
          : `flex min-w-0 items-center gap-2 @max-[26rem]/askhead:gap-x-1 @max-[37rem]/panehead:pointer-fine:gap-x-1 ${place}`
      }
      data-ask-head-controls=""
      ref={controlsRef}
    >
      {stacked || mark === undefined ? null : <Mark mark={mark} moved={drawn.moved} />}
      {urgency.priority === undefined ? null : (
        <span
          className="inline-flex shrink-0 md:-mx-2 md:@max-[26rem]/askhead:-mr-1 md:@max-[37rem]/panehead:-mr-1"
          data-ask-head-priority=""
          data-ask-priority=""
        >
          <RefusalHost.Provider value={refusalHost}>
            <PriorityControl
              chevron={urgency.priority.chevron}
              compact
              disabled={urgency.priority.disabled}
              issueKey={urgency.priority.issueKey}
              priority={urgency.priority.priority}
              variant="design"
            />
          </RefusalHost.Provider>
        </span>
      )}
      {urgency.word === undefined ? null : <UrgencyHeadWord urgency={urgency.word} />}
      {status === undefined ? null : (
        <span
          className="inline-flex shrink-0 items-center gap-2 text-xs font-semibold @max-[26rem]/askhead:gap-1 @max-[37rem]/panehead:gap-1"
          data-ask-head-status=""
        >
          {status.issue === undefined ? null : <StatusGlyph status={status.issue} />}
          {status.record === undefined ? null : (
            <span data-ask-state={status.record.state}>
              {status.record.word}
              {status.record.version === undefined ? null : ` v${status.record.version}`}
            </span>
          )}
        </span>
      )}
      {replied === undefined ? null : (
        <span
          className={`max-w-[40%] min-w-0 truncate text-xs ${pageMutedText}`}
          data-inbox-reply-chip=""
          title={`${replied} replied`}
        >
          <span className="md:@max-[72rem]/askhead:sr-only">{replied} replied</span>
          <span
            aria-hidden="true"
            className="hidden size-5 items-center justify-center md:@max-[72rem]/askhead:inline-flex"
          >
            <KindGlyph kind="agent" />
          </span>
        </span>
      )}
      {inLine ? <HeadIssuePlace drawn={drawn} inLine /> : null}
      <span
        className={
          wrap
            ? `ml-auto flex max-w-full ${tooltips ? "shrink-0" : "min-w-0"} flex-wrap items-center justify-end gap-2 @max-[26rem]/askhead:gap-x-1 @max-[37rem]/panehead:pointer-fine:gap-x-1 md:shrink-0 md:flex-nowrap ${inReadingView ? "min-h-9" : dismiss === undefined ? "" : "max-md:min-h-8"} ${ofThread}`
            : "ml-auto flex shrink-0 items-center gap-2 @max-[26rem]/askhead:gap-x-1 @max-[37rem]/panehead:pointer-fine:gap-x-1"
        }
      >
        {assign === undefined ? null : (
          <GivesWay place="assign">
            <RefusalHost.Provider value={refusalHost}>
              <HeadAssign {...assign} />
            </RefusalHost.Provider>
          </GivesWay>
        )}
        {snooze === undefined ? null : <Snooze refusalHost={refusalHost} snooze={snooze} />}
        {dismiss === undefined ? null : <DismissControl inHead thread={dismiss} />}
        {pin === null ? null : <GivesWay place="pin">{pin}</GivesWay>}
        <AskMoreMenu
          {...more}
          acts={
            actsOf === undefined
              ? undefined
              : { className: phone ? "" : GIVES_WAY.pin.inMenu, of: actsOf }
          }
          assign={
            assign === undefined ? undefined : { className: GIVES_WAY.assign.inMenu, facts: assign }
          }
          refusalIn={refusalHost}
        />
      </span>
      {head.steps === undefined || stacked ? null : (
        <span className="flex shrink-0 items-center gap-2" data-ask-head-steps="">
          <HeadStepControls steps={head.steps} />
        </span>
      )}
    </span>
  );
}

export function HeadKindPlace({
  drawn,
  inPane = false,
}: {
  drawn: DrawnHead;
  inPane?: boolean;
}): ReactNode {
  const { compactKind, head, phone } = drawn;
  if (head.kind === undefined) return null;
  return (
    <span className="-col-start-2 row-start-1 flex self-center justify-self-end">
      <KindLabel
        compact={compactKind}
        compactInTightHead={inPane ? undefined : head.kind.compactInTightHead}
        kind={head.kind.kind}
        phone={phone}
      />
    </span>
  );
}

export function HeadRefusalPlace({ drawn }: { drawn: DrawnHead }): ReactNode {
  return (
    <span
      // biome-ignore lint/plugin/literal-style: the head's lasting notes hang from the head band's issue line (useHeadNote places them) and take the lines their words need over the card, never in flow, so nothing moves and no head row appears or hides with them; z-20 keeps them over the head's words and under the head's More menu (z-30), so the open menu paints over them and takes the presses
      className={`absolute z-20 flex flex-col overflow-y-auto rounded-md border px-2 py-1 *:my-auto empty:hidden ${pageHairBorder} ${pagePaperBg}`}
      data-ask-head-refusal=""
      ref={drawn.onRefusalHost}
    />
  );
}
