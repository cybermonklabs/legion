import { inboxThreadRow } from "@legion/contracts/dispatch-api-constants";
import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { askThreadQuery } from "../../api/queries";
import type { MyReplyRow } from "../../api/types";
import { issueProject } from "../../lib/issue-key";
import { issuePriority } from "../issue/issue-priority";
import { blockFragment } from "../refs/block-reference";
import { buildReferencePath, documentRoute } from "../refs/routes";
import { ThreadHead, type ThreadHeadAsk, type ThreadHeadProps } from "../threads/ThreadHead";
import { threadOwner, threadReferenceRoute, threadType } from "./list-row";
import type { QuestionDocument } from "./ReadingPaneHead";

export function threadPagePath({
  questionDocument,
  sectionBlockId,
  thread,
}: {
  questionDocument?: QuestionDocument | undefined;
  sectionBlockId?: string | undefined;
  thread: Pick<MyReplyRow, "ref">;
}): string {
  const page =
    questionDocument === undefined
      ? thread.ref
      : buildReferencePath(
          documentRoute({
            issue_key: questionDocument.issueKey,
            kind: "doc",
            primary: questionDocument.document.primary,
            project: issueProject(questionDocument.issueKey),
            session_id: null,
            slug: questionDocument.document.slug,
          })
        );
  const block = sectionBlockId ?? questionDocument?.blockId;
  return block === undefined || block === null ? page : `${page}${blockFragment(block)}`;
}

interface ThreadPaneHeadProps {
  mark?: ThreadHeadProps["mark"];
  questionDocument?: QuestionDocument | undefined;
  sectionBlockId?: string | undefined;
  thread: MyReplyRow;
}

function RowThreadHead({
  ask,
  mark,
  questionDocument,
  sectionBlockId,
  thread,
}: ThreadPaneHeadProps & { ask?: ThreadHeadAsk }): ReactNode {
  const row = inboxThreadRow(thread);
  return (
    <ThreadHead
      ask={ask}
      dismissThread={thread}
      issueStatus={row.kind === "agent" ? undefined : row.issue_status}
      key={thread.thread_id}
      kind={threadType(thread)}
      mark={mark}
      openPage={threadPagePath({ questionDocument, sectionBlockId, thread })}
      owner={row.kind === "agent" ? { session: row.session } : threadOwner(row)}
      priority={row.kind === "agent" || row.issue === undefined ? undefined : issuePriority(row)}
      reference={threadReferenceRoute(thread)}
    />
  );
}

function AskRowThreadHead(props: ThreadPaneHeadProps): ReactNode {
  const ask = useQuery({ ...askThreadQuery(props.thread.thread_id), enabled: false }).data?.ask;
  return <RowThreadHead {...props} ask={ask} />;
}

export function ThreadPaneHead(props: ThreadPaneHeadProps): ReactNode {
  return props.thread.kind === "ask" ? (
    <AskRowThreadHead {...props} />
  ) : (
    <RowThreadHead {...props} />
  );
}
