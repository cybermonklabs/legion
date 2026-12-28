import { useQuery } from "@tanstack/react-query";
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
import { IssueLine } from "../../issue-page/BlockedByControl";
import { DetailsErrorLine, useTitlesRetry } from "../../issue-page/details-error";
import { DeletedLine, useNodeLine } from "../../issue-page/node-line";
import { PROPERTY_LABELS } from "../../issue-page/property-labels";
import { NODE_REFERENCES_WORDS } from "../../issue-page/page-words";
import { type BlockItemKind, routeItem } from "../../refs/block-reference";
import { EditedMark } from "../../refs/PostMarks";
import { postDeletion } from "../../refs/post-marks";
import {
  askQuery,
  commentQuery,
  EVENT_FRESH,
  messageQuery,
  standsFailed,
} from "../../refs/reference-target";
import {
  buildDispatchReference,
  type DispatchReferenceRoute,
  parseNodeReference,
  referenceHref,
} from "../../refs/routes";
import { askTextSource, textSourceOf } from "../../refs/text-references";
import { SidebarRow } from "../IssueSidebar";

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

export function IssueRelationRows({ issue }: { issue: IssueDetails }): ReactNode {
  const { duplicate_of: duplicate, filed_from: filed } = issue;
  const filedRoute = filed === undefined ? undefined : parseNodeReference(filed);
  const item = filedRoute === undefined ? undefined : routeItem(filedRoute);
  const duplicateRef = duplicate ? buildDispatchReference({ key: duplicate, kind: "issue" }) : undefined;
  const refs = [duplicateRef, item === undefined ? undefined : filed].filter(
    (ref): ref is string => ref !== undefined
  );
  const namesOptions = referenceTargetsQuery(refs);
  const names = useQuery({ ...namesOptions, ...EVENT_FRESH, enabled: refs.length > 0 });
  const duplicateRow = useRef<HTMLDivElement>(null);
  const filedRow = useRef<HTMLDivElement>(null);
  const duplicateRetry = useTitlesRetry(names, namesOptions.queryKey, () =>
    duplicateRow.current?.querySelector<HTMLElement>("a[href]")
  );
  const filedRetry = useTitlesRetry(names, namesOptions.queryKey, () =>
    filedRow.current?.querySelector<HTMLElement>("a[href]")
  );
  const nameFailed = standsFailed(names);
  return (
    <>
      {duplicateRef === undefined || duplicate === undefined ? null : (
        <SidebarRow label={PROPERTY_LABELS.duplicate_of}>
          <div className="w-full min-w-0" ref={duplicateRow}>
            <IssueLine issueKey={duplicate} title={names.data?.targets.find((target) => target.ref === duplicateRef)?.name} />
            {nameFailed ? (
              <DetailsErrorLine message="Could not read the duplicate issue's title." retrying={names.isFetching} {...duplicateRetry} />
            ) : null}
          </div>
        </SidebarRow>
      )}
      {filedRoute === undefined || item === undefined ? null : (
        <SidebarRow label={PROPERTY_LABELS.filed_from}>
          <div className="w-full min-w-0" ref={filedRow}>
            <FiledFrom item={item} route={filedRoute} target={names.data?.targets.find((target) => target.ref === filed)} />
            {nameFailed ? (
              <DetailsErrorLine message="Could not read what this issue was filed from." retrying={names.isFetching} {...filedRetry} />
            ) : null}
          </div>
        </SidebarRow>
      )}
    </>
  );
}

function FiledFrom({ item, route, target }: {
  item: FiledItem;
  route: DispatchReferenceRoute;
  target: ReferenceTarget | undefined;
}): ReactNode {
  const key = "key" in route ? route.key : undefined;
  const deleted = postDeletion(target);
  const worded = target !== undefined && target.gone !== true && deleted === null;
  const askOptions = askQuery(item.kind === "ask" ? item.id : undefined);
  const commentOptions = commentQuery(item.kind === "comment" ? item.id : undefined);
  const messageOptions = messageQuery(key, item.kind === "message" ? item.id : undefined);
  const ask = useQuery({ ...askOptions, ...EVENT_FRESH, enabled: worded && item.kind === "ask", select: askText });
  const comment = useQuery({ ...commentOptions, ...EVENT_FRESH, enabled: worded && item.kind === "comment", select: commentText });
  const message = useQuery({ ...messageOptions, ...EVENT_FRESH, enabled: worded && item.kind === "message" && key !== undefined, select: messageText });
  const answer = item.kind === "ask" ? ask : item.kind === "comment" ? comment : message;
  const queryKey = item.kind === "ask" ? askOptions.queryKey : item.kind === "comment" ? commentOptions.queryKey : messageOptions.queryKey;
  const text = worded ? answer.data : undefined;
  const { line, reads } = useNodeLine({
    id: item.id,
    source: text?.source,
    text: text?.text ?? "",
    tree: text?.tree,
    type: item.kind,
  }, { surface: "node-row-parent-line" });
  const link = useRef<HTMLAnchorElement>(null);
  const retry = useTitlesRetry(answer, queryKey, () => link.current);
  const href = referenceHref(route);
  const word = NODE_REFERENCES_WORDS.kinds[item.kind];
  if (target?.gone === true) return <span>{word} · Deleted</span>;
  const content = deleted === null ? <>{word}{line ? ` · ${line}` : null}<EditedMark at={text === undefined ? undefined : target?.edited_at} /></> : <>{word} · <DeletedLine deleted={deleted} /></>;
  return (
    <>
      {reads}
      {href === undefined ? content : (
        <Link className={`dispatch-inline-link [overflow-wrap:anywhere] ${linkText} ${linkHoverText}`} ref={link} to={href}>{content}</Link>
      )}
      {worded && standsFailed(answer) ? (
        <DetailsErrorLine message="Could not read what this issue was filed from." retrying={answer.isFetching} {...retry} />
      ) : null}
    </>
  );
}
