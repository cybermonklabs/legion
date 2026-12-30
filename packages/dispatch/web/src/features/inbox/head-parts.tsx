import { useFittedTitle } from "@legion/design/compositions";
import { KindGlyph } from "@legion/design/ui";
import { type ReactNode, useContext } from "react";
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
import { PHONE_VIEWPORT_QUERY, useMediaQuery } from "../shell/useDialog";
import { type AssignFacts, HeadAssign } from "./AssignToMe";
import {
  DismissControl,
  RowDismissContext,
  useMutedInDone,
  useMuteOffered,
} from "./DismissControl";
import { HeadActsContext } from "./head-acts";
import { AskMoreMenu } from "./head-more";
import type { InboxListRow } from "./list-row";
import { MarkCheckbox, ThreadMarkCheckbox } from "./MarkCheckbox";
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
  readonly urgency: HeadUrgency;
}

export interface DrawnHead {
  readonly compactKind: boolean;
  readonly controlsRef: (element: HTMLSpanElement | null) => void;
  readonly head: HeadPlaces;
  readonly onRefusalHost: (host: HTMLSpanElement | null) => void;
  readonly refusalHost: HTMLSpanElement | null;
}

const KIND_WORDS: Record<InboxThreadType, string> = {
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

function KindLabel({
  compact,
  compactInTightHead,
  kind,
}: NonNullable<HeadPlaces["kind"]> & { compact: boolean }): ReactNode {
  const page = usePageWords();
  const tooltips = useTooltips();
  return (
    <span
      className={`inline-flex h-7 shrink-0 items-center gap-2 whitespace-nowrap @max-[26rem]/askhead:gap-1 text-xs font-normal pointer-coarse:h-9 ${pageMutedText}`}
      data-ask-kind={kind}
      title={compact && tooltips ? KIND_WORDS[kind] : undefined}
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
          compact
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

function Mark({ mark }: { mark: HeadMark }): ReactNode {
  return mark.kind === "ask" ? (
    <MarkCheckbox id={mark.id} marked={mark.marked} name={mark.name} onMark={mark.onMark} />
  ) : (
    <ThreadMarkCheckbox
      marked={mark.marked}
      onMark={mark.onMark}
      row={mark.row}
      thread={mark.thread}
    />
  );
}

const ASSIGN_GROUP =
  "md:@min-[27rem]/askhead:@container/acts md:@min-[27rem]/askhead:flex-1 md:@min-[27rem]/askhead:flex-nowrap";
const ASSIGN_ROOM = {
  alone: {
    group: ASSIGN_GROUP,
    inHead:
      "not-any-pointer-coarse:not-empty:@min-[17.25rem]/acts:flex any-pointer-coarse:not-empty:@min-[18rem]/acts:flex",
    inMenu:
      "not-any-pointer-coarse:@min-[17.25rem]/acts:hidden any-pointer-coarse:@min-[18rem]/acts:hidden",
  },
  besideDismiss: {
    group: ASSIGN_GROUP,
    inHead:
      "not-any-pointer-coarse:not-empty:@min-[21.25rem]/acts:flex any-pointer-coarse:not-empty:@min-[22rem]/acts:flex",
    inMenu:
      "not-any-pointer-coarse:@min-[21.25rem]/acts:hidden any-pointer-coarse:@min-[22rem]/acts:hidden",
  },
  besideDismissAndPin: {
    group: ASSIGN_GROUP,
    inHead:
      "not-any-pointer-coarse:not-empty:@min-[23.75rem]/acts:flex any-pointer-coarse:not-empty:@min-[25.25rem]/acts:flex",
    inMenu:
      "not-any-pointer-coarse:@min-[23.75rem]/acts:hidden any-pointer-coarse:@min-[25.25rem]/acts:hidden",
  },
  besidePin: {
    group: ASSIGN_GROUP,
    inHead:
      "not-any-pointer-coarse:not-empty:@min-[19.75rem]/acts:flex any-pointer-coarse:not-empty:@min-[21.25rem]/acts:flex",
    inMenu:
      "not-any-pointer-coarse:@min-[19.75rem]/acts:hidden any-pointer-coarse:@min-[21.25rem]/acts:hidden",
  },
  besideMute: {
    group: ASSIGN_GROUP,
    inHead:
      "not-any-pointer-coarse:not-empty:@min-[25.75rem]/acts:flex any-pointer-coarse:not-empty:@min-[26.5rem]/acts:flex",
    inMenu:
      "not-any-pointer-coarse:@min-[25.75rem]/acts:hidden any-pointer-coarse:@min-[26.5rem]/acts:hidden",
  },
  snoozed: {
    group: "md:@min-[27rem]/askhead:@container/acts md:@min-[27rem]/askhead:flex-1",
    inHead: "not-empty:@min-[35.25rem]/acts:flex",
    inMenu: "@min-[35.25rem]/acts:hidden",
  },
} as const;

function Assign({
  className,
  facts,
  refusalHost,
}: {
  className: string;
  facts: AssignFacts;
  refusalHost: HTMLSpanElement | null;
}): ReactNode {
  return (
    <span
      className={`hidden shrink-0 items-center pointer-coarse:[&_button]:h-9 ${className}`}
      data-head-assign=""
    >
      <RefusalHost.Provider value={refusalHost}>
        <HeadAssign {...facts} />
      </RefusalHost.Provider>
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

const SNOOZED_ROOM =
  "md:@min-[27rem]/askhead:@container/snooze md:@min-[27rem]/askhead:min-w-23 md:@min-[27rem]/askhead:flex-1 md:@min-[27rem]/askhead:justify-end";

function isSnoozed(snooze: HeadActions["snooze"]): boolean {
  return snooze?.kind === "ready" && snooze.until !== null;
}

function Snooze({
  refusalHost,
  snooze,
}: {
  refusalHost: HTMLSpanElement | null;
  snooze: NonNullable<HeadActions["snooze"]>;
}): ReactNode {
  const snoozed = isSnoozed(snooze);
  return (
    <span className={`relative inline-flex shrink-0 items-center ${snoozed ? SNOOZED_ROOM : ""}`}>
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
        <button aria-disabled="true" className={dsGhostControl} type="button">
          <ClockIcon className="hidden max-md:block @max-[26rem]/askhead:block" />
          <span className="max-md:sr-only @max-[26rem]/askhead:sr-only">Snooze</span>
        </button>
      )}
    </span>
  );
}

export function HeadIssuePlace({ drawn }: { drawn: DrawnHead }): ReactNode {
  const { issue, mark } = drawn.head;
  if (issue === undefined) return null;
  return (
    <span className="flex min-w-0 items-center gap-2" data-ask-head-issue="">
      {mark === undefined ? null : <Mark mark={mark} />}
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
  besideKind = false,
  drawn,
}: {
  besideKind?: boolean;
  drawn: DrawnHead;
}): ReactNode {
  const tooltips = useTooltips();
  const inReadingView = useContext(ReadingViewSlotsContext) !== null;
  const { controlsRef, head, refusalHost } = drawn;
  const { actions, mark, replied, status, urgency } = head;
  const { assign, more, snooze } = actions;
  const dismiss = useContext(RowDismissContext) === undefined ? undefined : actions.dismiss;
  const headActs = useContext(HeadActsContext);
  const actsInMenu = useMediaQuery(PHONE_VIEWPORT_QUERY);
  const actsOf = actions.dismiss?.thread_id;
  const pin = actsOf === undefined || actsInMenu ? null : headActs(actsOf);
  const muted = useMutedInDone(dismiss);
  const snoozed = isSnoozed(snooze);
  const muteInMenu = snoozed || (inReadingView && actsInMenu);
  const besideMute = useMuteOffered(dismiss) && !muteInMenu;
  const inIssue = head.issue !== undefined;
  const wrap = head.flow === "wrap";
  const ofThread =
    wrap && dismiss !== undefined
      ? "@max-[24rem]/askhead:basis-full @max-[30rem]/askhead:pointer-coarse:-mr-2"
      : "";
  const room =
    ASSIGN_ROOM[
      snoozed
        ? "snoozed"
        : dismiss === undefined
          ? pin === null
            ? "alone"
            : "besidePin"
          : besideMute
            ? "besideMute"
            : pin === null
              ? "besideDismiss"
              : "besideDismissAndPin"
    ];
  const place = `${besideKind ? "" : "ds-press-below"} ${inIssue ? "col-span-2 row-start-2" : ""}`;
  return (
    <span
      className={
        wrap
          ? `flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 @max-[26rem]/askhead:gap-x-1 pointer-coarse:gap-y-2 ${place}`
          : `flex min-w-0 items-center gap-2 @max-[26rem]/askhead:gap-x-1 ${place}`
      }
      data-ask-head-controls=""
      ref={controlsRef}
    >
      {inIssue || mark === undefined ? null : <Mark mark={mark} />}
      {urgency.priority === undefined ? null : (
        <span className="inline-flex shrink-0" data-ask-head-priority="" data-ask-priority="">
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
      {status === undefined && !muted ? null : (
        <span
          className="inline-flex shrink-0 items-center gap-2 text-xs font-semibold @max-[26rem]/askhead:gap-1"
          data-ask-head-status=""
        >
          {status?.issue === undefined ? null : <StatusGlyph status={status.issue} />}
          {status?.record === undefined ? null : (
            <span data-ask-state={status.record.state}>
              {status.record.word}
              {status.record.version === undefined ? null : ` v${status.record.version}`}
            </span>
          )}
          {muted ? <span data-inbox-muted="">Muted</span> : null}
        </span>
      )}
      {replied === undefined ? null : (
        <span
          className={`max-w-[40%] min-w-0 truncate text-xs ${pageMutedText}`}
          data-inbox-reply-chip=""
          title={`${replied} replied`}
        >
          {replied} replied
        </span>
      )}
      <span
        className={
          wrap
            ? `ml-auto flex max-w-full ${tooltips ? "shrink-0" : "min-w-0"} flex-wrap items-center justify-end gap-2 @max-[26rem]/askhead:gap-x-1 ${inReadingView ? "min-h-9" : dismiss === undefined ? "" : "max-md:min-h-8"} ${ofThread} ${assign === undefined && !snoozed ? "" : room.group}`
            : "ml-auto flex shrink-0 items-center gap-2 @max-[26rem]/askhead:gap-x-1"
        }
      >
        {assign === undefined ? null : (
          <Assign className={room.inHead} facts={assign} refusalHost={refusalHost} />
        )}
        {snooze === undefined ? null : <Snooze refusalHost={refusalHost} snooze={snooze} />}
        {dismiss === undefined ? null : (
          <RefusalHost.Provider value={refusalHost}>
            <DismissControl mute={!muteInMenu} place="head" shown thread={dismiss} />
          </RefusalHost.Provider>
        )}
        {pin}
        <AskMoreMenu
          {...more}
          actsOf={actsInMenu ? actsOf : undefined}
          assign={assign === undefined ? undefined : { className: room.inMenu, facts: assign }}
          mute={muteInMenu ? dismiss : undefined}
          refusalIn={refusalHost}
        />
      </span>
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
  const { compactKind, head } = drawn;
  if (head.kind === undefined) return null;
  return (
    <span className="-col-start-2 row-start-1 flex self-center justify-self-end">
      <KindLabel
        compact={compactKind}
        compactInTightHead={inPane ? undefined : head.kind.compactInTightHead}
        kind={head.kind.kind}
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
