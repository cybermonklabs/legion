import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useContext } from "react";

import { issueQuery } from "../../api/queries";
import type { InboxThreadType, MyReplyRow, OpenAskOwner } from "../../api/types";
import { usePaintMark } from "../../components/list/paint-mark";
import { askUrgency } from "../../components/list/urgency-words";
import { type AskCardHead, askHeadActs, askSettledState } from "../inbox/AskFrameHead";
import type { OwnedAsk } from "../inbox/ask-name";
import { CardHead } from "../inbox/card-head";
import type { InboxListRow } from "../inbox/list-row";
import { ReadingViewSlotsContext } from "../inbox/reading-view-slots";
import { useAskSnoozeState } from "../inbox/useAskSnooze";
import { useControlName } from "../inbox/useControlName";
import { useWithinIssue } from "../inbox/within-issue";
import { issuePriority, type PriorityView } from "../issue/issue-priority";
import { buildDispatchReference, type DispatchReferenceRoute } from "../refs/routes";
import { PHONE_VIEWPORT_QUERY, useMediaQuery } from "../shell/useDialog";

type ThreadHeadOwner = OpenAskOwner | { session: { id: string; name: string } } | null;

export interface ThreadHeadProps {
  ask?: OwnedAsk;
  askActs?: Pick<NonNullable<AskCardHead["actions"]>, "assigns" | "snoozes" | "viewer">;
  dismissThread?: MyReplyRow;
  issueStatus?: string;
  kind: InboxThreadType | undefined;
  mark?: {
    marked: boolean;
    onMark: (id: string, range: boolean) => void;
    row: InboxListRow;
    thread: MyReplyRow;
  };
  ofAsk?: boolean;
  openPage: string;
  opening?: boolean;
  owner: ThreadHeadOwner;
  priority?: PriorityView;
  reference?: DispatchReferenceRoute;
}

export function ThreadHead({
  ask,
  askActs,
  dismissThread,
  issueStatus,
  kind,
  mark,
  ofAsk = false,
  openPage,
  opening = false,
  owner,
  priority,
  reference,
}: ThreadHeadProps): ReactNode {
  const inReadingView = useContext(ReadingViewSlotsContext) !== null;
  const elementTiming = usePaintMark("inbox-content");
  const issue = owner !== null && "issue" in owner ? owner.issue : undefined;
  const document = owner !== null && "document" in owner ? owner.document : undefined;
  const session = owner !== null && "session" in owner ? owner.session : undefined;
  const needsIssue = issue !== undefined && (issueStatus === undefined || priority === undefined);
  const issueRead = useQuery({ ...issueQuery(issue?.key), enabled: needsIssue });
  const status = issueStatus ?? issueRead.data?.status;
  const issueClosed =
    issueRead.data === undefined ? status === "done" : issueRead.data.closed_at !== null;
  const within = useWithinIssue(issue?.key);
  const showOwner = !inReadingView && owner !== null && !within;
  const shownPriority =
    priority ?? (issueRead.data === undefined ? undefined : issuePriority(issueRead.data));
  const settled = ask === undefined ? undefined : askSettledState(ask);
  const handset = useMediaQuery(PHONE_VIEWPORT_QUERY);
  const { name, reads } = useControlName(ask, undefined);
  const snoozeState = useAskSnoozeState(
    ask?.id ?? "",
    askActs?.snoozes === true && ask?.state === "open",
    undefined
  );
  const acts =
    ask === undefined
      ? undefined
      : askHeadActs({
          actions: askActs,
          ask,
          issueKey: issue?.key ?? null,
          label: name,
          snoozeState,
        });
  return (
    <>
      <CardHead
        copy={reference === undefined ? undefined : buildDispatchReference(reference)}
        head={{
          actions: {
            assign:
              acts?.assign === undefined ? undefined : { facts: acts.assign, inMenu: handset },
            dismiss: dismissThread,
            more: {
              ...(acts?.more ?? {
                label: "",
                namesQuestion: false,
                sessionAuthor:
                  session === undefined
                    ? undefined
                    : { id: session.id, title: session.name || undefined },
              }),
              openPage,
              reference,
            },
            mute: dismissThread === undefined ? undefined : { inMenu: inReadingView && handset },
            snooze: acts?.snooze,
          },
          flow: ofAsk ? "wrap" : "line",
          issue: showOwner
            ? {
                document:
                  document === undefined
                    ? undefined
                    : {
                        elementTiming,
                        look: "text",
                        name: document.name,
                        project: document.project,
                        slug: document.slug,
                      },
                issue:
                  issue === undefined
                    ? undefined
                    : { elementTiming, issueKey: issue.key, title: issue.title },
                session:
                  session === undefined
                    ? undefined
                    : { elementTiming, name: session.name, to: openPage },
              }
            : undefined,
          kind:
            kind === undefined
              ? undefined
              : {
                  compact: false,
                  compactInTightHead: ofAsk && !showOwner ? "thread" : undefined,
                  kind,
                },
          mark: showOwner && mark !== undefined ? { kind: "thread", ...mark } : undefined,
          status:
            opening || (status === undefined && settled?.word === undefined)
              ? undefined
              : {
                  issue: status,
                  record:
                    settled?.word === undefined || ask === undefined
                      ? undefined
                      : { state: ask.state, version: settled.version, word: settled.word },
                },
          urgency: {
            priority:
              issue === undefined || shownPriority === undefined
                ? undefined
                : {
                    chevron: ask === undefined || ask.state === "open",
                    disabled: issueClosed,
                    issueKey: issue.key,
                    priority: shownPriority,
                  },
            word: ask === undefined ? undefined : askUrgency(ask.urgency),
          },
        }}
      />
      {reads}
    </>
  );
}
