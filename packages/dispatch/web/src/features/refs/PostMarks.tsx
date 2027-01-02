import { type ReactNode, useEffect } from "react";
import { Timestamp } from "../../components/list/age";
import { textMutedOnSurface, textMutedOnSurfaceMuted } from "../../theme/shell-classes";
import { AgentName } from "./AgentName";
import { POST_MARK_WORDS, type PostDeletion } from "./post-marks";

export function DeletedBody({
  actorName,
  className = "",
  deleted,
  elementTiming,
  marks,
  onGrey = false,
  onRendered,
}: {
  actorName?: string;
  className?: string;
  deleted: PostDeletion;
  elementTiming?: string;
  marks?: {
    readonly own: Readonly<Record<string, string>>;
    readonly theirs: Readonly<Record<string, string>>;
  };
  onGrey?: boolean;
  onRendered?: () => void;
}): ReactNode {
  useEffect(() => onRendered?.(), [onRendered]);
  const actor =
    deleted.by === null
      ? undefined
      : (actorName ?? <AgentName actor={deleted.by} inline kind="static" />);
  const time = <Timestamp at={deleted.at} />;
  return (
    <span
      className={`italic ${onGrey ? textMutedOnSurfaceMuted : textMutedOnSurface} ${className}`}
      data-post-deleted=""
      {...{ elementtiming: elementTiming }}
      {...marks?.own}
    >
      {actor === undefined ? (
        POST_MARK_WORDS.deleted
      ) : (
        <>
          {POST_MARK_WORDS.deleted_by}{" "}
          {marks === undefined ? actor : <span {...marks.theirs}>{actor}</span>}
        </>
      )}{" "}
      · {marks === undefined ? time : <span {...marks.theirs}>{time}</span>}
    </span>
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
