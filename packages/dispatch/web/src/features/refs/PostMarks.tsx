import { type ReactNode, useEffect } from "react";

import { InboxOpenTextBox } from "../../components/InboxOpenTextBox";
import { Timestamp } from "../../components/list/age";
import { INBOX_OPEN_BODY_ATTRIBUTE } from "../../lib/timing-contract";
import { textMutedOnSurface } from "../../theme/shell-classes";
import { AgentName } from "./AgentName";
import { POST_MARK_WORDS, type PostDeletion } from "./post-marks";

export function DeletedBody({
  actorName,
  className = "",
  deleted,
  elementTiming,
  inboxOpenTiming,
  marks,
  onRendered,
}: {
  actorName?: string;
  className?: string;
  deleted: PostDeletion;
  elementTiming?: string;
  inboxOpenTiming?: string | undefined;
  marks?: {
    readonly own: Readonly<Record<string, string>>;
    readonly theirs: Readonly<Record<string, string>>;
  };
  onRendered?: () => void;
}): ReactNode {
  useEffect(() => onRendered?.(), [onRendered]);
  const actor =
    deleted.by === null
      ? undefined
      : (actorName ?? <AgentName actor={deleted.by} inline kind="static" />);
  const time = <Timestamp at={deleted.at} />;
  const line = (
    <>
      {actor === undefined ? (
        POST_MARK_WORDS.deleted
      ) : (
        <>
          {POST_MARK_WORDS.deleted_by}{" "}
          {marks === undefined ? actor : <span {...marks.theirs}>{actor}</span>}
        </>
      )}{" "}
      · {marks === undefined ? time : <span {...marks.theirs}>{time}</span>}
    </>
  );
  const deletedClass = `italic ${textMutedOnSurface} ${className}`;
  return inboxOpenTiming === undefined ? (
    <span
      className={deletedClass}
      data-post-deleted=""
      {...{ elementtiming: elementTiming }}
      {...marks?.own}
    >
      {line}
    </span>
  ) : (
    <div {...{ [INBOX_OPEN_BODY_ATTRIBUTE]: "" }}>
      <InboxOpenTextBox
        attributes={{ className: deletedClass, "data-post-deleted": "", ...marks?.own }}
        element="div"
        identifier={inboxOpenTiming}
        shows={[deleted.at, deleted.by?.id ?? "", actorName ?? ""]}
      >
        {line}
      </InboxOpenTextBox>
    </div>
  );
}

export function EditedMark({
  at,
  className,
  deleted,
  marks,
}: {
  at: string | null | undefined;
  className?: string;
  deleted?: PostDeletion | null;
  marks?: Readonly<Record<string, string>>;
}): ReactNode {
  if (at === null || at === undefined || (deleted ?? null) !== null) return null;
  const mark = ` · ${POST_MARK_WORDS.edited}`;
  return className === undefined && marks === undefined ? (
    mark
  ) : (
    <span className={className} {...marks}>
      {mark}
    </span>
  );
}
