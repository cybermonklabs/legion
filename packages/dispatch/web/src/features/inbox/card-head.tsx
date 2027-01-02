import type { InboxThreadType } from "@legion/contracts";
import {
  CardHeader,
  type CardHeaderIssue,
  type CardHeaderLink,
  type CardHeaderMarks,
  type CardHeaderNote,
  type CardHeaderPriority,
  type CardHeaderProps,
} from "@legion/design/compositions";
import { type ReactNode, useContext } from "react";
import { useHref, useLinkClickHandler } from "react-router-dom";

import { heldPress } from "../../components/held-press";
import { usePriorityPick } from "../../components/list/priority";
import { statusIconTestId } from "../../components/list/status-glyph";
import { ListPanel, type ListPanelFacts, useListControl } from "../../components/MultiSelect";
import { usePageWords } from "../../components/tooltips";
import { PHONE_VIEWPORT_QUERY, useMediaQuery } from "../../hooks/useDialog";
import { statusText } from "../../lib/issue-status";
import { useIssuePriority } from "../issue/useIssuePriority";
import { buildIssuePath, buildProjectPath } from "../refs/page-routes";
import { referenceTriggerProps } from "../refs/reference-trigger";
import { useFollowWorkspaceLink } from "../refs/WorkspaceLink";
import { ASSIGN_MARK, useHeadAssign } from "./AssignToMe";
import { dismissAct, useDismissPress } from "./DismissControl";
import { useHeadPin } from "./head-acts";
import { HeadMoreHung, useHeadMore } from "./head-more";
import type { HeadIssue, HeadMark, HeadPlaces, HeadPriority } from "./head-places";
import { useHeadSnooze } from "./head-snooze";
import { rowId } from "./list-row";
import { MARK_MARK, markBox } from "./MarkCheckbox";
import { usePaneItemHead } from "./pane-item-nav";
import { threadSign } from "./RowMarks";
import { ReadingViewSlotsContext } from "./reading-view-slots";
import { useRefusalNote } from "./refusal-note";
import { useThreadLine } from "./ThreadTitle";

const KIND_WORDS: Record<InboxThreadType, string> = {
  agent: "Agent message",
  approval: "Approval request",
  "check-in": "Check-in",
  comment: "Comment",
  decision: "Decision",
  message: "Message",
  question: "Question",
};

const SIGN_ONLY_UNDER = { ask: "22rem", thread: "30rem" } as const;

const CARD = "[data-ask-card], [data-inbox-thread-card], [data-inbox-row]";

const MARKS: CardHeaderMarks = {
  assign: { "data-head-assign": "" },
  assignButton: ASSIGN_MARK,
  controls: { "data-ask-head-controls": "" },
  copied: { "data-ask-copy-status": "" },
  dismiss: { "data-head-dismiss": "" },
  glyph: { "data-ask-glyph": "" },
  issue: { "data-ask-head-issue": "" },
  issueKey: { "data-ask-issue-key": "" },
  kindWord: { "data-ask-kind-word": "" },
  line: { "data-pane-head-line": "" },
  mark: MARK_MARK,
  more: { "data-ask-more": "" },
  note: { "data-ask-head-refusal": "" },
  pin: { "data-head-pin": "" },
  pinButton: { "data-card-pin": "" },
  priority: { "data-ask-head-priority": "", "data-ask-priority": "" },
  replied: { "data-inbox-reply-chip": "" },
  second: { "data-pane-head-second": "" },
  snoozed: { "data-ask-snoozed": "" },
  snoozeRoom: { "data-head-snooze-room": "" },
  snoozeSizes: { "data-head-snooze-sizes": "" },
  status: { "data-ask-head-status": "" },
  time: { "data-list-form": "relative", "data-list-part": "age" },
  unsnooze: { "data-inbox-unsnooze": "" },
};

const NO_PRIORITY = { from: null, level: null, own: null } as const;

function useHeadLink(to: string, workspace = false): Required<CardHeaderLink> {
  const follow = useLinkClickHandler<HTMLAnchorElement>(to);
  const openInWorkspace = useFollowWorkspaceLink();
  return {
    href: useHref(to),
    onFollow: (event) => {
      if (workspace) openInWorkspace(event);
      if (!event.defaultPrevented) follow(event);
    },
  };
}

function useHeadPriority(facts: HeadPriority | undefined): {
  readonly level: number | null;
  readonly note: CardHeaderNote | undefined;
  readonly panel: ListPanelFacts;
  readonly priority: CardHeaderPriority | undefined;
  readonly source: string | undefined;
} {
  const page = usePageWords();
  const issueKey = facts?.issueKey ?? "";
  const write = useIssuePriority(issueKey, facts?.priority ?? NO_PRIORITY);
  const { description, dimmed, list, refusal } = usePriorityPick(
    issueKey,
    write,
    facts?.disabled ?? true
  );
  const { from, level } = write.shown;
  const { button, name, nameId, panel, shownId } = useListControl({
    ...list,
    children: level === null ? "No priority" : `P${level}`,
  });
  const note = useRefusalNote("priority", {
    discard: write.discard,
    failed: refusal !== undefined,
    pending: write.pending,
    retry: write.retry,
    words: refusal ?? "",
  });
  const source = from === null ? undefined : ({ key: from, kind: "issue" } as const);
  const link = useHeadLink(source === undefined ? "" : buildIssuePath(source), true);
  if (facts === undefined) {
    return { level: null, note: undefined, panel: null, priority: undefined, source: undefined };
  }
  return {
    level,
    note,
    panel,
    priority: {
      chevron: facts.chevron,
      description,
      level,
      list: { button, name, nameId, shownId },
      source:
        source === undefined
          ? undefined
          : { ...link, issueKey: source.key, word: page?.CONTROL_LABELS.priority_from ?? "from" },
      waits: dimmed,
    },
    source: from ?? undefined,
  };
}

function useHeadIssue({ document, issue, session }: HeadIssue = {}): {
  readonly issue: CardHeaderIssue | undefined;
  readonly mark: Readonly<Record<`data-${string}`, string>> | undefined;
} {
  const route =
    issue !== undefined
      ? ({ key: issue.issueKey, kind: "issue" } as const)
      : document !== undefined
        ? ({ kind: "document", project: document.project, slug: document.slug } as const)
        : undefined;
  const to =
    session?.to ??
    issue?.to ??
    document?.to ??
    (route === undefined
      ? ""
      : route.kind === "issue"
        ? buildIssuePath(route)
        : buildProjectPath(route));
  const link = useHeadLink(to, session !== undefined);
  const mark = route === undefined ? undefined : referenceTriggerProps(route);
  if (issue !== undefined) {
    const { elementTiming, issueKey, title } = issue;
    return {
      issue: { ...link, elementTiming, issueKey, kind: "issue", title },
      mark: { "data-issue-unit": issueKey, ...mark },
    };
  }
  if (document !== undefined) {
    const { elementTiming, look, name, project } = document;
    return {
      issue: {
        ...link,
        elementTiming,
        kind: "document",
        name,
        note: "Project document",
        project,
        tall: look === "control",
      },
      mark,
    };
  }
  return {
    issue:
      session === undefined
        ? undefined
        : { ...link, elementTiming: session.elementTiming, kind: "session", name: session.name },
    mark: undefined,
  };
}

function headMark(mark: HeadMark | undefined, line: string | undefined): CardHeaderProps["mark"] {
  if (mark === undefined) return undefined;
  const [id, name] = mark.kind === "ask" ? [mark.id, mark.name] : [rowId(mark.row), line ?? ""];
  return markBox(id, mark.marked, name, mark.onMark);
}

function setPaneLine(line: HTMLElement): void {
  line
    .closest<HTMLElement>("[data-inbox-pane-content]")
    ?.style.setProperty("--pane-head-line", `${line.getBoundingClientRect().height}px`);
}

export function CardHead({
  copy,
  head,
}: {
  copy: string | undefined;
  head: HeadPlaces;
}): ReactNode {
  const page = usePageWords();
  const reading = useContext(ReadingViewSlotsContext) !== null;
  const inPane = usePaneItemHead();
  const phone = useMediaQuery(PHONE_VIEWPORT_QUERY);
  const { actions, kind, status, urgency } = head;
  const threadId = actions.dismiss?.thread_id;
  const priority = useHeadPriority(urgency.priority);
  const { issue, mark: issueMark } = useHeadIssue(head.issue);
  const marked = useThreadLine(head.mark?.kind === "thread" ? head.mark.thread : undefined);
  const assign = useHeadAssign(actions.assign);
  const snooze = useHeadSnooze(actions.snooze);
  const dismiss = useDismissPress(actions.dismiss);
  const dismissed = useThreadLine(dismiss === undefined ? undefined : actions.dismiss);
  const pin = useHeadPin(phone ? undefined : threadId);
  const more = useHeadMore({ ...actions.more, acts: threadId, assign: actions.assign });
  const notes = [priority.note, assign.note, ...snooze.notes, more.note].filter(
    (note) => note !== undefined
  );
  const copied = copy === undefined ? undefined : { "data-ask-copy": copy };
  const until = actions.snooze?.until ?? undefined;
  const word = urgency.word;
  return (
    <>
      <CardHeader
        actions={{
          assign: assign.press,
          dismiss: dismissAct(dismiss, dismissed.line),
          more: more.more,
          pin:
            pin === null
              ? undefined
              : {
                  label: pin.pinned ? "Unpin" : "Pin",
                  onPress: heldPress(false, pin.toggle).onClick,
                  pressed: pin.pinned,
                },
          snooze: snooze.snooze,
        }}
        flow={head.flow}
        issue={issue}
        issueWaits={head.issueHeld}
        kind={
          kind === undefined
            ? undefined
            : {
                sign: threadSign(kind.kind),
                signOnlyUnder:
                  kind.compactInTightHead === undefined
                    ? undefined
                    : SIGN_ONLY_UNDER[kind.compactInTightHead],
                word: KIND_WORDS[kind.kind],
              }
        }
        mark={headMark(head.mark, marked.line)}
        marks={{
          ...MARKS,
          dismissButton: dismiss === undefined ? undefined : { "data-inbox-dismiss": dismiss.id },
          head: { "data-ask-card-actions": "", "data-ask-card-head": "", ...copied },
          issueLink: issueMark,
          issueStatus:
            status?.issue === undefined
              ? undefined
              : {
                  "data-list-form": "glyph",
                  "data-list-part": "status",
                  "data-status-glyph": status.issue,
                  "data-testid": statusIconTestId(status.issue),
                },
          kind:
            kind === undefined ? undefined : { ...page?.pageChrome, "data-ask-kind": kind.kind },
          level: page?.authorText,
          list: {
            "data-list-form": "design",
            "data-list-part": "priority",
            "data-priority-control": String(priority.level ?? "none"),
          },
          noteRetry: page?.pageChrome,
          record:
            status?.record === undefined ? undefined : { "data-ask-state": status.record.state },
          source: { ...page?.pageChrome, "data-priority-source": "" },
          sourceLink:
            priority.source === undefined
              ? undefined
              : referenceTriggerProps({ key: priority.source, kind: "issue" }),
          until: until === undefined ? undefined : { "data-inbox-snoozed-until": until },
          urgency:
            word === undefined
              ? undefined
              : {
                  ...page?.pageChrome,
                  "data-ask-head-urgency": "",
                  "data-ask-urgency": word,
                  "data-list-form": "head",
                  "data-list-part": "urgency",
                },
        }}
        noteOver={CARD}
        notes={notes}
        onLineResize={inPane ? setPaneLine : undefined}
        palette={page === null ? undefined : "page"}
        place={reading ? "reading" : inPane ? "pane" : "card"}
        priority={priority.priority}
        replied={head.replied}
        status={
          status === undefined
            ? undefined
            : {
                issue:
                  status.issue === undefined
                    ? undefined
                    : { state: status.issue, word: statusText(status.issue) },
                record: status.record?.word,
              }
        }
        urgency={word === "med" ? "medium" : word}
      />
      <ListPanel panel={priority.panel} />
      <ListPanel panel={snooze.panel} />
      <HeadMoreHung hung={more.hung} />
      {marked.reads}
      {dismissed.reads}
    </>
  );
}
