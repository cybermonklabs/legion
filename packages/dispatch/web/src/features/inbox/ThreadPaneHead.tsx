import type { Ask, MyReplyRow } from "@legion/contracts";
import { inboxThreadRow } from "@legion/contracts/dispatch-api-constants";
import { useQuery } from "@tanstack/react-query";
import { lazy, type ReactNode, Suspense, useCallback, useState } from "react";

import { useReadState } from "../../api/page-error";
import { askThreadQuery, whoAmIQuery } from "../../api/queries";
import { issuePriority } from "../issue/issue-priority";
import { blockFragment } from "../refs/block-reference";
import { ThreadHead, type ThreadHeadProps } from "../threads/ThreadHead";
import type { AskCardHead } from "./AskFrameHead";
import { checkInIssueOf } from "./check-ins/check-in-rows";
import { type HeadMenuSection, HeadMenuSectionContext } from "./head-acts";
import { threadOwner, threadReferenceRoute, threadType } from "./list-row";

const CheckInMoreSection = lazy(() =>
  import("./check-ins/CheckInMoreSection").then((module) => ({
    default: module.CheckInMoreSection,
  }))
);
const NewCheckInDialog = lazy(() =>
  import("./check-ins/CheckInMoreSection").then((module) => ({ default: module.NewCheckInDialog }))
);

function threadPagePath({
  sectionBlockId,
  thread,
}: {
  sectionBlockId?: string | undefined;
  thread: Pick<MyReplyRow, "ref">;
}): string {
  return sectionBlockId === undefined
    ? thread.ref
    : `${thread.ref}${blockFragment(sectionBlockId)}`;
}

interface ThreadPaneHeadProps {
  mark?: ThreadHeadProps["mark"];
  sectionBlockId?: string | undefined;
  thread: MyReplyRow;
}

export function useReplyAskActs(
  ask: Pick<Ask, "state"> | undefined
): Pick<NonNullable<AskCardHead["actions"]>, "assigns" | "snoozes" | "viewer"> {
  const viewer = useQuery(whoAmIQuery()).data?.login;
  return { assigns: ask?.state === "open", snoozes: true, viewer };
}

function RowThreadHead({
  ask,
  askActs,
  mark,
  opening = false,
  sectionBlockId,
  thread,
}: ThreadPaneHeadProps & Pick<ThreadHeadProps, "ask" | "askActs" | "opening">): ReactNode {
  const row = inboxThreadRow(thread);
  const issueKey = checkInIssueOf(thread);
  const [choosing, setChoosing] = useState<string>();
  const section = useCallback<HeadMenuSection>(
    (threadId, close) =>
      issueKey === undefined ? null : (
        <Suspense fallback={null}>
          <CheckInMoreSection
            close={close}
            issueKey={issueKey}
            onChooseAgent={() => {
              close();
              setChoosing(threadId);
            }}
            threadId={threadId}
          />
        </Suspense>
      ),
    [issueKey]
  );
  const head = (
    <ThreadHead
      ask={ask}
      askActs={askActs}
      dismissThread={thread}
      issueStatus={row.kind === "agent" ? undefined : row.issue_status}
      key={thread.thread_id}
      kind={threadType(thread)}
      mark={mark}
      menuSectionOf={issueKey === undefined ? undefined : thread.thread_id}
      ofAsk={thread.kind === "ask"}
      openPage={threadPagePath({ sectionBlockId, thread })}
      opening={opening}
      owner={row.kind === "agent" ? { session: row.session } : threadOwner(row)}
      priority={row.kind === "agent" || row.issue === undefined ? undefined : issuePriority(row)}
      reference={threadReferenceRoute(thread)}
    />
  );
  return issueKey === undefined ? (
    head
  ) : (
    <HeadMenuSectionContext value={section}>
      {head}
      {choosing === thread.thread_id ? (
        <Suspense fallback={null}>
          <NewCheckInDialog
            issueKey={issueKey}
            onClose={() => setChoosing(undefined)}
            threadId={choosing}
          />
        </Suspense>
      ) : null}
    </HeadMenuSectionContext>
  );
}

function AskRowThreadHead(props: ThreadPaneHeadProps): ReactNode {
  const options = askThreadQuery(props.thread.thread_id);
  const read = useQuery({ ...options, enabled: false });
  const { replaced } = useReadState(options.queryKey);
  const ask = replaced ? undefined : read.data?.ask;
  const askActs = useReplyAskActs(ask);
  return <RowThreadHead {...props} ask={ask} askActs={askActs} opening={read.isPending} />;
}

export function ThreadPaneHead(props: ThreadPaneHeadProps): ReactNode {
  return props.thread.kind === "ask" ? (
    <AskRowThreadHead {...props} />
  ) : (
    <RowThreadHead {...props} />
  );
}
