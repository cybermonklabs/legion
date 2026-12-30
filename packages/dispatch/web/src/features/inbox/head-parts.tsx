import { useFittedTitle } from "@legion/design/compositions";
import { KindGlyph } from "@legion/design/ui";
import type { ReactNode } from "react";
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
import type { OwnedAsk } from "./ask-name";
import { DismissControl, useMutedInDone } from "./DismissControl";
import { AskMoreMenu } from "./head-more";
import type { InboxListRow } from "./list-row";
import { MarkCheckbox, ThreadMarkCheckbox } from "./MarkCheckbox";
import { SnoozeControl } from "./SnoozeControl";
import { isIndefinite } from "./snooze";
import { useControlName } from "./useControlName";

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
  readonly name:
    | { readonly kind: "ask"; readonly ask: OwnedAsk }
    | { readonly kind: "label"; readonly label: string; readonly namesQuestion: boolean };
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
  readonly assign?: { readonly facts: AssignFacts; readonly inMenu: boolean };
  readonly dismiss?: MyReplyRow;
  readonly more: HeadMore;
  readonly mute?: { readonly inMenu: boolean };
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
    readonly compact: boolean;
    readonly compactInTightHead: keyof typeof TIGHT_KIND | undefined;
    readonly kind: InboxThreadType;
  };
  readonly mark?: HeadMark;
  readonly replied?: string;
  readonly status?: HeadStatus;
  readonly urgency: HeadUrgency;
}

export interface DrawnHead {
  readonly controlsRef?: (element: HTMLSpanElement | null) => void;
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
}: NonNullable<HeadPlaces["kind"]>): ReactNode {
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
          className={`shrink-0 whitespace-nowrap ${pageMutedText}`}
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

function Assign({
  facts,
  refusalHost,
}: {
  facts: AssignFacts;
  refusalHost: HTMLSpanElement | null;
}): ReactNode {
  return (
    <span className="ml-auto flex shrink-0 items-center gap-2 empty:hidden" data-head-assign="">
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
        <button aria-disabled="true" className={dsGhostControl} type="button">
          <ClockIcon className="hidden max-md:block @max-[26rem]/askhead:block" />
          <span className="max-md:sr-only @max-[26rem]/askhead:sr-only">Snooze</span>
        </button>
      )}
    </span>
  );
}

type MoreMenu = Omit<HeadMore, "name"> & {
  readonly assign: AssignFacts | undefined;
  readonly mute: MyReplyRow | undefined;
  readonly refusalIn: HTMLSpanElement | null;
};

function AskNamedMore({ ask, ...menu }: MoreMenu & { readonly ask: OwnedAsk }): ReactNode {
  const { name, reads } = useControlName(ask, undefined);
  return (
    <>
      <AskMoreMenu {...menu} label={name} namesQuestion />
      {reads}
    </>
  );
}

function More({
  assign,
  more: { name, ...more },
  mute,
  refusalHost,
}: {
  assign: AssignFacts | undefined;
  more: HeadMore;
  mute: MyReplyRow | undefined;
  refusalHost: HTMLSpanElement | null;
}): ReactNode {
  const menu: MoreMenu = { ...more, assign, mute, refusalIn: refusalHost };
  return name.kind === "ask" ? (
    <AskNamedMore {...menu} ask={name.ask} />
  ) : (
    <AskMoreMenu {...menu} label={name.label} namesQuestion={name.namesQuestion} />
  );
}

export function HeadIssuePlace({ drawn }: { drawn: DrawnHead }): ReactNode {
  const { head, refusalHost } = drawn;
  const { issue, mark } = head;
  const assign = head.actions.assign;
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
      {assign === undefined || assign.inMenu ? null : (
        <Assign facts={assign.facts} refusalHost={refusalHost} />
      )}
    </span>
  );
}

export function HeadControlsPlace({ drawn }: { drawn: DrawnHead }): ReactNode {
  const tooltips = useTooltips();
  const { controlsRef, head, refusalHost } = drawn;
  const { actions, mark, replied, status, urgency } = head;
  const { assign, dismiss, more, mute, snooze } = actions;
  const muted = useMutedInDone(dismiss);
  const muteInMenu = dismiss !== undefined && mute?.inMenu === true;
  const inIssue = head.issue !== undefined;
  const wrap = head.flow === "wrap";
  const ofThread =
    wrap && dismiss !== undefined
      ? "@max-[24rem]/askhead:basis-full @max-[30rem]/askhead:pointer-coarse:-mr-2"
      : "";
  const below = inIssue ? "@max-[44rem]/askhead:col-span-2 @max-[44rem]/askhead:row-start-2" : "";
  return (
    <span
      className={
        wrap
          ? `flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 @max-[26rem]/askhead:gap-x-1 pointer-coarse:gap-y-2 ${below}`
          : `flex min-w-0 items-center gap-2 @max-[26rem]/askhead:gap-x-1 ${below}`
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
      {inIssue || assign === undefined || assign.inMenu ? null : (
        <Assign facts={assign.facts} refusalHost={refusalHost} />
      )}
      <span
        className={
          wrap
            ? `ml-auto flex max-w-full ${tooltips ? "shrink-0" : "min-w-0"} flex-wrap items-center justify-end gap-2 @max-[26rem]/askhead:gap-x-1 ${ofThread}`
            : "ml-auto flex shrink-0 items-center gap-2 @max-[26rem]/askhead:gap-x-1"
        }
      >
        {snooze === undefined ? null : <Snooze refusalHost={refusalHost} snooze={snooze} />}
        {dismiss === undefined ? null : (
          <RefusalHost.Provider value={refusalHost}>
            <DismissControl
              mute={mute !== undefined && !muteInMenu}
              place="head"
              shown
              thread={dismiss}
            />
          </RefusalHost.Provider>
        )}
        <More
          assign={assign?.inMenu === true ? assign.facts : undefined}
          more={more}
          mute={muteInMenu ? dismiss : undefined}
          refusalHost={refusalHost}
        />
      </span>
    </span>
  );
}

export function HeadKindPlace({ drawn }: { drawn: DrawnHead }): ReactNode {
  const { head } = drawn;
  if (head.kind === undefined) return null;
  return (
    <span
      className={
        head.issue === undefined
          ? "flex self-center justify-self-end"
          : "flex self-center justify-self-end @max-[44rem]/askhead:col-start-2 @max-[44rem]/askhead:row-start-1"
      }
    >
      <KindLabel {...head.kind} />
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
