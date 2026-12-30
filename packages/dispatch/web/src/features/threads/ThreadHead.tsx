import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useContext } from "react";

import { issueQuery } from "../../api/queries";
import type { InboxThreadType, MyReplyRow, OpenAskOwner } from "../../api/types";
import { askUrgency } from "../../components/list/urgency-words";
import { askSettledState, sessionHandles } from "../inbox/AskFrameHead";
import type { OwnedAsk } from "../inbox/ask-name";
import { CardHead } from "../inbox/card-head";
import type { InboxListRow } from "../inbox/list-row";
import { ReadingViewSlotsContext } from "../inbox/reading-view-slots";
import { useWithinIssue } from "../inbox/within-issue";
import { issuePriority, type PriorityView } from "../issue/issue-priority";
import { buildDispatchReference, type DispatchReferenceRoute } from "../refs/routes";
import { PHONE_VIEWPORT_QUERY, useMediaQuery } from "../shell/useDialog";

type ThreadHeadOwner = OpenAskOwner | { session: { id: string; name: string } } | null;

export type ThreadHeadAsk = OwnedAsk;

export interface ThreadHeadProps {
  ask?: ThreadHeadAsk;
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
  const handset = useMediaQuery(PHONE_VIEWPORT_QUERY);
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
  const sessionAuthor =
    session === undefined
      ? ask === undefined
        ? undefined
        : sessionHandles(ask.author)
      : { id: session.id, title: session.name || undefined };
  return (
    <CardHead
      copy={reference === undefined ? undefined : buildDispatchReference(reference)}
      head={{
        actions: {
          dismiss: dismissThread,
          more: {
            name:
              ask === undefined
                ? { kind: "label", label: "", namesQuestion: false }
                : { ask, kind: "ask" },
            openPage,
            reference,
            sessionAuthor,
          },
          mute: dismissThread === undefined ? undefined : { inMenu: inReadingView && handset },
        },
        flow: ofAsk ? "wrap" : "line",
        issue: showOwner
          ? {
              document:
                document === undefined
                  ? undefined
                  : {
                      elementTiming: "inbox-content",
                      look: "text",
                      name: document.name,
                      project: document.project,
                      slug: document.slug,
                    },
              issue:
                issue === undefined
                  ? undefined
                  : { elementTiming: "inbox-content", issueKey: issue.key, title: issue.title },
              session:
                session === undefined
                  ? undefined
                  : { elementTiming: "inbox-content", name: session.name, to: openPage },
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
  );
}
