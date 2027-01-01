import { actorActText } from "@legion/contracts/actor-label";
import { Fragment, type ReactNode, useLayoutEffect, useMemo, useState } from "react";
import type { DisplayTree, SearchAsk } from "../../api/types";
import { Timestamp } from "../../components/list/age";
import { badgeLow, textPrimaryOnSurface } from "../../theme/classes";
import { textMutedOnSurfaceMuted, textSecondaryOnSurface } from "../../theme/shell-classes";
import { AskResolutionLine } from "../refs/AgentName";
import { MarkdownBody } from "../refs/MarkdownBody";
import { MarkdownPreview } from "../refs/MarkdownPreview";
import { drawWithEngine, loadedEngine } from "../refs/markdown-engine";
import {
  commentCount,
  cutScope,
  EMPTY_CUT,
  type TaskCommentScope,
  taskFormOrdinals,
  WHOLE_TEXT,
} from "../refs/task-comments";
import type { TextSource } from "../refs/text-references";
import { textHead, treeHead } from "../refs/tree-fragment";

function askStateLabel(ask: SearchAsk): string {
  if (ask.state === "open") return "Open";
  if (ask.state === "answered") return "Answered";
  return ask.answer === undefined ? "Closed, no answer" : "Closed after an answer";
}

export const ANSWER_PREVIEW_CHARS = 280;

function useAnswerHeadScope(
  whole: DisplayTree | undefined,
  head: DisplayTree | undefined
): TaskCommentScope {
  const [scope, setScope] = useState<TaskCommentScope>(EMPTY_CUT);
  useLayoutEffect(() => {
    if (whole === undefined || head === undefined) {
      setScope(EMPTY_CUT);
      return;
    }
    return drawWithEngine(whole, (document) => {
      const cut = document === undefined ? undefined : loadedEngine()?.draw(head);
      if (document === undefined || cut === undefined) {
        setScope(EMPTY_CUT);
        return;
      }
      const kept = commentCount(cut);
      setScope(cutScope(taskFormOrdinals(document).filter((ordinal) => ordinal < kept)));
    });
  }, [head, whole]);
  return scope;
}

export function AskHitStatus({
  ask,
  linkLook,
  muted,
  source,
}: {
  ask: SearchAsk;
  linkLook?: "text";
  muted: boolean;
  source?: TextSource;
}): ReactNode {
  const answer = ask.state === "open" ? undefined : ask.answer;
  const whole = answer?.text_tree;
  const head = useMemo(
    () => (whole === undefined ? undefined : treeHead(whole, ANSWER_PREVIEW_CHARS)),
    [whole]
  );
  const headScope = useAnswerHeadScope(whole, head);
  const resolution = ask.resolution;
  return (
    <div
      className={`mt-1 min-w-0 text-xs ${muted ? textMutedOnSurfaceMuted : textSecondaryOnSurface}`}
    >
      <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
        <span
          className={`inline-flex min-h-5 items-center rounded-full px-2 font-medium ${badgeLow.bg} ${badgeLow.text}`}
        >
          {askStateLabel(ask)}
        </span>
        {ask.state === "resolved" && resolution !== undefined ? (
          <span className="min-w-0 [overflow-wrap:anywhere]">
            <AskResolutionLine agent="static" resolution={resolution} /> ·{" "}
            <Timestamp at={resolution.at} />
          </span>
        ) : null}
        {answer === undefined ? null : (
          <span
            className={`min-w-0 [overflow-wrap:anywhere] ${ask.state === "resolved" ? "basis-full" : ""}`}
          >
            {actorActText(answer.user, answer.act)} · <Timestamp at={answer.at} /> ·{" "}
            {(answer.selected ?? []).length === 0 ? (
              "No option chosen"
            ) : (
              <>
                Chose{" "}
                {(answer.selected ?? []).map((label, index) => (
                  <Fragment key={label}>
                    {index === 0 ? null : ", "}
                    {}
                    <MarkdownBody
                      taskComments={WHOLE_TEXT}
                      markdown={label}
                      source={source}
                      surface="search-ask-chosen-options"
                      tree={answer.selected_trees?.[index]}
                      variant="inline"
                      wholeText
                    />
                  </Fragment>
                ))}
              </>
            )}
          </span>
        )}
      </div>
      {answer === undefined || answer.text === null || answer.text === "" ? null : (
        <MarkdownPreview
          className={`mt-1 ${muted ? textMutedOnSurfaceMuted : textPrimaryOnSurface}`}
          lines={3}
          linkLook={linkLook}
          markdown={textHead(answer.text, ANSWER_PREVIEW_CHARS)}
          source={source}
          surface="search-ask-status"
          taskComments={headScope}
          tree={head}
          wholeText
        />
      )}
    </div>
  );
}
