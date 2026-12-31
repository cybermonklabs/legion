import { type QueryClient, useMutation, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useRef } from "react";
import { Link } from "react-router-dom";

import { referenceTargetsQuery } from "../../../api/queries";
import type {
  AskRead,
  CommentRead,
  IssueDetails,
  MessageRead,
  ReferenceTarget,
} from "../../../api/types";
import { linkHoverText, linkText } from "../../../theme/shell-classes";
import { useCachedAgentText } from "../../refs/AgentName";
import { BLOCK_ITEM_WORDS } from "../../refs/block-item-words";
import { type BlockItemKind, routeItem } from "../../refs/block-reference";
import {
  firstLineReading,
  type FirstLineReading,
  useFirstLine,
} from "../../refs/first-line-reading";
import { DeletedBody, EditedMark } from "../../refs/PostMarks";
import { POST_MARK_WORDS, type PostDeletion, postDeletion } from "../../refs/post-marks";
import { askQuery, commentQuery, messageQuery } from "../../refs/reference-target";
import {
  buildDispatchReference,
  type DispatchReferenceRoute,
  parseNodeReference,
  referenceHref,
} from "../../refs/routes";
import { askTextSource, textSourceOf } from "../../refs/text-references";
import { DeletedLine } from "../DeletedLine";
import { DetailsErrorLine, useRetryHandOff } from "../details-error";
import { IssueLine } from "../IssueLine";
import { SidebarRow } from "../IssueSidebar";
import { authorText, pageChrome } from "../page-text-marks";
import { PROPERTY_LABELS } from "../property-labels";

const FILED_FROM_UNREADABLE = "Could not read what this issue was filed from.";

const askText = ({ ask }: AskRead) => ({
  source: askTextSource(ask),
  text: ask.question,
  tree: ask.question_tree,
});
const commentText = ({ comment }: CommentRead) => ({
  source: textSourceOf("comment", comment.id, comment.issue_key, comment.question_document),
  text: comment.body,
  tree: comment.body_tree,
});
const messageText = ({ message }: MessageRead) => ({
  source: textSourceOf("message", message.id, message.issue_key, message.question_document),
  text: message.body,
  tree: message.body_tree,
});

interface FiledItem {
  readonly id: string;
  readonly kind: BlockItemKind;
}

async function readTarget(
  client: QueryClient,
  reference: string
): Promise<ReferenceTarget | undefined> {
  const { targets } = await client.fetchQuery({
    ...referenceTargetsQuery([reference]),
    staleTime: 0,
  });
  return targets.find((target) => target.ref === reference);
}

async function readPostedText(client: QueryClient, item: FiledItem, issueKey: string | undefined) {
  switch (item.kind) {
    case "ask":
      return askText(await client.fetchQuery({ ...askQuery(item.id), staleTime: 0 }));
    case "comment":
      return commentText(await client.fetchQuery({ ...commentQuery(item.id), staleTime: 0 }));
    case "message":
      return issueKey === undefined
        ? undefined
        : messageText(await client.fetchQuery({ ...messageQuery(issueKey, item.id), staleTime: 0 }));
  }
}

type FiledRead =
  | { readonly kind: "deleted"; readonly deleted: PostDeletion }
  | { readonly kind: "gone" }
  | {
      readonly kind: "post";
      readonly editedAt: string | null | undefined;
      readonly issue: string | undefined;
      readonly reading: FirstLineReading;
    };

async function retryFiledFrom(
  client: QueryClient,
  item: FiledItem,
  reference: string,
  key: string | undefined
): Promise<FiledRead | undefined> {
  const target = await readTarget(client, reference);
  if (target === undefined) return undefined;
  const deleted = postDeletion(target);
  if (deleted !== null) return { kind: "deleted", deleted };
  if (target.gone === true) return { kind: "gone" };
  const post = await readPostedText(client, item, key);
  if (post === undefined) return undefined;
  return {
    kind: "post",
    editedAt: target.edited_at,
    issue: post.source?.issue,
    reading: firstLineReading(post.text, post.tree),
  };
}

export function IssueRelationRows({ issue }: { issue: IssueDetails }): ReactNode {
  const { duplicate_of: duplicate, filed_from: filed } = issue;
  const filedRoute = filed === undefined ? undefined : parseNodeReference(filed);
  const item = filedRoute === undefined ? undefined : routeItem(filedRoute);
  return (
    <>
      {duplicate ? (
        <DuplicateOf
          issueKey={duplicate}
          key={`${issue.key}:${duplicate}`}
          title={issue.duplicate_of_title}
        />
      ) : null}
      {filed === undefined || filedRoute === undefined || item === undefined ? null : (
        <FiledFrom
          deleted={postDeletion({
            deleted_at: issue.filed_from_deleted_at ?? null,
            deleted_by: issue.filed_from_deleted_by ?? null,
          })}
          editedAt={issue.filed_from_edited_at}
          item={item}
          key={`${issue.key}:${filed}`}
          markdown={issue.filed_from_line}
          reference={filed}
          route={filedRoute}
        />
      )}
    </>
  );
}

function DuplicateOf({
  issueKey,
  title,
}: {
  issueKey: string;
  title: string | undefined;
}): ReactNode {
  const client = useQueryClient();
  const row = useRef<HTMLDivElement>(null);
  const retry = useRetryHandOff(() => row.current?.querySelector<HTMLElement>("a[href]"));
  const read = useMutation({
    mutationFn: async () => {
      const reference = buildDispatchReference({ key: issueKey, kind: "issue" });
      return (await readTarget(client, reference))?.name;
    },
  });
  const name = title ?? read.data;
  return (
    <SidebarRow label={PROPERTY_LABELS.duplicate_of}>
      <div className="w-full min-w-0" ref={row}>
        <IssueLine issueKey={issueKey} title={name} />
        {name === undefined ? (
          <DetailsErrorLine
            message="Could not read the duplicate issue's title."
            onRetry={() => read.mutate()}
            retrying={read.isPending}
            {...retry}
          />
        ) : null}
      </div>
    </SidebarRow>
  );
}

function FiledFrom({
  deleted,
  editedAt,
  item,
  markdown,
  reference,
  route,
}: {
  deleted: PostDeletion | null;
  editedAt: string | null | undefined;
  item: FiledItem;
  markdown: string | undefined;
  reference: string;
  route: DispatchReferenceRoute;
}): ReactNode {
  const client = useQueryClient();
  const link = useRef<HTMLAnchorElement>(null);
  const retry = useRetryHandOff(() => link.current);
  const agents = useCachedAgentText();
  const key = "key" in route ? route.key : undefined;
  const read = useMutation({ mutationFn: () => retryFiledFrom(client, item, reference, key) });
  const fallback = deleted === null && markdown === undefined ? read.data : undefined;
  const href = referenceHref(route);
  let detail: ReactNode;
  if (deleted !== null) {
    detail = (
      <>
        {" · "}
        <DeletedBody
          {...(deleted.by === null ? {} : { actorName: agents.author(deleted.by) })}
          deleted={deleted}
          marks={{ own: pageChrome, theirs: authorText }}
        />
      </>
    );
  } else if (fallback?.kind === "deleted") {
    detail = (
      <>
        {" · "}
        <DeletedLine deleted={fallback.deleted} />
      </>
    );
  } else if (fallback?.kind === "gone") {
    detail = <> · {POST_MARK_WORDS.deleted}</>;
  } else {
    detail = (
      <>
        {fallback?.kind === "post" ? (
          <FiledFromLine issue={fallback.issue} readNames reading={fallback.reading} />
        ) : markdown === undefined || markdown === "" ? null : (
          <FiledFromLine issue={key} reading={{ markdown }} />
        )}
        <EditedMark at={editedAt ?? fallback?.editedAt} />
      </>
    );
  }
  const content = (
    <>
      {BLOCK_ITEM_WORDS[item.kind]}
      {detail}
    </>
  );
  return (
    <SidebarRow label={PROPERTY_LABELS.filed_from}>
      <div className="w-full min-w-0">
        {href === undefined ? (
          content
        ) : (
          <Link
            className={`dispatch-inline-link [overflow-wrap:anywhere] ${linkText} ${linkHoverText}`}
            ref={link}
            to={href}
          >
            {content}
          </Link>
        )}
        {deleted === null && markdown === undefined && fallback === undefined ? (
          <DetailsErrorLine
            message={FILED_FROM_UNREADABLE}
            onRetry={() => read.mutate()}
            retrying={read.isPending}
            {...retry}
          />
        ) : null}
      </div>
    </SidebarRow>
  );
}

function FiledFromLine({
  issue,
  readNames = false,
  reading,
}: {
  issue: string | undefined;
  readNames?: boolean;
  reading: FirstLineReading;
}): ReactNode {
  const { line, reads } = useFirstLine(reading, { issue, surface: "node-row-parent-line" });
  return (
    <>
      {readNames ? reads : null}
      {line ? ` · ${line}` : null}
    </>
  );
}
